package main

import (
	"cmp"
	"context"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/server"
	"cefiro-gpu-manager/internal/sim"
)

// demoOf is the system that CEFIRO_GPU_MANAGER_DEMO asks for by name, "" when it is a plain yes
// or no.
func demoOf() model.Platform {
	p := model.Platform(strings.ToLower(strings.TrimSpace(os.Getenv("CEFIRO_GPU_MANAGER_DEMO"))))
	if !slices.Contains(sim.Platforms, p) {
		return ""
	}
	return p
}

// setupDemo points the server at a simulated machine, with its data in a
// temporary directory and a library of made-up firmware images.
func setupDemo(o *server.Options) error {
	dir, err := os.MkdirTemp("", "cefiro-gpu-manager-demo-")
	if err != nil {
		return err
	}
	h := sim.Demo(cmp.Or(demoOf(), model.Debian))
	if o.Self.DataDir == "" {
		o.Self.DataDir = "/mnt/tank/cefiro-gpu-manager" // only TrueNAS uses it
	}
	o.DataDir, o.Host, o.Open = dir, h, true
	o.Prepare = func(m *firmware.Manager, _ *config.Store) error { return m.Seed(sim.DemoImages()...) }
	o.Demo = map[string]func(){
		"vms-off":  func() { h.PowerVMs(false) },
		"vms-on":   func() { h.PowerVMs(true) },
		"reboot":   func() { restart(h, o.Self, false) },
		"powercut": func() { restart(h, o.Self, true) },
	}
	return nil
}

// restart does what the machine would: the boot service runs, then the guests
// start.
func restart(h *sim.Host, self boot.Self, cold bool) {
	h.PowerVMs(false)
	h.Reboot(cold)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if c, err := boot.Copy(h, self).Load(true); err != nil {
		log.Printf("demo: %v", err)
	} else if c != nil {
		if err := boot.Provision(ctx, h, c, nil); err != nil {
			log.Printf("demo: %v", err)
		}
	}
	h.PowerVMs(true)
}
