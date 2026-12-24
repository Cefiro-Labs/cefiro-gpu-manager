package tuning

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/telemetry"
)

const capFile = "/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/power1_cap"

// oven is a card with heat: a part of the rise is the chip's, which is quick, and
// the rest the heatsink's, which is slow and better the faster the fan.
type oven struct {
	*rig
	rise, quick, slow, fan float64 // °C at full power; share of the chip; s; what the fan improves
	load                   float64 // of its factory power
	chip, sink             float64
	at                     time.Time
}

func newOven(t *testing.T, kernel string, fw fwimage.Info) *oven {
	r := newRig(t, kernel, fw)
	r.watch()
	return &oven{rig: r, rise: 55, quick: 0.35, slow: 90, load: 1, at: time.UnixMilli(1e12)}
}

// watch is Cefiro starting, after a crash if there was another.
func (r *rig) watch() {
	r.hold = NewHolder(r, func(string) (*model.GPU, *config.Card) { return r.g, &r.card }, func(*model.GPU) *model.Profile { return r.profile })
}

func (o *oven) cap() float64 { return float64(host.ReadIntOr(o, capFile, 0)) / 1e6 }

func (o *oven) temp() float64 { return 33 + o.chip + o.sink }

func (o *oven) sample(mode string) *model.Sample {
	return &model.Sample{T: o.at.UnixMilli(), BDF: bdf, Mode: mode, Temps: []model.Temp{{Key: "vram", C: 99}, {Key: "pkg", C: math.Round(o.temp())}}}
}

// run lets time pass, with a reading every 5 s, and returns the hottest it was.
func (o *oven) run(d time.Duration) (top float64) {
	dt := 0.5
	tdp := float64(o.g.TDPWatts)
	for i := range int(d.Seconds() / dt) {
		heat := min(o.cap(), o.load*tdp) / tdp * o.rise * (1 - o.fan*min(max((o.temp()-50)/40, 0), 1))
		o.chip += dt / 2 * (heat*o.quick - o.chip)
		o.sink += dt / o.slow * (heat*(1-o.quick) - o.sink)
		o.at = o.at.Add(time.Duration(dt * float64(time.Second)))
		if i%10 == 9 {
			o.hold.See(o.sample(telemetry.ModeLive))
		}
		top = max(top, o.temp())
	}
	return top
}

func (o *oven) want(c model.TuningConfig) { o.t.Helper(); o.must(c); o.Changes() }

func TestHoldsTheTemperature(t *testing.T) {
	for _, c := range []struct{ rise, quick, slow, fan float64 }{
		{55, 0.35, 90, 0.35}, {55, 0.35, 90, 0}, {48, 0.15, 30, 0.35}, {70, 0.6, 30, 0}, {70, 0.15, 240, 0.35}, {48, 0.6, 240, 0},
	} {
		o := newOven(t, "7.2", sim.GoldenB50)
		o.rise, o.quick, o.slow, o.fan = c.rise, c.quick, c.slow, c.fan
		o.want(model.TuningConfig{HoldTemp: n(70)})
		o.run(8 * time.Minute)
		least, most, writes := o.cap(), o.cap(), 0
		top := 0.0
		for range 60 {
			top = max(top, o.run(5*time.Second))
			least, most, writes = min(least, o.cap()), max(most, o.cap()), writes+len(o.writes())
		}
		if top > 71.6 || o.temp() < 68 || most-least > 4 || writes > 20 {
			t.Errorf("%+v: up to %.1f °C, now %.1f, %.0f to %.0f W in %d writes", c, top, o.temp(), least, most, writes)
		}
		if o.cap() < 36 || o.cap() > 69 {
			t.Errorf("%+v: this case holds nothing: %.0f W", c, o.cap())
		}
	}
}

func TestHoldLeavesACoolCardAlone(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.rise = 30
	o.want(model.TuningConfig{HoldTemp: n(70)})
	if o.run(10 * time.Minute); o.cap() != 70 || len(o.writes()) != 0 {
		t.Errorf("a card that never gets hot is at %.0f W", o.cap())
	}
}

func TestHoldGivesThePowerBack(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(10 * time.Minute)
	low := o.cap()
	if low > 50 {
		t.Fatalf("not held: %.0f W", low)
	}
	// A card at rest is not touched, not even to give it back.
	o.Changes()
	for range 100 {
		o.at = o.at.Add(time.Minute)
		o.hold.See(o.sample(telemetry.ModeIdle))
		o.hold.See(o.sample(telemetry.ModeAsleep))
	}
	if len(o.writes()) != 0 || o.cap() != low {
		t.Error("a card at rest was written to")
	}
	// A light load needs no limit.
	o.load, o.chip, o.sink = 0.2, 5, 5
	if o.run(10 * time.Minute); o.cap() != 70 {
		t.Errorf("cold and still at %.0f W", o.cap())
	}
}

func TestHoldNeverGoesPastTheLimits(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.rise = 150
	o.want(model.TuningConfig{HoldTemp: n(50), PowerCap: n(60)})
	for range 200 {
		o.run(5 * time.Second)
		if o.cap() > 60 || o.cap() < 35 {
			t.Fatalf("%.0f W", o.cap())
		}
	}
	if o.cap() != 35 {
		t.Errorf("not at the minimum: %.0f W", o.cap())
	}
	// It does not carry the hours at the minimum over to when it can work again.
	o.rise = 28
	o.chip, o.sink = 0, 0
	if o.run(4 * time.Minute); o.cap() < 38 {
		t.Errorf("stuck at %.0f W and %.0f °C", o.cap(), o.temp())
	}
}

// What the page shows as the power limit is the one of the person.
func TestHoldIsNotTheLimitOfThePerson(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60), PowerCap: n(65)})
	o.run(10 * time.Minute)
	if o.cap() >= 60 {
		t.Fatalf("not held: %.0f W", o.cap())
	}
	s := o.state()
	if s.PowerCap.Value != 65 || s.PowerCap.Default != 70 || s.Hold.Value != 60 || len(s.Drift) != 0 {
		t.Errorf("%+v %+v %v", s.PowerCap, s.Hold, s.Drift)
	}
	// The plan does not expire because the temperature moves.
	p := o.plan(model.TuningConfig{HoldTemp: n(60), PowerCap: n(50)})
	before := p.Fingerprint()
	o.load = 0.5
	if o.run(3 * time.Minute); before != p.Fingerprint() {
		t.Error("the plan went stale by itself")
	}
	if c := p.Changes[2]; c.Before.EN != "65 W" || c.After.EN != "50 W" {
		t.Errorf("%+v", c)
	}
	if j := o.apply(p); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if o.state().PowerCap.Value != 50 || o.cap() != 50 {
		t.Errorf("%+v", o.state().PowerCap)
	}
}

// A reading that arrives while a job writes must not get in its way.
func TestHoldWaitsForAJob(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(5 * time.Minute)
	seen := false
	during := func(do func() error) {
		o.OnWrite = func(p, _ string) error {
			if strings.HasSuffix(p, "gt0/freq0/max_freq") {
				return do()
			}
			return nil
		}
	}
	during(func() error {
		for range 20 {
			o.at = o.at.Add(5 * time.Second)
			o.hold.See(o.sample(telemetry.ModeLive))
		}
		seen = true
		return nil
	})
	o.chip = 60 // now it would lower the power all the way
	o.must(model.TuningConfig{HoldTemp: n(60), PowerCap: n(66), ClockMax: n(2000)})
	if !seen || o.cap() != 66 {
		t.Errorf("the job left %.0f W", o.cap())
	}
	if o.run(20 * time.Second); o.cap() == 66 {
		t.Error("nobody holds it after the job")
	}
	// Also when the job fails.
	during(func() error { return syscall.EIO })
	if j := o.apply(o.plan(model.TuningConfig{HoldTemp: n(60)})); j.Status != plan.Failed {
		t.Fatal("it did not fail")
	}
	o.OnWrite = nil
	o.Changes()
	o.chip = 0
	if o.run(4 * time.Minute); len(o.writes()) == 0 {
		t.Error("nobody holds it after a job that failed")
	}
}

func TestHoldEnds(t *testing.T) {
	for name, end := range map[string]func(*oven){
		"asked": func(o *oven) { o.must(model.TuningConfig{}) },
		"asked, with other settings": func(o *oven) {
			o.must(model.TuningConfig{ClockMax: n(2000)})
		},
		"Cefiro stops": func(o *oven) { o.hold.Release() },
	} {
		o := newOven(t, "7.2", sim.GoldenB50)
		o.want(model.TuningConfig{HoldTemp: n(60)})
		if o.run(5 * time.Minute); o.cap() > 60 {
			t.Fatalf("%s: not held: %.0f W", name, o.cap())
		}
		if end(o); o.cap() != 70 {
			t.Errorf("%s: left at %.0f W", name, o.cap())
		}
		// The readings may go on for a while.
		o.Changes()
		if o.run(time.Minute); len(o.writes()) != 0 {
			t.Errorf("%s: it goes on", name)
		}
	}
}

// After a crash the card stays with the last limit. That one is not taken for its own.
func TestHoldAfterACrash(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(5 * time.Minute)
	low := o.cap()
	o.watch()
	o.load, o.chip, o.sink = 0.2, 0, 0
	if o.run(10 * time.Minute); low > 60 || o.cap() != 70 {
		t.Errorf("%.0f W before, %.0f W now", low, o.cap())
	}
	// Also before there is any work, whatever is done next.
	for name, c := range map[string]struct {
		do   func(*oven)
		want float64
	}{
		"looking":             {func(*oven) {}, 0},
		"no longer held":      {func(o *oven) { o.must(model.TuningConfig{}) }, 70},
		"only another limit":  {func(o *oven) { o.must(model.TuningConfig{PowerCap: n(65)}) }, 65},
		"Cefiro stops":        {func(o *oven) { o.hold.Release() }, 70},
		"another temperature": {func(o *oven) { o.must(model.TuningConfig{HoldTemp: n(65)}); o.load = 0.2; o.run(5 * time.Minute) }, 70},
	} {
		o := newOven(t, "7.2", sim.GoldenB50)
		o.want(model.TuningConfig{HoldTemp: n(60)})
		o.run(5 * time.Minute)
		low := o.cap()
		o.chip, o.sink = 0, 0
		o.watch()
		o.hold.See(o.sample(telemetry.ModeIdle))
		if name != "Cefiro stops" { // nobody looked
			if s := o.state(); s.PowerCap.Value != 70 || s.PowerCap.Default != 70 || len(s.Drift) != 0 {
				t.Errorf("%s: %+v %v", name, s.PowerCap, s.Drift)
			}
		}
		if c.want == 0 {
			c.want = low
		}
		if c.do(o); low > 60 || o.cap() != c.want {
			t.Errorf("%s: %.0f W before, %.0f W now, want %.0f", name, low, o.cap(), c.want)
		}
	}
}

// A reading that was under way when Cefiro stops does not lower the limit again.
func TestHoldEndsDuringAReading(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(5 * time.Minute)
	card, ended := o.hold.card, make(chan bool)
	once := false
	o.hold.card = func(bdf string) (*model.GPU, *config.Card) {
		if !once {
			once = true
			go func() { o.hold.Release(); close(ended) }()
			for !o.hold.over() {
				time.Sleep(time.Millisecond)
			}
			select {
			case <-ended:
			case <-time.After(50 * time.Millisecond):
			}
		}
		return card(bdf)
	}
	o.chip = 60
	o.at = o.at.Add(5 * time.Second)
	o.hold.See(o.sample(telemetry.ModeLive))
	if <-ended; o.cap() != 70 {
		t.Errorf("left at %.0f W", o.cap())
	}
}

// boots makes the driver of a card trim what is written to the limit of the boot.
func (r *rig) boots(watts int64) {
	now := watts * 1e6
	r.Hook(capFile, func() string { return strconv.FormatInt(now, 10) + "\n" }, func(v string) error {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		now = min(n, watts*1e6)
		return err
	})
}

// Before 7.5 the driver only tells the limit of the boot while nobody lowers it.
func TestABoardWithAnotherLimit(t *testing.T) {
	above := newOven(t, "7.3", sim.GoldenB50)
	above.boots(90)
	for _, c := range []model.TuningConfig{{PowerCap: n(80)}, {PowerCap: n(60)}, {PowerCap: n(65), HoldTemp: n(60)}, {HoldTemp: n(60)}} {
		above.must(c)
		above.run(5 * time.Minute)
		above.watch() // it does not depend on what Cefiro remembers while it runs
		if p := above.state().PowerCap; p.Default != 90 || p.Max != 90 {
			t.Errorf("%+v: %+v", c, p)
		}
	}
	if above.must(model.TuningConfig{}); above.cap() != 90 || above.card.BootPower != 0 {
		t.Errorf("back to %.0f W, %v", above.cap(), above.card.BootPower)
	}
	// And one that boots below: what is shown is what there is.
	below := newOven(t, "7.3", sim.GoldenB50)
	below.boots(55)
	below.rise = 60
	below.want(model.TuningConfig{HoldTemp: n(60)})
	below.run(5 * time.Minute)
	if below.cap() > 50 {
		t.Fatalf("not held: %.0f W", below.cap())
	}
	below.load, below.chip, below.sink = 0.2, 0, 0
	below.run(10 * time.Minute)
	if s := below.state(); s.PowerCap.Value != 55 || below.cap() != 55 {
		t.Errorf("%.0f W, and it says %+v", below.cap(), s.PowerCap)
	}
}

// Goals and holds never go above the limit that a board really has.
func TestABoardWithLessThanUsual(t *testing.T) {
	o := newOven(t, "7.3", sim.GoldenB50)
	o.boots(55)
	for _, id := range []string{"cool", "save", "temp", "cool", "full"} {
		g := Guide(o, o.g, o.profile, o.state(), &o.card).Goals
		i := slices.IndexFunc(g, func(x model.Goal) bool { return x.ID == id })
		o.must(g[i].Config)
		if want := g[i].Config.PowerCap; want != nil && int(o.cap()) != *want {
			t.Errorf("%s: at %.0f W", id, o.cap())
		}
		if id == "temp" {
			// At rest, and also for a Cefiro that has just started.
			for range 2 {
				if s := o.state(); s.PowerCap.Value != 55 || len(s.Drift) != 0 {
					t.Errorf("%+v %v", s.PowerCap, s.Drift)
				}
				o.watch()
			}
		}
	}
	if o.cap() != 55 {
		t.Errorf("back to %.0f W", o.cap())
	}
	// What another program had set is not the limit of the card.
	o = newOven(t, "7.3", sim.GoldenB50)
	if err := o.WriteAttr(capFile, "45000000"); err != nil {
		t.Fatal(err)
	}
	o.must(model.TuningConfig{PowerCap: n(60), HoldTemp: n(60)})
	o.watch()
	o.state()
	if o.must(model.TuningConfig{}); o.cap() != 70 {
		t.Errorf("back to %.0f W", o.cap())
	}
}

// After a reboot nobody has set the limit again, and it is said although a temperature
// is watched too.
func TestALimitLostWithAHold(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	c := model.TuningConfig{HoldTemp: n(70), PowerCap: n(50)}
	o.must(c)
	if err := o.WriteAttr(capFile, "70000000"); err != nil {
		t.Fatal(err)
	}
	o.watch()
	if s := o.state(); s.PowerCap.Value != 70 || len(s.Drift) != 1 {
		t.Errorf("%+v %v", s.PowerCap, s.Drift)
	}
	if o.must(c); o.cap() != 50 || len(o.state().Drift) != 0 {
		t.Errorf("%.0f W, %v", o.cap(), o.state().Drift)
	}
}

// A limit that cannot be given back is not passed over in silence.
func TestHoldThatCannotEnd(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(5 * time.Minute)
	low := o.cap()
	o.OnWrite = func(string, string) error { return syscall.EIO }
	j := o.apply(o.plan(model.TuningConfig{}))
	if j.Status != plan.Failed || !strings.Contains(j.Error.EN, "did not take its power limit back") {
		t.Errorf("%s: %v", j.Status, j.Error)
	}
	bilingual(t, "error", *j.Error)
	if s := o.state(); s.PowerCap.Value != low {
		t.Errorf("it is at %.0f W and says %.0f", low, s.PowerCap.Value)
	}
	o.OnWrite = nil
	if o.run(10 * time.Second); o.cap() != 70 || o.state().PowerCap.Value != 70 {
		t.Errorf("it did not try again: %.0f W", o.cap())
	}
}

// Whoever asked for a temperature is told when nobody keeps it.
func TestHoldThatCannotBe(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*oven)
		says string
	}{
		"in order":             {func(*oven) {}, ""},
		"an impossible limit":  {func(o *oven) { o.Set(capFile, "560000000\n") }, "cannot watch it now"},
		"a limit that is lost": {func(o *oven) { o.run(time.Minute); o.Set(capFile, "0\n"); o.run(time.Minute) }, "cannot watch it now"},
		"no sensor":            {func(o *oven) { o.Remove("/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/temp2_label") }, "cannot watch it now"},
		"writes that fail":     {func(o *oven) { o.OnWrite = func(string, string) error { return syscall.EIO }; o.run(time.Minute) }, "cannot lower the power"},
		"one that failed, once": {func(o *oven) {
			o.OnWrite = func(string, string) error { return syscall.EIO }
			o.run(time.Minute)
			o.OnWrite = nil
			o.run(time.Minute)
		}, ""},
		"read-only": {func(o *oven) { o.hold = nil }, "CEFIRO_GPU_MANAGER_READONLY"},
	} {
		o := newOven(t, "7.2", sim.GoldenB50)
		o.want(model.TuningConfig{HoldTemp: n(60)})
		o.chip = 40
		c.edit(o)
		s := o.state()
		if c.says == "" {
			if len(s.Drift) != 0 || s.Hold.Value != 60 {
				t.Errorf("%s: %v %+v", name, s.Drift, s.Hold)
			}
			continue
		}
		if len(s.Drift) != 1 || !strings.Contains(s.Drift[0].EN, c.says) {
			t.Fatalf("%s: %v", name, s.Drift)
		}
		bilingual(t, name, s.Drift[0])
		if held := name == "writes that fail"; (s.Hold.Value > 0) != held {
			t.Errorf("%s: %+v", name, s.Hold)
		}
	}
}

func TestHoldWithoutReadings(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.chip = 60
	for _, s := range []*model.Sample{
		{BDF: bdf, Mode: telemetry.ModeLive, Temps: []model.Temp{{Key: "pkg", C: 95, Stale: true}}},
		{BDF: bdf, Mode: telemetry.ModeLive, Temps: []model.Temp{{Key: "vram", C: 95}}},
		{BDF: bdf, Mode: telemetry.ModeOff},
	} {
		o.hold.See(s)
	}
	if len(o.writes()) != 0 {
		t.Error("it acted on nothing")
	}
	// The driver was reloaded: the card is at its factory limit again.
	o.run(time.Minute)
	o.hold.See(o.sample(telemetry.ModeOff))
	if err := o.WriteAttr(capFile, "70000000"); err != nil {
		t.Fatal(err)
	}
	o.chip = 0
	if s := o.state(); s.PowerCap.Value != 70 {
		t.Errorf("%+v", s.PowerCap)
	}
	if o.run(5 * time.Minute); o.cap() > 60 {
		t.Errorf("not held again: %.0f W", o.cap())
	}
}

// A driver that trims what is written must not be written to at every reading.
func TestHoldAcceptsWhatTheDriverTrims(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(10 * time.Minute)
	now := int64(o.cap()) * 1e6
	writes := 0
	o.Hook(capFile, func() string { return strconv.FormatInt(now, 10) + "\n" }, func(string) error { writes++; return nil })
	o.load, o.chip, o.sink = 0.2, 0, 0
	o.run(10 * time.Minute)
	stuck := writes
	if o.run(10 * time.Minute); writes != stuck {
		t.Errorf("%d more writes of the same", writes-stuck)
	}
}

func TestHoldState(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*rig)
		ok   bool
	}{
		{"7.2", func(*rig) {}, true},
		{"no power limit", func(r *rig) { r.Remove(capFile) }, false},
		{"no sensor", func(r *rig) { r.Remove("/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/temp2_label") }, false},
	} {
		r := newRig(t, "7.2", sim.Public41B50)
		c.edit(r)
		s := r.state()
		if s.Hold.Supported != c.ok || s.Hold.Min != 50 || s.Hold.Max != 90 {
			t.Errorf("%s: %+v", c.name, s.Hold)
		}
		bilingual(t, c.name, s.Hold.Reason)
		p := r.plan(model.TuningConfig{HoldTemp: n(70)})
		if p.Blocked() == c.ok {
			t.Errorf("%s: %v", c.name, codes(p, plan.Block))
		}
	}
	r := newRig(t, "7.2", sim.GoldenB50)
	for _, bad := range []int{49, 91, 0, -5} {
		if _, err := PlanApply(r, r.g, r.profile, model.TuningConfig{HoldTemp: n(bad)}, nil, r.save, nil); err == nil {
			t.Errorf("%d °C was accepted", bad)
		}
	}
	// Read-only: nobody watches, and it is said.
	r.card.Tuning = &model.TuningConfig{HoldTemp: n(70)}
	if s := r.state(); len(s.Drift) != 1 || !strings.Contains(s.Drift[0].EN, "look-only") {
		t.Errorf("%v", s.Drift)
	}
}

func TestHoldPlan(t *testing.T) {
	o := newOven(t, "7.2", sim.GoldenB50)
	p := o.plan(model.TuningConfig{HoldTemp: n(65)})
	last := p.Changes[len(p.Changes)-1]
	if len(p.Steps) != 0 || p.Risk != plan.RiskSafe || !strings.Contains(p.Summary.EN, "starts watching") || last.After.EN != "65 °C" || last.Before.EN != "not watched" {
		t.Errorf("%+v %+v", p, last)
	}
	if got := codes(p, plan.Info); len(got) != 1 || got[0] != "hold-running" {
		t.Errorf("%v: it does not get lost at a restart", got)
	}
	for _, x := range p.Notices {
		bilingual(t, x.Code, x.Body)
	}
	if !strings.Contains(p.Rollback.EN, "A reboot does not end the temperature watch") {
		t.Error(p.Rollback.EN)
	}
	o.apply(p)
	for want, c := range map[string]model.TuningConfig{"new temperature": {HoldTemp: n(60)}, "stops watching": {}, "already like this": {HoldTemp: n(65)}} {
		if s := o.plan(c).Summary; !strings.Contains(s.EN, want) {
			t.Errorf("%s: %s", want, s.EN)
		}
	}
	// Nothing new to say about what was already so.
	if got := codes(o.plan(model.TuningConfig{HoldTemp: n(65), ClockMax: n(2000)}), plan.Info); len(got) != 1 || got[0] != "not-persistent" {
		t.Errorf("%v", got)
	}
	p = o.plan(model.TuningConfig{})
	if last = p.Changes[len(p.Changes)-1]; last.After.EN != "not watched" || last.Note.Empty() {
		t.Errorf("%+v", last)
	}
	// With the patched kernel, the card itself may come first.
	o.Cards[0].PatchKernel()
	if got := codes(o.plan(model.TuningConfig{HoldTemp: n(75), TempLimit: n(80)}), plan.Warn); !strings.Contains(strings.Join(got, " "), "hold-useless") {
		t.Errorf("%v", got)
	}
}
