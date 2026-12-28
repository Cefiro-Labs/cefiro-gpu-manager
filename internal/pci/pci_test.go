package pci_test

import (
	"testing"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

func TestB65AndB65SuperDetection(t *testing.T) {
	const gib = int64(1) << 30

	t.Run("standard B65", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65(3)}})
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65" || g.Board != "ASRock Creator" || g.Chip != "G31" || g.VRAMBytes != 32*gib || g.TDPWatts != 200 || g.Link.MaxWidth != 16 {
			t.Fatalf("got %+v", g)
		}
	})

	t.Run("reference B65 Super", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65 Super" || g.Maker != "ASUS" || g.Chip != "G31" || g.VRAMBytes != 32*gib || g.TDPWatts != 260 || g.Link.MaxWidth != 16 {
			t.Fatalf("got %+v", g)
		}
	})

	t.Run("partner B65 Super higher TBP", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			tdp  int
		}{{"ASUS UGen 280W", 280}, {"Sparkle Blower 302W", 302}} {
			c := sim.B65Super(3)
			c.TDP = tc.tdp
			h := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{c}})
			g := pci.Read(h, "0000:03:00.0")
			if g.Model != "Arc Pro B65 Super" || g.TDPWatts != tc.tdp {
				t.Errorf("%s: got model=%q tdp=%d", tc.name, g.Model, g.TDPWatts)
			}
		}
	})

	t.Run("B65 Super with lowered power cap on pre-7.5 kernel", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		if err := h.WriteAttr("/sys/bus/pci/devices/0000:03:00.0/hwmon/hwmon4/power1_cap", "180000000"); err != nil {
			t.Fatal(err)
		}
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
			t.Fatalf("got model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("B65 Super with lowered power cap on 7.5 kernel keeps cap_max TDP", func(t *testing.T) {
		c := sim.B65Super(3)
		c.TDP = 280
		h := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{c}})
		if err := h.WriteAttr("/sys/bus/pci/devices/0000:03:00.0/hwmon/hwmon4/power1_cap", "180000000"); err != nil {
			t.Fatal(err)
		}
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 280 {
			t.Fatalf("got model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("standard B65 ignores 8x xe power cap bug", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65(3)}})
		h.Set("/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0/hwmon/hwmon4/power1_cap", "1600000000\n")
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65" || g.TDPWatts != 200 {
			t.Fatalf("8x bug misclassified B65: model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("suspended B65 Super does not wake card and RememberVariant restores it", func(t *testing.T) {
		c := sim.B65Super(3)
		c.TDP = 280
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{c}})
		awake := pci.Read(h, "0000:03:00.0")
		if awake.Model != "Arc Pro B65 Super" || awake.TDPWatts != 280 {
			t.Fatalf("awake: %+v", awake)
		}
		real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
		h.Set(real+"/power/runtime_status", "suspended\n")
		woke := false
		h.Hook(real+"/tile0/gt0/freq0/rp0_freq", func() string { woke = true; return "2750\n" }, nil)
		h.Hook(real+"/hwmon/hwmon4/power1_cap", func() string { woke = true; return "280000000\n" }, nil)
		asleep := pci.Read(h, "0000:03:00.0")
		if woke {
			t.Fatal("pci.Read probed xe sysfs while card was suspended")
		}
		if asleep.Model != "Arc Pro B65" {
			t.Fatalf("expected raw suspended read to default to Arc Pro B65, got %q", asleep.Model)
		}
		pci.RememberVariant(asleep, awake, 0)
		if asleep.Model != "Arc Pro B65 Super" || asleep.TDPWatts != 280 {
			t.Fatalf("after RememberVariant: model=%q tdp=%d", asleep.Model, asleep.TDPWatts)
		}
	})

	t.Run("RememberVariant from bootPowerW and mismatch guard", func(t *testing.T) {
		g := &model.GPU{BDF: "0000:03:00.0", Device: "e222", SubVendor: "1043", SubDevice: "8999", Model: "Arc Pro B65", TDPWatts: 200}
		other := &model.GPU{BDF: "0000:03:00.0", Device: "e222", SubVendor: "1849", SubDevice: "6027", Model: "Arc Pro B65 Super", TDPWatts: 280}
		pci.RememberVariant(g, other, 0)
		if g.Model != "Arc Pro B65" {
			t.Fatalf("adopted variant of a different board: %+v", g)
		}
		pci.RememberVariant(g, nil, 1600) // 8x bug must not trigger Super
		if g.Model != "Arc Pro B65" {
			t.Fatalf("8x bootPower triggered Super: %+v", g)
		}
		pci.RememberVariant(g, nil, 280)
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 280 {
			t.Fatalf("bootPower did not restore Super: %+v", g)
		}
	})
}
