package downloads

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/fetch/fetchtest"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// world is a machine with its cards and, outside, the servers of the publishers.
type world struct {
	*testing.T
	h  *sim.Host
	fw *firmware.Manager
	e  *plan.Engine
	w  *Watcher
	o  Options

	mu    sync.Mutex
	mode  string
	intel bool
	asked []string // the paths, in order
	files map[string]func(http.ResponseWriter, *http.Request)
	// signed is when LVFS signed the catalogue, zero when it did not.
	signed time.Time
}

func open(t *testing.T, vms ...sim.VM) *world {
	t.Helper()
	x := &world{T: t, mode: Auto, signed: time.Now().Add(-time.Hour), files: map[string]func(http.ResponseWriter, *http.Request){}}
	x.h = sim.New(sim.Options{Platform: model.Proxmox, Cards: []sim.CardOptions{sim.GunnirB50(3)}, VMs: vms})
	x.h.Set("/proc/meminfo", "MemTotal: 64000000 kB\nMemAvailable:   32000000 kB\n")
	x.h.Handle("7zzs", func(_ context.Context, c host.Cmd) (host.Result, error) {
		out := strings.TrimPrefix(c.Args[3], "-o")
		b, err := os.ReadFile(c.Args[4])
		os.MkdirAll(out, 0o700)
		return host.Result{}, errors.Join(err, os.WriteFile(filepath.Join(out, "firmware.xml"), b, 0o600))
	})
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if x.fw, err = firmware.New(x.h, filepath.Join(dir, "firmware"), store); err != nil {
		t.Fatal(err)
	}
	c := fetch.New("test", fetchtest.Transport(t, func(w http.ResponseWriter, r *http.Request) {
		x.mu.Lock()
		x.asked = append(x.asked, r.URL.Path)
		f := x.files[path.Base(r.URL.Path)]
		x.mu.Unlock()
		if f == nil {
			http.NotFound(w, r)
			return
		}
		f(w, r)
	}))
	c.Pause = time.Millisecond
	x.fw.Client = c
	x.e = plan.NewEngine(x.h, "", nil)
	x.o = Options{Dir: filepath.Join(dir, "downloads"), Host: x.h, Firmware: x.fw, Client: c, Engine: x.e,
		Cards:   func() []*model.GPU { return pci.Discover(x.h) },
		Known:   func([]*model.GPU) map[string]*model.FirmwareState { return nil },
		Mode:    func() (string, bool) { x.mu.Lock(); defer x.mu.Unlock(); return x.mode, x.intel },
		Changed: func() {}}
	x.restart()
	x.lvfs()
	return x
}

// restart is what a new version of the container does.
func (x *world) restart() {
	x.Helper()
	w, err := New(x.o)
	if err != nil {
		x.Fatal(err)
	}
	w.verify = func(jcat, data []byte) (time.Time, error) {
		if x.signed.IsZero() {
			return x.signed, errors.New("not signed by LVFS")
		}
		return x.signed, nil
	}
	w.offered = nil
	x.w = w
}

func (x *world) serve(name, content, tag string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.files[name] = func(w http.ResponseWriter, r *http.Request) {
		if tag != "" {
			w.Header().Set("ETag", tag)
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(content))
	}
}

func (x *world) answer(name string, code int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.files[name] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

// requests returns the paths asked for since the last time, without their folder.
func (x *world) requests() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	var out []string
	for _, a := range x.asked {
		out = append(out, path.Base(a))
	}
	x.asked = nil
	return strings.Join(out, " ")
}

func (x *world) turn() {
	x.w.lookAll(context.Background())
	x.w.bringAll(context.Background())
}

// tomorrow makes everything due.
func (x *world) tomorrow() {
	x.w.edit(func(m *memory) {
		m.LVFS.Next, m.Intel.Next = time.Now().Add(-time.Minute), time.Now().Add(-time.Minute)
		for _, t := range m.Tries {
			t.At = t.At.Add(-25 * time.Hour)
		}
	})
}

// cab is a package on LVFS: here, whatever bytes, since what is inside is for the firmware
// package to test.
type cab struct{ name, content, image string }

func hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

const catalogue = "firmware-09999-stable.xml.zst"

// lvfs publishes a catalogue with the packages this version of Cefiro knows and some more.
func (x *world) lvfs(more ...cab) {
	var b, z bytes.Buffer
	b.WriteString(`<components origin="lvfs">`)
	for i := range 1001 {
		fmt.Fprintf(&b, `<component type="firmware"><id>org.example.x%d</id></component>`, i)
	}
	for i, c := range append([]cab{{"intel-arc-bmg-21.1180.cab", "known", ""}}, more...) {
		image := hash(c.image)
		if c.image == "" { // one that is in the catalogue of the program
			image = known(x)
		}
		fmt.Fprintf(&b, `<component id="%d" type="firmware"><id>com.intel.arc.b50.fwcode.firmware</id><provides><firmware type="flashed">00000000-0000-5000-8000-000000000000</firmware></provides>
<custom><value key="LVFS::UpdateProtocol">com.intel.gsc</value></custom><releases><release version="21.1190"><checksum type="sha256" target="content" filename="bmg.bin">%s</checksum>
<artifacts><artifact type="binary"><location>https://fwupd.org/downloads/%s-%s</location><checksum type="sha256">%s</checksum><size type="download">%d</size></artifact></artifacts></release></releases></component>`,
			i+1, image, hash(c.content), c.name, hash(c.content), len(c.content))
		x.serve(hash(c.content)+"-"+c.name, c.content, "")
	}
	b.WriteString(`</components>`)
	w := gzip.NewWriter(&z)
	fmt.Fprintf(w, `{"Items":[{"Id":%q,"Blobs":[]}]}`, catalogue)
	w.Close()
	x.serve("firmware.xml.zst.jcat", z.String(), `"`+hash(b.String())[:8]+`"`)
	x.serve(catalogue, b.String(), "")
}

// known is an image that this version of Cefiro knows.
func known(x *world) string {
	const sha = "348c97e2014f13e1856ea33e4bc019197a78d9ab88a2d619fd9b6d5485bc64c5"
	if !x.fw.Knows(sha) {
		x.Fatal("it is no longer in the catalogue")
	}
	return sha
}

const look1 = "firmware.xml.zst.jcat " + catalogue

func (x *world) item(id string) *Item {
	for _, i := range x.w.missing() {
		if i.ID == id {
			return &i
		}
	}
	return nil
}

// It asks once a day, also when the container restarts in a loop, and does not take the
// catalogue again if it has not changed.
func TestOnceADay(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.mode = Notify
	x.turn()
	if got := x.requests(); got != look1 {
		t.Fatalf("the first time: %s", got)
	}
	x.turn()
	x.restart()
	x.turn()
	if got := x.requests(); got != "" {
		t.Errorf("again on the same day: %s", got)
	}
	m := x.w.memory().LVFS
	if wait := time.Until(m.Next); m.Status != fine || wait < 23*time.Hour || wait > 28*time.Hour || m.Seen.ETag == "" {
		t.Errorf("%+v", m)
	}
	x.tomorrow()
	x.turn()
	if got, s := x.requests(), x.w.memory().LVFS.Status; got != "firmware.xml.zst.jcat" || s != fine {
		t.Errorf("the next day: %s, %s", got, s)
	}
	x.mode = Off
	x.tomorrow()
	x.turn()
	if got := x.requests(); got != "" {
		t.Errorf("off: %s", got)
	}
	// Somebody asks for it.
	if err := x.w.Look(); err == nil {
		t.Error("twice in a minute")
	}
	x.w.edit(func(m *memory) { m.LVFS.Tried = time.Now().Add(-time.Hour) })
	if err := x.w.Look(); err != nil {
		t.Error(err)
	}
	x.turn()
	if got := x.requests(); got != "firmware.xml.zst.jcat" {
		t.Errorf("by hand: %s", got)
	}
}

// What the server says never passes for "nothing new" when it is not understood.
func TestLookFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spoil  func(*world)
		status string
		soon   bool // it asks again in an hour or two
	}{
		"down":          {func(x *world) { x.answer("firmware.xml.zst.jcat", 502) }, unreachable, true},
		"halfway":       {func(x *world) { x.answer(catalogue, 503) }, unreachable, true},
		"too many":      {func(x *world) { x.answer("firmware.xml.zst.jcat", 429) }, refused, false},
		"a web page":    {func(x *world) { x.serve("firmware.xml.zst.jcat", "<html>", `"x"`) }, failed, false},
		"another page":  {func(x *world) { x.serve(catalogue, "<components/>", "") }, failed, false},
		"bad signature": {func(x *world) { x.signed = time.Time{} }, failed, false},
		"unpacker": {func(x *world) {
			x.h.Handle("7zzs", func(context.Context, host.Cmd) (host.Result, error) { return host.Result{Code: 2}, nil })
		}, failed, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := open(t)
			x.mode = Notify
			c.spoil(x)
			x.turn()
			m := x.w.memory().LVFS
			if m.Status != c.status || m.Error.Empty() || !m.Good.IsZero() || m.Seen.ETag != "" || m.Tried.IsZero() {
				t.Errorf("%+v", m)
			}
			if soon := time.Until(m.Next) < 3*time.Hour; soon != c.soon {
				t.Errorf("next: %v", time.Until(m.Next))
			}
			if c := x.w.Check(); c != nil && c.Status == "warn" {
				t.Errorf("it complains on the first day: %+v", c)
			}
			x.w.edit(func(m *memory) { m.LVFS.Since = time.Now().Add(-15 * 24 * time.Hour) })
			if k := x.w.Check(); k == nil || k.Status != "warn" || !strings.Contains(k.Title.ES, "15 días") {
				t.Errorf("after two weeks: %+v", k)
			}
		})
	}
}

// A catalogue signed before the last one comes from a server that lags behind.
func TestOlderCatalogue(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.mode = Notify
	x.turn()
	x.tomorrow()
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.signed = x.signed.Add(-time.Hour)
	x.turn()
	if m := x.w.memory().LVFS; m.Status != fine || len(m.Found) > 0 {
		t.Errorf("%+v", m)
	}
	x.tomorrow()
	x.signed = x.signed.Add(2 * time.Hour)
	x.turn()
	if m := x.w.memory().LVFS; !slices.Equal(m.Found, []string{"LVFS 21.1190"}) {
		t.Errorf("%+v", m)
	}
}

// ours is what the test asks about: the machine of the tests also wants the packages that
// the program knows, which here answer 404.
const ours = "lvfs-21.1190"

func TestNews(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.mode = Notify
	x.turn()
	if i := x.item(ours); i == nil || i.Status != "ask" || i.Why.Empty() || x.requests() != look1 {
		t.Fatalf("it should only tell: %+v", i)
	}
	if c := x.w.Check(); c == nil || c.Status != "info" {
		t.Errorf("%+v", c)
	}
	x.mode = Auto
	if i := x.item(ours); i.Status != "next" {
		t.Errorf("%+v", i)
	}
	x.turn()
	if got := x.requests(); !strings.Contains(got, hash("new")+"-intel-arc-bmg-21.1190.cab") {
		t.Errorf("it was not downloaded: %s", got)
	}
	// It is no package at all, so it fails: once a day, three times.
	for n := 1; n <= 3; n++ {
		i := x.item(ours)
		if i.Status != "failed" || i.Again != (n < 3) || i.Say.Empty() {
			t.Errorf("after %d tries: %+v", n, i)
		}
		x.turn()
		if got := x.requests(); strings.Contains(got, hash("new")) {
			t.Errorf("twice on the same day: %s", got)
		}
		x.tomorrow()
		x.turn()
		if got := strings.Contains(x.requests(), hash("new")); got != (n < 3) {
			t.Errorf("on day %d: %v", n+1, got)
		}
	}
	if c := x.w.Check(); c == nil || c.Status != "info" || !strings.Contains(c.Title.ES, "LVFS 21.1190") {
		t.Errorf("%+v", c)
	}
	jobs := x.e.Jobs()
	if len(jobs) == 0 || slices.ContainsFunc(jobs, func(j *plan.Job) bool { return !j.Auto || j.Kind != "firmware.fetch" }) {
		t.Errorf("%d jobs", len(jobs))
	}
}

// What the publisher took down is not asked for again.
func TestWithdrawn(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
	x.answer(hash("new")+"-intel-arc-bmg-21.1190.cab", 410)
	x.turn()
	if i := x.item(ours); i.Status != "failed" || i.Again || !strings.Contains(i.Say.ES, "ya no lo ofrece") {
		t.Errorf("%+v", i)
	}
}

func TestNoRoom(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.w.edit(func(m *memory) { m.LVFS.Status = unreachable })
	for _, i := range x.w.missing() {
		if i.Status != "waiting" || i.Say.Empty() {
			t.Errorf("without a connection: %+v", i)
		}
	}
	if available(x.h) != 32000000<<10 {
		t.Error(available(x.h))
	}
	x.h.Set("/proc/meminfo", "x")
	if available(x.h) != -1 {
		t.Error(available(x.h))
	}
}

// slow serves a package that never ends, and tells when somebody is waiting for it.
func (x *world) slow(name string) (started chan bool) {
	started = make(chan bool, 1)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.files[name] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "3")
		w.Write([]byte("n"))
		w.(http.Flusher).Flush()
		started <- true
		<-r.Context().Done()
	}
	return started
}

func TestCancel(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		stop   func(x *world, end func())
		status string
	}{
		"by hand": {func(x *world, _ func()) { x.e.Cancel(x.e.Jobs()[0].ID) }, "stopped"},
		"for something else": {func(x *world, _ func()) {
			if !x.w.Bringing(ours) || !x.w.Yield() || x.e.Busy() {
				x.Error("it does not make way")
			}
		}, "next"},
		"turning it off":  {func(x *world, _ func()) { x.mu.Lock(); x.mode = Notify; x.mu.Unlock(); x.w.Poke() }, "ask"},
		"stopping Cefiro": {func(_ *world, end func()) { end() }, "next"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := open(t)
			x.lvfs(cab{"intel-arc-bmg-21.1190.cab", "new", "new image"})
			started := x.slow(hash("new") + "-intel-arc-bmg-21.1190.cab")
			x.w.settle = time.Millisecond
			ctx, end := context.WithCancel(context.Background())
			defer end()
			go x.w.Run(ctx)
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("it did not start")
			}
			if i := x.item(ours); i.Status != "running" || i.Job == "" {
				t.Errorf("%+v", i)
			}
			c.stop(x, end)
			for range 200 {
				if i := x.item(ours); i != nil && i.Status == c.status {
					end()
					x.w.Wait(context.Background())
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Errorf("%+v", x.item(ours))
		})
	}
}

// feed is what Intel's assistant reads, with a driver of each group.
func feed(pro, gaming string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	f, _ := z.Create("software-configurations.json")
	entry := func(group, build string) string {
		return fmt.Sprintf(`{"GroupId":%q,"Id":%s,"Version":"32.0.101.%s","DisplayReleaseDate":"2026-12-11T00:00:00Z","Components":[{"Category":"Graphics","Version":"32.0.101.%s"}],"Files":[{"Url":"https://downloadmirror.intel.com/%s/gfx_win_101.%s.exe","Size":900000000}]}`,
			group, build, build, build, build, build)
	}
	fmt.Fprintf(f, "[%s,%s]", entry("741626", pro), entry("785597", gaming))
	z.Close()
	return b.String()
}

func TestIntel(t *testing.T) {
	t.Parallel()
	x := open(t)
	x.mode = Notify
	x.serve("en", feed("8976", "9400"), "")
	news, listed := false, 0
	x.w.sign = func(context.Context, int64, origin.Range) (*origin.Signature, error) {
		return &origin.Signature{Digest: [32]byte{1}}, nil
	}
	x.w.list = func(context.Context, int64, origin.Range) ([]origin.Entry, error) {
		listed++
		out := []origin.Entry{{Name: "Graphics/ifwi/bmg/golden-fwdata/x_golden.bin", Size: 258048, CRC32: 0x82a72f16}, {Name: "Graphics/other.dll", Size: 10, CRC32: 1}}
		if news {
			out = append(out, origin.Entry{Name: "Graphics/ifwi/bmg/fwcode/y.bin", Size: 10, CRC32: 2})
		}
		return out, nil
	}
	x.turn()
	if got := x.requests(); strings.Contains(got, "en") || listed > 0 {
		t.Errorf("Intel was asked with the switch off: %s", got)
	}
	x.intel = true
	x.turn()
	// The one it knows is not looked at, and the new one has nothing new inside.
	if m := x.w.memory(); m.Intel.Status != fine || len(m.Intel.Found) > 0 || listed != 1 || !slices.Equal(m.Read, []string{"https://downloadmirror.intel.com/9400/gfx_win_101.9400.exe"}) {
		t.Fatalf("%d, %+v", listed, m)
	}
	x.tomorrow()
	x.turn()
	if listed != 1 {
		t.Error("it looked inside the same driver twice")
	}
	news = true
	x.serve("en", feed("8976", "9500"), "")
	x.tomorrow()
	x.turn()
	i := x.item("intel-9500")
	if m := x.w.memory(); i == nil || i.Status != "ask" || i.Bytes != 900000000 || !slices.Equal(m.Intel.Found, []string{"Intel driver 101.9500"}) {
		t.Errorf("%+v, %+v", i, m.Intel)
	}

	// One that is not Intel's, or that cannot be looked into, is told and not downloaded.
	x.serve("en", feed("8976", "9600"), "")
	x.w.sign = func(context.Context, int64, origin.Range) (*origin.Signature, error) {
		return nil, errors.New("not Intel's")
	}
	x.tomorrow()
	x.turn()
	if m := x.w.memory(); m.Intel.Status != failed || x.item("intel-9600") != nil {
		t.Errorf("%+v", m.Intel)
	}
}

// vm is a Windows VM with a partition of the card or, with function 0, the whole of it.
func vm(id int, function string) sim.VM {
	return sim.VM{ID: id, Name: fmt.Sprintf("win-%d", id), Devices: []string{"0000:03:00." + function}}
}

func (x *world) offer(content string) {
	x.w.offered = []windows{{id: "windows-1", name: "101.1", url: "https://downloadmirror.intel.com/1/gfx_win_101.1.exe", bytes: int64(len(content)), sum: hash(content), devices: []string{"e212"}}}
	x.serve("gfx_win_101.1.exe", content, "")
}

func TestDriverForVMs(t *testing.T) {
	t.Parallel()
	const content = "MZ this is a driver"
	whole := open(t, vm(101, "0"))
	whole.offer(content)
	if i := whole.item("windows-1"); i != nil {
		t.Errorf("a driver for a VM with the whole card, which would write the firmware: %+v", i)
	}

	x := open(t, vm(101, "1"), vm(102, "2"))
	x.offer(content)
	if i := x.item("windows-1"); i == nil || !strings.Contains(i.Why.ES, "win-101 y win-102") {
		t.Fatalf("%+v", i)
	}
	x.turn()
	d := x.w.State(context.Background()).Drivers
	if len(d) != 1 || !d[0].Have || d[0].Link != nil || x.item("windows-1") != nil {
		t.Fatalf("%+v", d)
	}

	get := func(method, code, span string) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		mux.Handle("GET /d/{code}", x.w)
		r := httptest.NewRequest(method, "/d/"+code, nil)
		if span != "" {
			r.Header.Set("Range", span)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := get("GET", "", ""); w.Code != 404 {
		t.Errorf("without a link: %d", w.Code)
	}
	if err := x.w.Share("windows-1", true); err != nil {
		t.Fatal(err)
	}
	link := x.w.State(context.Background()).Drivers[0].Link
	if link == nil || len(link.Code) != 10 || time.Until(link.Until) > linkLife {
		t.Fatalf("%+v", link)
	}
	if w := get("GET", strings.ToUpper(link.Code), ""); w.Code != 200 || w.Body.String() != content || !strings.Contains(w.Header().Get("Content-Disposition"), "gfx_win_101.1.exe") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := get("GET", link.Code, "bytes=3-6"); w.Code != 206 || w.Body.String() != "this" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := get("HEAD", link.Code, ""); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("%d", w.Code)
	}
	x.restart()
	x.offer(content)
	if w := get("GET", link.Code, ""); w.Code != 200 {
		t.Error("the link did not outlive a restart")
	}
	x.w.edit(func(m *memory) { m.Links["windows-1"].Until = time.Now().Add(-time.Second) })
	if w := get("GET", link.Code, ""); w.Code != 404 || x.w.State(context.Background()).Drivers[0].Link != nil {
		t.Errorf("after a day: %d", w.Code)
	}
	x.w.Share("windows-1", true)
	code := x.w.State(context.Background()).Drivers[0].Link.Code
	x.w.Share("windows-1", false)
	if w := get("GET", code, ""); w.Code != 404 {
		t.Error("it was taken back")
	}

	// Deleted here, it does not come back by itself, and by hand it does.
	if err := x.w.Drop("windows-1"); err != nil {
		t.Fatal(err)
	}
	if x.w.Drop("windows-1") == nil || x.w.Share("windows-1", true) == nil || x.item("windows-1") != nil {
		t.Error("it is still there")
	}
	p, err := x.w.PlanDriver("windows-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.e.Apply(x.e.Submit(p).ID, plan.Approval{}); err != nil {
		t.Fatal(err)
	}
	x.e.WaitIdle(context.Background())
	if !x.w.State(context.Background()).Drivers[0].Have || len(x.w.memory().Dropped) != 0 {
		t.Error("downloaded by hand, it is not here")
	}
	if _, err := x.w.PlanDriver("../x"); err == nil {
		t.Error("a driver that does not exist")
	}
}

// A driver that is not the one that was published does not get its name.
func TestAnotherDriver(t *testing.T) {
	t.Parallel()
	x := open(t, vm(101, "1"))
	x.offer("MZ this is a driver")
	x.serve("gfx_win_101.1.exe", "MZ this is another", "")
	x.turn()
	if d := x.w.State(context.Background()).Drivers[0]; d.Have {
		t.Errorf("%+v", d)
	}
	if left, _ := os.ReadDir(x.w.tmp()); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// The demo asks nobody anything.
func TestDemo(t *testing.T) {
	t.Parallel()
	x := open(t, vm(101, "1"))
	x.o.Demo = true
	w, err := New(x.o)
	if err != nil {
		t.Fatal(err)
	}
	w.Run(context.Background())
	s := w.State(context.Background())
	if w.Look() == nil || len(s.Missing) != 0 || !s.Drivers[0].Have || len(s.Drivers[0].For) != 1 || s.Looks[0].Status != fine || x.requests() != "" {
		t.Errorf("%+v", s)
	}
}

func TestKnownDrivers(t *testing.T) {
	t.Parallel()
	for _, d := range drivers {
		if len(d.sum) != 64 && len(d.sum) != 128 || d.bytes < 300<<20 || !strings.HasSuffix(d.url, "/gfx_win_"+d.name+".exe") || d.notes.Empty() || len(d.devices) == 0 {
			t.Errorf("%+v", d)
		}
	}
}

func TestDamagedMemory(t *testing.T) {
	t.Parallel()
	x := open(t)
	os.WriteFile(x.w.path(), []byte(`{"lvfs":`), 0o600)
	x.restart()
	x.mode = Notify
	x.turn()
	if got := x.requests(); got != look1 {
		t.Errorf("%s", got)
	}
}
