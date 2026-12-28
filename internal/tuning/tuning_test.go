package tuning

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const bdf = "0000:03:00.0"

func TestMain(m *testing.M) {
	provisionWait = 0
	os.Exit(m.Run())
}

// rig is a host with one card and somewhere to save its configuration.
type rig struct {
	*sim.Host
	t       *testing.T
	g       *model.GPU
	profile *model.Profile
	card    config.Card
	saved   int
	hold    *Holder
}

func newRig(t *testing.T, kernel string, fw fwimage.Info) *rig {
	c := sim.B50(3)
	c.FWData = fw
	return rigWith(t, kernel, c)
}

func rigWith(t *testing.T, kernel string, c sim.CardOptions) *rig {
	h := sim.New(sim.Options{Kernel: kernel, Cards: []sim.CardOptions{c}})
	p := c.FWData.Profile()
	p.Version, p.LimitsKnown = fmt.Sprintf("%d.%d", c.FWData.Major, c.FWData.Minor), true
	return &rig{Host: h, t: t, g: pci.Discover(h)[0], profile: p}
}

func (r *rig) save(f func(*config.Card)) error { r.saved++; f(&r.card); return nil }

func (r *rig) plan(want model.TuningConfig) *plan.Plan {
	r.t.Helper()
	p, err := PlanApply(r, r.g, r.profile, want, &r.card, r.save, r.hold)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// apply runs a plan through the real engine.
func (r *rig) apply(p *plan.Plan) *plan.Job {
	r.t.Helper()
	e := plan.NewEngine(r, "", nil)
	e.Submit(p)
	a := plan.Approval{}
	for _, n := range p.Notices {
		a.Acks = append(a.Acks, n.Code)
	}
	j, err := e.Apply(p.ID, a)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.WaitIdle(ctx); err != nil {
		r.t.Fatal(err)
	}
	return e.Job(j.ID)
}

func (r *rig) must(want model.TuningConfig) {
	r.t.Helper()
	if j := r.apply(r.plan(want)); j.Status != plan.Done {
		r.t.Fatalf("%v", j.Error)
	}
}

func (r *rig) state() *model.TuningState { return State(r, r.g, r.profile, &r.card, r.hold) }

// writes are the attributes changed since the last look, without their paths.
func (r *rig) writes() (out []string) {
	for _, l := range r.Changes() {
		if s, ok := strings.CutPrefix(l, "attr "); ok {
			s = strings.TrimPrefix(s, "/sys/bus/pci/devices/"+bdf+"/")
			out = append(out, strings.TrimPrefix(s, "hwmon/hwmon4/"))
		}
	}
	return out
}

func codes(p *plan.Plan, l plan.Level) (out []string) {
	for _, n := range p.Notices {
		if n.Level == l {
			out = append(out, n.Code)
		}
	}
	return out
}

func n(v int) *int { return &v }

func bilingual(t *testing.T, where string, x i18n.Text) {
	t.Helper()
	if x.ES == "" || x.EN == "" || strings.Contains(x.ES+x.EN, "%!") || strings.ContainsAny(x.ES+x.EN, "!¡") {
		t.Errorf("%s: %+v", where, x)
	}
}

func TestStateOfAGoldenB50(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	s := r.state()
	if !s.Available || s.ClockMax != (model.Range{Supported: true, Reason: s.ClockMax.Reason, Value: 2600, Min: 400, Max: 2600, Default: 2600, Step: 50}) {
		t.Errorf("%+v", s.ClockMax)
	}
	if s.ClockMin.Value != 1200 || s.ClockMin.Default != 1200 || s.ClockMin.Min != 400 {
		t.Errorf("%+v", s.ClockMin)
	}
	// 84 W is what its FWDATA declares, and more than a slot gives.
	if p := s.PowerCap; !p.Supported || p.Value != 70 || p.Default != 70 || p.Max != 70 || p.Min != 35 || !strings.Contains(p.Reason.ES, "conector") {
		t.Errorf("%+v", p)
	}
	if s.PowerProfile.Value != "base" || !slices.Equal(s.PowerProfile.Options, []string{"base", "power_saving"}) {
		t.Errorf("%+v", s.PowerProfile)
	}
	if s.Fan.Supported || s.Fan.Points == nil || !strings.Contains(s.Fan.Reason.EN, "7.5") {
		t.Errorf("%+v", s.Fan)
	}
	if s.TempLimit.Supported || s.Drift == nil || s.Desired != nil {
		t.Errorf("%+v", s)
	}
	for where, x := range map[string]i18n.Text{"min": s.ClockMin.Reason, "max": s.ClockMax.Reason, "power": s.PowerCap.Reason, "temp": s.TempLimit.Reason, "profile": s.PowerProfile.Reason, "fan": s.Fan.Reason} {
		bilingual(t, where, x)
	}
	if r.writes() != nil {
		t.Error("looking changed something")
	}
}

func TestWhyThereIsNoTemperatureLimit(t *testing.T) {
	b60 := sim.B60(3)
	for _, c := range []struct {
		name    string
		r       *rig
		patched bool
		ok      bool
		want    []string // in the reason
	}{
		{"golden, official kernel", newRig(t, "7.5", sim.GoldenB50), false, false, []string{"no official kernel", "nothing is missing on the firmware side", "60 to 100"}},
		{"public, official kernel", newRig(t, "7.2", sim.Public41B50), false, false, []string{"no official kernel", "203.41", "golden", "60 °c"}},
		{"public, patched kernel", newRig(t, "7.2", sim.Public41B50), true, false, []string{"that is not enough", "203.41", "golden"}},
		{"golden, patched kernel", newRig(t, "7.2", sim.GoldenB50), true, true, []string{"unofficial"}},
		{"B60, patched kernel", rigWith(t, "7.2", b60), true, true, []string{"unofficial"}},
	} {
		if c.patched {
			c.r.Cards[0].PatchKernel()
		}
		l := c.r.state().TempLimit
		if l.Supported != c.ok {
			t.Errorf("%s: supported %v", c.name, l.Supported)
		}
		for _, w := range c.want {
			if !strings.Contains(strings.ToLower(l.Reason.EN), w) {
				t.Errorf("%s: %q is not in %q", c.name, w, l.Reason.EN)
			}
		}
		bilingual(t, c.name, l.Reason)
	}
	r := newRig(t, "7.2", sim.GoldenB50)
	r.profile = nil
	if l := r.state().TempLimit; strings.Contains(l.Reason.EN, "FWDATA of your card") {
		t.Errorf("it claims to know the FWDATA: %q", l.Reason.EN)
	}
}

// A FWDATA newer than the catalogue may well have the ranges: nothing may be said
// of them, nor refused.
func TestUnknownLimits(t *testing.T) {
	for name, c := range map[string]sim.CardOptions{"B50": sim.B50(3), "B60": sim.B60(3), "B65": sim.B65(3), "B65 Super": sim.B65Super(3)} {
		r := rigWith(t, "7.2", c)
		r.profile = &model.Profile{Version: "203.55", VFs: -1}
		for _, patched := range []bool{false, true} {
			if patched {
				r.Cards[0].PatchKernel()
			}
			l := r.state().TempLimit
			bilingual(t, name, l.Reason)
			if !strings.Contains(l.Reason.EN, "203.55") || !strings.Contains(l.Reason.EN, "is not known") || !strings.Contains(l.Reason.ES, "No se sabe") {
				t.Errorf("%s, patched %t: it does not say that it does not know: %s", name, patched, l.Reason.EN)
			}
			for _, lie := range []string{"declares", "none is known", "that is not enough", "0 °C."} {
				if strings.Contains(l.Reason.EN, lie) {
					t.Errorf("%s, patched %t: %q in %q", name, patched, lie, l.Reason.EN)
				}
			}
			if l.Supported != patched || patched && (l.Min != 60 || l.Max != 100 || l.Default != 100) {
				t.Errorf("%s, patched %t: %+v", name, patched, l)
			}
		}
		tdp := float64(r.g.TDPWatts)
		if p := r.state().PowerCap; !p.Supported || p.Min != tdp/2 || p.Max != tdp {
			t.Errorf("%s: %+v", name, p)
		}
		p := r.plan(model.TuningConfig{TempLimit: n(80)})
		if p.Blocked() || slices.Contains(codes(p, plan.Info), "brake-60") {
			t.Errorf("%s: %+v", name, p.Notices)
		}
		if j := r.apply(p); j.Status != plan.Done || r.state().TempLimit.Value != 80 {
			t.Errorf("%s: %+v", name, j.Error)
		}
	}
}

// Some cards only have the sustained limit, which has no file with its ceiling.
func TestOnlySustainedPower(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	hw := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/hwmon/hwmon4"
	r.Drop(hw + "/power1_cap")
	r.Drop(hw + "/power1_cap_max")
	limit := "70000000"
	r.Hook(hw+"/power1_max", func() string { return limit + "\n" }, func(v string) error { limit = v; return nil })
	for _, c := range []struct {
		want  model.TuningConfig
		limit string
		watts float64
	}{{model.TuningConfig{PowerCap: n(50)}, "50000000", 50}, {model.TuningConfig{PowerCap: n(65)}, "65000000", 65}, {model.TuningConfig{}, "70000000", 70}} {
		r.must(c.want)
		if p := r.state().PowerCap; limit != c.limit || p.Value != c.watts || p.Max != 70 || p.Default != 70 {
			t.Errorf("limit %s: %+v", limit, p)
		}
	}
}

func TestStateOnOldKernelsAndOtherDrivers(t *testing.T) {
	r := newRig(t, "6.17", sim.GoldenB50)
	if s := r.state(); s.PowerProfile.Supported || s.PowerProfile.Options == nil || !strings.Contains(s.PowerProfile.Reason.EN, "6.18") {
		t.Errorf("%+v", s.PowerProfile)
	}
	r.Drop("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/hwmon")
	if s := r.state(); !s.Available || s.PowerCap.Supported || !strings.Contains(s.PowerCap.Reason.EN, "FW code") {
		t.Errorf("%+v", s.PowerCap)
	}
	r.Drop("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/tile0")
	if s := r.state(); s.Available {
		t.Error("nothing to adjust and it is available")
	} else {
		bilingual(t, "recovery", s.Reason)
	}
	for _, d := range []string{"vfio-pci", "none"} {
		c := sim.B50(3)
		c.Driver = d
		r := rigWith(t, "7.2", c)
		s := r.state()
		if s.Available || s.Drift == nil || s.Fan.Points == nil || s.PowerProfile.Options == nil {
			t.Errorf("%s: %+v", d, s)
		}
		bilingual(t, d, s.Reason)
		if _, err := PlanApply(r, r.g, nil, model.TuningConfig{ClockMax: n(2000)}, nil, r.save, nil); err == nil {
			t.Errorf("%s: made a plan", d)
		}
		if err := Provision(plan.NewExec(context.Background(), r, nil), r.g, model.TuningConfig{ClockMax: n(2000)}); err == nil {
			t.Errorf("%s: provisioned", d)
		}
	}
}

func TestPowerRangeWithoutProfile(t *testing.T) {
	r := rigWith(t, "7.2", sim.B60(3))
	r.profile = nil
	if p := r.state().PowerCap; p.Min != 100 || p.Max != 200 || strings.Contains(p.Reason.EN, "B50") {
		t.Errorf("%+v", p)
	}
	r.must(model.TuningConfig{PowerCap: n(120)})
	if p := r.state().PowerCap; p.Value != 120 || p.Max != 200 || p.Default != 200 {
		t.Errorf("once lowered, the way back is lost: %+v", p)
	}
}

func TestApplyAndReturnToFactory(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	want := model.TuningConfig{ClockMax: n(2000), PowerCap: n(55), PowerProfile: "power_saving"}
	p := r.plan(want)
	if len(p.Steps) != 3 || p.Risk != plan.RiskSafe || p.Phrase != "" || p.After != "" {
		t.Errorf("%+v", p)
	}
	var shown []string
	for _, s := range p.Steps {
		shown = append(shown, s.Commands...)
	}
	dev := "/sys/bus/pci/devices/" + bdf
	if !slices.Equal(shown, []string{
		"echo 55000000 > " + dev + "/hwmon/hwmon4/power1_cap",
		"echo 2000 > " + dev + "/tile0/gt0/freq0/max_freq",
		"echo power_saving > " + dev + "/tile0/gt0/freq0/power_profile",
		"echo power_saving > " + dev + "/tile0/gt1/freq0/power_profile",
	}) {
		t.Errorf("%q", shown)
	}
	effects := map[string]plan.Effect{}
	for _, c := range p.Changes {
		effects[c.Label.EN] = c.Effect
		bilingual(t, "change", c.Label)
	}
	if effects["Maximum clock"] != plan.Loss || effects["Maximum power"] != plan.Loss || effects["Minimum clock"] != plan.Keep || effects["Power profile"] != plan.Neutral {
		t.Errorf("%v", effects)
	}
	bilingual(t, "title", p.Title)
	bilingual(t, "summary", p.Summary)
	bilingual(t, "rollback", p.Rollback)
	if j := r.apply(p); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if got := r.writes(); !slices.Equal(got, []string{"power1_cap=55000000", "tile0/gt0/freq0/max_freq=2000", "tile0/gt0/freq0/power_profile=power_saving", "tile0/gt1/freq0/power_profile=power_saving"}) {
		t.Errorf("%q", got)
	}
	if s := r.state(); s.ClockMax.Value != 2000 || s.PowerCap.Value != 55 || s.PowerProfile.Value != "power_saving" || len(s.Drift) != 0 || s.Desired == nil {
		t.Errorf("%+v", s)
	}

	// Leaving a value out returns it to the factory one.
	r.must(model.TuningConfig{ClockMax: n(2000)})
	if s := r.state(); s.PowerCap.Value != 70 || s.PowerProfile.Value != "base" || s.ClockMax.Value != 2000 {
		t.Errorf("%+v", s)
	}
	r.writes()
	if p := r.plan(model.TuningConfig{ClockMax: n(2000)}); len(p.Steps) != 0 || !strings.Contains(p.Summary.EN, "already") {
		t.Errorf("nothing to do and %d steps", len(p.Steps))
	}
	r.must(model.TuningConfig{})
	if s := r.state(); s.ClockMax.Value != 2600 || r.card.Tuning != nil || s.Desired != nil {
		t.Errorf("%+v", r.card)
	}
}

func TestOrderOfClocks(t *testing.T) {
	for _, c := range []struct {
		from, to clock
		want     []string
	}{
		{clock{1200, 2600}, clock{800, 1000}, []string{"min_freq=800", "max_freq=1000"}},
		{clock{800, 1000}, clock{1500, 2600}, []string{"max_freq=2600", "min_freq=1500"}},
		{clock{1200, 2600}, clock{1200, 2000}, []string{"max_freq=2000"}},
		{clock{1200, 1500}, clock{1000, 1400}, []string{"max_freq=1400", "min_freq=1000"}},
	} {
		r := newRig(t, "7.2", sim.GoldenB50)
		r.must(model.TuningConfig{ClockMin: &c.from.min, ClockMax: &c.from.max})
		r.writes()
		r.must(model.TuningConfig{ClockMin: &c.to.min, ClockMax: &c.to.max})
		var got []string
		for _, w := range r.writes() {
			if s, ok := strings.CutPrefix(w, "tile0/gt0/freq0/"); ok {
				got = append(got, s)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%v to %v: %q", c.from, c.to, got)
		}
	}
}

func TestLowMinimumClock(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	p := r.plan(model.TuningConfig{ClockMin: n(400)})
	if !slices.Equal(codes(p, plan.Warn), []string{"clock-min-low"}) || p.Risk != plan.RiskCaution {
		t.Errorf("%+v", p.Notices)
	}
	for _, n := range p.Notices {
		if n.Code == "clock-min-low" && !n.Ack {
			t.Error("nobody has to accept it")
		}
	}
	r.apply(p)
	if v := read(r, r.g); v.clocks[0].min != 400 || v.clocks[1].min != 400 || v.clocks[1].max != 1500 {
		t.Errorf("both GTs of a G21 have the workaround: %+v", v.clocks)
	}
	if p := r.plan(model.TuningConfig{ClockMin: n(400), PowerCap: n(60)}); len(codes(p, plan.Warn)) != 0 {
		t.Error("it asks again about what is already in force")
	}
	// A low maximum takes the minimum down with it.
	r.must(model.TuningConfig{ClockMax: n(900)})
	if v := read(r, r.g); v.clocks[0] != (clock{900, 900}) || v.clocks[1].min != 900 {
		t.Errorf("%+v", v.clocks)
	}
	r.must(model.TuningConfig{ClockMin: n(1500)})
	if v := read(r, r.g); v.clocks[0].min != 1500 || v.clocks[1].min != 1200 {
		t.Errorf("%+v", v.clocks)
	}
}

func TestRejectedValues(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	curve := func(p ...int) model.TuningConfig {
		c := model.TuningConfig{FanMode: "manual"}
		for i := 0; i < len(p); i += 2 {
			c.FanCurve = append(c.FanCurve, model.FanPoint{TempC: p[i], Percent: p[i+1]})
		}
		return c
	}
	long := []int{}
	for i := range 11 {
		long = append(long, 20+i, 50)
	}
	for name, c := range map[string]model.TuningConfig{
		"no limit":             {PowerCap: n(0)},
		"above the boot value": {PowerCap: n(84)},
		"too little power":     {PowerCap: n(20)},
		"clock too low":        {ClockMin: n(300)},
		"clock too high":       {ClockMax: n(3000)},
		"min above max":        {ClockMin: n(2000), ClockMax: n(1500)},
		"profile":              {PowerProfile: "turbo; rm -rf /"},
		"fan mode":             {FanMode: "silent"},
		"no curve":             {FanMode: "manual"},
		"one point":            curve(50, 50),
		"eleven points":        curve(long...),
		"temperature falls":    curve(50, 20, 40, 100),
		"speed falls":          curve(40, 60, 90, 50),
		"end mark":             curve(0, 0, 90, 100),
		"too hot":              curve(40, 20, 120, 100),
		"too fast":             curve(40, 20, 90, 101),
	} {
		_, err := PlanApply(r, r.g, r.profile, c, nil, r.save, nil)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		bilingual(t, name, i18n.FromError(err))
	}
}

func TestUnsupportedIsBlocked(t *testing.T) {
	r := newRig(t, "6.17", sim.Public41B50)
	p := r.plan(model.TuningConfig{TempLimit: n(80), PowerProfile: "power_saving", FanMode: "full", ClockMax: n(2000)})
	if !p.Blocked() || !slices.Equal(codes(p, plan.Block), []string{"unsupported-temp", "unsupported-profile", "unsupported-fan"}) {
		t.Errorf("%+v", p.Notices)
	}
	if !slices.Contains(codes(p, plan.Info), "brake-60") {
		t.Error("nothing about the slowdown at 60 °C")
	}
	for _, x := range p.Notices {
		bilingual(t, x.Code, x.Title)
		bilingual(t, x.Code, x.Body)
	}
}

func TestFailureGoesBack(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	r.must(model.TuningConfig{PowerCap: n(60)})
	saved := r.saved
	r.OnWrite = func(p, v string) error {
		if strings.HasSuffix(p, "gt0/freq0/max_freq") && v == "2000" {
			return errors.New("input/output error")
		}
		return nil
	}
	j := r.apply(r.plan(model.TuningConfig{PowerCap: n(45), ClockMax: n(2000)}))
	if j.Status != plan.Failed || r.saved != saved || *r.card.Tuning.PowerCap != 60 {
		t.Errorf("%+v", j)
	}
	if s := r.state(); s.PowerCap.Value != 60 || s.ClockMax.Value != 2600 {
		t.Errorf("left half done: %+v", s)
	}
}

func TestSilentRefusalIsNoticed(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	// Before 7.4 the driver may swallow the error of the card.
	cap := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/hwmon/hwmon4/power1_cap"
	r.Hook(cap, func() string { return "70000000\n" }, func(string) error { return nil })
	j := r.apply(r.plan(model.TuningConfig{PowerCap: n(50)}))
	if j.Status != plan.Failed || r.saved != 0 || !strings.Contains(j.Error.ES, "70000000") {
		t.Errorf("%+v", j.Error)
	}
	bilingual(t, "error", *j.Error)
}

func TestCardThatBootsWithLessPower(t *testing.T) {
	r := rigWith(t, "7.2", sim.B60(3))
	limit := 150000000
	r.Hook("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/"+bdf+"/hwmon/hwmon4/power1_cap",
		func() string { return fmt.Sprintln(limit) }, func(v string) error { fmt.Sscan(v, &limit); limit = min(limit, 150000000); return nil })
	r.must(model.TuningConfig{PowerCap: n(120)})
	p := r.plan(model.TuningConfig{})
	j := r.apply(p)
	if j.Status != plan.Done || limit != 150000000 {
		t.Errorf("%v, limit %d", j.Error, limit)
	}
	if !slices.ContainsFunc(j.Log, func(l plan.Line) bool { return l.Kind == "warn" && strings.Contains(l.Text, "150000000") }) {
		t.Error("the trimmed value is not in the log")
	}
}

func TestRetriesWhileTheGPURestarts(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	fails := 2
	r.OnWrite = func(p, _ string) error {
		if fails > 0 {
			fails--
			return syscall.EAGAIN
		}
		return nil
	}
	r.must(model.TuningConfig{ClockMax: n(2000)})
}

func TestStalePlan(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	p := r.plan(model.TuningConfig{ClockMax: n(2000)})
	before := p.Fingerprint()
	r.WriteAttr(pci.Dev(bdf, "hwmon/hwmon4/power1_cap"), "50000000")
	if p.Fingerprint() == before {
		t.Error("somebody else changed the card and the plan does not notice")
	}
}

func TestTemperatureLimit(t *testing.T) {
	r := newRig(t, "7.2", sim.GoldenB50)
	r.Cards[0].PatchKernel()
	p := r.plan(model.TuningConfig{TempLimit: n(80)})
	if !slices.Equal(codes(p, plan.Warn), []string{"temp-unofficial"}) || p.Risk != plan.RiskCaution {
		t.Errorf("%+v", p.Notices)
	}
	if j := r.apply(p); j.Status != plan.Done || r.state().TempLimit.Value != 80 {
		t.Errorf("%+v", j.Error)
	}
	r.must(model.TuningConfig{})
	if v := r.state().TempLimit.Value; v != 100 {
		t.Errorf("%v", v)
	}

	// The patch says yes to everything. Without knowing the FWDATA, only reading
	// back tells that the card ignored it.
	r = newRig(t, "7.2", sim.Public41B50)
	r.Cards[0].PatchKernel()
	r.profile = nil
	j := r.apply(r.plan(model.TuningConfig{TempLimit: n(80)}))
	if j.Status != plan.Failed || r.saved != 0 || !strings.Contains(j.Error.EN, "FWDATA") {
		t.Errorf("%+v", j)
	}
}

func points(p ...int) (c []model.FanPoint) {
	for i := 0; i < len(p); i += 2 {
		c = append(c, model.FanPoint{TempC: p[i], Percent: p[i+1]})
	}
	return c
}

func TestFanCurve(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	s := r.state()
	if !s.Fan.Supported || s.Fan.Mode != "auto" || len(s.Fan.Points) != 10 || s.Fan.Points[3] != (model.FanPoint{TempC: 60, Percent: 39}) || s.Fan.MaxRPM != 5600 || !s.Fan.Guard {
		t.Fatalf("%+v", s.Fan)
	}
	r.WriteAttr(guardFile(bdf), "0")
	r.writes()

	want := model.TuningConfig{FanCurve: points(40, 25, 60, 50, 85, 100)}
	p := r.plan(want)
	if len(codes(p, plan.Warn)) != 0 || !slices.Contains(codes(p, plan.Info), "fan-guard") {
		t.Errorf("%+v", p.Notices)
	}
	if j := r.apply(p); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if got := r.writes(); !slices.Equal(got, []string{
		"tjmax_fan_control_enable=1", "pwm1_enable=1",
		"pwm1_auto_point1_temp=40000", "pwm1_auto_point1_pwm=64",
		"pwm1_auto_point2_temp=60000", "pwm1_auto_point2_pwm=128",
		"pwm1_auto_point3_temp=85000", "pwm1_auto_point3_pwm=255",
		"pwm1_auto_point4_temp=0", "pwm1_auto_point4_pwm=0",
	}) {
		t.Errorf("%q", got)
	}
	s = r.state()
	if s.Fan.Mode != "manual" || !slices.Equal(s.Fan.Points, want.FanCurve) || !s.Fan.Guard || len(s.Drift) != 0 || r.card.Tuning.FanMode != "manual" {
		t.Errorf("%+v %v", s.Fan, s.Drift)
	}
	if p := r.plan(want); len(p.Steps) != 0 {
		t.Error("it writes again what is already there")
	}

	// Ten points have no end mark.
	ten := points(30, 10, 35, 15, 40, 20, 45, 30, 50, 40, 55, 50, 60, 60, 70, 70, 80, 90, 90, 100)
	r.must(model.TuningConfig{FanMode: "manual", FanCurve: ten})
	if s := r.state(); !slices.Equal(s.Fan.Points, ten) {
		t.Errorf("%+v", s.Fan.Points)
	}
	r.must(model.TuningConfig{FanMode: "full"})
	if s := r.state(); s.Fan.Mode != "full" {
		t.Errorf("%+v", s.Fan)
	}
	r.must(model.TuningConfig{})
	if s := r.state(); s.Fan.Mode != "auto" || !s.Fan.Guard {
		t.Errorf("%+v", s.Fan)
	}
}

func TestFanFailureRestoresTheCurve(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	old := points(40, 30, 85, 100)
	r.must(model.TuningConfig{FanMode: "manual", FanCurve: old})
	r.OnWrite = func(p, v string) error {
		if strings.HasSuffix(p, "pwm1_auto_point4_pwm") {
			// The firmware rejects the table: the driver goes back to its own.
			r.OnWrite = nil
			r.WriteAttr(strings.Replace(p, "auto_point4_pwm", "enable", 1), "2")
			return syscall.EIO
		}
		return nil
	}
	j := r.apply(r.plan(model.TuningConfig{FanMode: "manual", FanCurve: points(30, 20, 60, 60, 90, 100)}))
	if j.Status != plan.Failed {
		t.Fatal("it did not fail")
	}
	if s := r.state(); s.Fan.Mode != "manual" || !slices.Equal(s.Fan.Points, old) {
		t.Errorf("%+v", s.Fan)
	}
}

func TestDangerousCurves(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	fixed := model.TuningConfig{FanMode: "manual", FanCurve: points(30, 40, 90, 40)}
	p := r.plan(fixed)
	if !slices.Equal(codes(p, plan.Warn), []string{"fan-fixed"}) || p.Blocked() || p.Risk != plan.RiskCaution {
		t.Errorf("%+v", p.Notices)
	}
	for _, n := range p.Notices {
		if n.Level == plan.Warn && !n.Ack {
			t.Errorf("%s: nobody has to accept it", n.Code)
		}
		bilingual(t, n.Code, n.Title)
		bilingual(t, n.Code, n.Body)
	}
	if p := r.plan(model.TuningConfig{FanMode: "manual", FanCurve: points(30, 20, 95, 81)}); !slices.Equal(codes(p, plan.Warn), []string{"fan-weak"}) {
		t.Errorf("between points: %+v", codes(p, plan.Warn))
	}

	// Without the card's own protection nothing would save it.
	r.Drop("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + bdf + "/tjmax_fan_control_enable")
	if p := r.plan(fixed); !slices.Equal(codes(p, plan.Block), []string{"fan-weak"}) {
		t.Errorf("%+v", p.Notices)
	}
}

func TestDrift(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	r.must(model.TuningConfig{ClockMin: n(1000), ClockMax: n(2010), PowerCap: n(60), PowerProfile: "power_saving", FanMode: "manual", FanCurve: points(40, 30, 85, 100)})
	if s := r.state(); len(s.Drift) != 0 {
		t.Errorf("the rounding of the card is not drift: %v", s.Drift)
	}
	r.Reboot(false)
	s := r.state()
	if len(s.Drift) != 5 {
		t.Errorf("%v", s.Drift)
	}
	for _, d := range s.Drift {
		bilingual(t, "drift", d)
	}
}

func TestProvision(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	want := model.TuningConfig{ClockMax: n(2000), PowerCap: n(50), PowerProfile: "power_saving", FanMode: "manual", FanCurve: points(40, 30, 85, 100)}
	var log []string
	e := plan.NewExec(context.Background(), r, func(kind, line string) { log = append(log, line) })
	if err := Provision(e, r.g, want); err != nil {
		t.Fatal(err)
	}
	r.card.Tuning = &want
	if s := r.state(); len(s.Drift) != 0 || s.ClockMin.Value != 1200 {
		t.Errorf("%v", s.Drift)
	}
	if len(r.writes()) == 0 || len(log) == 0 {
		t.Error("nothing was done")
	}
	if err := Provision(e, r.g, want); err != nil || r.writes() != nil {
		t.Errorf("not idempotent: %v", err)
	}
}

func TestProvisionDoesWhatItCan(t *testing.T) {
	r := newRig(t, "6.18", sim.GoldenB50) // the kernel was changed: no fan control
	e := plan.NewExec(context.Background(), r, nil)
	err := Provision(e, r.g, model.TuningConfig{ClockMax: n(2000), PowerCap: n(90), FanMode: "full", TempLimit: n(80)})
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{"fan", "own limit", "out of range"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q is not in %q", w, err)
		}
	}
	if s := r.state(); s.ClockMax.Value != 2000 || s.PowerCap.Value != 70 {
		t.Errorf("%+v", s)
	}
	// Lower than what it would offer without knowing the FWDATA, but it was saved.
	if err := Provision(e, r.g, model.TuningConfig{PowerCap: n(30)}); err != nil || r.state().PowerCap.Value != 30 {
		t.Errorf("%v", err)
	}
}

func TestProvisionRefreshesB65SuperIdentity(t *testing.T) {
	c := sim.B65Super(3)
	c.TDP = 280
	r := rigWith(t, "7.2", c)
	// Simulate an early boot pci.Discover before xe published freq0/hwmon:
	// the card looked like a 200 W standard B65, and power1_cap was already
	// lowered below the saved 240 W target.
	stale := *r.g
	stale.Model, stale.TDPWatts = "Arc Pro B65", 200
	if err := r.WriteAttr("/sys/bus/pci/devices/"+bdf+"/hwmon/hwmon4/power1_cap", "220000000"); err != nil {
		t.Fatal(err)
	}
	e := plan.NewExec(context.Background(), r, nil)
	if err := Provision(e, &stale, model.TuningConfig{PowerCap: n(240)}); err != nil {
		t.Fatalf("Provision rejected 240W on B65 Super with stale GPU metadata: %v", err)
	}
	if s := r.state(); s.PowerCap.Value != 240 {
		t.Errorf("got powerCap %.0f, want 240", s.PowerCap.Value)
	}
}
