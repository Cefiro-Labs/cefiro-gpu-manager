package boot

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const numvfs = "/sys/bus/pci/devices/0000:03:00.0/sriov_numvfs"

// canRun leaves the start-up script ready to run, as it is on a host that uses it.
func canRun(h *sim.Host) { h.Own(rcLocal, 0o755, "0:0") }

// Recipes from the forums, each with the mode it leads to and what the app has
// to do to split the card or to keep it on the host.
func TestConflicts(t *testing.T) {
	const modprobe = "/etc/modprobe.d/vfio.conf"
	two := []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
	for _, c := range []struct {
		name    string
		opt     sim.Options
		prepare func(*sim.Host)
		next    model.Mode
		line    string // of the conflict; "" when there must be none
		file    string // where it is
		after   string // what is left in that file
	}{
		{"ids and softdep", sim.Options{}, func(h *sim.Host) {
			h.Set(modprobe, "options vfio-pci ids=8086:e212,8086:e2f7 disable_vga=1\nsoftdep xe pre: vfio-pci\n")
		}, model.ModeVFIO, "options vfio-pci ids=8086:e212,8086:e2f7 disable_vga=1", modprobe,
			"# disabled by cefiro-gpu-manager: options vfio-pci ids=8086:e212,8086:e2f7 disable_vga=1\noptions vfio-pci disable_vga=1\n# disabled by cefiro-gpu-manager: softdep xe pre: vfio-pci\n"},
		{"ids shared with another device", sim.Options{}, func(h *sim.Host) {
			h.Set(modprobe, "options vfio-pci ids=10de:2204,8086:e212\n")
			h.Set("/etc/modules", "vfio-pci\n")
		}, model.ModeVFIO, "options vfio-pci ids=10de:2204,8086:e212", modprobe,
			"# disabled by cefiro-gpu-manager: options vfio-pci ids=10de:2204,8086:e212\noptions vfio-pci ids=10de:2204\n"},
		{"ids of something else", sim.Options{}, func(h *sim.Host) { h.Set(modprobe, "options vfio-pci ids=10de:2204\n") }, model.ModeXe, "", modprobe, "options vfio-pci ids=10de:2204\n"},
		{"blacklist", sim.Options{}, func(h *sim.Host) { h.Set("/etc/modprobe.d/blacklist.conf", "blacklist nouveau\nblacklist xe\n") }, model.ModeNone, "blacklist xe", "/etc/modprobe.d/blacklist.conf", "blacklist nouveau\n# disabled by cefiro-gpu-manager: blacklist xe\n"},
		{"commented out", sim.Options{}, func(h *sim.Host) { h.Set("/etc/modprobe.d/blacklist.conf", "#blacklist xe\n") }, model.ModeXe, "", "/etc/modprobe.d/blacklist.conf", "#blacklist xe\n"},
		{"xe options", sim.Options{}, func(h *sim.Host) {
			h.Set("/etc/modprobe.d/xe.conf", "options xe force_probe=!e212 vram_bar_size=-1\n")
		}, model.ModeNone, "options xe force_probe=!e212 vram_bar_size=-1", "/etc/modprobe.d/xe.conf",
			"# disabled by cefiro-gpu-manager: options xe force_probe=!e212 vram_bar_size=-1\noptions xe vram_bar_size=-1\n"},
		{"on the kernel line", sim.Options{Cmdline: "vfio-pci.ids=8086:e212,8086:e2f7,10de:2204 iommu=pt"}, nil, model.ModeXe, "vfio-pci.ids=8086:e212,8086:e2f7", "/etc/default/grub", "quiet vfio-pci.ids=10de:2204 iommu=pt"},
		{"once per device on the kernel line", sim.Options{Cmdline: "vfio-pci.ids=8086:e2f7 vfio-pci.ids=8086:e212 iommu=pt"}, func(h *sim.Host) { h.Set("/etc/modules", "vfio-pci\n") }, model.ModeVFIO, "vfio-pci.ids=8086:e212,8086:e2f7", "/etc/default/grub", "quiet iommu=pt"},
		{"forbidden on the kernel line", sim.Options{Cmdline: "xe.force_probe=!e212"}, nil, model.ModeNone, "xe.force_probe=!e212", "/etc/default/grub", "\"quiet\""},
		{"nomodeset", sim.Options{Cmdline: "nomodeset"}, nil, model.ModeNone, "nomodeset", "/etc/default/grub", "\"quiet\""},
		{"no partitions at all", sim.Options{Cmdline: "xe.max_vfs=0"}, nil, model.ModeXe, "xe.max_vfs=0", "/etc/default/grub", "\"quiet\""},
		{"driverctl", sim.Options{Platform: model.Fedora}, func(h *sim.Host) { h.Set("/etc/driverctl.d/0000:03:00.0", "vfio-pci\n") }, model.ModeVFIO, "vfio-pci", "/etc/driverctl.d/0000:03:00.0", ""},
		{"udev rule", sim.Options{}, func(h *sim.Host) {
			h.Set("/etc/udev/rules.d/99-arc.rules", "ACTION==\"add\", KERNEL==\"0000:03:00.0\", ATTR{sriov_numvfs}=\"4\"\n")
		}, model.ModeSRIOV, "ACTION==\"add\", KERNEL==\"0000:03:00.0\", ATTR{sriov_numvfs}=\"4\"", "/etc/udev/rules.d/99-arc.rules", "# disabled by cefiro-gpu-manager: ACTION==\"add\", KERNEL==\"0000:03:00.0\", ATTR{sriov_numvfs}=\"4\"\n"},
		{"udev rule of a network card", sim.Options{}, func(h *sim.Host) {
			h.Set("/etc/udev/rules.d/99-net.rules", "KERNEL==\"0000:0a:00.0\", ATTR{sriov_numvfs}=\"4\"\nSUBSYSTEM==\"net\", ATTR{device/sriov_numvfs}=\"2\"\n")
		}, model.ModeXe, "", "/etc/udev/rules.d/99-net.rules", "KERNEL==\"0000:0a:00.0\", ATTR{sriov_numvfs}=\"4\"\nSUBSYSTEM==\"net\", ATTR{device/sriov_numvfs}=\"2\"\n"},
		{"guarded in a start-up script", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "#!/bin/sh -e\nif [ -e "+numvfs+" ]; then\n  echo 4 > "+numvfs+"\nfi\n/root/backup.sh &\n")
		}, model.ModeSRIOV, "echo 4 > " + numvfs, rcLocal,
			"#!/bin/sh -e\nif [ -e " + numvfs + " ]; then\n# disabled by cefiro-gpu-manager:   echo 4 > " + numvfs + "\n:\nfi\n/root/backup.sh &\n"},
		{"with tee and quotes", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "#!/bin/bash\necho 4 | sudo tee -a \""+numvfs+"\" >/dev/null\n")
		}, model.ModeSRIOV, "echo 4 | sudo tee -a \"" + numvfs + "\" >/dev/null", rcLocal,
			"#!/bin/bash\n# disabled by cefiro-gpu-manager: echo 4 | sudo tee -a \"" + numvfs + "\" >/dev/null\n:\n"},
		{"a script that only looks", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "#!/bin/sh\n[ \"$(cat "+numvfs+")\" -gt 0 ] && logger split\ncat "+numvfs+" > /root/vfs\n")
		}, model.ModeXe, "", rcLocal, "#!/bin/sh\n[ \"$(cat " + numvfs + ")\" -gt 0 ] && logger split\ncat " + numvfs + " > /root/vfs\n"},
		{"crontab", sim.Options{}, func(h *sim.Host) {
			h.Set("/etc/crontab", "0 3 * * * root /root/backup.sh\n@reboot root echo 4 > "+numvfs+"\n")
		}, model.ModeSRIOV, "@reboot root echo 4 > " + numvfs, "/etc/crontab", "0 3 * * * root /root/backup.sh\n# disabled by cefiro-gpu-manager: @reboot root echo 4 > " + numvfs + "\n"},
		{"keeping its error message", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "#!/bin/sh\nerr=$(echo 4 2>&1 > "+numvfs+") || logger \"$err\"\n")
		}, model.ModeSRIOV, "err=$(echo 4 2>&1 > " + numvfs + ") || logger \"$err\"", rcLocal,
			"#!/bin/sh\n# disabled by cefiro-gpu-manager: err=$(echo 4 2>&1 > " + numvfs + ") || logger \"$err\"\n:\n"},
		{"in backticks", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "#!/bin/sh\nout=`echo 4 > "+numvfs+"`\n")
		}, model.ModeSRIOV, "out=`echo 4 > " + numvfs + "`", rcLocal,
			"#!/bin/sh\n# disabled by cefiro-gpu-manager: out=`echo 4 > " + numvfs + "`\n:\n"},
		{"crontab, keeping its error message", sim.Options{}, func(h *sim.Host) {
			h.Set("/etc/cron.d/vfs", "@reboot root e=$(echo 4 2>&1 > "+numvfs+") || logger \"$e\"\n")
		}, model.ModeSRIOV, "@reboot root e=$(echo 4 2>&1 > " + numvfs + ") || logger \"$e\"", "/etc/cron.d/vfs",
			"# disabled by cefiro-gpu-manager: @reboot root e=$(echo 4 2>&1 > " + numvfs + ") || logger \"$e\"\n"},
		{"reserved from a start-up script", sim.Options{}, func(h *sim.Host) {
			h.Set(rcLocal, "echo vfio-pci > /sys/bus/pci/devices/0000:03:00.0/driver_override\necho 0000:03:00.0 > /sys/bus/pci/devices/0000:03:00.0/driver/unbind\necho 0000:03:00.0 > /sys/bus/pci/drivers_probe\n")
		}, model.ModeVFIO, "echo vfio-pci > /sys/bus/pci/devices/0000:03:00.0/driver_override", rcLocal,
			"# disabled by cefiro-gpu-manager: echo vfio-pci > /sys/bus/pci/devices/0000:03:00.0/driver_override\n:\n# disabled by cefiro-gpu-manager: echo 0000:03:00.0 > /sys/bus/pci/devices/0000:03:00.0/driver/unbind\n:\n# disabled by cefiro-gpu-manager: echo 0000:03:00.0 > /sys/bus/pci/drivers_probe\n:\n"},
		{"by its number", sim.Options{Cards: two}, func(h *sim.Host) { h.Set(rcLocal, "echo 7 > /sys/class/drm/card1/device/sriov_numvfs\n") },
			model.ModeSRIOV, "echo 7 > /sys/class/drm/card1/device/sriov_numvfs", rcLocal, "# disabled by cefiro-gpu-manager: echo 7 > /sys/class/drm/card1/device/sriov_numvfs\n:\n"},
		{"by the number of another card", sim.Options{Cards: two}, func(h *sim.Host) { h.Set("/etc/sysfs.conf", "class/drm/card2/device/sriov_numvfs = 7\n") },
			model.ModeXe, "", "/etc/sysfs.conf", "class/drm/card2/device/sriov_numvfs = 7\n"},
		{"truenas", sim.Options{Platform: model.TrueNAS}, func(h *sim.Host) {
			h.Set("/data/freenas-v1.db", `{"isolated_gpu_pci_ids":["0000:03:00.0","0000:09:00.0"]}`)
		}, model.ModeVFIO, "0000:03:00.0", "/data/freenas-v1.db", `"isolated_gpu_pci_ids":["0000:09:00.0"]`},
		{"unraid", sim.Options{Platform: model.Unraid}, func(h *sim.Host) {
			h.Set(unraidVFIO, "BIND=0000:0a:00.0|10de:2204 0000:03:00.0|8086:e212 0000:04:00.0|8086:e2f7\n")
		}, model.ModeVFIO, "0000:03:00.0|8086:e212", unraidVFIO, "BIND=0000:0a:00.0|10de:2204\n"},
		{"unraid splitting it", sim.Options{Platform: model.Unraid}, func(h *sim.Host) {
			h.Set(unraidSRIOV, "VFS=0000:03:00.0|8086:e212|4 0000:0a:00.0|8086:1572|2\n")
		}, model.ModeSRIOV, "0000:03:00.0|8086:e212|4", unraidSRIOV, "VFS=0000:0a:00.0|8086:1572|2\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var f []func(*sim.Host)
			if c.prepare != nil {
				f = append(f, c.prepare, canRun)
			}
			r := newRig(t, c.opt, f...)
			st := r.state().Cards[0]
			if st.Next != c.next {
				t.Errorf("next: %q, want %q", st.Next, c.next)
			}
			i := slices.IndexFunc(st.Conflicts, func(k model.Conflict) bool { return k.Line == c.line })
			if c.line == "" && len(st.Conflicts) > 0 || c.line != "" && i < 0 {
				t.Fatalf("%+v", st.Conflicts)
			}
			for _, k := range st.Conflicts {
				if k.File == "" || k.Explain.ES == "" || k.Explain.EN == "" {
					t.Errorf("%+v", k)
				}
			}
			p := r.mode(model.ModeSRIOV)
			if p.Blocked() {
				t.Fatalf("%+v", p.Notices)
			}
			if slices.Contains(codes(p), "conflicts") != (c.line != "") {
				t.Errorf("%v", codes(p))
			}
			old := text(r.h, c.file)
			r.must(p)
			got := text(r.h, c.file)
			if got != old && !strings.HasPrefix(c.file, "/data") {
				kept := append(host.Glob(r.h, plan.BackupDir, "*"), host.Glob(r.h, unraidDir+"/backup", "*")...)
				if !slices.ContainsFunc(kept, func(p string) bool { return text(r.h, p) == old }) {
					t.Errorf("no copy of %s was kept", c.file)
				}
			}
			if c.file == "/etc/default/grub" || strings.HasPrefix(c.file, "/data") {
				if !strings.Contains(got, c.after) {
					t.Errorf("%s:\n%s", c.file, got)
				}
			} else if got != c.after {
				t.Errorf("%s:\n%s\nwant:\n%s", c.file, got, c.after)
			}
			if n := r.state().Cards[0]; n.Next != model.ModeSRIOV || len(n.Conflicts) > 0 {
				t.Errorf("%+v", n)
			}
			r.h.Reboot(false)
			if d := r.gpu().Driver; d != "xe" {
				t.Errorf("started with %q", d)
			}
		})
	}
}

// A recipe by ids takes every identical card; the reservation by address does not.
func TestIDsBecomeAnAddress(t *testing.T) {
	r := newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}}, func(h *sim.Host) {
		h.Set("/etc/modprobe.d/vfio.conf", "options vfio-pci ids=8086:e212\nsoftdep xe pre: vfio-pci\n")
		h.Reboot(false)
	})
	if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "vfio-pci" || b != "vfio-pci" {
		t.Fatalf("%q %q", a, b)
	}
	r.must(r.mode(model.ModeXe, 3))
	r.must(r.mode(model.ModeVFIO, 0x43))
	r.h.Reboot(false)
	if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "xe" || b != "vfio-pci" {
		t.Errorf("%q %q", a, b)
	}
}

func TestOldProvisioner(t *testing.T) {
	r := newRig(t, sim.Options{}, (*sim.Host).ArcService)
	st := r.state()
	if st.Service.Legacy != "arc-sriov.service" || st.Cards[0].Next != model.ModeSRIOV {
		t.Fatalf("%+v", st)
	}
	p := r.mode(model.ModeVFIO)
	if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool {
		return n.Code == "legacy" && n.Ack && strings.Contains(n.Fix.ES, "systemctl enable arc-sriov.service")
	}) {
		t.Errorf("%+v", p.Notices)
	}
	script, conf := text(r.h, "/usr/local/sbin/arc-mode.sh"), text(r.h, "/etc/arc-sriov.conf")
	r.must(p)
	if st := r.state(); st.Service.Legacy != "" || st.Cards[0].Next != model.ModeVFIO {
		t.Errorf("%+v", st)
	}
	if !r.h.Exists("/etc/systemd/system/arc-sriov.service") || text(r.h, "/usr/local/sbin/arc-mode.sh") != script || text(r.h, "/etc/arc-sriov.conf") != conf {
		t.Error("the person's own files were touched")
	}
}

// On Unraid the same file starts the web page, the array and the VMs: it can
// never come out broken.
func TestUnraidStartsAllTheSame(t *testing.T) {
	r := newRig(t, sim.Options{Platform: model.Unraid}, func(h *sim.Host) {
		h.Set(unraidGo, "#!/bin/bash\nif [ -e "+numvfs+" ]; then\n  echo 4 > "+numvfs+"\nfi\n/usr/local/sbin/emhttp &\n")
	})
	r.must(r.mode(model.ModeXe))
	want := "#!/bin/bash\nif [ -e " + numvfs + " ]; then\n# disabled by cefiro-gpu-manager:   echo 4 > " + numvfs + "\n:\nfi\n/usr/local/sbin/emhttp &\n"
	if got := text(r.h, unraidGo); got != want {
		t.Errorf("%s", got)
	}
}

// What cannot be taken out safely stops the plan, which says where it is.
func TestByHand(t *testing.T) {
	const (
		override = "echo vfio-pci > /sys/bus/pci/devices/$d/driver_override"
		initTop  = "/etc/initramfs-tools/scripts/init-top/vfio.sh"
	)
	for _, c := range []struct {
		name string
		opt  sim.Options
		path string
		text string
		line string
		next model.Mode
		undo string // part of what the person is told to do
	}{
		{"a condition in one line", sim.Options{}, rcLocal, "#!/bin/sh\nif [ -e " + numvfs + " ]; then echo 4 > " + numvfs + "; fi\n", "if [ -e " + numvfs + " ]; then echo 4 > " + numvfs + "; fi", model.ModeSRIOV, rcLocal},
		{"a line that goes on", sim.Options{}, rcLocal, "#!/bin/sh\necho 4 \\\n > " + numvfs + "\n", "> " + numvfs, model.ModeSRIOV, rcLocal},
		{"a quote left open", sim.Options{}, rcLocal, "#!/bin/sh\nbash -c 'echo 4 > " + numvfs + "\nsleep 5'\n", "bash -c 'echo 4 > " + numvfs, model.ModeSRIOV, rcLocal},
		{"not a shell script", sim.Options{}, rcLocal, "#!/usr/bin/env python3\nos.system('echo 4 > " + numvfs + "')\n", "os.system('echo 4 > " + numvfs + "')", model.ModeSRIOV, rcLocal},
		{"unraid", sim.Options{Platform: model.Unraid}, unraidGo, "#!/bin/bash\nfor n in 4; do echo $n > " + numvfs + "; done\n/usr/local/sbin/emhttp\n", "for n in 4; do echo $n > " + numvfs + "; done", model.ModeSRIOV, unraidGo},
		{"initramfs script", sim.Options{}, initTop, "#!/bin/sh\nfor d in 0000:03:00.0 0000:04:00.0; do\n  " + override + "\ndone\nmodprobe -i vfio-pci\n", override, model.ModeVFIO, "update-initramfs -u -k all"},
		{"without the domain", sim.Options{}, initTop, "DEVS=\"03:00.0 04:00.0\"\nfor d in $DEVS; do echo vfio_pci > /sys/bus/pci/devices/0000:$d/driver_override; done\n", "for d in $DEVS; do echo vfio_pci > /sys/bus/pci/devices/0000:$d/driver_override; done", model.ModeVFIO, initTop},
		{"by model", sim.Options{}, "/etc/initramfs-tools/hooks/vfio", "for d in $(lspci -Dnd 8086:e212 | cut -d' ' -f1); do\n" + override + "\ndone\n", override, model.ModeVFIO, "/etc/initramfs-tools/hooks/vfio"},
		{"dracut module", sim.Options{Platform: model.Fedora}, "/usr/lib/dracut/modules.d/64vfio/vfio.sh", "d=0000:03:00.0\n" + override + "\n", override, model.ModeVFIO, "dracut -f --regenerate-all"},
		{"arch hook", sim.Options{Platform: model.Arch}, "/etc/initcpio/hooks/vfio", "run_hook() {\nd=0000:03:00.0\n" + override + "\n}\n", override, model.ModeVFIO, "mkinitcpio -P"},
		{"when a module loads", sim.Options{Platform: model.Arch}, "/usr/local/bin/vfio-override.sh", "#!/bin/sh\nd=0000:03:00.0\n" + override + "\nmodprobe -i vfio-pci\n", override, model.ModeVFIO, "/etc/modprobe.d/vfio.conf"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.opt, func(h *sim.Host) {
				h.Set("/etc/modprobe.d/vfio.conf", "install vfio-pci /usr/local/bin/vfio-override.sh\n")
				h.Set(c.path, c.text)
			}, canRun)
			st := r.state().Cards[0]
			if st.Next != c.next || len(st.Conflicts) != 1 || st.Conflicts[0].File != c.path || st.Conflicts[0].Line != c.line {
				t.Fatalf("%+v", st)
			}
			for _, m := range hostModes {
				p := r.mode(m)
				n := notice(p, "by-hand")
				if !p.Blocked() || len(p.Steps) != 0 || n == nil || !strings.Contains(n.Body.ES, c.path+": "+c.line) || !strings.Contains(n.Fix.ES, c.undo) || !strings.Contains(n.Fix.EN, c.undo) {
					t.Errorf("%s: %+v", m, p.Notices)
				}
			}
			if c.next == model.ModeVFIO {
				if p := r.mode(model.ModeVFIO); p.Blocked() {
					t.Errorf("it wants the same: %+v", p.Notices)
				}
			}
		})
	}
}

// What may or may not be about the card is shown, and nothing depends on it.
// What is about another one is not even shown.
func TestNotSure(t *testing.T) {
	const (
		initTop = "/etc/initramfs-tools/scripts/init-top/vfio.sh"
		prereqs = "#!/bin/sh\ncase \"$1\" in prereqs) exit 0 ;; esac\n"
	)
	reserved := sim.B50(3)
	reserved.Driver = "vfio-pci"
	for _, c := range []struct {
		name, path, text string
		shown            bool
		opt              sim.Options
	}{
		{"card10 is not card1", rcLocal, "echo 4 > /sys/class/drm/card10/device/sriov_numvfs\n", true, sim.Options{}},
		{"a pattern", rcLocal, "echo 4 | tee /sys/class/drm/card*/device/sriov_numvfs\n", true, sim.Options{}},
		{"a variable", "/etc/crontab", "@reboot root echo 4 > /sys/class/drm/card$N/device/sriov_numvfs\n", true, sim.Options{}},
		{"the card has no number now", rcLocal, "echo 4 > /sys/class/drm/card1/device/sriov_numvfs\n", true, sim.Options{Cards: []sim.CardOptions{reserved}}},
		{"every spare card", initTop, prereqs + "for i in /sys/bus/pci/devices/*/boot_vga; do\necho vfio-pci > ${i%/*}/driver_override\ndone\n", true, sim.Options{}},
		{"another address", initTop, prereqs + "# not 0000:03:00.0\nfor d in 0000:0a:00.0 0000:0a:00.1; do echo vfio-pci > /sys/bus/pci/devices/$d/driver_override; done\n", false, sim.Options{}},
		{"another model", initTop, prereqs + "for d in $(lspci -Dnd 10de:2204); do echo vfio-pci > /sys/bus/pci/devices/$d/driver_override; done\n", false, sim.Options{}},
		{"another driver", initTop, prereqs + "echo > /sys/bus/pci/devices/0000:03:00.0/driver_override\n", false, sim.Options{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.opt, func(h *sim.Host) { h.Set(c.path, c.text) }, canRun)
			st := r.state().Cards[0]
			if st.Next != model.ModeXe || (len(st.Conflicts) == 1) != c.shown || len(st.Conflicts) > 1 {
				t.Fatalf("%+v", st)
			}
			for _, m := range []model.Mode{model.ModeSRIOV, model.ModeVFIO} {
				p := r.mode(m)
				if p.Blocked() || notice(p, "conflicts") != nil {
					t.Errorf("%s: %+v", m, p.Notices)
				}
				r.must(p)
			}
			if got := text(r.h, c.path); got != c.text {
				t.Errorf("%s", got)
			}
		})
	}
}

// systemd only runs /etc/rc.local when it can be executed. On Unraid the script is
// another one, on a USB drive that keeps no permissions.
func TestScriptThatIsTurnedOff(t *testing.T) {
	const body = "#!/bin/sh\necho 4 > " + numvfs + "\n"
	for _, c := range []struct {
		perm fs.FileMode
		next model.Mode
	}{{0o644, model.ModeXe}, {0o600, model.ModeXe}, {0o755, model.ModeSRIOV}, {0o700, model.ModeSRIOV}} {
		r := newRig(t, sim.Options{}, func(h *sim.Host) { h.Set(rcLocal, body); h.Own(rcLocal, c.perm, "0:0") })
		if st := r.state().Cards[0]; st.Next != c.next || (len(st.Conflicts) == 1) != (c.next == model.ModeSRIOV) {
			t.Errorf("%o: %+v", c.perm, st)
		}
		// Nobody else is going to split it, so the service alone is not enough.
		r.h.WriteAttr(pci.Dev(bdf(3), "sriov_numvfs"), "2")
		if n := notice(r.service(true), "mode-needed"); (n != nil) != (c.next == model.ModeXe) {
			t.Errorf("%o: %+v", c.perm, n)
		}
	}
	r := newRig(t, sim.Options{Platform: model.Unraid}, func(h *sim.Host) { h.Set(unraidGo, body); h.Own(unraidGo, 0o600, "0:0") })
	if st := r.state().Cards[0]; st.Next != model.ModeSRIOV {
		t.Errorf("unraid: %+v", st)
	}
}

// Other services that split the card, however they call their script, and the
// ones that only look like it.
func TestRivals(t *testing.T) {
	const (
		script = "/usr/local/sbin/b50.sh"
		split  = "#!/bin/bash\necho 4 > " + numvfs + "\n"
		elf    = "\x7fELF\x00sriov_numvfs\x00e212\x00"
	)
	web, err := os.ReadFile("../../deploy/" + webUnit)
	if err != nil {
		t.Fatal(err)
	}
	run := "ExecStart=" + script
	for _, c := range []struct {
		name, unit, exec string
		script           string
		line             string // "" when it is not one
	}{
		{"by its number", "b50-vfs.service", run, "#!/bin/bash\necho 0 > /sys/class/drm/card1/device/sriov_numvfs\necho 4 > /sys/class/drm/card1/device/sriov_numvfs\n", run},
		{"without the domain", "b50-vfs.service", run, "#!/bin/bash\nPF=03:00.0\necho 4 > /sys/bus/pci/devices/0000:$PF/sriov_numvfs\n", run},
		{"by its model", "b50-vfs.service", run, "#!/bin/bash\nPF=$(lspci -Dnd 8086:e212 | cut -d' ' -f1 | head -1)\necho 4 > /sys/bus/pci/devices/$PF/sriov_numvfs\n", run},
		{"by its own name", "arc-vfs.service", run, "#!/bin/bash\n. /etc/default/b50\necho 4 > /sys/bus/pci/devices/$PF/sriov_numvfs\n", run},
		{"by its own name, for another card", "arc-vfs.service", run, "#!/bin/bash\necho 4 > /sys/bus/pci/devices/0000:43:00.0/sriov_numvfs\n", ""},
		{"a network card without the domain", "vfs.service", run, "#!/bin/bash\nPF=0a:00.0 # not 03:00.0\necho 4 > /sys/bus/pci/devices/0000:0a:00.0/sriov_numvfs\n", ""},
		{"direct", "b50-vfs.service", "ExecStart=" + script + " 4", split, "ExecStart=" + script + " 4"},
		{"through bash", "b50-vfs.service", "ExecStart=/bin/bash " + script, split, "ExecStart=/bin/bash " + script},
		{"through env", "b50-vfs.service", "ExecStart=-/usr/bin/env bash \"" + script + "\" sriov", split, "ExecStart=-/usr/bin/env bash \"" + script + "\" sriov"},
		{"inside a command", "b50-vfs.service", "ExecStart=/bin/sh -c 'sleep 5; " + script + "'", split, "ExecStart=/bin/sh -c 'sleep 5; " + script + "'"},
		{"in the second command", "b50-vfs.service", "ExecStart=/bin/true\nExecStart=" + script, split, "ExecStart=" + script},
		{"before the main one", "b50-vfs.service", "ExecStartPre=+/bin/sh " + script + "\nExecStart=/bin/true", split, "ExecStartPre=+/bin/sh " + script},
		{"in two lines", "b50-vfs.service", "ExecStart=/bin/bash \\\n  " + script, split, "ExecStart=/bin/bash    " + script},
		{"without a script", "b50-vfs.service", "ExecStart=/bin/sh -c 'echo 4 > " + numvfs + "'", "", "ExecStart=/bin/sh -c 'echo 4 > " + numvfs + "'"},
		{"a network card", "vfs.service", "ExecStart=/bin/bash " + script, "#!/bin/bash\necho 4 > /sys/bus/pci/devices/0000:0a:00.0/sriov_numvfs\n", ""},
		{"a program", "monitor.service", "ExecStart=/opt/bin/monitor --all", elf, ""},
		{"a device", "dog.service", "ExecStart=/usr/bin/feed /dev/watchdog /run/dog.sh", "", ""},
		{"Cefiro without Docker", webUnit, "", elf, ""}, // as deploy/install.sh leaves it
	} {
		t.Run(c.name, func(t *testing.T) {
			path := "/etc/systemd/system/" + c.unit
			r := newRig(t, sim.Options{}, func(h *sim.Host) {
				h.Set(path, "[Service]\nType=oneshot\n"+c.exec+"\n")
				if c.unit == webUnit {
					h.Set(path, string(web))
				}
				for _, p := range []string{script, "/opt/bin/monitor", "/opt/cefiro-gpu-manager/bin/cefiro-gpu-manager"} {
					h.Set(p, c.script)
				}
				h.Link("/etc/systemd/system/multi-user.target.wants/"+c.unit, path)
				for _, p := range []string{"/dev/watchdog", "/run/dog.sh"} {
					h.Hook(p, func() string { t.Errorf("%s was opened", p); return "" }, nil)
				}
			})
			legacy, next := "", model.ModeXe
			if c.line != "" {
				legacy, next = c.unit, model.ModeSRIOV
			}
			st := r.state()
			if st.Service.Legacy != legacy || st.Cards[0].Next != next {
				t.Fatalf("%+v", st)
			}
			if k := st.Cards[0].Conflicts; c.line != "" && (len(k) != 1 || k[0].Line != c.line) {
				t.Errorf("%+v", k)
			}
			build := []func() *plan.Plan{func() *plan.Plan { return r.service(true) }, func() *plan.Plan { return r.mode(model.ModeVFIO) }}
			for _, makePlan := range build {
				p := makePlan()
				if (notice(p, "legacy") != nil) != (c.line != "") {
					t.Errorf("%+v", p.Notices)
				}
			}
			// Each successful change invalidates plans reviewed before it.
			for _, makePlan := range build {
				r.must(makePlan())
				if on := r.h.Exists("/etc/systemd/system/multi-user.target.wants/" + c.unit); on != (c.line == "") {
					t.Fatalf("enabled: %v", on)
				}
			}
		})
	}
	// What names no card is only shown. It may be for a network card, so no plan
	// touches it or counts on it.
	const number = "echo 4 > /sys/bus/pci/devices/$PF/sriov_numvfs\n"
	for _, c := range []struct {
		name, script string
		shown        bool
	}{
		{"in a file of settings", "#!/bin/bash\n. /etc/default/b50\n" + number, true},
		{"named only in a comment", "#!/bin/bash\n# not for 0000:03:00.0\n. /etc/default/nic\n" + number, true},
		{"by the name in lspci", "#!/bin/bash\nPF=$(lspci -D | awk '/Battlemage/{print $1; exit}')\n" + number, true},
		{"all in one line", "#!/bin/bash\necho 4 > /sys/bus/pci/devices/$(lspci -D | awk '/VGA/{print $1}')/sriov_numvfs\n", true},
		{"keeping its error message", "#!/bin/bash\nPF=$(lspci -D | awk '/Battlemage/{print $1; exit}')\nerr=$(echo 4 2>&1 > /sys/bus/pci/devices/$PF/sriov_numvfs)\n", true},
		{"one command inside another", "#!/bin/bash\nerr=$(echo 4 2>&1 > /sys/bus/pci/devices/$(basename $(ls -d /sys/bus/pci/drivers/xe/0*))/sriov_numvfs)\n", true},
		{"every graphics card", "#!/bin/bash\necho 4 | tee /sys/class/drm/card*/device/sriov_numvfs\n", true},
		{"a number that is nobody's", "#!/bin/bash\necho 4 > /sys/class/drm/card7/device/sriov_numvfs\n", true},
		{"a network interface", "#!/bin/bash\nfor i in $IFACES; do echo 4 > /sys/class/net/$i/device/sriov_numvfs; done\n", false},
		{"another model", "#!/bin/bash\nPF=$(lspci -Dnd 8086:1572 | cut -d' ' -f1)\n" + number, false},
		{"it only looks", "#!/bin/bash\ncat /sys/bus/pci/devices/$PF/sriov_numvfs > /run/vfs\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			const path, wants = "/etc/systemd/system/b50-vfs.service", "/etc/systemd/system/multi-user.target.wants/b50-vfs.service"
			r := newRig(t, sim.Options{}, func(h *sim.Host) {
				h.Set(path, "[Service]\nType=oneshot\n"+run+"\n")
				h.Set(script, c.script)
				h.Link(wants, path)
			})
			st := r.state()
			if st.Service.Legacy != "" || st.Cards[0].Next != model.ModeXe || (len(st.Cards[0].Conflicts) == 1) != c.shown {
				t.Fatalf("%+v", st)
			}
			for _, k := range st.Cards[0].Conflicts {
				if !k.Harmless || k.Splits || k.File != path || !strings.Contains(k.Explain.ES, "systemctl disable b50-vfs.service") || !strings.Contains(k.Explain.EN, "systemctl disable b50-vfs.service") {
					t.Errorf("%+v", k)
				}
			}
			build := []func() *plan.Plan{func() *plan.Plan { return r.service(true) }, func() *plan.Plan { return r.mode(model.ModeSRIOV) }, func() *plan.Plan { return r.mode(model.ModeVFIO) }}
			for _, makePlan := range build {
				p := makePlan()
				if notice(p, "legacy") != nil || notice(p, "conflicts") != nil {
					t.Errorf("%+v", p.Notices)
				}
			}
			// Each successful change invalidates plans reviewed before it.
			for _, makePlan := range build {
				r.must(makePlan())
				if !r.h.Exists(wants) {
					t.Fatal("it was disabled")
				}
			}
		})
	}
	// Two of them are accepted one by one.
	r := newRig(t, sim.Options{}, (*sim.Host).ArcService, func(h *sim.Host) {
		h.Set("/etc/systemd/system/b50.service", "[Service]\nExecStart=/bin/bash "+script+"\n")
		h.Set(script, split)
		h.Link("/etc/systemd/system/multi-user.target.wants/b50.service", "/etc/systemd/system/b50.service")
	})
	for _, p := range []*plan.Plan{r.service(true), r.mode(model.ModeVFIO)} {
		seen := codes(p)
		if slices.Sort(seen); len(slices.Compact(slices.Clone(seen))) != len(seen) || notice(p, "legacy-b50.service") == nil {
			t.Errorf("%v", seen)
		}
	}
}
