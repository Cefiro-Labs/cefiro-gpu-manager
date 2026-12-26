package sim

import (
	"context"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

func TestRebootDropsRunningGuests(t *testing.T) {
	h := Demo(model.Proxmox)
	h.Start(101)
	h.Reboot(false)
	if h.held("0000:03:00.1") {
		t.Fatal("old guest still holds a partition")
	}
}

func TestSimulatedKernelLimits(t *testing.T) {
	h := New(Options{Cards: []CardOptions{B50(3)}, Cmdline: "xe.max_vfs=2"})
	d := "/sys/bus/pci/devices/0000:03:00.0"
	if pci.Read(h, "0000:03:00.0").TotalVFs != 2 || h.WriteAttr(d+"/sriov_numvfs", "3") == nil {
		t.Fatal("kernel limit ignored")
	}
	for _, p := range []string{d + "/sriov_numvfs", "/proc/cmdline", "/dev/example"} {
		if h.WriteFile(p, nil, 0600) == nil || h.Remove(p) == nil {
			t.Errorf("accepted ordinary file changes on %s", p)
		}
	}
	h.Handle("fixture", func(ctx context.Context, c host.Cmd) (host.Result, error) { return host.Result{}, ctx.Err() })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Run(ctx, host.Cmd{Name: "fixture", MustFinish: true}); err != nil {
		t.Fatal(err)
	}
}
