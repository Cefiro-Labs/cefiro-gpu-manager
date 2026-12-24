package boot

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func (r *rig) profile(m model.Mode, seen Seen) model.BootProfile {
	r.Helper()
	st := State(context.Background(), r.h, r.info(), pci.Discover(r.h), r.store.Get(), seen)
	for _, p := range st.Cards[0].Profiles {
		if p.Mode == m {
			return p
		}
	}
	r.Fatalf("there is no profile %q", m)
	return model.BootProfile{}
}

func (r *rig) choice(c Choice) *plan.Plan {
	r.Helper()
	r.follow()
	p, err := PlanMode(context.Background(), r.h, r.info(), r.gpu(), c, r.self, r.store)
	if err != nil {
		r.Fatal(err)
	}
	r.checkText(p)
	return p
}

func two() *model.SRIOVConfig {
	v := model.VFConfig{VRAMMiB: 7680, QuantumMS: 16, TimeoutUS: 16000, Driver: "vfio-pci"}
	return &model.SRIOVConfig{VFs: []model.VFConfig{v, v}, HostQuantumMS: 16, HostTimeoutUS: 16000}
}

// What each profile says about this machine, before anything is chosen.
func TestProfiles(t *testing.T) {
	none, screen := sim.B50(3), sim.B50(3)
	none.FWData.VFs = 0
	screen.BootVGA = true
	noIOMMU := func(r *rig) { r.h.Drop("/sys/kernel/iommu_groups") }
	split := func(n int) func(*rig) {
		return func(r *rig) {
			c := two()
			for len(c.VFs) < n {
				c.VFs = append(c.VFs, c.VFs[0])
			}
			if err := r.store.UpdateCard(r.gpu(), func(k *config.Card) { k.SRIOV = c }); err != nil {
				r.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name    string
		opt     sim.Options
		do      func(*rig)
		seen    Seen
		mode    model.Mode
		blocked bool
		split   bool
		why     string // part of what it says, "-" for nothing
		options string // those proposed go with a +
	}{
		{"split, undecided", sim.Options{}, nil, Seen{}, model.ModeSRIOV, false, true, "-", "pci=noats"},
		{"split, decided", sim.Options{}, split(2), Seen{}, model.ModeSRIOV, false, false, "-", "pci=noats"},
		{"split, too many", sim.Options{}, split(30), Seen{}, model.ModeSRIOV, false, true, "30 particiones", "pci=noats"},
		{"split, after a hang", sim.Options{}, split(2), Seen{Hang: true}, model.ModeSRIOV, false, false, "-", "+pci=noats"},
		{"split, no addresses", sim.Options{}, split(2), Seen{NoRoom: true}, model.ModeSRIOV, false, false, "-", "pci=noats pci=realloc"},
		{"split, firmware without it", sim.Options{Cards: []sim.CardOptions{none}}, nil, Seen{}, model.ModeSRIOV, true, false, "firmware", "pci=noats"},
		{"split, old kernel", sim.Options{Kernel: "6.17"}, func(r *rig) {
			if err := r.h.WriteFile("/sys/bus/pci/devices/0000:03:00.0/sriov_totalvfs", []byte("0\n"), 0o644); err != nil {
				r.Fatal(err)
			}
		}, Seen{}, model.ModeSRIOV, true, false, "El kernel 6.17", "pci=noats"},
		{"whole", sim.Options{}, nil, Seen{}, model.ModeVFIO, false, false, "-", "+pci=noats"},
		{"whole, already set", sim.Options{Cmdline: "pci=noats"}, nil, Seen{}, model.ModeVFIO, false, false, "-", "+pci=noats"},
		{"whole, the only screen", sim.Options{Cards: []sim.CardOptions{screen}}, nil, Seen{}, model.ModeVFIO, false, false, "pantalla", "+pci=noats"},
		{"whole, AMD without IOMMU", sim.Options{}, noIOMMU, Seen{}, model.ModeVFIO, true, false, "IOMMU", ""},
		{"whole, Intel without IOMMU", sim.Options{Intel: true}, noIOMMU, Seen{}, model.ModeVFIO, false, false, "IOMMU", "+intel_iommu=on"},
		{"host", sim.Options{}, nil, Seen{Hang: true}, model.ModeXe, false, false, "-", ""},
		{"aside", sim.Options{}, nil, Seen{}, model.ModeNone, false, false, "-", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.opt)
			if c.do != nil {
				c.do(r)
			}
			p := r.profile(c.mode, c.seen)
			var options []string
			for _, o := range p.Options {
				if o.On {
					o.Param = "+" + o.Param
				}
				options = append(options, o.Param)
				if o.Why.ES == "" || o.Why.EN == "" {
					t.Errorf("%s says nothing", o.Param)
				}
			}
			if got := strings.Join(options, " "); got != c.options {
				t.Errorf("options %q, want %q", got, c.options)
			}
			if p.Blocked != c.blocked || p.NeedsSplit != c.split {
				t.Errorf("%+v", p)
			}
			if c.why == "-" && !p.Why.Empty() || c.why != "-" && !strings.Contains(p.Why.ES, c.why) || !p.Why.Empty() && p.Why.EN == "" {
				t.Errorf("why: %+v", p.Why)
			}
		})
	}
}

// One plan and one restart for the mode, its options and its split.
func TestProfileInOnePlan(t *testing.T) {
	for _, s := range systems {
		t.Run(s.name, func(t *testing.T) {
			r := newRig(t, s.opt, s.prepare...)
			p := r.choice(Choice{Mode: model.ModeSRIOV, Params: map[string]bool{"pci=noats": true}, Split: two()})
			if p.After != plan.Reboot {
				t.Errorf("after: %q", p.After)
			}
			r.must(p)
			k := r.store.Card(r.gpu())
			if k.Mode != model.ModeSRIOV || k.SRIOV == nil || len(k.SRIOV.VFs) != 2 {
				t.Fatalf("saved: %+v", k)
			}
			if n := r.param("pci=noats"); n == nil || !n.Configured {
				t.Errorf("%+v", n)
			}
			// The next time there is nothing left to do.
			if again := r.choice(Choice{Mode: model.ModeSRIOV, Params: map[string]bool{"pci=noats": true}}); len(again.Steps) != 0 {
				t.Errorf("%+v", again.Steps)
			}
			r.h.Reboot(false)
			if !slices.Contains(strings.FieldsFunc(r.info().Cmdline, func(c rune) bool { return c == ' ' || c == ',' || c == '=' }), "noats") {
				t.Errorf("%q", r.info().Cmdline)
			}
		})
	}
}

// What only shows at the next boot does not ask for a restart, nor says "at once".
func TestNextBoot(t *testing.T) {
	r := newRig(t, sim.Options{})
	if p := r.choice(Choice{Mode: model.ModeSRIOV, Split: two()}); p.After != plan.NextBoot || slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "staged" }) ||
		len(p.AfterDo) != 1 || !strings.Contains(p.AfterDo[0].Body.ES, "Hasta entonces no existen") {
		t.Errorf("%q %+v %+v", p.After, p.Notices, p.AfterDo)
	}
	if p := r.choice(Choice{Mode: model.ModeVFIO, Params: map[string]bool{"pci=noats": true}}); p.After != plan.Reboot || slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "ats" }) {
		t.Errorf("%q %+v", p.After, p.Notices)
	}
	if p := r.choice(Choice{Mode: model.ModeVFIO}); !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "ats" }) {
		t.Error("it does not warn about ATS")
	}
}

// A machine with the IOMMU off can turn it on with the same plan, if it is Intel's.
func TestProfileTurnsIOMMUOn(t *testing.T) {
	r := newRig(t, sim.Options{Intel: true}, func(h *sim.Host) { h.Drop("/sys/kernel/iommu_groups") })
	if p := r.choice(Choice{Mode: model.ModeVFIO}); !p.Blocked() {
		t.Error("without the option it must not go on")
	}
	p := r.choice(Choice{Mode: model.ModeVFIO, Params: map[string]bool{"intel_iommu=on": true}})
	if p.Blocked() || !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "iommu-bios" && n.Ack }) {
		t.Errorf("%+v", p.Notices)
	}
	r.must(p)
}
