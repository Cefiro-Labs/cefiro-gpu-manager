package pci

import (
	"errors"
	"fmt"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/plan"
)

// Bind gives a device to a driver: "vfio-pci", "xe" or "none". The caller must
// have checked that nobody holds the device: releasing one that a VM has open
// blocks in the kernel until the VM stops.
//
// For xe the override is cleared instead of naming it, because kernels from 7.5
// on refuse overrides to drivers that did not opt in.
func Bind(e *plan.Exec, bdf, driver string) error {
	if !IsBDF(bdf) {
		return fmt.Errorf("invalid PCI address %q", bdf)
	}
	if !IsVF(e.Host, bdf) {
		return fmt.Errorf("refusing to rebind physical card %s while running", bdf)
	}
	want := driver
	switch driver {
	case "vfio-pci":
	case "none":
		want = ""
	case "xe":
	default:
		return fmt.Errorf("unknown driver %q", driver)
	}
	now := Driver(e.Host, bdf)
	if want != "" && !e.Host.Exists("/sys/bus/pci/drivers/"+driver) {
		if _, err := e.Command(host.Cmd{Name: "modprobe", Args: []string{driver}, OnHost: true, Timeout: time.Minute}); err != nil {
			return err
		}
	}
	override := driver
	if driver == "xe" {
		override = ""
	}
	if Override(e.Host, bdf) != override {
		// An empty write is ignored by sysfs: the newline is what clears it.
		if err := e.Attr(Dev(bdf, "driver_override"), override+"\n"); err != nil {
			return err
		}
	}
	if now == want {
		return nil
	}
	if now != "" {
		if err := e.Attr(Dev(bdf, "driver/unbind"), bdf); err != nil {
			return err
		}
	}
	if want == "" {
		return nil
	}
	// Whoever got there first gave it the right driver, and that is fine. The
	// kernel links the driver before starting it, though, so when the write never
	// came back the link proves nothing.
	if err := e.Attr("/sys/bus/pci/drivers/"+driver+"/bind", bdf); err != nil && (errors.Is(err, host.ErrStuck) || Driver(e.Host, bdf) != want) {
		return err
	}
	return e.Wait(10*time.Second, bdf+" to be bound to "+driver, func() bool { return Driver(e.Host, bdf) == want })
}

// BindCommands shows what Bind would do to a device bound to now.
func BindCommands(bdf, now, driver string) []string {
	var out []string
	if driver == "xe" {
		out = append(out, "echo > "+Dev(bdf, "driver_override"))
	} else {
		out = append(out, "echo "+driver+" > "+Dev(bdf, "driver_override"))
	}
	if now == driver || (driver == "none" && now == "") {
		return out
	}
	if now != "" {
		out = append(out, "echo "+bdf+" > "+Dev(bdf, "driver/unbind"))
	}
	if driver != "none" {
		out = append(out, "echo "+bdf+" > /sys/bus/pci/drivers/"+driver+"/bind")
	}
	return out
}
