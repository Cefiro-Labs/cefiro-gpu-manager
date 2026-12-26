package server

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/telemetry"
)

const reviewBDF = "0000:03:00.0"
const reviewSplit = `{"kind":"boot.mode","gpu":"0000:03:00.0","mode":"sriov","preset":"equal-4"}`

func reviewSetup(t *testing.T, h *sim.Host) func(*Options) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func(o *Options) { o.Open, o.Host, o.Self = true, h, boot.Self{Binary: self} }
}

func reviewApply(t *testing.T, s *Server, p *plan.Plan) error {
	t.Helper()
	if p.Blocked() {
		t.Fatal("original plan was blocked")
	}
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	j, err := s.engine.Apply(p.ID, a)
	if err != nil {
		return err
	}
	if err = s.engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if end := s.engine.Job(j.ID); end.Status != plan.Done {
		t.Fatalf("job failed: %v", end.Error)
	}
	return nil
}

func TestReviewBootAfterFirmwareChange(t *testing.T) {
	h := sim.New(sim.Options{Platform: model.Debian, Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, reviewSetup(t, h))
	old := planOf(t, web.URL, c, reviewSplit)
	h.Cards[0].Flash.Data = sim.Public41B50
	code, _ := call(t, c, "GET", web.URL+"/api/gpus/"+reviewBDF+"/firmware?refresh=1", "")
	if code != 200 {
		t.Fatal(code)
	}
	now := planOf(t, web.URL, c, reviewSplit)
	if !now.Blocked() || notice(now.Notices, "fwdata-waits") == nil {
		t.Fatal("expected current plan to block the split")
	}
	if err := reviewApply(t, s, old); !errors.Is(err, plan.ErrStale) {
		t.Fatalf("new plan blocked (fwdata-waits), old plan returned %v, saved split = %+v, pending capacity = %d", err, s.store.Get().Cards[reviewBDF].SRIOV, h.Cards[0].Flash.Data.VFs)
	}
}

func TestReviewOldDisableVsStaged(t *testing.T) {
	h := sim.New(sim.Options{Platform: model.Debian, Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, reviewSetup(t, h))
	carryOut(t, web.URL, c, strings.Replace(reviewSplit, "equal-4", "equal-2", 1))
	old := planOf(t, web.URL, c, `{"kind":"sriov.disable","gpu":"0000:03:00.0"}`)
	carryOut(t, web.URL, c, reviewSplit)
	before := s.store.Get().Cards[reviewBDF]
	if before.Staged == "" || len(before.SRIOV.VFs) != 4 {
		t.Fatal("split not staged")
	}
	if err := reviewApply(t, s, old); !errors.Is(err, plan.ErrStale) {
		after := s.store.Get().Cards[reviewBDF]
		t.Fatalf("old disable returned %v, before = 4 VFs, after = %v, mode = %s", err, after.SRIOV, after.Mode)
	}
}

func TestReviewOldTuningVsHold(t *testing.T) {
	web, c, s := start(t, reviewSetup(t, sim.Demo(model.Proxmox)))
	old := planOf(t, web.URL, c, `{"kind":"tuning.apply","gpu":"0000:03:00.0","tuning":{}}`)
	carryOut(t, web.URL, c, `{"kind":"tuning.apply","gpu":"0000:03:00.0","tuning":{"holdTemp":65}}`)
	if !s.hold.Wants(reviewBDF) {
		t.Fatal("not held initially")
	}
	if err := reviewApply(t, s, old); !errors.Is(err, plan.ErrStale) {
		t.Fatalf("old tuning returned %v, hold active after = %t, original summary = %q", err, s.hold.Wants(reviewBDF), old.Summary.ES)
	}
}

func TestReviewRecoveryBoot(t *testing.T) {
	h := sim.New(sim.Options{Cmdline: "cefiro-gpu-manager.off=1", Cards: []sim.CardOptions{sim.B50(3)}})
	setup := reviewSetup(t, h)
	_, _, s := start(t, func(o *Options) {
		setup(o)
		db, err := config.Open(o.DataDir)
		if err != nil {
			t.Fatal(err)
		}
		temp := 65
		if err := db.UpdateCard(&model.GPU{BDF: reviewBDF, Device: "e212", Vendor: "8086", SubVendor: "8086", SubDevice: "1114"}, func(k *config.Card) {
			k.Tuning = &model.TuningConfig{HoldTemp: &temp}
		}); err != nil {
			t.Fatal(err)
		}
	})
	file := "/sys/bus/pci/devices/" + reviewBDF + "/hwmon/hwmon4/power1_cap"
	before := host.ReadIntOr(h, file, 0)
	if before == 0 {
		t.Fatal("no power cap")
	}
	if s.tele.Seen != nil {
		for i := range 20 {
			s.tele.Seen(&model.Sample{T: time.Now().Add(time.Duration(i) * 5 * time.Second).UnixMilli(), BDF: reviewBDF, Mode: telemetry.ModeLive, Temps: []model.Temp{{Key: "pkg", C: 85}}})
		}
	}
	if after := host.ReadIntOr(h, file, 0); before != after {
		line, _ := host.ReadString(h, "/proc/cmdline")
		t.Errorf("cmdline=%s, power changed from %d W to %d W", line, before/1e6, after/1e6)
	}
}

func TestReviewProtectionNeedsAnExplicitChoice(t *testing.T) {
	web, c, s := start(t, reviewSetup(t, sim.Demo(model.Proxmox)))
	g := s.gpu(reviewBDF)
	if s.store.Card(g).UnlockFWData {
		t.Fatal("already unlocked")
	}
	url := web.URL + "/api/gpus/" + reviewBDF + "/firmware/protect"
	for _, body := range []string{`{}`, `{"protected":null}`, `{"protected":false} {}`} {
		code, _ := call(t, c, "POST", url, body)
		if code != http.StatusBadRequest || s.store.Card(g).UnlockFWData {
			t.Fatalf("invalid value %q: HTTP %d", body, code)
		}
	}
	if code, _ := call(t, c, "POST", url, `{"protected":false}`); code != http.StatusNoContent || !s.store.Card(g).UnlockFWData {
		t.Fatalf("explicit choice ignored: HTTP %d", code)
	}
}

// A container can see the GPU and still lack the host PID namespace.
// Stop at the first attempted change. All devices live in sim.Host.
type reviewPIDHost struct {
	*sim.Host
	attempted bool
}

func (h *reviewPIDHost) Info() host.Info {
	info := h.Host.Info()
	info.Problem = "pid-host"
	return info
}
func (h *reviewPIDHost) ReadDir(p string) ([]string, error) {
	if p == "/proc" {
		return []string{"1"}, nil
	}
	return h.Host.ReadDir(p)
}
func (h *reviewPIDHost) WriteAttr(p, v string) error {
	if p == "/sys/bus/pci/devices/"+reviewBDF+"/sriov_numvfs" && v == "0" {
		h.attempted = true
	}
	return errors.New("review: stop before any simulated write")
}

func TestReviewMissingHostProcesses(t *testing.T) {
	base := sim.Demo(model.Proxmox)
	h := &reviewPIDHost{Host: base}
	web, c, s := start(t, func(o *Options) { o.Host = h; o.Open = true })
	const req = `{"kind":"sriov.disable","gpu":"0000:03:00.0"}`
	other, client, _ := start(t, reviewSetup(t, base))
	if !planOf(t, other.URL, client, req).Blocked() {
		t.Fatal("control failed: expected VMs in use")
	}
	p := planOf(t, web.URL, c, req)
	if p.Blocked() {
		return
	}
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	if _, err := s.engine.Apply(p.ID, a); err != nil {
		return
	}
	if err := s.engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.attempted {
		t.Fatal("attempt to remove partitions while 3 guests are running and Info.Problem=pid-host")
	}
}

// A successful sysfs write is not evidence that the kernel removed the VFs.
type reviewIgnoredZero struct{ *sim.Host }

func (h *reviewIgnoredZero) WriteAttr(p, v string) error {
	if p == "/sys/bus/pci/devices/"+reviewBDF+"/sriov_numvfs" && v == "0" {
		return nil
	}
	return h.Host.WriteAttr(p, v)
}

func TestReviewIgnoredDisable(t *testing.T) {
	base := sim.Demo(model.Proxmox)
	base.PowerVMs(false)
	h := &reviewIgnoredZero{base}
	web, c, s := start(t, func(o *Options) { o.Host = h; o.Open = true })
	p := planOf(t, web.URL, c, `{"kind":"sriov.disable","gpu":"0000:03:00.0"}`)
	if p.Blocked() || len(p.Steps) == 0 {
		t.Fatal("expected a disable plan")
	}
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	j, err := s.engine.Apply(p.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.state.drop()
	if n := s.gpu(reviewBDF).NumVFs; s.engine.Job(j.ID).Status == plan.Done && n > 0 {
		t.Fatalf("reported success, still %d VFs", n)
	}
}

func TestReviewBootCopyFailure(t *testing.T) {
	h := sim.New(sim.Options{Platform: model.Debian, Cards: []sim.CardOptions{sim.B50(3)}})
	web, c, s := start(t, reviewSetup(t, h))
	carryOut(t, web.URL, c, reviewSplit)
	s.store.Host.Save = func(*config.Config) error { return errors.New("simulated host disk error") }
	p := planOf(t, web.URL, c, `{"kind":"tuning.apply","gpu":"0000:03:00.0","tuning":{"powerCap":60}}`)
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	job, err := s.engine.Apply(p.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	end := s.engine.Job(job.ID)
	if end.Status != plan.Failed || end.Error == nil || !strings.Contains(end.Error.EN, "boot service") {
		t.Fatalf("missing partial save error: %+v", end)
	}
	live := s.store.Get().Cards[reviewBDF]
	onBoot, err := s.store.Host.Load(true)
	if err != nil || onBoot == nil || live.Tuning == nil {
		t.Fatal("setup failed", err)
	}
	if onBoot.Cards[reviewBDF].Tuning != nil || !s.store.Pending(reviewBDF) {
		t.Fatal("expected a pending boot copy")
	}
}

// Trigger the second request at the exact moment the first starts reading its body.
type reviewBody struct {
	*strings.Reader
	another func()
}

func (b *reviewBody) Read(buf []byte) (int, error) {
	if b.another != nil {
		b.another()
		b.another = nil
	}
	return b.Reader.Read(buf)
}

func TestReviewSettingsLostUpdate(t *testing.T) {
	_, _, s := start(t, reviewSetup(t, sim.Demo(model.Proxmox)))
	h := s.Handler()
	url := "http://localhost/api/config/settings"
	body := &reviewBody{strings.NewReader(`{"alertTempC":72}`), func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("PUT", url, strings.NewReader(`{"downloads":"off"}`)))
		if w.Code != 204 || s.store.Get().Settings.Downloads != "off" {
			t.Fatal("second request failed", w.Code)
		}
	}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PUT", url, body))
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
	cfg := s.store.Get().Settings
	if cfg.Downloads != "off" || cfg.AlertTempC != 72 {
		t.Fatalf("both requests returned 204, downloads=%q alert=%d", cfg.Downloads, cfg.AlertTempC)
	}
}

func TestReviewPowerAfterLocalSaveError(t *testing.T) {
	web, c, s := start(t, reviewSetup(t, sim.Demo(model.Proxmox)))
	p := planOf(t, web.URL, c, tuned)
	if p.Blocked() {
		t.Fatal("expected a valid tuning plan")
	}
	file := "/sys/bus/pci/devices/" + reviewBDF + "/hwmon/hwmon4/power1_cap"
	before := host.ReadIntOr(s.host, file, 0)
	if before != 70e6 {
		t.Fatal("expected the demo cap of 70 W")
	}
	// Same failure injection as TestFullDataFolder, but after planning.
	if err := os.Mkdir(s.opt.DataDir+"/config.json.tmp", 0700); err != nil {
		t.Fatal(err)
	}
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	j, err := s.engine.Apply(p.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.engine.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	end := s.engine.Job(j.ID)
	if end.Status != plan.Failed || end.Error == nil {
		t.Fatal("expected a failed job")
	}
	if after := host.ReadIntOr(s.host, file, 0); before != after {
		t.Fatalf("job failed, hardware %d W -> %d W, saved tuning=%v, error=%v", before/1e6, after/1e6, s.store.Card(s.gpu(reviewBDF)).Tuning, end.Error.ES)
	}
}

type reviewReading struct {
	*sim.Host
	onRead func()
}

func (h *reviewReading) ReadFile(p string) ([]byte, error) {
	data, err := h.Host.ReadFile(p)
	if p == "/etc/hostname" && h.onRead != nil {
		f := h.onRead
		h.onRead = nil
		f()
	}
	return data, err
}

func TestReviewDropWhileReading(t *testing.T) {
	h := &reviewReading{Host: sim.Demo(model.Proxmox)}
	h.Set("/etc/hostname", "before")
	_, _, s := start(t, func(o *Options) { o.Host = h; o.Open = true })
	h.onRead = func() { h.Set("/etc/hostname", "after"); s.state.drop() }
	s.state.drop()
	s.state.get()
	if h.onRead != nil {
		t.Fatal("test did not trigger an invalidation")
	}
	if got := s.state.get().Host.Hostname; got != "after" {
		t.Fatalf("the next request still returned %q after invalidation", got)
	}
}

func TestListenerFailureWaitsForWrite(t *testing.T) {
	_, _, s := start(t, func(o *Options) { o.Open = true })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	started, release := make(chan struct{}), make(chan struct{})
	p := s.engine.Submit(&plan.Plan{Kind: "test", Steps: []plan.Step{{NoCancel: true, Run: func(e *plan.Exec) error {
		close(started)
		<-release
		return nil
	}}}})
	if _, err := s.engine.Apply(p.ID, plan.Approval{}); err != nil {
		t.Fatal(err)
	}
	<-started
	done := make(chan error, 1)
	go func() { done <- s.serve(t.Context(), ln) }()
	ln.Close()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("returned during protected step: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) || s.engine.Busy() {
			t.Fatalf("listener error=%v busy=%v", err, s.engine.Busy())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not stop after the job finished")
	}
}

func TestPanelNames(t *testing.T) {
	_, _, s := start(t, func(o *Options) { o.Listen = "panel.lan:8650"; o.AllowedHosts = "gpu.example.test, other.lan" })
	h := s.Handler()
	for name, want := range map[string]int{
		"localhost:8650": 200, "127.0.0.1": 200, "[::1]:8650": 200, "panel.lan": 200,
		"GPU.example.test:443": 200, "other.lan.": 200, "unconfigured.example.test": http.StatusMisdirectedRequest,
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/session", nil)
		r.Host = name
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", name, w.Code, want)
		}
	}
}

func TestLoginAccounting(t *testing.T) {
	a := auth{fails: make(map[string]failure)}
	now := time.Now()
	client := func(addr string) string { return clientIP(&http.Request{RemoteAddr: addr}) }
	if client("[2001:db8::1]:23") != client("[2001:db8::2]:24") || client("[2001:db8::1]:23") == client("[2001:db8:0:1::1]:23") {
		t.Fatal("unexpected IPv6 grouping")
	}
	a.attempts = 60
	a.window = now.Add(time.Minute)
	if wait := a.attempt("client", now); wait != time.Minute {
		t.Fatalf("global wait=%s", wait)
	}
	if wait := a.attempt("client", a.window); wait != 0 {
		t.Fatalf("wait after reset=%s", wait)
	}
}
