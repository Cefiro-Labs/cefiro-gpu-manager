package server

import (
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/tuning"
)

func TestB65SuperPreservedAcrossSuspendAndBootPower(t *testing.T) {
	super := sim.B65Super(0x43)
	super.TDP = 280
	h := sim.New(sim.Options{Platform: model.Proxmox, Kernel: "7.2", Cards: []sim.CardOptions{sim.B65(3), super}})
	_, _, s := start(t, func(o *Options) { o.Host = h })

	st := s.state.get()
	if len(st.GPUs) != 2 {
		t.Fatalf("got %d GPUs", len(st.GPUs))
	}
	if st.GPUs[0].Model != "Arc Pro B65" || st.GPUs[0].TDPWatts != 200 {
		t.Fatalf("card 0: %+v", st.GPUs[0])
	}
	if st.GPUs[1].Model != "Arc Pro B65 Super" || st.GPUs[1].TDPWatts != 280 {
		t.Fatalf("card 1: %+v", st.GPUs[1])
	}

	// Suspending the B65 Super keeps its identity and TDP in cached state.
	h.Set("/sys/devices/pci0000:00/0000:00:43.1/0000:41:00.0/0000:42:01.0/0000:43:00.0/power/runtime_status", "suspended\n")
	s.state.refresh()
	st = s.state.get()
	if st.GPUs[1].Model != "Arc Pro B65 Super" || st.GPUs[1].TDPWatts != 280 {
		t.Fatalf("suspended card 1 lost Super identity: %+v", st.GPUs[1])
	}

	// A B65 Super bound to vfio-pci is still recognized when BootPower was recorded.
	vfio := sim.B65Super(3)
	vfio.Driver = "vfio-pci"
	h2 := sim.New(sim.Options{Platform: model.Proxmox, Kernel: "7.2", Cards: []sim.CardOptions{vfio}})
	_, _, s2 := start(t, func(o *Options) { o.Host = h2 })
	if err := s2.store.UpdateCard(s2.state.get().GPUs[0], func(c *config.Card) { c.BootPower = 280 }); err != nil {
		t.Fatal(err)
	}
	s2.state.refresh()
	g := s2.state.get().GPUs[0]
	if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 280 {
		t.Fatalf("vfio card with BootPower: %+v", g)
	}
}

func TestB65SuperResetAndBackoffAndMixedBootNotices(t *testing.T) {
	t.Run("pre-7.5 B65 Super lowered to 250W before start still resets to 260W", func(t *testing.T) {
		h := sim.New(sim.Options{Platform: model.Proxmox, Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		if err := h.WriteAttr("/sys/bus/pci/devices/0000:03:00.0/hwmon/hwmon4/power1_cap", "250000000"); err != nil {
			t.Fatal(err)
		}
		_, _, s := start(t, func(o *Options) { o.Host = h })
		g := s.state.get().GPUs[0]
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
			t.Fatalf("got model=%q tdp=%d, want 260", g.Model, g.TDPWatts)
		}
		p := s.fw.State(t.Context(), g, false).Profile
		plan, err := tuning.PlanApply(h, g, p, model.TuningConfig{}, s.store.Card(g), s.store.Saver(g), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Steps) == 0 {
			t.Fatalf("reset plan has 0 steps; expected step to restore 260 W")
		}
	})

	t.Run("disabled PL2 is not re-polled across server state refreshes", func(t *testing.T) {
		h := sim.New(sim.Options{Platform: model.Proxmox, Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		reads := 0
		h.Hook("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0/hwmon/hwmon4/power1_cap", func() string {
			reads++
			return "0\n"
		}, nil)
		_, _, s := start(t, func(o *Options) { o.Host = h })
		s.state.refresh()
		reads = 0 // ignore simulator warm-up and the initial discovery read
		for range 4 {
			s.state.refresh()
		}
		if reads != 0 {
			t.Errorf("disabled power1_cap read %d additional times across 4 server refreshes, want 0", reads)
		}
		if g := s.state.get().GPUs[0]; g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
			t.Errorf("got model=%q tdp=%d, want Arc Pro B65 Super 260W", g.Model, g.TDPWatts)
		}
	})

	t.Run("mixed B65 and B65 Super on appliances name the actual peer model", func(t *testing.T) {
		for _, plat := range []model.Platform{model.TrueNAS, model.Unraid} {
			h := sim.New(sim.Options{Platform: plat, Kernel: "7.2", Cards: []sim.CardOptions{sim.B65(3), sim.B65Super(0x43)}})
			_, _, s := start(t, func(o *Options) { o.Host = h })
			st := s.state.get()
			if len(st.Boot.Cards) != 2 {
				t.Fatalf("%s: expected 2 boot cards, got %d", plat, len(st.Boot.Cards))
			}
			for i, wantOther := range []string{"Arc Pro B65 Super", "Arc Pro B65"} {
				var none model.BootProfile
				for _, pr := range st.Boot.Cards[i].Profiles {
					if pr.Mode == model.ModeNone {
						none = pr
					}
				}
				if !none.Blocked || !strings.Contains(none.Why.EN, wantOther) || !strings.Contains(none.Why.ES, wantOther) || !strings.Contains(none.Why.EN, "8086:e222") {
					t.Errorf("%s card %d (%s): ModeNone profile=%+v, want blocked naming %q", plat, i, st.GPUs[i].Model, none, wantOther)
				}
				p, err := boot.PlanMode(t.Context(), h, st.Host, st.GPUs[i], boot.Choice{Mode: model.ModeNone}, s.opt.Self, s.store)
				if err != nil {
					t.Fatalf("%s card %d PlanMode: %v", plat, i, err)
				}
				if !p.Blocked() || !strings.Contains(p.Notices[0].Body.EN, wantOther) || !strings.Contains(p.Notices[0].Body.ES, wantOther) {
					t.Errorf("%s card %d plan notices=%+v, want blocked naming %q", plat, i, p.Notices, wantOther)
				}
			}
		}
	})

	t.Run("single B65 Super ModeNone notice on TrueNAS warns about shared 8086:e222", func(t *testing.T) {
		h := sim.New(sim.Options{Platform: model.TrueNAS, Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		_, _, s := start(t, func(o *Options) { o.Host = h })
		st := s.state.get()
		p, err := boot.PlanMode(t.Context(), h, st.Host, st.GPUs[0], boot.Choice{Mode: model.ModeNone}, s.opt.Self, s.store)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, n := range p.Notices {
			if n.Code == "by-model" && strings.Contains(n.Body.EN, "8086:e222") && strings.Contains(n.Body.EN, "B65") && strings.Contains(n.Body.ES, "8086:e222") {
				found = true
			}
		}
		if !found {
			t.Errorf("expected by-model notice mentioning shared 8086:e222, got %+v", p.Notices)
		}
	})
}
