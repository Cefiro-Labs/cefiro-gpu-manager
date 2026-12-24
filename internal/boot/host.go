package boot

import (
	"context"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/platform"
)

// Host identifies the machine.
func Host(ctx context.Context, h host.Host) model.HostInfo {
	in := h.Info()
	i := model.HostInfo{Container: in.Container, ReadOnly: in.ReadOnly, Simulated: in.Simulated, Problem: in.Problem}
	i.Platform, i.OSName = platform.Detect(h)
	i.Kernel, _ = host.ReadString(h, "/proc/sys/kernel/osrelease")
	i.Cmdline, _ = host.ReadString(h, "/proc/cmdline")
	// In /proc a container finds its own name, not the host's.
	for _, p := range []string{"/etc/hostname", "/etc/HOSTNAME", "/proc/sys/kernel/hostname"} {
		if i.Hostname, _ = host.ReadString(h, p); i.Hostname != "" {
			break
		}
	}
	cpu := text(h, "/proc/cpuinfo")
	switch {
	case strings.Contains(cpu, "GenuineIntel"):
		i.CPUVendor = "intel"
	case strings.Contains(cpu, "AuthenticAMD"):
		i.CPUVendor = "amd"
	}
	groups, _ := h.ReadDir("/sys/kernel/iommu_groups")
	i.IOMMU = len(groups) > 0
	i.Lockdown = "none"
	if _, l, ok := strings.Cut(sys(h, "/sys/kernel/security/lockdown"), "["); ok {
		i.Lockdown, _, _ = strings.Cut(l, "]")
	}
	i.Virtual = virtual(h, cpu)
	return i
}

func text(h host.Host, p string) string { b, _ := h.ReadFile(p); return string(b) }

// sys reads a file of securityfs or efivarfs. They are filesystems of their own,
// mounted on top of sysfs, that a container does not get: process 1 does.
func sys(h host.Host, p string) string {
	if s := text(h, "/proc/1/root"+p); s != "" {
		return s
	}
	return text(h, p)
}

// virtual tells whether the "host" is a system container or a virtual machine,
// where the driver at boot is somebody else's business.
func virtual(h host.Host, cpu string) string {
	kind := strings.TrimSpace(text(h, "/run/systemd/container"))
	for e := range strings.SplitSeq(text(h, "/proc/1/environ"), "\x00") {
		if v, ok := strings.CutPrefix(e, "container="); ok && kind == "" {
			kind = v
		}
	}
	if kind != "" {
		return kind
	}
	flags := false
	for l := range strings.Lines(cpu) {
		if strings.HasPrefix(l, "flags") {
			flags = strings.Contains(l+" ", " hypervisor")
			break
		}
	}
	if !flags {
		return ""
	}
	vendor, _ := host.ReadString(h, "/sys/class/dmi/id/sys_vendor")
	for k, v := range map[string]string{"QEMU": "kvm", "VMware": "vmware", "innotek": "virtualbox", "Microsoft": "hyper-v", "Xen": "xen"} {
		if strings.Contains(vendor, k) {
			return v
		}
	}
	return "vm"
}
