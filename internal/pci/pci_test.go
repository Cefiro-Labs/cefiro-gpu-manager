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
		// An awake standard B65 is never overridden by a stale previous reading or BootPower.
		awakeB65 := &model.GPU{BDF: "0000:03:00.0", Device: "e222", SubVendor: "1043", SubDevice: "8999", Driver: "xe", Runtime: "active", Model: "Arc Pro B65", TDPWatts: 200}
		staleSuper := &model.GPU{BDF: "0000:03:00.0", Device: "e222", SubVendor: "1043", SubDevice: "8999", Model: "Arc Pro B65 Super", TDPWatts: 280}
		pci.RememberVariant(awakeB65, staleSuper, 280)
		if awakeB65.Model != "Arc Pro B65" || awakeB65.TDPWatts != 200 {
			t.Fatalf("awake B65 was overridden: %+v", awakeB65)
		}
	})

	t.Run("standard B65 with PL1 200W and higher burst PL2 stays B65", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{sim.B65(3)}})
		real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
		h.Set(real+"/hwmon/hwmon4/power1_max", "200000000\n")
		h.Set(real+"/hwmon/hwmon4/power1_cap_max", "260000000\n")
		h.Set(real+"/hwmon/hwmon4/power1_cap", "260000000\n")
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65" || g.TDPWatts != 200 {
			t.Fatalf("PL2 burst misclassified B65: model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("unreadable power1_cap_max falls back to power1_cap", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{sim.B65Super(3)}})
		real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
		h.Drop(real + "/tile0/gt0/freq0/rp0_freq")
		h.Set(real+"/hwmon/hwmon4/power1_cap_max", "invalid\n")
		g := pci.Read(h, "0000:03:00.0")
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
			t.Fatalf("fallback failed: model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("disabled power1_cap_max does not probe power1_cap", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{sim.B65Super(3)}})
		real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
		h.Set(real+"/hwmon/hwmon4/power1_cap_max", "0\n")
		probedCap := false
		h.Hook(real+"/hwmon/hwmon4/power1_cap", func() string { probedCap = true; return "0\n" }, nil)
		g := pci.Read(h, "0000:03:00.0")
		if probedCap {
			t.Fatal("probed power1_cap even though power1_cap_max was 0")
		}
		if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
			t.Fatalf("got model=%q tdp=%d", g.Model, g.TDPWatts)
		}
	})

	t.Run("B65 Super with cap lowered to 250-259W on pre-7.5 kernel keeps 260W reference TDP", func(t *testing.T) {
		for _, capUW := range []string{"250000000", "255000000"} {
			h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
			if err := h.WriteAttr("/sys/bus/pci/devices/0000:03:00.0/hwmon/hwmon4/power1_cap", capUW); err != nil {
				t.Fatal(err)
			}
			g := pci.Read(h, "0000:03:00.0")
			if g.Model != "Arc Pro B65 Super" || g.TDPWatts != 260 {
				t.Errorf("cap=%s: got model=%q tdp=%d, want 260", capUW, g.Model, g.TDPWatts)
			}
		}
	})

	t.Run("suspending and resuming states do not probe xe sysfs", func(t *testing.T) {
		for _, status := range []string{"suspending", "resuming"} {
			h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
			real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
			h.Set(real+"/power/runtime_status", status+"\n")
			probed := false
			h.Hook(real+"/tile0/gt0/freq0/rp0_freq", func() string { probed = true; return "2750\n" }, nil)
			h.Hook(real+"/hwmon/hwmon4/power1_cap", func() string { probed = true; return "260000000\n" }, nil)
			g := pci.Read(h, "0000:03:00.0")
			if probed {
				t.Errorf("runtime_status=%s probed xe sysfs", status)
			}
			if g.Model != "Arc Pro B65" {
				t.Errorf("runtime_status=%s: expected raw fallback Arc Pro B65, got %q", status, g.Model)
			}
		}
	})

	t.Run("VariantCache backs off disabled power cap and respects authoritative 7.5 cap_max", func(t *testing.T) {
		h := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		real := "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/0000:03:00.0"
		reads := 0
		h.Hook(real+"/hwmon/hwmon4/power1_cap", func() string { reads++; return "0\n" }, nil)
		var cache pci.VariantCache
		for range 4 {
			gpus := cache.Discover(h, nil)
			if len(gpus) != 1 || gpus[0].Model != "Arc Pro B65 Super" || gpus[0].TDPWatts != 260 {
				t.Fatalf("unexpected GPU: %+v", gpus)
			}
		}
		if reads != 1 {
			t.Errorf("disabled power1_cap was read %d times across 4 refreshes, want 1", reads)
		}

		// On kernel 7.5+, authoritative power1_cap_max=260W is not overridden by stale BootPower=302W.
		h75 := sim.New(sim.Options{Kernel: "7.5", Cards: []sim.CardOptions{sim.B65Super(3)}})
		var cache75 pci.VariantCache
		gpus := cache75.Discover(h75, func(*model.GPU) float64 { return 302 })
		if gpus[0].TDPWatts != 260 {
			t.Errorf("kernel 7.5 authoritative cap_max=260 overridden by stale BootPower=302: got %d", gpus[0].TDPWatts)
		}
		// On kernel 7.2, clearing stale BootPower=302W returns live 260W (not poisoned).
		h72 := sim.New(sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B65Super(3)}})
		var cache72 pci.VariantCache
		if got := cache72.Discover(h72, func(*model.GPU) float64 { return 302 })[0].TDPWatts; got != 302 {
			t.Fatalf("with BootPower=302 on pre-7.5 got %d, want 302", got)
		}
		if got := cache72.Discover(h72, func(*model.GPU) float64 { return 0 })[0].TDPWatts; got != 260 {
			t.Errorf("after clearing BootPower on pre-7.5 got %d, want 260", got)
		}
	})
}
