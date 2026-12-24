package telemetry

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

func TestPace(t *testing.T) {
	watched, alert, alone := need{policy: "adaptive", viewers: true}, need{policy: "adaptive", alert: true}, need{policy: "adaptive"}
	for _, c := range []struct {
		name string
		p    pace
		n    need
		want time.Duration
	}{
		{"load, watched", pace{}, watched, liveEvery},
		{"load, alert only", pace{}, alert, alertEvery},
		{"load, nobody", pace{}, alone, aloneEvery},
		{"load just ended", pace{idle: true, settling: true}, watched, restFor},
		{"idle, watched", pace{idle: true}, watched, idleEvery},
		{"idle, alert only", pace{idle: true}, alert, idleAlone},
		{"idle, always", pace{idle: true, settling: true}, need{policy: "always"}, liveEvery},
		{"viewers policy, nobody", pace{}, need{policy: "viewers", alert: true}, never},
		{"viewers policy, watched", pace{}, need{policy: "viewers", viewers: true}, liveEvery},
		{"no policy yet", pace{}, need{viewers: true}, liveEvery},
		{"load, held, nobody", pace{}, need{policy: "adaptive", close: true}, closeEvery},
		{"load, held, watched", pace{}, need{policy: "adaptive", close: true, viewers: true}, liveEvery},
		{"load just ended, held", pace{idle: true, settling: true}, need{policy: "adaptive", close: true}, restFor},
		{"idle, held", pace{idle: true}, need{policy: "adaptive", close: true}, idleEvery},
		{"viewers policy, held", pace{}, need{policy: "viewers", close: true}, closeEvery},
	} {
		if got := c.p.interval(c.n); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if (pace{}).due(time.Now(), need{policy: "viewers"}) {
		t.Error("read a card that nobody looks at")
	}
	if restFor < 30*time.Second || restFor > time.Minute || idleEvery < time.Minute {
		t.Error("the card does not get the rest it needs")
	}
}

// Whoever holds a temperature gets every reading, also when nobody looks.
func TestClose(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.busy = true
	held, seen := false, 0
	b.c.Close = func(string) bool { return held }
	b.c.Seen = func(s *model.Sample) { seen++ }
	loose := len(b.run(time.Minute))
	held = true
	if n := len(b.run(time.Minute)); n < 10 || n > 13 || loose >= n || seen != n+loose {
		t.Errorf("%d readings a minute, %d before, %d told", n, loose, seen)
	}
}

func TestLoadThenRest(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	_, leave := b.c.Subscribe()
	defer leave()
	b.busy, b.watts = true, 66
	at := b.run(6 * time.Second)
	if len(at) != 4 || at[1]-at[0] != liveEvery || at[3]-at[2] != liveEvery {
		t.Fatalf("under load it was read at %v", at)
	}
	s := b.last()
	if s.Mode != "live" || value(s.Power.Card) != 66 || s.GTs[0].ActMHz != 2300 || s.GTs[0].Idle || s.GTs[0].ReqMHz != 2300 {
		t.Errorf("%+v", s)
	}

	b.busy, b.watts = false, 12
	at = b.run(3 * time.Second)
	if len(at) != 2 {
		t.Fatalf("the load ended and it was read at %v", at)
	}
	s = b.last()
	if s.Mode != "idle" || !s.GTs[0].Idle || s.GTs[0].IdlePct != nil || len(s.Temps) == 0 || value(s.Power.Card) != 12 {
		t.Errorf("the last values were not kept: %+v", s)
	}

	at = b.run(4 * time.Minute)
	if len(at) != 4 || at[0] < 40*time.Second || at[1]-at[0] != idleEvery || at[3]-at[2] != idleEvery {
		t.Fatalf("at rest it was read at %v", at)
	}
	s = b.last()
	if s.Mode != "idle" || value(s.GTs[0].IdlePct) != 100 || value(s.Power.Card) != 12 {
		t.Errorf("%+v", s)
	}

	b.busy = true
	at = b.run(idleEvery + 5*time.Second)
	if len(at) < 3 || b.last().Mode != "live" {
		t.Errorf("a new load was not noticed: %v", at)
	}
}

// Whoever closes the page and comes back finds no gap: it was read less on purpose.
func TestNobodyLooksForAWhile(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.busy, b.watts = true, 66
	gaps := func() (n int) {
		for _, v := range b.c.History(b50, 2*time.Minute).Series["power.card"] {
			if v == nil {
				n++
			}
		}
		return n
	}
	_, leave := b.c.Subscribe()
	b.run(time.Minute)
	before := gaps()
	leave()
	b.run(40 * time.Second)
	_, leave = b.c.Subscribe()
	defer leave()
	b.run(6 * time.Second)
	if now := gaps(); before < 30 || now > before-28 {
		t.Errorf("%d points without a value, there were %d", now, before)
	}
}

func TestRestDoesNotWakeTheGT(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.perf = func([]uint64) ([]uint64, error) { t.Error("counters opened at rest"); return nil, errors.New("no") }
	read := b.sweep()
	if len(read) == 0 {
		t.Fatal("nothing was read")
	}
	for _, p := range read {
		if strings.HasSuffix(p, "cur_freq") || strings.Contains(p, "throttle") {
			t.Errorf("read %s", p)
		}
	}
}

func TestSuspendedCardIsLeftAlone(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.setting.Polling = "always"
	b.sweep()
	b.set("/sys/bus/pci/devices/"+b50+"/power/runtime_status", "suspended")
	ch, leave := b.c.Subscribe()
	defer leave()
	<-ch
	if at := b.run(2 * time.Minute); len(at) != 0 {
		t.Fatalf("a suspended card was read at %v", at)
	}
	if h := b.c.History(b50, 5*time.Minute); h.Series["temp.pkg"] == nil || h.Now["temp.pkg"] != nil {
		t.Error("its last reading passes for a current one")
	}
	s := <-ch
	if s.Mode != "asleep" || s.Temps == nil || len(s.Temps) != 0 || s.Power.Card != nil || s.VRAM.Total != 16<<30 || s.VRAM.Used != -1 {
		t.Errorf("%+v", s)
	}
	if len(ch) != 0 {
		t.Error("the same news was sent again and again")
	}
	if b.set("/sys/bus/pci/devices/"+b50+"/power/runtime_status", "active"); len(b.run(liveEvery+tick)) == 0 {
		t.Error("it was not read after waking up")
	}
}

func TestCardWithoutXe(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.sweep()
	if err := b.WriteAttr("/sys/bus/pci/drivers/xe/unbind", b50); err != nil {
		t.Fatal(err)
	}
	if at := b.run(5 * time.Second); len(at) != 0 || b.last().Mode != "off" {
		t.Errorf("read at %v, mode %s", at, b.last().Mode)
	}
}

func TestViewersPolicy(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.setting.Polling, b.setting.AlertTempC = "viewers", 90
	b.busy = true
	if at := b.run(time.Minute); len(at) != 0 {
		t.Fatalf("nobody was looking and it was read at %v", at)
	}
	_, leave := b.c.Subscribe()
	if at := b.run(3 * time.Second); len(at) != 2 || at[0] != tick {
		t.Errorf("somebody came and it was read at %v", at)
	}
	leave()
	leave()
	if at := b.run(time.Minute); len(at) != 0 {
		t.Errorf("everybody left and it was read at %v", at)
	}
}

func TestHot(t *testing.T) {
	for _, c := range []struct {
		name  string
		temps []model.Temp
		limit int
		want  bool
	}{
		{"above", []model.Temp{{Key: "vram", C: 60}, {Key: "pkg", C: 88}}, 80, true},
		{"just there", []model.Temp{{Key: "pkg", C: 80}}, 80, false},
		{"only the memory", []model.Temp{{Key: "pkg", C: 70}, {Key: "vram", C: 88}}, 80, false},
		{"no warning wanted", []model.Temp{{Key: "pkg", C: 88}}, 0, false},
		{"frozen", []model.Temp{{Key: "pkg", C: 88, Stale: true}}, 80, false},
		{"unknown", nil, 80, false},
	} {
		if got := tooHot(&model.Sample{Temps: c.temps}, c.limit); got != c.want {
			t.Errorf("%s: %t", c.name, got)
		}
	}

	b := newBench(t, "7.2", sim.GoldenB50)
	b.setting.AlertTempC = 80
	b.busy = true
	b.temp("pkg", 88)
	if b.run(tick); !b.last().Hot {
		t.Errorf("no warning: %+v", b.last())
	}
	b.temp("pkg", 70)
	if b.run(alertEvery + tick); b.last().Hot {
		t.Errorf("it has cooled down: %+v", b.last())
	}
	b.temp("pkg", 88)
	if b.run(alertEvery + tick); !b.last().Hot {
		t.Errorf("no warning the second time: %+v", b.last())
	}
	b.set("/sys/bus/pci/devices/"+b50+"/power/runtime_status", "suspended")
	if b.run(liveEvery + tick); b.last().Hot {
		t.Errorf("a card asleep is not hot: %+v", b.last())
	}
}

func TestHungCardDoesNotStopTheOther(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50, sim.B60(0x43))
	b.setting.Polling = "always"
	release := make(chan struct{})
	b.hang = func(p string) {
		if strings.HasPrefix(p, "/sys/bus/pci/devices/0000:43:00.0/tile0") {
			<-release
		}
	}
	var last = func() int64 {
		for _, s := range b.c.Latest() {
			if s.BDF == b50 {
				return s.T
			}
		}
		return 0
	}
	for range 4 {
		before := last()
		b.step(2 * time.Second)
		b.c.sweep(context.Background())
		for end := time.Now().Add(2 * time.Second); last() == before; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the healthy card is no longer read")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := b.c.Refresh(ctx, "0000:43:00.0"); err == nil {
		t.Error("the hung card was refreshed")
	}
	close(release)
}

// What was read last does not pass for the present when the card cannot be read.
func TestSilent(t *testing.T) {
	inMetrics := func(b *bench) bool {
		var out strings.Builder
		b.c.WriteMetrics(&out)
		return strings.Contains(out.String(), `mode{gpu="0000:03:00.0",mode="silent"} 1`+"\n") && !strings.Contains(out.String(), "temperature_celsius{")
	}
	t.Run("hung", func(t *testing.T) {
		b := newBench(t, "7.2", sim.GoldenB50)
		b.setting.Polling, b.setting.AlertTempC, b.busy = "always", 80, true
		b.temp("pkg", 88)
		told := 0
		b.c.Seen = func(*model.Sample) { told++ }
		b.run(5 * time.Second)
		before := told
		release := make(chan struct{})
		b.hang = func(p string) {
			if strings.Contains(p, "/hwmon") {
				<-release
			}
		}
		ch, leave := b.c.Subscribe()
		defer leave()
		<-ch
		b.step(liveEvery)
		visit := b.c.sweep(context.Background())
		turn := func(d time.Duration) *model.Sample {
			b.step(d)
			b.c.sweep(context.Background())
			return b.last()
		}
		if s := turn(2 * time.Second); s.Mode != "live" {
			t.Errorf("its last reading still stands, and it is %s", s.Mode)
		}
		s := turn(time.Minute)
		if s.Mode != "silent" || len(s.Temps) != 0 || s.Power.Card != nil || s.VRAM.Total != 16<<30 || s.VRAM.Used != -1 || !s.Hot {
			t.Errorf("%+v", s)
		}
		if h := b.c.History(b50, 5*time.Minute); h.Now["temp.pkg"] != nil || h.Series["temp.pkg"] == nil {
			t.Error("the history does not say the same")
		}
		if turn(time.Hour); len(ch) != 1 || told != before {
			t.Errorf("sent %d times, and %d to who acts on the readings", len(ch), told-before)
		}
		if !inMetrics(b) {
			t.Error("the metrics do not say it")
		}
		close(release)
		visit.Wait()
		if b.run(liveEvery + tick); b.last().Mode != "live" || b.last().T < s.T {
			t.Errorf("it answers again: %+v", b.last())
		}
	})
	t.Run("firmware being written", func(t *testing.T) {
		b := newBench(t, "7.2", sim.GoldenB50)
		b.setting.Polling = "always"
		writing := false
		b.c.Skip = func(string) bool { return writing }
		b.run(5 * time.Second)
		writing = true
		if b.run(2 * time.Second); b.last().Mode == "silent" {
			t.Error("its last reading still stood")
		}
		if at := b.run(10 * time.Second); len(at) != 0 || b.last().Mode != "silent" || !inMetrics(b) {
			t.Errorf("read at %v, %+v", at, b.last())
		}
		writing = false
		if b.run(2 * time.Second); b.last().Mode == "silent" {
			t.Error("it was not read after the write")
		}
	})
	t.Run("from the start", func(t *testing.T) {
		b := newBench(t, "7.2", sim.GoldenB50)
		b.c.Skip = func(string) bool { return true }
		if b.sweep(); b.last().Mode != "silent" {
			t.Errorf("%+v", b.last())
		}
	})
	t.Run("on waking up", func(t *testing.T) {
		b := newBench(t, "7.2", sim.GoldenB50)
		b.set("/sys/bus/pci/devices/"+b50+"/power/runtime_status", "suspended")
		b.run(time.Minute)
		b.set("/sys/bus/pci/devices/"+b50+"/power/runtime_status", "active")
		release := make(chan struct{})
		defer close(release)
		b.hang = func(p string) {
			if strings.Contains(p, "/tile0/") {
				<-release
			}
		}
		b.step(2 * time.Second)
		b.c.sweep(context.Background())
		for _, c := range []struct {
			d    time.Duration
			want string
		}{{time.Second, "asleep"}, {answerIn, "silent"}} {
			b.step(c.d)
			b.c.sweep(context.Background())
			if got := b.last().Mode; got != c.want {
				t.Errorf("%s later it is %s, want %s", c.d, got, c.want)
			}
		}
	})
}

func TestSubscribe(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.setting.Polling = "always"
	b.sweep()
	ch, leave := b.c.Subscribe()
	defer leave()
	if s := <-ch; s.BDF != b50 {
		t.Errorf("%+v", s)
	}
	b.run(2 * time.Minute) // far more than the channel holds
	if len(ch) != cap(ch) {
		t.Errorf("%d samples waiting", len(ch))
	}
}

func TestRefresh(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.sweep()
	b.temp("pkg", 38)
	ctx := context.Background()
	if err := b.c.Refresh(ctx, b50); err != nil {
		t.Fatal(err)
	}
	if b.last().Temps[0].C != 38 || !slices.Equal(b.pulse, []string{"/sys/kernel/debug/dri/" + b50 + "/forcewake_all"}) {
		t.Errorf("%v %v", b.last().Temps, b.pulse)
	}
	if err := b.c.Refresh(ctx, b50); err != nil || len(b.pulse) != 1 {
		t.Errorf("a second click woke the card again: %v %v", err, b.pulse)
	}

	// The same value read again is not an old one.
	b.temp("pkg", 62)
	b.run(5 * time.Minute)
	if !temp(b.last(), "pkg").Stale {
		t.Fatalf("%+v", b.last().Temps)
	}
	if err := b.c.Refresh(ctx, b50); err != nil || temp(b.last(), "pkg").Stale || len(b.pulse) != 2 {
		t.Errorf("%v %+v %v", err, b.last().Temps, b.pulse)
	}
	if b.run(4 * time.Minute); !temp(b.last(), "pkg").Stale {
		t.Error("it has not moved since, and nobody says so")
	}

	b.step(time.Minute)
	b.Drop("/sys/kernel/debug")
	for _, bdf := range []string{b50, "0000:99:00.0", "../../etc"} {
		err := b.c.Refresh(ctx, bdf)
		if text := i18n.FromError(err); err == nil || text.ES == "" || text.ES == text.EN {
			t.Errorf("%s: %v", bdf, err)
		}
	}
}

func TestLatched(t *testing.T) {
	sample := func(mode string, watts, idle float64) *model.Sample {
		return &model.Sample{Mode: mode, Power: model.Power{Card: &watts}, GTs: []model.GT{{Idle: true, IdlePct: &idle}, {N: 1, Idle: true, IdlePct: &idle}}}
	}
	settling := sample("idle", 43, 100)
	settling.GTs[0].IdlePct = nil
	frozen := sample("live", 43, 100)
	frozen.Temps = []model.Temp{{Key: "pkg", C: 71, Stale: true}}
	working := sample("idle", 43, 100)
	working.GTs[1].Idle = false
	for name, c := range map[string]struct {
		s    *model.Sample
		want bool
	}{
		"stuck":             {sample("idle", 43, 99.8), true},
		"at rest":           {sample("idle", 11, 99.8), false},
		"no power reading":  {&model.Sample{Mode: "idle", GTs: settling.GTs}, false},
		"load just ended":   {settling, false},
		"under load":        {sample("live", 43, 20), false},
		"always, frozen":    {frozen, true},
		"always, settling":  {sample("live", 43, 100), false},
		"media engine busy": {working, false},
		"none":              {nil, false},
	} {
		if Latched(c.s) != c.want {
			t.Errorf("%s: %v", name, !c.want)
		}
	}
}

func TestLatchIsSeenByTheCollector(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	_, leave := b.c.Subscribe()
	defer leave()
	b.busy, b.watts = true, 66
	b.run(3 * time.Second)
	b.busy, b.watts = false, 43
	b.run(3 * time.Second)
	if Latched(b.last()) {
		t.Error("said to be stuck when the load has just ended")
	}
	if b.run(time.Minute); !Latched(b.last()) {
		t.Errorf("not noticed: %+v", b.last())
	}
}

func TestWriteMetrics(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.setting.Polling, b.busy, b.watts, b.pkgPerWatt = "always", true, 60, 2
	b.run(5 * time.Second)
	b.mu.Lock()
	b.read = nil
	b.mu.Unlock()
	var out strings.Builder
	b.c.WriteMetrics(&out)
	if len(b.read) != 0 {
		t.Errorf("a scrape read %v", b.read)
	}
	for _, want := range []string{
		"# HELP cefiro_gpu_manager_temperature_celsius ", "# TYPE cefiro_gpu_manager_temperature_celsius gauge\n",
		`cefiro_gpu_manager_temperature_celsius{gpu="0000:03:00.0",sensor="pkg"} 40` + "\n",
		`cefiro_gpu_manager_power_watts{gpu="0000:03:00.0",sensor="card"} 60` + "\n",
		`cefiro_gpu_manager_card_info{gpu="0000:03:00.0",model="Arc Pro B50"} 1` + "\n",
		`cefiro_gpu_manager_mode{gpu="0000:03:00.0",mode="live"} 1` + "\n",
		`cefiro_gpu_manager_clock_mhz{gpu="0000:03:00.0",gt="0"} 2300` + "\n",
		`cefiro_gpu_manager_power_limit_watts{gpu="0000:03:00.0"} 70` + "\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out.String(), `sensor="pkg"} 120`) {
		t.Error("exported a chip power above the card's")
	}
	for l := range strings.Lines(out.String()) {
		if !strings.HasPrefix(l, "# ") && !strings.HasPrefix(l, "cefiro_gpu_manager_") {
			t.Errorf("bad line %q", l)
		}
	}
	New(b, func() []*model.GPU { return nil }, b.c.settings).WriteMetrics(io.Discard)
}

func TestEmptyCollector(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	if l := b.c.Latest(); l == nil || len(l) != 0 {
		t.Errorf("%v", l)
	}
	if h := b.c.History(b50, time.Hour); h.Series == nil || h.Step <= 0 {
		t.Errorf("%+v", h)
	}
}

// TestDemo reads the demo as the app would, with the real clock.
func TestDemo(t *testing.T) {
	h := sim.Demo(model.Proxmox)
	h.Cards[0].RunOnHost("immich-ml", 300<<20)
	c := New(h, func() []*model.GPU { return pci.Discover(h) }, func() config.Settings { return config.Defaults().Settings })
	_, leave := c.Subscribe()
	defer leave()
	ctx := context.Background()
	c.sweep(ctx).Wait()
	c.cards[b50].pace.last = time.Time{}
	c.cards[b50].checked = time.Time{}
	c.sweep(ctx).Wait()
	l := c.Latest()
	if len(l) != 2 || l[0].BDF != b50 {
		t.Fatalf("%d samples", len(l))
	}
	s := l[0]
	if s.Mode != "live" || len(s.Temps) < 8 || len(s.Fans) != 1 || len(s.GTs) != 2 || len(s.Engines) != 5 || len(s.Funcs) != 4 || len(s.Clients) != 1 {
		t.Fatalf("%+v", s)
	}
	pkg := s.Temps[0]
	if pkg.Key != "pkg" || pkg.C < 38 || pkg.C > 80 || pkg.CritC != 100 {
		t.Errorf("%+v", pkg)
	}
	if w := value(s.Power.Card); w < 8 || w > 71 || value(s.Power.Cap) != 70 || !s.Power.PkgSuspect || value(s.Power.VRAM) <= 0 {
		t.Errorf("card %v, %+v", w, s.Power)
	}
	if value(s.VRAM.MHz) != 1750 || value(s.VRAM.GBps) <= 0 || value(s.PCIe.RxMBps) <= 0 || s.VRAM.Used < 14<<30 {
		t.Errorf("%+v %+v", s.VRAM, s.PCIe)
	}
	if e := s.Clients[0]; e.Name != "immich-ml" || e.VRAM != 300<<20 || len(e.Engines) != 2 {
		t.Errorf("%+v", e)
	}
	if l[1].Mode != "idle" {
		t.Errorf("the B60 has nothing to do and is %s", l[1].Mode)
	}
}
