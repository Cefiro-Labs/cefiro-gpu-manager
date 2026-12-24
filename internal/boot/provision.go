package boot

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sriov"
	"cefiro-gpu-manager/internal/tuning"
)

// What the tests replace.
var (
	provisionSRIOV  = sriov.Provision
	provisionTuning = tuning.Provision
	readyTimeout    = 30 * time.Second // udev loads xe while the service starts
)

// Provision is what the boot service runs: it applies the saved partitioning and
// tuning to every card, and goes on with the next card when one fails.
func Provision(ctx context.Context, h host.Host, cfg *config.Config, log func(string)) error {
	if log == nil {
		log = func(string) {}
	}
	if line, _ := host.ReadString(h, "/proc/cmdline"); has(line, off) {
		log(off.String() + " on the kernel command line: nothing to do")
		return nil
	}
	// Without systemd nobody else keeps how it went. It stays when the service does not
	// reach the end, and it goes away with the machine.
	_ = h.WriteFile(failedMark, []byte("started\n"), 0o644)
	var failed []error
	for _, bdf := range slices.Sorted(maps.Keys(cfg.Cards)) {
		c := cfg.Cards[bdf]
		split := c.Mode == model.ModeSRIOV && c.SRIOV != nil && len(c.SRIOV.VFs) > 0
		tune := c.Tuning.AtBoot() && c.Mode != model.ModeVFIO && c.Mode != model.ModeNone
		if !split && !tune {
			continue
		}
		say := func(kind, line string) { log(bdf + ": " + kind + ": " + line) }
		if err := provision(plan.NewExec(ctx, h, say), bdf, c, split, tune); err != nil {
			say("error", err.Error())
			failed = append(failed, fmt.Errorf("%s: %w", bdf, err))
			continue
		}
		say("info", "ready")
	}
	if len(failed) == 0 {
		_ = h.Remove(failedMark)
	}
	return errors.Join(failed...)
}

// failedMark is there when the last boot could not leave the cards ready.
const failedMark = "/run/cefiro-gpu-manager.failed"

func provision(e *plan.Exec, bdf string, c *config.Card, split, tune bool) error {
	h := e.Host
	if !pci.IsBDF(bdf) || !h.Exists(pci.Dev(bdf)) {
		return errors.New("there is no device at this address: has the card been moved?")
	}
	g := pci.Read(h, bdf)
	if !c.Matches(g) {
		return fmt.Errorf("the device is %s:%s (%s:%s) and the settings were made for %s (%s:%s): skipped",
			g.Vendor, g.Device, g.SubVendor, g.SubDevice, c.Device, c.SubVendor, c.SubDevice)
	}
	if split && g.HWTotalVFs == 0 {
		return errors.New("the card's firmware offers no partitions")
	}
	ready := func() bool {
		return pci.Driver(h, bdf) == "xe" && h.Exists(pci.Dev(bdf, "drm")) &&
			// xe publishes the first one or both, depending on the kernel.
			(!split || h.Exists(pci.Dev(bdf, "sriov_numvfs")) && (h.Exists(pci.Dev(bdf, "sriov_admin")) || h.Exists("/sys/kernel/debug/dri/"+bdf)))
	}
	if err := e.Wait(readyTimeout, "xe to take the card", ready); err != nil {
		if d := pci.Driver(h, bdf); d != "" && d != "xe" {
			return fmt.Errorf("%s has the card: it is not moved while the host is running", d)
		}
		return err
	}
	gpus := pci.Discover(h)
	guests.Fill(h, gpus)
	i := slices.IndexFunc(gpus, func(g *model.GPU) bool { return g.BDF == bdf })
	if i < 0 {
		return errors.New("the card has just disappeared")
	}
	g = gpus[i]
	sriov.Fill(h, g, c)
	var errs []error
	if split {
		if err := provisionSRIOV(e, g, *c.SRIOV); err != nil {
			errs = append(errs, fmt.Errorf("splitting it: %w", err))
		}
	}
	if tune {
		if err := provisionTuning(e, g, *c.Tuning); err != nil {
			errs = append(errs, fmt.Errorf("tuning it: %w", err))
		}
	}
	return errors.Join(errs...)
}
