package boot

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func (r *rig) params(changes map[string]bool) (*plan.Plan, error) {
	p, err := PlanParams(context.Background(), r.h, r.info(), changes)
	if err == nil {
		r.checkText(p)
	}
	return p, err
}

func (r *rig) param(name string) *model.KernelParam {
	ps := r.state().Params
	if i := slices.IndexFunc(ps, func(p model.KernelParam) bool { return p.Param == name }); i >= 0 {
		return &ps[i]
	}
	return nil
}

func TestParamsEverywhere(t *testing.T) {
	for _, s := range systems {
		t.Run(s.name, func(t *testing.T) {
			s.opt.Cmdline = "console=ttyS0 pci=realloc pcie_aspm=off"
			r := newRig(t, s.opt, s.prepare...)
			was := r.disk()
			before := r.info().Cmdline
			p, err := r.params(map[string]bool{"pci=noats": true, "pcie_aspm=off": false, "iommu=pt": true})
			if err != nil {
				t.Fatal(err)
			}
			r.must(p)
			if n := r.param("pci=noats"); n == nil || n.Active || !n.Configured || n.Advice != "optional" {
				t.Errorf("before the restart: %+v", n)
			}
			if again, _ := r.params(map[string]bool{"pci=noats": true, "pcie_aspm=off": false}); len(again.Steps) != 0 {
				t.Errorf("%+v", again.Steps)
			}
			r.h.Reboot(false)
			line := r.info().Cmdline
			for _, w := range []string{"console=ttyS0", "pci=realloc,noats", "iommu=pt"} {
				if !slices.Contains(strings.Fields(line), w) {
					t.Errorf("%s is not in %q", w, line)
				}
			}
			if strings.Contains(line, "pcie_aspm") || strings.Count(line, "pci=") != 1 {
				t.Errorf("%q", line)
			}
			if n := r.param("pci=noats"); n == nil || !n.Active || !n.Configured {
				t.Errorf("after the restart: %+v", n)
			}
			if r.param("pcie_aspm=off") != nil {
				t.Error("a leftover is offered to be added")
			}
			undo := map[string]bool{"pci=noats": false}
			if s.loader != "truenas" { // it sets this one by itself
				undo["iommu=pt"] = false
			}
			if p, err = r.params(undo); err != nil {
				t.Fatal(err)
			}
			r.must(p)
			r.h.Reboot(false)
			if now := r.info().Cmdline; now != strings.Replace(before, " pcie_aspm=off", "", 1) {
				t.Errorf("%q\nwas\n%q", now, before)
			}
			rest := func(s string) string { return strings.ReplaceAll(s, " pcie_aspm=off", "") }
			for f, now := range r.disk() {
				if old, ok := was[f]; ok && rest(now) != rest(old) {
					t.Errorf("%s:\n%s\nwas:\n%s", f, now, old)
				}
			}
		})
	}
}

func TestParamAdvice(t *testing.T) {
	noBar := sim.B50(3)
	for _, c := range []struct {
		name   string
		opt    sim.Options
		advice map[string]string // "" when it must not appear
	}{
		{"amd proxmox", sim.Options{Cmdline: "amd_iommu=on intel_iommu=on"}, map[string]string{"pci=noats": optional, "iommu=pt": optional, "amd_iommu=on": useless, "intel_iommu=on": useless,
			"pcie_acs_override=downstream,multifunction": avoid, "pci=realloc": optional, "nomodeset": "", "pcie_aspm=off": "", "cefiro-gpu-manager.off=1": "", "xe.vram_bar_size=-1": ""}},
		{"clean amd", sim.Options{}, map[string]string{"amd_iommu=on": "", "intel_iommu=on": ""}},
		{"intel that turns it on by itself", sim.Options{Intel: true, Cards: []sim.CardOptions{noBar}}, map[string]string{"intel_iommu=on": useless}},
		{"intel with the parameter", sim.Options{Intel: true, Cmdline: "intel_iommu=on"}, map[string]string{"intel_iommu=on": recommended}},
		{"debian", sim.Options{Platform: model.Debian}, map[string]string{"pcie_acs_override=downstream,multifunction": ""}},
		{"debian with it", sim.Options{Platform: model.Debian, Cmdline: "pcie_acs_override=downstream,multifunction"}, map[string]string{"pcie_acs_override=downstream,multifunction": optional}},
		{"truenas sets its own", sim.Options{Platform: model.TrueNAS}, map[string]string{"amd_iommu=on": "", "intel_iommu=on": "", "iommu=pt": "", "pci=noats": optional}},
		{"harmful", sim.Options{Cmdline: "pcie_aspm=force nomodeset xe.max_vfs=0 cefiro-gpu-manager.off=1"}, map[string]string{"pcie_aspm=force": avoid, "nomodeset": avoid, "xe.max_vfs=0": avoid, "cefiro-gpu-manager.off=1": avoid}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.opt)
			for name, want := range c.advice {
				got := ""
				if p := r.param(name); p != nil {
					got = p.Advice
				}
				if got != want {
					t.Errorf("%s: %q, want %q", name, got, want)
				}
			}
		})
	}
	seen := map[string]bool{}
	for _, k := range catalog {
		if k.title.ES == "" || k.title.EN == "" || k.body.ES == "" || k.body.EN == "" {
			t.Errorf("%s: incomplete", k)
		}
		seen[k.String()] = true
	}
	if !seen["pci=noats"] || !seen["iommu=pt"] {
		t.Error("the catalogue lost its main entries")
	}
}

func TestParamsRefused(t *testing.T) {
	r := newRig(t, sim.Options{Cmdline: "nomodeset"})
	for _, c := range []map[string]bool{
		{}, {"init=/bin/sh": true}, {"pci=noats quiet": true}, {"pci=noats\" evil": true}, {"nomodeset": true}, {"pcie_aspm=force": true}, {"amd_iommu=on": true}, {"intel_iommu=on": true}, {"quiet": false},
	} {
		if p, err := r.params(c); err == nil {
			t.Errorf("%v was accepted: %+v", c, p.Changes)
		}
	}
	with := newRig(t, sim.Options{Platform: model.Arch, Cmdline: "pcie_acs_override=downstream,multifunction"})
	if p, err := with.params(map[string]bool{"pcie_acs_override=downstream,multifunction": false}); err != nil || p.Blocked() || !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "acs-gone" }) {
		t.Errorf("nobody says that the groups may join again: %v %+v", err, p)
	}
	// The way back that the page promises is there while the parameter is in force.
	if p, err := with.params(map[string]bool{"pcie_acs_override=downstream,multifunction": true}); err != nil {
		t.Errorf("%v %+v", err, p)
	}
	// What TrueNAS sets by itself is nobody's choice, not even when it is also written by hand.
	nas := newRig(t, sim.Options{Platform: model.TrueNAS, Intel: true, Cmdline: "intel_iommu=on iommu=pt"})
	for _, name := range []string{"intel_iommu=on", "iommu=pt"} {
		if _, err := nas.params(map[string]bool{name: false}); err == nil || nas.param(name) != nil {
			t.Errorf("%s can be removed on TrueNAS", name)
		}
	}
	// One that only the person wrote, because this version does not set it, can go.
	nas = newRig(t, sim.Options{Platform: model.TrueNAS, Cmdline: "amd_iommu=on"}, func(h *sim.Host) {
		h.Set("/proc/cmdline", "BOOT_IMAGE=/ROOT/27.0.1@/boot/vmlinuz root=ZFS=boot-pool/ROOT/27.0.1 ro iommu=pt\n")
	})
	if k := nas.param("amd_iommu=on"); k == nil || k.Active || !k.Configured {
		t.Errorf("%+v", k)
	}
	if p, err := nas.params(map[string]bool{"amd_iommu=on": false}); err != nil || p.Blocked() || len(p.Steps) == 0 {
		t.Errorf("the page offers to remove it: %v %+v", err, p)
	}
	if p, err := r.params(map[string]bool{"pcie_acs_override=downstream,multifunction": true}); err != nil || p.Risk != plan.RiskDanger || !p.Notices[0].Ack {
		t.Errorf("%+v %v", p, err)
	}
	n := newRig(t, sim.Options{Platform: model.TrueNAS})
	if _, err := n.params(map[string]bool{"iommu=pt": false}); err == nil {
		t.Error("a parameter of TrueNAS itself cannot be removed")
	}
	// A file that cannot be understood is not touched.
	r.h.Set("/etc/default/grub", "GRUB_CMDLINE_LINUX_DEFAULT=\"quiet\n")
	if _, err := r.params(map[string]bool{"pci=noats": true}); err == nil {
		t.Error("a damaged file was edited")
	}
	// The boot menu comes out without it: the check notices and all goes back.
	r = newRig(t, sim.Options{})
	was := r.disk()
	p, err := r.params(map[string]bool{"pci=noats": true})
	if err != nil {
		t.Fatal(err)
	}
	r.h.Handle("update-grub", func(context.Context, host.Cmd) (host.Result, error) { return sim.OK("") })
	if j := r.apply(p); j.Status != plan.Failed || !strings.Contains(j.Error.EN, "pci=noats") {
		t.Errorf("%s %+v", j.Status, j.Error)
	}
	r.sameDisk(was)
}

// Recent versions of Unraid can start with GRUB, and keep both menus.
func TestUnraidWithGrub(t *testing.T) {
	menu := "menuentry 'Unraid OS' {\n  linux /bzimage %s\n  initrd /bzroot\n}\nmenuentry 'Unraid OS Safe Mode' {\n  linux /bzimage unraidsafemode\n  initrd /bzroot\n}\n"
	r := newRig(t, sim.Options{Platform: model.Unraid}, func(h *sim.Host) { h.Set(unraidGrub, strings.Replace(menu, " %s", " pci=realloc", 1)) })
	p, err := r.params(map[string]bool{"pci=noats": true})
	if err != nil {
		t.Fatal(err)
	}
	r.must(p)
	if got, want := text(r.h, unraidGrub), strings.Replace(menu, "%s", "pci=realloc,noats", 1); got != want {
		t.Errorf("%s\nwant\n%s", got, want)
	}
	if got := text(r.h, syslinuxCfg); strings.Count(got, "pci=noats") != 2 {
		t.Errorf("%s", got)
	}
}
