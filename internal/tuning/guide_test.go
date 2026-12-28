package tuning

import (
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func (r *rig) guide() *model.TuningGuide { return Guide(r, r.g, r.profile, r.state(), &r.card) }

func need(t *testing.T, g *model.TuningGuide, control, id string) model.Need {
	t.Helper()
	for _, n := range g.Needs[control] {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("%s does not mention %s: %+v", control, id, g.Needs[control])
	return model.Need{}
}

// ready tells the controls that lack nothing.
func ready(g *model.TuningGuide) (out []string) {
	for c, l := range g.Needs {
		if !slices.ContainsFunc(l, func(n model.Need) bool { return n.Status != model.NeedOK }) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

func TestGuideNeeds(t *testing.T) {
	for _, c := range []struct {
		name, kernel string
		fw           fwimage.Info
		edit         func(*rig)
		ready        string
		control, id  string // the need to look at
		status       model.NeedStatus
		says, page   string
		command      string
	}{
		{name: "golden", kernel: "7.2", fw: sim.GoldenB50, ready: "clock hold power profile", control: "temp", id: "fwdata", status: model.NeedOK, says: "60 to 100 °C"},
		{name: "golden, patch", kernel: "7.2", fw: sim.GoldenB50, ready: "clock hold power profile", control: "temp", id: "patch", status: model.NeedMissing, says: "nyone having tried it on a B50"},
		{name: "public", kernel: "7.2", fw: sim.Public41B50, ready: "clock hold power profile", control: "temp", id: "fwdata", status: model.NeedMissing, says: "golden", page: "firmware"},
		{name: "fan before its time", kernel: "7.2", fw: sim.GoldenB50, ready: "clock hold power profile", control: "fan", id: "kernel", status: model.NeedMissing, says: "February 2027"},
		{name: "the card's part of the fan is not known yet", kernel: "7.2", fw: sim.GoldenB50, ready: "clock hold power profile", control: "fan", id: "table", status: model.NeedUnknown},
		{name: "fan", kernel: "7.5", fw: sim.GoldenB50, ready: "clock fan hold power profile", control: "fan", id: "kernel", status: model.NeedOK, says: "7.5"},
		{name: "a card without a fan table", kernel: "7.5", fw: sim.GoldenB50, ready: "clock hold power profile", control: "fan", id: "table", status: model.NeedMissing, page: "firmware",
			edit: func(r *rig) {
				for i := range 3 {
					r.Drop("/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/pwm" + string(rune('1'+i)) + "_enable")
				}
			}},
		{name: "old kernel, profile", kernel: "6.17", fw: sim.GoldenB50, ready: "clock hold power", control: "profile", id: "kernel", status: model.NeedMissing, says: "Proxmox", command: "apt install proxmox-default-kernel"},
		{name: "older kernel, power", kernel: "6.16", fw: sim.GoldenB50, edit: func(r *rig) { r.Drop(capFile) }, ready: "clock", control: "power", id: "kernel", status: model.NeedMissing, command: "apt install proxmox-default-kernel"},
		{name: "older kernel, hold", kernel: "6.16", fw: sim.GoldenB50, edit: func(r *rig) { r.Drop(capFile) }, ready: "clock", control: "hold", id: "power", status: model.NeedMissing},
		{name: "old FW code", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Drop(capFile) }, ready: "clock profile", control: "power", id: "limit", status: model.NeedMissing, page: "firmware"},
		{name: "a limit that was not read at boot", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Set(capFile, "560000000\n") }, ready: "clock profile", control: "power", id: "limit", status: model.NeedMissing, says: "560 W"},
		{name: "a limit of 0", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Set(capFile, "0\n") }, ready: "clock profile", control: "power", id: "limit", status: model.NeedMissing, says: "7.3.9"},
		{name: "no sensor", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Drop("/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/temp2_label") }, ready: "clock power profile", control: "hold", id: "sensor", status: model.NeedMissing, page: "doctor"},
		{name: "LACT", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Set("/etc/systemd/system/multi-user.target.wants/lactd.service", "") }, ready: "clock hold profile", control: "power", id: "rival", status: model.NeedWarn, command: "systemctl disable --now lactd"},
		{name: "only signed drivers", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Set("/sys/module/module/parameters/sig_enforce", "Y\n") }, ready: "clock hold power profile", control: "temp", id: "signature", status: model.NeedMissing},
		{name: "patched", kernel: "7.2", fw: sim.GoldenB50, edit: func(r *rig) { r.Cards[0].PatchKernel() }, ready: "clock hold power profile temp", control: "temp", id: "patch", status: model.NeedOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.kernel, c.fw)
			if c.edit != nil {
				c.edit(r)
			}
			g := r.guide()
			if got := strings.Join(ready(g), " "); got != c.ready {
				t.Errorf("ready: %s, want %s", got, c.ready)
			}
			n := need(t, g, c.control, c.id)
			if n.Status != c.status || !strings.Contains(n.Detail.EN+n.More.EN, c.says) || n.Page != c.page {
				t.Errorf("%+v", n)
			}
			if c.command != "" && !slices.Contains(n.Commands, c.command) || c.command == "" && len(n.Commands) > 0 {
				t.Errorf("commands: %q", n.Commands)
			}
			for control, l := range g.Needs {
				for _, n := range l {
					bilingual(t, control+" "+n.ID, n.Title)
					bilingual(t, control+" "+n.ID, n.Detail)
				}
			}
		})
	}
}

// A control that says that it works must lack nothing, and the other way round.
func TestGuideAgreesWithTheState(t *testing.T) {
	for _, kernel := range []string{"6.17", "6.18", "7.2", "7.5"} {
		for _, fw := range []fwimage.Info{sim.GoldenB50, sim.Public41B50} {
			r := newRig(t, kernel, fw)
			s, g := r.state(), r.guide()
			for control, ok := range map[string]bool{"power": s.PowerCap.Supported, "hold": s.Hold.Supported, "temp": s.TempLimit.Supported, "fan": s.Fan.Supported, "profile": s.PowerProfile.Supported, "clock": s.ClockMax.Supported} {
				if slices.Contains(ready(g), control) != ok {
					t.Errorf("%s: %s: supported %t, %+v", kernel, control, ok, g.Needs[control])
				}
			}
		}
	}
}

func TestGuideWithoutTheCard(t *testing.T) {
	c := sim.B50(3)
	c.Driver = "vfio-pci"
	r := rigWith(t, "7.2", c)
	if g := r.guide(); len(g.Goals) != 0 || len(g.Needs) != 1 || need(t, g, "card", "driver").Page != "boot" {
		t.Errorf("%+v", g)
	}
	// And with a kernel that could not take it back either.
	c = sim.B60(3)
	c.Driver = "vfio-pci"
	r = rigWith(t, "7.2", c)
	r.Set("/proc/sys/kernel/osrelease", "6.12.41+deb13-amd64\n")
	if l := r.guide().Needs["card"]; len(l) != 2 || l[0].ID != "kernel" || l[1].Page != "boot" {
		t.Errorf("%+v", l)
	}
	// Nobody has it: because it was chosen, because of the kernel, or who knows.
	for _, c := range []struct {
		card            sim.CardOptions
		kernel, over    string
		id, title, page string
		commands        bool
	}{
		{sim.B60(3), "6.14.11-4-pve", "", "kernel", "Linux 6.15", "", true},
		{sim.B60(3), "6.17.2-1-pve", "", "driver", "xe driver", "doctor", false},
		{sim.B50(3), "6.8.12-9-pve", "", "kernel", "Linux 6.12", "", true},
		{sim.B50(3), "6.12.1", "", "driver", "xe driver", "doctor", false},
		{sim.B50(3), "6.12.1", "none", "driver", "xe driver", "boot", false},
	} {
		c.card.Driver = "none"
		r := rigWith(t, "7.2", c.card)
		r.Set("/proc/sys/kernel/osrelease", c.kernel+"\n")
		r.g.Override = c.over
		n := need(t, r.guide(), "card", c.id)
		if !strings.Contains(n.Title.EN, c.title) || n.Page != c.page || len(n.Commands) > 0 != c.commands || n.Status != model.NeedMissing {
			t.Errorf("%s: %+v", c.kernel, n)
		}
		if c.id == "driver" && (!strings.Contains(n.Detail.ES, "«Apartada»") || !strings.Contains(n.Detail.EN, `"Set aside"`)) { // as on the Boot page
			t.Errorf("%+v", n.Detail)
		}
		bilingual(t, c.id, n.Detail)
	}
}

func TestGoals(t *testing.T) {
	ids := func(g []model.Goal) (out []string) {
		for _, x := range g {
			out = append(out, x.ID)
		}
		return out
	}
	for name, c := range map[string]struct {
		card       sim.CardOptions
		cool, save int
		coolSays   string
	}{
		"B50": {sim.B50(3), 60, 45, "no published figures"},
		"B60": {sim.B60(3), 160, 140, "119 to 162 W"},
	} {
		r := rigWith(t, "7.2", c.card)
		g := r.guide().Goals
		if !slices.Equal(ids(g), []string{"temp", "cool", "save", "full"}) {
			t.Fatalf("%s: %v", name, ids(g))
		}
		if *g[0].Config.HoldTemp != 70 || *g[1].Config.PowerCap != c.cool || *g[2].Config.PowerCap != c.save || g[2].Config.PowerProfile != "power_saving" || !g[3].Config.Empty() {
			t.Errorf("%s: %+v", name, g)
		}
		if !strings.Contains(g[1].Text.EN, c.coolSays) {
			t.Errorf("%s: %s", name, g[1].Text.EN)
		}
		// Each of them can be applied as it is.
		for _, x := range g {
			bilingual(t, x.ID, x.Title)
			bilingual(t, x.ID, x.Text)
			if p := r.plan(x.Config); p.Blocked() {
				t.Errorf("%s: %s: %v", name, x.ID, codes(p, plan.Block))
			}
		}
	}
	// A card that slows down at 60 °C is kept under that.
	r := newRig(t, "7.2", sim.Public41B50)
	if x := r.guide().Goals[0]; *x.Config.HoldTemp != 56 || !strings.Contains(x.Text.EN, "400 MHz") {
		t.Errorf("%+v", x)
	}
	if x := r.guide().Goals[3]; x.ID != "full" || strings.Contains(x.Title.EN, "Full") || !strings.Contains(x.Text.EN, "60 °C") {
		t.Errorf("%+v", x)
	}
	// One that the catalogue does not know yet gets the same advice, and no claims.
	r.profile, r.g.HWTotalVFs = &model.Profile{Version: "203.43"}, 2
	if x := r.guide().Goals[0]; *x.Config.HoldTemp != 56 || strings.Contains(x.Text.EN, "400 MHz") {
		t.Errorf("%+v", x)
	}
	// What this kernel does not offer is not part of any.
	if g := newRig(t, "6.17", sim.GoldenB50).guide().Goals; g[2].Config.PowerProfile != "" {
		t.Errorf("%+v", g[2])
	}
	r = newRig(t, "7.2", sim.GoldenB50)
	r.Drop(capFile)
	if g := r.guide().Goals; !slices.Equal(ids(g), []string{"full"}) {
		t.Errorf("%v", ids(g))
	}
	// A board with another limit gets its own numbers, and nobody else's figures.
	r = rigWith(t, "7.2", sim.B60(3))
	s := r.state()
	s.PowerCap.Default, s.PowerCap.Value = 250, 250
	if g := goals(r.g, r.profile, s, 0); *g[1].Config.PowerCap != 200 || *g[2].Config.PowerCap != 175 || strings.Contains(g[1].Text.EN, "162") {
		t.Errorf("%+v", g)
	}
	// Also one that booted below, until the person sets a limit.
	s.PowerCap.Default, s.PowerCap.Value = 200, 150
	if g := goals(r.g, r.profile, s, 0); *g[1].Config.PowerCap != 120 || !strings.Contains(g[1].Text.EN, "instead of 150") {
		t.Errorf("%+v", g)
	}
	s.Desired = &model.TuningConfig{PowerCap: n(150)}
	if g := goals(r.g, r.profile, s, 0); *g[1].Config.PowerCap != 160 {
		t.Errorf("%+v", g)
	}
}

// Kept under 58 °C, nobody has to be told about the slowdown at 60.
func TestHoldBelowTheBrake(t *testing.T) {
	r := newRig(t, "7.2", sim.Public41B50)
	for hold, want := range map[int]string{0: "brake-60 not-persistent", 56: "not-persistent hold-running hold-brake", 70: "brake-60 not-persistent hold-running hold-useless"} {
		c := model.TuningConfig{PowerCap: n(60)}
		if hold > 0 {
			c.HoldTemp = &hold
		}
		p := r.plan(c)
		if got := strings.Join(append(codes(p, plan.Info), codes(p, plan.Warn)...), " "); got != want {
			t.Errorf("%d: %s, want %s", hold, got, want)
		}
	}
}

// A limit that the driver did not read right is never written to.
func TestLimitThatCannotBe(t *testing.T) {
	for _, v := range []string{"0\n", "560000000\n"} {
		r := newRig(t, "7.2", sim.GoldenB50)
		r.Set(capFile, v)
		if p := r.plan(model.TuningConfig{PowerCap: n(50)}); !p.Blocked() || len(p.Steps) != 0 {
			t.Errorf("%q: %+v", v, p.Steps)
		}
		if p := r.plan(model.TuningConfig{ClockMax: n(2000)}); p.Blocked() || len(p.Steps) != 1 {
			t.Errorf("%q: %+v", v, p.Steps)
		}
	}
	// It happens while holding too: a 0 is a reading that failed.
	o := newOven(t, "7.2", sim.GoldenB50)
	o.want(model.TuningConfig{HoldTemp: n(60)})
	o.run(5 * 60e9)
	writes := 0
	o.Hook(capFile, func() string { return "0\n" }, func(string) error { writes++; return nil })
	if o.run(60e9); writes != 0 {
		t.Errorf("%d writes", writes)
	}
}

// A driver patched before 7.5 stages the curve in another way.
func TestForeignFan(t *testing.T) {
	r := newRig(t, "7.5", sim.GoldenB50)
	r.Set("/proc/sys/kernel/osrelease", "7.0.0-27-generic\n")
	if !r.state().Fan.Supported {
		t.Error("a distribution that brings it earlier is as good")
	}
	r.Set("/sys/module/xe/taint", "OE\n")
	if l := r.guide().Needs["fan"]; len(l) != 2 || l[0].Status != model.NeedMissing || l[1].ID != "official" {
		t.Errorf("%+v", l)
	}
	if f := r.state().Fan; f.Supported || !strings.Contains(f.Reason.EN, "modified") {
		t.Errorf("%+v", f)
	}
	// One that brings no fan control is not in the way of anything.
	for i := range 3 {
		r.Drop("/sys/bus/pci/devices/" + bdf + "/hwmon/hwmon4/pwm" + string(rune('1'+i)) + "_enable")
	}
	if l := r.guide().Needs["fan"]; len(l) != 2 || l[1].ID != "table" || l[1].Status != model.NeedUnknown {
		t.Errorf("%+v", l)
	}
}

// The patch was refused on the board of Intel: nothing is known of the others.
func TestPatchOnAB70(t *testing.T) {
	for vendor, refused := range map[string]bool{"8086": true, "1849": false} {
		c := sim.B60(3)
		c.Device, c.SubVendor = "e223", vendor
		if n := need(t, rigWith(t, "7.2", c).guide(), "temp", "patch"); strings.Contains(n.Detail.EN, "refuses it") != refused {
			t.Errorf("%s: %s", vendor, n.Detail.EN)
		}
	}
}

func TestB65AndB65SuperGoals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		card     sim.CardOptions
		wantMax  float64
		wantCool int
		wantSave int
	}{
		{"B65", sim.B65(3), 200, 160, 140},
		{"B65 Super 260W", sim.B65Super(3), 260, 210, 180},
		{"B65 Super 280W", func() sim.CardOptions { c := sim.B65Super(3); c.TDP = 280; return c }(), 280, 225, 195},
	} {
		r := rigWith(t, "7.5", tc.card)
		st := r.state()
		if !st.PowerCap.Supported || st.PowerCap.Max != tc.wantMax {
			t.Fatalf("%s: powerCap=%+v, want max %.0f", tc.name, st.PowerCap, tc.wantMax)
		}
		g := r.guide()
		got := map[string]int{}
		for _, goal := range g.Goals {
			if goal.Config.PowerCap != nil {
				got[goal.ID] = *goal.Config.PowerCap
			}
		}
		if got["cool"] != tc.wantCool || got["save"] != tc.wantSave {
			t.Errorf("%s: goals=%v, want cool=%d save=%d", tc.name, got, tc.wantCool, tc.wantSave)
		}
	}
}
