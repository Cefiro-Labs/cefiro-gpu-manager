package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const (
	card  = "0000:03:00.0"
	other = "0000:43:00.0"
	copyP = "/etc/cefiro-gpu-manager/config.json"
	split = `{"kind":"sriov.apply","gpu":"` + card + `","sriov":{"hostQuantumMs":4,"hostTimeoutUs":4000,"vfs":[{"vramMiB":4096,"quantumMs":4,"timeoutUs":4000,"driver":"vfio-pci","label":"a"},{"vramMiB":4096,"quantumMs":4,"timeoutUs":4000,"driver":"vfio-pci","label":"b"}]}}`

	unsplit   = `{"kind":"sriov.disable","gpu":"` + card + `"}`
	untuned   = `{"kind":"tuning.apply","gpu":"` + card + `","tuning":{}}`
	tuned     = `{"kind":"tuning.apply","gpu":"` + card + `","tuning":{"powerCap":60}}`
	install   = `{"kind":"boot.service","install":true}`
	uninstall = `{"kind":"boot.service","install":false}`
)

func mode(bdf string, m model.Mode) string {
	return `{"kind":"boot.mode","gpu":"` + bdf + `","mode":"` + string(m) + `"}`
}

// site is a host with the app on it, which may start again with another data directory.
type site struct {
	*testing.T
	h   *sim.Host
	on  *ill // what the app sees of it
	bin string
	// copy is where the boot service keeps its configuration.
	copy string
	web  string
	c    *http.Client
	s    *Server
}

// ill is a host where some things may not work for a while.
type ill struct {
	*sim.Host
	full, busy atomic.Bool // no room left on its disk; TrueNAS's middleware does not answer
	asked      atomic.Int32
}

func (h *ill) WriteFile(p string, b []byte, m fs.FileMode) error {
	if h.full.Load() {
		return syscall.ENOSPC
	}
	return h.Host.WriteFile(p, b, m)
}

func (h *ill) Run(ctx context.Context, c host.Cmd) (host.Result, error) {
	if c.Name == "midclt" {
		if h.asked.Add(1); h.busy.Load() {
			return host.Result{Code: 1, Stderr: "Timed out"}, nil
		}
	}
	return h.Host.Run(ctx, c)
}

func newSite(t *testing.T, on model.Platform) *site {
	x := &site{T: t, h: sim.New(sim.Options{Platform: on, Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}}), bin: filepath.Join(t.TempDir(), "cefiro-gpu-manager"), copy: copyP}
	x.on = &ill{Host: x.h}
	if on == model.TrueNAS {
		x.copy = "/mnt/tank/cefiro-gpu-manager/boot/config.json"
	}
	if err := os.WriteFile(x.bin, []byte("\x7fELF Cefiro"), 0o755); err != nil {
		t.Fatal(err)
	}
	return x
}

func (x *site) start(dir string, readOnly bool) {
	x.Helper()
	web, c, s := start(x.T, func(o *Options) {
		o.Host, o.Open, o.ReadOnly, o.DataDir, o.Self = x.on, true, readOnly, dir, boot.Self{Binary: x.bin, DataDir: "/mnt/tank/cefiro-gpu-manager"}
	})
	x.web, x.c, x.s = web.URL, c, s
	x.h.Changes()
}

// look opens the pages that read the firmware, which notes down what it finds.
func (x *site) look() {
	x.Helper()
	for _, p := range []string{"/api/gpus/" + card + "/firmware", "/api/gpus/" + other + "/firmware", "/api/gpus/" + card + "/tuning", "/api/doctor"} {
		if code, b := call(x.T, x.c, "GET", x.web+p, ""); code != 200 {
			x.Fatalf("%s: %d %s", p, code, b)
		}
	}
}

func (x *site) plan(body string) (p plan.Plan) {
	x.Helper()
	code, b := call(x.T, x.c, "POST", x.web+"/api/plans", body)
	if err := json.Unmarshal([]byte(b), &p); code != 200 || err != nil {
		x.Fatalf("%d %s", code, b)
	}
	return p
}

func (x *site) do(body string) {
	x.Helper()
	if j := x.apply(x.plan(body)); j.Status != plan.Done {
		x.Fatalf("%s: %+v", body, j)
	}
}

func (x *site) pending(body string) {
	x.Helper()
	j := x.apply(x.plan(body))
	if j.Status != plan.Failed || j.Error == nil || !strings.Contains(j.Error.EN, "boot service") || !x.s.store.Pending(card) {
		x.Fatalf("expected a local decision pending host sync: %+v", j)
	}
}

// apply accepts a plan with all its warnings, and waits for it.
func (x *site) apply(p plan.Plan) (j plan.Job) {
	x.Helper()
	acks := []string{}
	for _, n := range p.Notices {
		if n.Ack {
			acks = append(acks, n.Code)
		}
	}
	a, _ := json.Marshal(plan.Approval{Acks: acks})
	code, b := call(x.T, x.c, "POST", x.web+"/api/plans/"+p.ID+"/apply", string(a))
	for i := 0; code == 200 && i < 500; i++ {
		if json.Unmarshal([]byte(b), &j); j.Status != plan.Running {
			break
		}
		time.Sleep(10 * time.Millisecond)
		_, b = call(x.T, x.c, "GET", x.web+"/api/jobs/"+j.ID, "")
	}
	if code != 200 {
		x.Fatalf("%d %s", code, b)
	}
	return j
}

// onHost is what the boot service will apply to a card.
func (x *site) onHost(bdf string) *config.Card {
	x.Helper()
	b, err := x.h.ReadFile(x.copy)
	if err != nil {
		x.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		x.Fatal(err)
	}
	if c.Cards[bdf] == nil {
		return &config.Card{}
	}
	return c.Cards[bdf]
}

func (x *site) wantSplit(what string) {
	x.Helper()
	if k := x.onHost(card); k.Mode != model.ModeSRIOV || k.SRIOV == nil || len(k.SRIOV.VFs) != 2 {
		x.Errorf("%s: the host has mode %q and split %+v", what, k.Mode, k.SRIOV)
	}
}

// installed leaves a card split at every boot, from a first data directory.
func (x *site) installed(dir string) {
	x.Helper()
	x.start(dir, false)
	x.do(split)
	x.do(mode(card, model.ModeSRIOV))
	x.look()
	x.wantSplit("at first")
}

// The app starts with an empty data directory on a host that already splits its
// card at boot: looking around must not change the next one.
func TestFreshDataFolder(t *testing.T) {
	x := newSite(t, "")
	first, second := t.TempDir(), t.TempDir()
	x.installed(first)
	if err := x.s.store.UpdateCard(&model.GPU{BDF: card, Device: "e212", SubVendor: "8086", SubDevice: "1114"}, func(c *config.Card) { c.UnlockFWData = true }); err != nil {
		t.Fatal(err)
	}
	x.start(second, false)
	if k := x.s.store.Get().Cards[card]; k == nil || k.Mode != model.ModeSRIOV || k.SRIOV.VFs[1].Label != "b" || k.UnlockFWData {
		t.Errorf("%s", x.s.store.Get().JSON())
	}
	x.look()
	x.wantSplit("after only looking")
	// The way in is of each installation, and never leaves its directory.
	one, _ := os.ReadFile(filepath.Join(first, "auth.json"))
	two, _ := os.ReadFile(filepath.Join(second, "auth.json"))
	copied, _ := x.h.ReadFile(copyP)
	if len(two) == 0 || string(one) == string(two) || strings.Contains(string(copied), "apiToken") || strings.Contains(string(copied), "hash") {
		t.Errorf("auth: %s\n%s\n%s", one, two, copied)
	}
	// What is chosen from here on reaches the host as always.
	x.do(unsplit)
	if k := x.onHost(card); k.SRIOV != nil || k.Mode != model.ModeSRIOV {
		t.Errorf("%+v", k)
	}
	x.do(split)
	x.wantSplit("split again")
	x.h.Reboot(false)
	b, _ := x.h.ReadFile(copyP)
	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := boot.Provision(t.Context(), x.h, c, nil); err != nil {
		t.Error(err)
	}
	if n, _ := x.h.ReadFile("/sys/bus/pci/devices/" + card + "/sriov_numvfs"); strings.TrimSpace(string(n)) != "2" {
		t.Errorf("after the restart: %s", n)
	}
	x.do(tuned)
	if k := x.onHost(card); k.Tuning == nil || *k.Tuning.PowerCap != 60 {
		t.Errorf("%+v", k)
	}
	x.do(untuned)
	x.do(mode(card, model.ModeXe))
	if k := x.onHost(card); k.Mode != model.ModeXe || k.Tuning != nil {
		t.Errorf("%+v", k)
	}
	x.do(uninstall)
	x.look()
	if x.h.Exists(copyP) {
		t.Error("the copy is still there, or came back")
	}
	x.start(t.TempDir(), false)
	if n := len(x.s.store.Get().Cards); n != 0 {
		t.Errorf("%d cards from nowhere", n)
	}
}

// A data directory that is older than what the host uses, because the last choices
// were made from another one.
func TestOlderDataFolder(t *testing.T) {
	x := newSite(t, "")
	old := t.TempDir()
	x.start(old, false)
	x.do(tuned)
	x.do(mode(card, model.ModeXe))
	x.do(mode(other, model.ModeXe))
	x.installed(t.TempDir())
	x.do(mode(other, model.ModeVFIO))

	x.start(old, false)
	x.look()
	x.wantSplit("after only looking")
	x.do(`{"kind":"tuning.apply","gpu":"` + card + `","tuning":{"powerCap":62}}`)
	x.wantSplit("after a tuning plan")
	if k := x.onHost(card); k.Tuning == nil || *k.Tuning.PowerCap != 62 {
		t.Errorf("%+v", k.Tuning)
	}
	x.do(install)
	x.wantSplit("after updating the service")
	x.do(mode(card, model.ModeXe))
	if k := x.onHost(card); k.Mode != model.ModeXe {
		t.Errorf("chosen here, and the host has %q", k.Mode)
	}
	if k := x.onHost(other); k.Mode != model.ModeVFIO {
		t.Errorf("a plan for one card left the other with %q", k.Mode)
	}
}

func TestHostCopyThatCannotBeRead(t *testing.T) {
	for _, bad := range []string{`{"version":1,"cards":{"0000:03`, "", `{"version":99,"cards":{}}`} {
		x := newSite(t, "")
		x.installed(t.TempDir())
		x.h.Set(copyP, bad)
		x.start(t.TempDir(), false)
		x.look()
		if b, _ := x.h.ReadFile(copyP); string(b) != bad {
			t.Errorf("%q became %q by looking", bad, b)
		}
		x.do(split) // approved: this one is written
		if k := x.onHost(card); k.SRIOV == nil || len(k.SRIOV.VFs) != 2 {
			t.Errorf("%q: %+v", bad, k)
		}
	}
}

func TestReadOnlyWritesNothingOnTheHost(t *testing.T) {
	x := newSite(t, "")
	x.installed(t.TempDir())
	was, _ := x.h.ReadFile(copyP)
	x.start(t.TempDir(), true)
	if k := x.s.store.Get().Cards[card]; k == nil || k.Mode != model.ModeSRIOV {
		t.Errorf("%+v", k)
	}
	x.look()
	if code, b := call(t, x.c, "PUT", x.web+"/api/config/settings", `{"polling":"always","alertTempC":70}`); code >= 300 {
		t.Errorf("%d %s", code, b)
	}
	for _, b := range []string{`{"polling":"always"}`, `{"polling":"always","alertTempC":null}`} { // the warning is not turned off by mistake
		if code, _ := call(t, x.c, "PUT", x.web+"/api/config/settings", b); code >= 300 || x.s.store.Get().Settings.AlertTempC != 70 {
			t.Errorf("%s: %d, %+v", b, code, x.s.store.Get().Settings)
		}
	}
	if c := x.h.Changes(); len(c) > 0 {
		t.Errorf("%v", c)
	}
	if now, _ := x.h.ReadFile(copyP); string(now) != string(was) {
		t.Errorf("%s", now)
	}
}

// What could not be written on the host is not forgotten, also when the app starts
// again, and until then it is worth more than what the host has.
func TestDecisionsThatDidNotReachTheHost(t *testing.T) {
	x := newSite(t, "")
	dir := t.TempDir()
	x.installed(dir)
	x.on.full.Store(true)
	x.pending(unsplit)
	x.wantSplit("with the disk full")
	x.start(dir, false)
	if k := x.s.store.Get().Cards[card]; k.SRIOV != nil || k.Mode != model.ModeSRIOV {
		t.Errorf("started again: %+v", k)
	}
	x.on.full.Store(false)
	x.start(dir, false)
	if k := x.onHost(card); k.SRIOV != nil || k.Mode != model.ModeSRIOV {
		t.Errorf("with room again: %+v", k)
	}
	x.start(t.TempDir(), false)
	if k := x.s.store.Get().Cards[card]; k == nil || k.SRIOV != nil || k.Mode != model.ModeSRIOV {
		t.Errorf("from a new directory: %+v", k)
	}
}

// Back in a data directory from before the host's present split: choosing the split
// of every boot again keeps that one, and uninstalling does not lose it.
func TestOlderSplit(t *testing.T) {
	x := newSite(t, "")
	old := t.TempDir()
	x.installed(old)
	x.start(t.TempDir(), false)
	x.do(unsplit)
	x.do(strings.Replace(split, `"vfs":[`, `"vfs":[{"vramMiB":2048,"quantumMs":4,"timeoutUs":4000,"driver":"vfio-pci","label":"new"},`, 1))
	want := func(what string) {
		t.Helper()
		if k := x.onHost(card); k.Mode != model.ModeSRIOV || k.SRIOV == nil || len(k.SRIOV.VFs) != 3 {
			t.Errorf("%s: %q %+v", what, k.Mode, k.SRIOV)
		}
	}
	want("at first")

	x.start(old, false)
	if n := len(x.s.store.Get().Cards[card].SRIOV.VFs); n != 3 {
		t.Errorf("the app shows %d partitions", n)
	}
	if p := x.plan(mode(card, model.ModeSRIOV)); len(p.Steps) != 0 || !strings.HasPrefix(p.Changes[1].After.EN, "3: ") {
		t.Errorf("%+v", p)
	}
	x.do(mode(card, model.ModeSRIOV))
	want("chosen again")
	x.do(uninstall)
	x.start(old, false)
	x.do(install)
	want("removed and installed again")
}

// Two apps with a directory each, both running. Each follows what the other does.
func TestTwoAppsAtOnce(t *testing.T) {
	x := newSite(t, "")
	x.installed(t.TempDir())
	one := *x
	x.start(t.TempDir(), false)
	stale := one.plan(mode(other, model.ModeVFIO))
	x.do(tuned) // that plan would take the tuning away again
	if code, b := call(t, one.c, "POST", one.web+"/api/plans/"+stale.ID+"/apply", `{"acks":["ats","firmware-from-vm"]}`); code != http.StatusConflict {
		t.Errorf("a plan from before what the other app did: %d %s", code, b)
	}
	x.do(mode(other, model.ModeVFIO))
	one.do(unsplit)
	if k := x.onHost(card); k.SRIOV != nil || k.Mode != model.ModeSRIOV || k.Tuning == nil {
		t.Errorf("%+v", k)
	}
	if k := x.onHost(other); k.Mode != model.ModeVFIO {
		t.Errorf("%+v", k)
	}
	x.do(untuned)
	if k := x.onHost(card); k.SRIOV != nil || k.Tuning != nil {
		t.Errorf("%+v", k)
	}
}

// TrueNAS's middleware may not answer while the machine starts. What it knows is
// taken as soon as it does, so what is removed on purpose is removed there too.
func TestBusyMiddleware(t *testing.T) {
	x := newSite(t, model.TrueNAS)
	x.start(t.TempDir(), false)
	x.do(split)
	x.do(tuned)
	x.do(mode(card, model.ModeSRIOV))
	x.wantSplit("at first")

	x.on.busy.Store(true)
	x.start(t.TempDir(), false)
	if n := len(x.s.store.Get().Cards); n != 0 {
		t.Errorf("%d cards from nowhere", n)
	}
	x.on.busy.Store(false)
	x.do(unsplit)
	x.do(untuned)
	if k := x.onHost(card); k.Mode != model.ModeSRIOV || k.SRIOV != nil || k.Tuning != nil {
		t.Errorf("%+v", k)
	}
	// Once the place is known, a save does not wait for the middleware.
	x.on.busy.Store(true)
	x.on.asked.Store(0)
	if err := x.s.store.UpdateCard(x.s.gpu(card), func(c *config.Card) { c.Seen = &config.Seen{TotalVFs: 5} }); err != nil {
		t.Fatal(err)
	}
	if k := x.onHost(card); k.Seen == nil || k.Seen.TotalVFs != 5 {
		t.Errorf("%+v", k.Seen)
	}
	// Decided without knowing what is there: it is not lost when it answers.
	x.start(t.TempDir(), false)
	x.pending(tuned)
	if k := x.onHost(card); k.Tuning != nil {
		t.Errorf("%+v", k.Tuning)
	}
	x.on.busy.Store(false)
	if err := x.s.follow(); err != nil {
		t.Fatal(err)
	}
	if k := x.onHost(card); k.Tuning == nil || k.Mode != model.ModeSRIOV {
		t.Errorf("%+v", k)
	}
}

// A full disk where the app keeps its data does not keep it from starting, and it
// says so before changing the host with what it does not know.
func TestFullDataFolder(t *testing.T) {
	x := newSite(t, "")
	old := t.TempDir()
	x.start(old, false)
	x.do(mode(card, model.ModeXe))
	x.installed(t.TempDir())
	block := filepath.Join(old, "config.json.tmp")
	if err := os.Mkdir(block, 0o755); err != nil {
		t.Fatal(err)
	}
	x.start(old, false)
	if code, b := call(t, x.c, "POST", x.web+"/api/plans", uninstall); code == 200 || !strings.Contains(b, "carpeta de datos") || !strings.Contains(b, "data folder") {
		t.Errorf("%d %s", code, b)
	}
	if err := os.Remove(block); err != nil {
		t.Fatal(err)
	}
	x.do(uninstall)
	if k := x.s.store.Get().Cards[card]; k.Mode != model.ModeSRIOV || k.SRIOV == nil {
		t.Errorf("%+v", k)
	}
}

// Something is noted down while a plan installs the service, and then the plan fails:
// neither the host nor the app keeps what it wanted.
func TestFailedPlanLeavesBothAsTheyWere(t *testing.T) {
	x := newSite(t, "")
	x.start(t.TempDir(), false)
	x.look()
	was := string(x.s.store.Get().JSON())
	p := x.plan(mode(card, model.ModeSRIOV))
	x.h.Handle("systemctl", func(_ context.Context, c host.Cmd) (host.Result, error) {
		if len(c.Args) > 0 && c.Args[0] == "enable" {
			if x.onHost(card).Mode != model.ModeSRIOV {
				t.Error("the copy was not there yet")
			}
			if _, err := x.s.store.Follow(); err != nil {
				t.Error(err)
			}
			return host.Result{Code: 1, Stderr: "Failed\n"}, nil
		}
		return sim.OK("")
	})
	if j := x.apply(p); j.Status != plan.Failed {
		t.Fatalf("%+v", j)
	}
	if now := string(x.s.store.Get().JSON()); now != was || x.h.Exists(copyP) {
		t.Errorf("%s\nwas\n%s", now, was)
	}
}
