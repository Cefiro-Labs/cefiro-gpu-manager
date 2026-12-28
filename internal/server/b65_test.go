package server

import (
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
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
