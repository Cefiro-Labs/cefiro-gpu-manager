package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// addPlatform creates the files that tell one distribution from another, and
// the commands it uses to persist boot settings. What lives on disk is created
// once; the rest is born again at every start, from what the disk says.
func (h *Host) addPlatform() {
	h.commands()
	h.Drop("/run")
	first := !h.Exists("/boot")
	if h.Opt.Platform == model.Unraid {
		for _, d := range []string{"/etc", "/usr", "/var", "/root"} { // it lives in memory
			h.Drop(d)
		}
		h.unraidRoot()
	}
	if first {
		h.install()
	}
	h.Set("/proc/sys/kernel/hostname", "homelab\n")
	vendor, unit := "AuthenticAMD", "ivhd0"
	if h.Opt.Intel {
		vendor, unit = "GenuineIntel", "dmar0"
	}
	h.Set("/proc/cpuinfo", "processor\t: 0\nvendor_id\t: "+vendor+"\nflags\t\t: fpu vme svm vmx\n")
	h.Dir("/sys/class/iommu/" + unit)
	h.Set("/proc/cmdline", h.bootLine()+"\n")
	h.firmware()
}

// firmware publishes which loader started the machine: systemd-boot leaves its
// name in an EFI variable.
func (h *Host) firmware() {
	loader := "GRUB 2.12"
	if h.Exists(esp) || h.Opt.Platform == model.Arch {
		loader = "systemd-boot 257.9"
	}
	b := []byte{6, 0, 0, 0}
	for _, r := range loader {
		b = append(b, byte(r), 0)
	}
	h.Set("/sys/firmware/efi/efivars/LoaderInfo-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f", string(b)+"\x00\x00")
}

// esp stands for the EFI partition that proxmox-boot-tool fills. It is not
// mounted on a real host either.
const esp = "/.esp"

// tools lists the programs of each platform that matter here.
var tools = map[model.Platform][]string{
	model.Proxmox: {"/usr/bin/pveversion", "/usr/bin/systemctl", "/usr/sbin/update-initramfs", "/usr/sbin/mkinitramfs", "/usr/bin/lsinitramfs", "/usr/sbin/update-grub", "/usr/sbin/proxmox-boot-tool", "/usr/sbin/modprobe", "/usr/bin/apt-cache"},
	model.Debian:  {"/usr/bin/systemctl", "/usr/sbin/update-initramfs", "/usr/sbin/mkinitramfs", "/usr/bin/lsinitramfs", "/usr/sbin/update-grub", "/usr/sbin/modprobe", "/usr/bin/apt-cache"},
	model.Fedora:  {"/usr/bin/systemctl", "/usr/bin/dracut", "/usr/bin/lsinitrd", "/usr/sbin/grubby", "/usr/sbin/restorecon", "/usr/sbin/modprobe", "/usr/bin/rpm", "/usr/bin/dnf"},
	model.SUSE:    {"/usr/bin/systemctl", "/usr/bin/dracut", "/usr/bin/lsinitrd", "/usr/sbin/grub2-mkconfig", "/usr/sbin/modprobe", "/usr/bin/rpm", "/usr/bin/zypper"},
	model.Arch:    {"/usr/bin/systemctl", "/usr/bin/mkinitcpio", "/usr/bin/lsinitcpio", "/usr/bin/modprobe", "/usr/bin/pacman"},
	model.TrueNAS: {"/usr/bin/systemctl", "/usr/bin/midclt", "/usr/sbin/update-initramfs", "/usr/sbin/mkinitramfs", "/usr/bin/lsinitramfs", "/usr/sbin/modprobe"},
	model.Unraid:  {"/usr/sbin/modprobe"},
}

var osRelease = map[model.Platform]string{
	model.Proxmox: "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n",
	model.Debian:  "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n",
	model.Fedora:  "PRETTY_NAME=\"Fedora Linux 44 (Server Edition)\"\nID=fedora\n",
	model.SUSE:    "PRETTY_NAME=\"openSUSE Tumbleweed\"\nID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n",
	model.Arch:    "PRETTY_NAME=\"Arch Linux\"\nID=arch\n",
	model.TrueNAS: "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n",
	model.Unraid:  "PRETTY_NAME=\"Unraid OS 7.3 x86_64\"\nID=unraid-os\nID_LIKE=slackware\n",
	model.OtherOS: "PRETTY_NAME=\"Void Linux\"\nID=void\n",
}

// install puts the system on a blank disk.
func (h *Host) install() {
	p, rel, extra := h.Opt.Platform, h.Release(), strings.TrimSpace(h.Opt.Cmdline)
	join := func(s ...string) string {
		return strings.Join(slices.DeleteFunc(s, func(w string) bool { return w == "" }), " ")
	}
	h.Dir("/boot")
	if p == model.Unraid {
		h.Set("/boot/config/go", "#!/bin/bash\n# Start the Management Utility\n/usr/local/sbin/emhttp\n")
		h.Set("/boot/syslinux/syslinux.cfg", "default menu.c32\nmenu title Lime Technology, Inc.\nprompt 0\ntimeout 50\n"+
			"label Unraid OS\n  menu default\n  kernel /bzimage\n  append "+join("initrd=/bzroot", extra)+"\n"+
			"label Unraid OS GUI Mode\n  kernel /bzimage\n  append "+join("initrd=/bzroot,/bzroot-gui", extra)+"\n"+
			"label Unraid OS Safe Mode (no plugins, no GUI)\n  kernel /bzimage\n  append initrd=/bzroot unraidsafemode\n"+
			"label Memtest86+\n  kernel /memtest\n")
		return
	}
	h.Set("/etc/hostname", "homelab\n")
	h.Set("/etc/os-release", osRelease[p])
	for _, t := range tools[p] {
		h.Set(t, "")
	}
	if h.Exists("/usr/bin/apt-cache") {
		h.Dir("/var/lib/apt/lists/partial")
	}
	h.Dir("/etc/systemd/system")
	h.Set("/etc/modules", "# /etc/modules: kernel modules to load at boot time.\n")
	h.Set("/etc/modprobe.d/amd64-microcode-blacklist.conf", "blacklist microcode\n")
	for _, r := range []string{oldRelease, rel} {
		h.Dir("/lib/modules/" + r)
		h.Set("/boot/vmlinuz-"+r, "")
	}
	switch p {
	case model.Proxmox, model.Debian:
		if p == model.Proxmox {
			h.Set("/etc/pve/storage.cfg", "")
			h.Set("/usr/share/perl5/PVE/pvecfg.pm", "package PVE::pvecfg;\n\nsub package {\n    return 'pve-manager';\n}\n\nsub version {\n    return '9.3.2';\n}\n")
		}
		h.Set("/etc/initramfs-tools/modules", "# List of modules that you want to include in your initramfs.\n")
		h.Dir("/etc/initramfs-tools/scripts/init-top")
		h.Dir("/etc/initramfs-tools/hooks")
		h.Set("/etc/default/grub", "# If you change this file, run 'update-grub' afterwards to update\n# /boot/grub/grub.cfg.\n\nGRUB_DEFAULT=0\nGRUB_TIMEOUT=5\nGRUB_DISTRIBUTOR=`( . /etc/os-release && echo ${NAME} )`\nGRUB_CMDLINE_LINUX_DEFAULT=\""+join("quiet", extra)+"\"\nGRUB_CMDLINE_LINUX=\"\"\n")
		h.must("update-grub")
		h.must("update-initramfs", "-u", "-k", "all")
	case model.Fedora:
		line := join("root=UUID=0a1b-2c3d ro rhgb quiet", extra)
		h.Set("/etc/kernel/cmdline", line+"\n")
		for _, r := range []string{oldRelease, rel} {
			h.Set("/boot/loader/entries/4f5e-"+r+".conf", "title Fedora Linux ("+r+") 44\nversion "+r+"\nlinux /vmlinuz-"+r+"\ninitrd /initramfs-"+r+".img\noptions "+line+"\n")
		}
		h.Set("/etc/default/grub", "GRUB_CMDLINE_LINUX=\"rhgb quiet\"\nGRUB_ENABLE_BLSCFG=true\n")
		h.must("dracut", "-f", "--regenerate-all")
	case model.SUSE:
		h.Set("/etc/default/grub", "GRUB_DEFAULT=saved\nGRUB_CMDLINE_LINUX=\"\"\nGRUB_CMDLINE_LINUX_DEFAULT=\""+join("splash=silent quiet", extra)+"\"\n")
		h.must("grub2-mkconfig", "-o", grub2)
		h.must("dracut", "-f", "--regenerate-all")
	case model.Arch:
		h.Set("/boot/loader/entries/arch.conf", "title Arch Linux\nlinux /vmlinuz-linux\ninitrd /initramfs-linux.img\noptions "+join("root=UUID=0a1b-2c3d rw", extra)+"\n")
		h.Set("/etc/mkinitcpio.conf", "MODULES=()\nBINARIES=()\nFILES=()\nHOOKS=(base systemd autodetect microcode modconf kms keyboard sd-vconsole block filesystems fsck)\n")
		h.Dir("/etc/mkinitcpio.conf.d")
		h.Set("/etc/mkinitcpio.d/linux.preset", "ALL_kver=\"/boot/vmlinuz-linux\"\nPRESETS=('default')\ndefault_image=\"/boot/initramfs-linux.img\"\n#default_uki=\"/efi/EFI/Linux/arch-linux.efi\"\n")
		h.must("mkinitcpio", "-P")
	case model.TrueNAS:
		h.Set("/etc/version", "27.0.1\n")
		h.Dir("/mnt/tank")
		h.setNAS(nas{Options: extra})
	}
}

// oldRelease is the previous kernel, still installed as in most hosts.
const oldRelease = "6.17.4-2-old"

func (h *Host) unraidRoot() {
	h.Set("/etc/HOSTNAME", "homelab\n")
	h.Set("/etc/os-release", osRelease[model.Unraid])
	h.Set("/etc/unraid-version", "version=\"7.3.3\"\n")
	h.Dir("/usr/local/sbin")
	for _, t := range tools[model.Unraid] {
		h.Set(t, "")
	}
}

// SystemdBoot turns a Proxmox host into one installed on ZFS: systemd-boot
// starts it from partitions managed by proxmox-boot-tool, and the kernel
// parameters are in /etc/kernel/cmdline. /etc/default/grub is still there and
// means nothing.
func (h *Host) SystemdBoot() {
	h.Drop("/boot/grub")
	h.Set("/etc/kernel/proxmox-boot-uuids", "8357-FBD5\n")
	h.Set("/etc/kernel/cmdline", strings.TrimSpace("root=ZFS=rpool/ROOT/pve-1 boot=zfs "+h.Opt.Cmdline)+"\n")
	h.must("proxmox-boot-tool", "refresh")
	h.Set("/proc/cmdline", h.bootLine()+"\n")
	h.firmware()
	h.Changes()
}

// Dracut turns a Debian host into a recent Ubuntu: dracut instead of
// initramfs-tools, behind the same update-initramfs name.
func (h *Host) Dracut() {
	h.Set("/etc/os-release", "PRETTY_NAME=\"Ubuntu 26.04.1 LTS\"\nID=ubuntu\nID_LIKE=debian\n")
	h.Drop("/etc/initramfs-tools")
	h.Drop("/usr/sbin/mkinitramfs")
	h.Drop("/usr/bin/lsinitramfs")
	h.Set("/usr/sbin/update-initramfs", "#!/bin/sh\nexec dracut -f --regenerate-all\n")
	h.Set("/usr/bin/dracut", "")
	h.Set("/usr/bin/lsinitrd", "")
	h.must("dracut", "-f", "--regenerate-all")
	h.Changes()
}

// ArcService installs the hand-made provisioner that some owners already have.
func (h *Host) ArcService() {
	h.Set("/etc/systemd/system/arc-sriov.service", "[Unit]\nDescription=Arc Pro B50: particiones SR-IOV\nBefore=pve-guests.service\n\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/usr/local/sbin/arc-mode.sh sriov\n\n[Install]\nWantedBy=multi-user.target\n")
	h.Set("/usr/local/sbin/arc-mode.sh", "#!/usr/bin/env bash\nCONF=${ARC_CONF:-/etc/arc-sriov.conf}\nPF=0000:03:00.0\nVFS=()\n. \"$CONF\"\necho \"${#VFS[@]}\" > \"/sys/bus/pci/devices/$PF/sriov_numvfs\"\n")
	h.Set("/etc/arc-sriov.conf", "VFS=(4096:4 4096:4)\n")
	h.must("systemctl", "enable", "arc-sriov.service")
	h.Changes()
}

// commands registers the programs. One that is not installed cannot be run.
func (h *Host) commands() {
	for name, f := range map[string]func(args []string) (host.Result, error){
		"systemctl": h.systemctl, "update-initramfs": h.updateInitramfs, "lsinitramfs": h.listImage,
		"update-grub":    func([]string) (host.Result, error) { return h.updateGrub("/boot/grub/grub.cfg") },
		"grub2-mkconfig": func(args []string) (host.Result, error) { return h.updateGrub(args[len(args)-1]) }, "proxmox-boot-tool": h.bootTool, "dracut": h.dracut, "lsinitrd": h.listImage,
		"mkinitcpio": h.mkinitcpio, "lsinitcpio": h.listImage, "grubby": h.grubby, "midclt": h.midclt, "apt-cache": h.aptCache,
		"rpm": h.rpm, "dnf": h.dnf, "zypper": h.zypper, "pacman": h.pacman,
		"modprobe":   func([]string) (host.Result, error) { return OK("") },
		"restorecon": func([]string) (host.Result, error) { return OK("") },
	} {
		h.Handle(name, func(_ context.Context, c host.Cmd) (host.Result, error) {
			if !host.HasCommand(h, name) {
				return host.Result{Code: 127}, fmt.Errorf("%s: command not found", name)
			}
			return f(c.Args)
		})
	}
	h.Handle("cefiro-gpu-manager", func(_ context.Context, c host.Cmd) (host.Result, error) { // its copy for the boot service
		if !h.Exists(c.Name) {
			return host.Result{Code: 127}, fmt.Errorf("%s: no such file or directory", c.Name)
		}
		return OK("dev\n")
	})
}

// coreutils registers what every system has.
func (h *Host) coreutils() {
	h.Handle("true", func(context.Context, host.Cmd) (host.Result, error) { return OK("") })
	for _, sh := range []string{"sh", "bash"} { // only asked whether a script is well written
		h.Handle(sh, func(context.Context, host.Cmd) (host.Result, error) { return OK("") })
	}
	h.Handle("stat", func(_ context.Context, c host.Cmd) (host.Result, error) { // stat -L -c FORMAT FILE...
		var r host.Result
		for _, p := range c.Args[3:] {
			access := h.Access(p)
			if access == "" {
				r.Code = 1
				r.Stderr += "stat: cannot statx '" + p + "': No such file or directory\n"
				continue
			}
			mode, owner, _ := strings.Cut(access, " ")
			kind := "regular file"
			if _, err := h.ReadDir(p); err == nil {
				kind = "directory"
			} else if strings.HasPrefix(p, "/dev/") {
				kind = "character special file"
			}
			uid, gid, _ := strings.Cut(owner, ":")
			// Nothing here keeps its date: it is all from now.
			r.Stdout += strings.NewReplacer("%Y", strconv.FormatInt(time.Now().Unix(), 10), "%a", mode, "%u", uid, "%g", gid, "%F", kind, "%s", strconv.Itoa(len(h.text(p))), "%n", p).Replace(c.Args[2]) + "\n"
		}
		return r, nil
	})
	h.Handle("chown", func(_ context.Context, c host.Cmd) (host.Result, error) { // chown UID:GID FILE
		mode, _, ok := strings.Cut(h.Access(c.Args[1]), " ")
		if !ok {
			return fail(1, "chown: cannot access '%s': No such file or directory", c.Args[1])
		}
		perm, _ := strconv.ParseUint(mode, 8, 32)
		h.Own(c.Args[1], fs.FileMode(perm), c.Args[0])
		return OK("")
	})
}

func (h *Host) must(name string, args ...string) {
	r, err := h.Run(context.Background(), host.Cmd{Name: name, Args: args})
	if err != nil || r.Code != 0 {
		panic(fmt.Sprintf("sim: %s: %v %s", name, err, r.Stderr))
	}
}

func fail(code int, format string, a ...any) (host.Result, error) {
	return host.Result{Code: code, Stderr: fmt.Sprintf(format, a...) + "\n"}, nil
}

func (h *Host) text(p string) string { b, _ := h.ReadFile(p); return string(b) }

func (h *Host) systemctl(args []string) (host.Result, error) {
	var flags, units []string
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
		} else {
			units = append(units, a)
		}
	}
	const dir = "/etc/systemd/system/"
	state := func(u string) string {
		switch {
		case !h.Exists(dir + u):
			return ""
		case h.Exists(dir + "multi-user.target.wants/" + u):
			return "enabled"
		}
		return "disabled"
	}
	active := func(u string) string {
		if s := strings.TrimSpace(h.text("/run/units/" + u)); s != "" {
			return s
		}
		return "inactive"
	}
	switch args[0] {
	case "daemon-reload":
		return OK("")
	case "enable", "disable":
		for _, u := range units {
			if state(u) == "" {
				return fail(1, "Failed to %s unit: Unit %s does not exist", args[0], u)
			}
			link := dir + "multi-user.target.wants/" + u
			if h.Drop(link); args[0] == "enable" {
				h.Link(link, dir+u)
			}
		}
		return OK("")
	case "is-enabled":
		s := state(units[0])
		if s == "" {
			return fail(4, "not-found")
		}
		return host.Result{Code: map[bool]int{false: 1}[s == "enabled"], Stdout: s + "\n"}, nil
	case "show":
		var out []string
		for _, u := range units {
			load := "loaded"
			if state(u) == "" {
				load = "not-found"
			}
			out = append(out, fmt.Sprintf("Id=%s\nLoadState=%s\nActiveState=%s\nUnitFileState=%s\n", u, load, active(u), state(u)))
		}
		return OK(strings.Join(out, "\n"))
	}
	return fail(1, "Unknown command verb %s.", args[0])
}

// aptCache answers "apt-cache policy PACKAGE..." about the packages that the cards depend
// on. There is a newer one with the files that xe loads into them.
func (h *Host) aptCache(args []string) (host.Result, error) {
	i := slices.Index(args, "policy")
	if i < 0 {
		return fail(100, "E: Invalid operation")
	}
	kernel := h.Opt.Kernel + ".5-1"
	system := map[string][2]string{"firmware-intel-graphics": {"20260810-1", "20261019-1"}, "linux-image-amd64": {kernel, kernel}}
	if h.Opt.Platform == model.Proxmox {
		system = map[string][2]string{"pve-firmware": {"3.18-9", "3.18-10"}, "proxmox-default-kernel": {"2.1.0", "2.1.0"}, "proxmox-kernel-" + h.Opt.Kernel: {kernel, kernel}}
	}
	var out strings.Builder
	for _, name := range args[i+1:] {
		v, known := system[name]
		if !known {
			continue
		}
		fmt.Fprintf(&out, "%s:\n  Installed: %s\n  Candidate: %s\n  Version table:\n", name, v[0], v[1])
		if v[0] != v[1] {
			fmt.Fprintf(&out, "     %s 500\n        500 http://deb.example.org trixie/main amd64 Packages\n *** %s 100\n        100 /var/lib/dpkg/status\n", v[1], v[0])
		} else {
			fmt.Fprintf(&out, " *** %s 500\n        500 http://deb.example.org trixie/main amd64 Packages\n        100 /var/lib/dpkg/status\n", v[0])
		}
	}
	return OK(out.String())
}

// packages are, on the systems without apt, those that the cards depend on: what is installed
// and what there is. As with apt, the files that xe loads have a newer one.
func (h *Host) packages() map[string][2]string {
	kernel := h.Opt.Kernel + ".5-1"
	switch h.Opt.Platform {
	case model.Fedora:
		return map[string][2]string{"intel-gpu-firmware": {"20261019-1.fc44", "20261117-1.fc44"}, "linux-firmware": {"20261019-1.fc44", "20261019-1.fc44"}, "kernel-core": {kernel, kernel}}
	case model.SUSE:
		return map[string][2]string{"kernel-firmware-i915": {"20261019-1.1", "20261117-1.1"}, "kernel-default": {kernel, kernel}}
	}
	return map[string][2]string{"linux-firmware-intel": {"20261019-1", "20261117-1"}, "linux": {kernel, kernel}}
}

// installed answers "rpm -q --qf FORMAT NAME..." and "pacman -Q NAME...".
func (h *Host) installed(names []string) (host.Result, error) {
	var r host.Result
	for _, n := range names {
		if v, ok := h.packages()[n]; ok {
			r.Stdout += n + " " + v[0] + "\n"
		} else {
			r.Stderr += "package " + n + " is not installed\n"
			r.Code = 1
		}
	}
	return r, nil
}

func (h *Host) rpm(args []string) (host.Result, error) { return h.installed(args[3:]) }

// dnf answers "dnf -q -C check-update NAME...".
func (h *Host) dnf(args []string) (host.Result, error) {
	var r host.Result
	for _, n := range args[3:] {
		if v := h.packages()[n]; v[0] != v[1] {
			r.Stdout += fmt.Sprintf("%-40s %-28s updates\n", n+".noarch", v[1])
			r.Code = 100
		}
	}
	return r, nil
}

// zypper answers "zypper --xmlout list-updates".
func (h *Host) zypper([]string) (host.Result, error) {
	out := "<?xml version='1.0'?>\n<stream>\n<update-status version=\"0.6\">\n<update-list>\n"
	for n, v := range h.packages() {
		if v[0] != v[1] {
			out += fmt.Sprintf("<update kind=\"package\" name=%q edition=%q arch=\"noarch\" edition-old=%q ><summary>Files</summary></update>\n", n, v[1], v[0])
		}
	}
	return OK(out + "</update-list>\n</update-status>\n</stream>\n")
}

// pacman answers "pacman -Q NAME..." and "pacman -Qu NAME...".
func (h *Host) pacman(args []string) (host.Result, error) {
	if args[0] == "-Q" {
		return h.installed(args[1:])
	}
	r := host.Result{Code: 1}
	for _, n := range args[1:] {
		if v := h.packages()[n]; v[0] != v[1] {
			r.Stdout += n + " " + v[0] + " -> " + v[1] + "\n"
			r.Code = 0
		}
	}
	return r, nil
}

// image is an initramfs: its files and what they hold.
type image map[string]string

func (h *Host) save(p string, i image) {
	b, _ := json.Marshal(i)
	h.Set(p, string(b))
}

func (h *Host) load(p string) image {
	i := image{}
	_ = json.Unmarshal([]byte(h.text(p)), &i)
	return i
}

func (h *Host) listImage(args []string) (host.Result, error) {
	p := args[len(args)-1]
	if !h.Exists(p) {
		return fail(1, "cannot open %s", p)
	}
	names := []string{}
	for n := range h.load(p) {
		names = append(names, n)
	}
	slices.Sort(names)
	return OK(strings.Join(names, "\n") + "\n")
}

// copyDir puts the files of a directory in the image.
func (h *Host) copyDir(i image, from, to string) {
	for _, p := range host.Glob(h, from, "*") {
		i[to+path.Base(p)] = h.text(p)
	}
}

func (i image) module(rel string, names ...string) {
	for _, n := range names {
		i["usr/lib/modules/"+rel+"/kernel/"+strings.ReplaceAll(n, "_", "-")+".ko.zst"] = ""
	}
}

func (i image) hasModule(name string) bool {
	for n := range i {
		if strings.HasSuffix(n, "/"+strings.ReplaceAll(name, "_", "-")+".ko.zst") {
			return true
		}
	}
	return false
}

// words are the lines of a file that are not comments, split.
func words(text string) [][]string {
	var out [][]string
	for l := range strings.Lines(text) {
		if f := strings.Fields(l); len(f) > 0 && !strings.HasPrefix(f[0], "#") {
			out = append(out, f)
		}
	}
	return out
}

func (h *Host) updateInitramfs(args []string) (host.Result, error) {
	if h.Exists("/usr/bin/dracut") {
		return h.dracut(nil)
	}
	var out strings.Builder
	for _, m := range host.Glob(h, "/lib/modules", "*") {
		rel := path.Base(m)
		i := image{"init": "", "usr/bin/kmod": "", "scripts/init-top/udev": ""}
		h.copyDir(i, "/etc/initramfs-tools/scripts/init-top", "scripts/init-top/")
		order := []string{}
		for n, body := range i {
			if s, ok := strings.CutPrefix(n, "scripts/init-top/"); ok {
				if order = append(order, s); s != "udev" && !strings.Contains(body, "prereqs)") {
					return fail(1, "E: %s was executed while the image was being built", n)
				}
			}
		}
		slices.Sort(order) // as tsort leaves scripts that do not depend on each other
		i["scripts/init-top/ORDER"] = strings.Join(order, "\n")
		h.copyDir(i, "/etc/modprobe.d", "etc/modprobe.d/")
		for _, w := range words(h.text("/etc/initramfs-tools/modules")) {
			i.module(rel, w[0])
			i["conf/modules"] += w[0] + "\n"
		}
		for _, p := range host.Glob(h, "/etc/initramfs-tools/hooks", "*") {
			for _, w := range words(h.text(p)) {
				if w[0] == "manual_add_modules" {
					i.module(rel, w[1:]...)
				}
			}
		}
		h.save("/boot/initrd.img-"+rel, i)
		fmt.Fprintf(&out, "update-initramfs: Generating /boot/initrd.img-%s\n", rel)
	}
	if h.Exists("/etc/kernel/proxmox-boot-uuids") {
		r, err := h.bootTool([]string{"refresh"})
		out.WriteString(r.Stdout)
		if err != nil || r.Code != 0 {
			return r, err
		}
	}
	return OK(out.String())
}

var (
	instHook = regexp.MustCompile(`inst_hook (\S+) (\d+) "\$moddir/([^"]+)"`)
	instMods = regexp.MustCompile(`instmods ([\w -]+)`)
)

func (h *Host) dracut([]string) (host.Result, error) {
	for _, m := range host.Glob(h, "/lib/modules", "*") {
		rel := path.Base(m)
		i := image{"init": ""}
		i.module(rel, "xe") // plymouth brings the graphics drivers in
		h.copyDir(i, "/etc/modprobe.d", "etc/modprobe.d/")
		for _, d := range host.Glob(h, "/usr/lib/dracut/modules.d", "*") {
			setup := h.text(d + "/module-setup.sh")
			for _, k := range instHook.FindAllStringSubmatch(setup, -1) {
				i["usr/lib/dracut/hooks/"+k[1]+"/"+k[2]+"-"+k[3]] = h.text(d + "/" + k[3])
			}
			for _, k := range instMods.FindAllStringSubmatch(setup, -1) {
				i.module(rel, strings.Fields(k[1])...)
			}
		}
		name := "/boot/initramfs-" + rel + ".img"
		switch h.Opt.Platform {
		case model.Debian:
			name = "/boot/initrd.img-" + rel
		case model.SUSE:
			name = "/boot/initrd-" + rel
		}
		h.save(name, i)
	}
	return OK("")
}

var bashList = regexp.MustCompile(`(?m)^(MODULES|FILES)\+?=\(([^)]*)\)`)

func (h *Host) mkinitcpio(args []string) (host.Result, error) {
	if len(args) != 1 || args[0] != "-P" {
		return fail(1, "mkinitcpio: only -P is simulated")
	}
	i := image{"init": ""}
	i.module("linux", "xe") // the kms hook
	h.copyDir(i, "/etc/modprobe.d", "etc/modprobe.d/")
	conf := h.text("/etc/mkinitcpio.conf")
	for _, p := range host.Glob(h, "/etc/mkinitcpio.conf.d", "*.conf") {
		conf += h.text(p)
	}
	for _, k := range bashList.FindAllStringSubmatch(conf, -1) {
		for _, w := range strings.Fields(k[2]) {
			if k[1] == "MODULES" {
				i.module("linux", w)
				i["conf/modules"] += w + "\n"
				continue
			}
			if !h.Exists(w) {
				return fail(1, "==> ERROR: file not found: `%s'", w)
			}
			i[strings.TrimPrefix(w, "/")] = h.text(w)
		}
	}
	h.save("/boot/initramfs-linux.img", i)
	return OK("==> Image generation successful\n")
}

var (
	assignment = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_]\w*)(\+?)=`)
	expansion  = regexp.MustCompile(`\$\{?(\w+)\}?`)
)

// shell evaluates the assignments of a file such as /etc/default/grub, on top of
// the variables already set.
func shell(text string, vars map[string]string) error {
	for text != "" {
		m, i := assignment.FindStringSubmatch(text), 0
		if m != nil {
			i = len(m[0])
		}
		var val strings.Builder
		quote, ended := byte(0), false
	statement:
		for ; i < len(text); i++ {
			c := text[i]
			switch {
			case c == '\\' && quote != '\'' && i+1 < len(text):
				i++
				if quote == '"' && strings.IndexByte("$`\"\\\n", text[i]) < 0 {
					val.WriteByte(c)
				}
				if text[i] != '\n' && !ended {
					val.WriteByte(text[i])
				}
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && strings.IndexByte("\"'`", c) >= 0:
				quote = c
			case quote == 0 && c == '\n':
				i++
				break statement
			case quote == 0 && c == '#' && (i == 0 || strings.IndexByte(" \t\n", text[i-1]) >= 0):
				for i+1 < len(text) && text[i+1] != '\n' {
					i++
				}
			case quote == 0 && (c == ' ' || c == '\t'):
				ended = true
			case !ended:
				val.WriteByte(c)
			}
		}
		if quote != 0 {
			return errors.New("Syntax error: Unterminated quoted string")
		}
		if m != nil {
			v := expansion.ReplaceAllStringFunc(val.String(), func(s string) string { return vars[expansion.FindStringSubmatch(s)[1]] })
			if m[2] == "+" {
				v = vars[m[1]] + v
			}
			vars[m[1]] = v
		}
		text = text[i:]
	}
	return nil
}

// grub2 is the menu of GRUB where the package is called that.
const grub2 = "/boot/grub2/grub.cfg"

func (h *Host) updateGrub(menu string) (host.Result, error) {
	vars := map[string]string{}
	for _, p := range append([]string{"/etc/default/grub"}, host.Glob(h, "/etc/default/grub.d", "*.cfg")...) {
		if err := shell(h.text(p), vars); err != nil {
			return fail(2, "/usr/sbin/grub-mkconfig: %s: %v", p, err)
		}
	}
	line := strings.Join(strings.Fields(vars["GRUB_CMDLINE_LINUX"]+" "+vars["GRUB_CMDLINE_LINUX_DEFAULT"]), " ")
	var b strings.Builder
	b.WriteString("### BEGIN /etc/grub.d/10_linux ###\n")
	for _, r := range []string{h.Release(), oldRelease} {
		fmt.Fprintf(&b, "menuentry 'GNU/Linux, with Linux %s' {\n\tlinux\t/boot/vmlinuz-%s root=/dev/mapper/pve-root ro  %s\n\tinitrd\t/boot/initrd.img-%s\n}\n", r, r, line, r)
	}
	h.Set(menu, b.String())
	return host.Result{Stderr: "Generating grub configuration file ...\ndone\n"}, nil
}

func (h *Host) bootTool(args []string) (host.Result, error) {
	if !h.Exists("/etc/kernel/proxmox-boot-uuids") {
		return fail(2, "E: /etc/kernel/proxmox-boot-uuids does not exist.")
	}
	switch args[0] {
	case "status":
		return OK("System currently booted with uefi\n8357-FBD5 is configured with: uefi (versions: " + h.Release() + ")\n")
	case "refresh":
		rel := h.Release()
		h.Set(esp+"/loader/entries/proxmox-"+rel+".conf", "title Proxmox Virtual Environment\nversion "+rel+"\noptions "+strings.TrimSuffix(h.text("/etc/kernel/cmdline"), "\n")+"\n")
		h.Set(esp+"/EFI/proxmox/"+rel+"/initrd.img-"+rel, h.text("/boot/initrd.img-"+rel))
		return OK("Copying and configuring kernels on /dev/disk/by-uuid/8357-FBD5\n")
	}
	return fail(1, "E: unknown command")
}

func (h *Host) grubby(args []string) (host.Result, error) {
	var add, remove []string
	info := false
	for _, a := range args {
		k, v, _ := strings.Cut(a, "=")
		switch k {
		case "--args":
			add = strings.Fields(v)
		case "--remove-args":
			remove = strings.Fields(v)
		case "--info":
			info = true
		}
	}
	// As the real one: adding a parameter replaces every other value of it.
	edit := func(line string) string {
		f := slices.DeleteFunc(strings.Fields(line), func(t string) bool {
			k, _, _ := strings.Cut(t, "=")
			return slices.Contains(remove, t) || slices.ContainsFunc(add, func(a string) bool { n, _, _ := strings.Cut(a, "="); return n == k })
		})
		return strings.Join(append(f, add...), " ")
	}
	var out strings.Builder
	for _, p := range host.Glob(h, "/boot/loader/entries", "*.conf") {
		lines := strings.Split(h.text(p), "\n")
		for i, l := range lines {
			if o, ok := strings.CutPrefix(l, "options "); ok {
				lines[i] = "options " + edit(o)
				fmt.Fprintf(&out, "args=\"%s\"\n", edit(o))
			}
		}
		h.Set(p, strings.Join(lines, "\n"))
	}
	if info {
		return OK(out.String())
	}
	h.Set("/etc/kernel/cmdline", edit(h.text("/etc/kernel/cmdline"))+"\n")
	return OK("")
}

// nas is the part of TrueNAS's database that matters here.
type nas struct {
	Options  string           `json:"kernel_extra_options"`
	Isolated []string         `json:"isolated_gpu_pci_ids"`
	Scripts  []map[string]any `json:"scripts"`
	Last     int              `json:"last"`
}

const nasDB = "/data/freenas-v1.db"

func (h *Host) nas() nas {
	var n nas
	_ = json.Unmarshal([]byte(h.text(nasDB)), &n)
	return n
}

func (h *Host) setNAS(n nas) { b, _ := json.Marshal(n); h.Set(nasDB, string(b)) }

func (h *Host) midclt(args []string) (host.Result, error) {
	if len(args) < 2 || args[0] != "call" {
		return fail(2, "usage: midclt call method [args]")
	}
	n := h.nas()
	arg := func(i int, v any) error {
		if len(args) < 3+i {
			return errors.New("missing argument")
		}
		return json.Unmarshal([]byte(args[2+i]), v)
	}
	reply := func(v any) (host.Result, error) {
		b, err := json.Marshal(v)
		if err != nil {
			return fail(1, "%v", err)
		}
		return OK(string(b) + "\n")
	}
	gpus := map[string]any{}
	console := true
	for _, c := range h.Cards {
		gpus["Intel Corporation Battlemage ["+c.BDF+"]"] = map[string]any{"pci_slot": c.BDF, "uses_system_critical_devices": false, "critical_reason": nil}
		console = console && !c.Opt.BootVGA
	}
	if console {
		gpus["ASPEED Graphics Family [0000:c4:00.0]"] = map[string]any{"pci_slot": "0000:c4:00.0", "uses_system_critical_devices": false, "critical_reason": nil}
	}
	config := func() any {
		return map[string]any{"id": 1, "kernel_extra_options": n.Options, "isolated_gpu_pci_ids": append([]string{}, n.Isolated...)}
	}
	switch args[1] {
	case "system.advanced.config":
		return reply(config())
	case "system.advanced.get_gpu_pci_choices":
		return reply(gpus)
	case "system.advanced.update":
		var in struct {
			Options *string `json:"kernel_extra_options"`
		}
		if err := arg(0, &in); err != nil {
			return fail(1, "%v", err)
		}
		if in.Options != nil {
			if strings.ContainsAny(*in.Options, "\n\"") {
				return fail(1, "[EINVAL] kernel_extra_options: invalid character and not allowed")
			}
			n.Options = *in.Options
		}
		h.setNAS(n)
		return reply(config())
	case "system.advanced.update_gpu_pci_ids":
		var ids []string
		if err := arg(0, &ids); err != nil {
			return fail(1, "%v", err)
		}
		if len(ids) > 0 && len(ids) >= len(gpus) {
			return fail(1, "[EINVAL] gpu_settings.isolated_gpu_pci_ids: A minimum of 1 GPU is required for the host to ensure it functions as desired.")
		}
		n.Isolated = ids
		h.setNAS(n)
		return reply(nil)
	case "initshutdownscript.query":
		return reply(append([]map[string]any{}, n.Scripts...))
	case "initshutdownscript.create":
		s := map[string]any{}
		if err := arg(0, &s); err != nil {
			return fail(1, "%v", err)
		}
		n.Last++
		s["id"] = n.Last
		n.Scripts = append(n.Scripts, s)
		h.setNAS(n)
		return reply(s)
	case "initshutdownscript.update", "initshutdownscript.delete":
		var id int
		if err := arg(0, &id); err != nil {
			return fail(1, "%v", err)
		}
		k := slices.IndexFunc(n.Scripts, func(s map[string]any) bool { return fmt.Sprint(s["id"]) == strconv.Itoa(id) })
		if k < 0 {
			return fail(1, "[ENOENT] script %d does not exist", id)
		}
		if strings.HasSuffix(args[1], "delete") {
			n.Scripts = slices.Delete(n.Scripts, k, k+1)
			h.setNAS(n)
			return reply(true)
		}
		if err := arg(1, &n.Scripts[k]); err != nil {
			return fail(1, "%v", err)
		}
		h.setNAS(n)
		return reply(n.Scripts[k])
	}
	if strings.HasSuffix(args[1], ".query") {
		return OK("[]\n")
	}
	return fail(1, "[ENOMETHOD] Method %q not found", args[1])
}

// bootLine is the command line the bootloader passes to the kernel.
func (h *Host) bootLine() string {
	option := func(p string) string {
		for l := range strings.Lines(h.text(p)) {
			if o, ok := strings.CutPrefix(l, "options "); ok {
				return strings.TrimSpace(o)
			}
		}
		return ""
	}
	rel := h.Release()
	switch {
	case h.Opt.Platform == model.Unraid:
		inDefault := false
		for _, w := range words(h.text("/boot/syslinux/syslinux.cfg")) {
			switch {
			case w[0] == "label":
				inDefault = false
			case w[0] == "menu" && w[1] == "default":
				inDefault = true
			case w[0] == "append" && inDefault:
				return "BOOT_IMAGE=/bzimage " + strings.Join(w[1:], " ")
			}
		}
	case h.Opt.Platform == model.TrueNAS:
		return strings.TrimSpace("BOOT_IMAGE=/ROOT/27.0.1@/boot/vmlinuz-" + rel + " root=ZFS=boot-pool/ROOT/27.0.1 ro intel_iommu=on amd_iommu=on iommu=pt " + h.nas().Options)
	case h.Exists(esp):
		return "initrd=\\EFI\\proxmox\\" + rel + "\\initrd.img-" + rel + " " + option(esp+"/loader/entries/proxmox-"+rel+".conf")
	case h.Opt.Platform == model.Arch:
		return "initrd=\\initramfs-linux.img " + option("/boot/loader/entries/arch.conf")
	case h.Opt.Platform == model.Fedora:
		return "BOOT_IMAGE=(hd0,gpt2)/vmlinuz-" + rel + " " + option("/boot/loader/entries/4f5e-"+rel+".conf")
	}
	for _, w := range words(h.text("/boot/grub/grub.cfg") + h.text(grub2)) {
		if w[0] == "linux" {
			return "BOOT_IMAGE=" + strings.Join(w[1:], " ")
		}
	}
	return "root=/dev/sda1 ro"
}

// bootImage is the initramfs that the next start loads.
func (h *Host) bootImage() image {
	rel := h.Release()
	for _, p := range []string{esp + "/EFI/proxmox/" + rel + "/initrd.img-" + rel, "/boot/initrd.img-" + rel, "/boot/initramfs-" + rel + ".img", "/boot/initrd-" + rel, "/boot/initramfs-linux.img"} {
		if h.Exists(p) {
			return h.load(p)
		}
	}
	return image{}
}

// setting finds a kernel parameter or a module option: "xe", "force_probe".
func (h *Host) setting(line string, conf [][]string, module, option string) string {
	out := ""
	for _, t := range strings.Fields(line) {
		if k, v, _ := strings.Cut(t, "="); norm(k) == norm(module+"."+option) {
			out = v
		}
	}
	for _, w := range conf {
		if len(w) > 2 && w[0] == "options" && norm(w[1]) == norm(module) {
			for _, o := range w[2:] {
				if k, v, _ := strings.Cut(o, "="); norm(k) == option {
					out = v
				}
			}
		}
	}
	return out
}

// norm makes names comparable: the kernel takes "-" and "_" as the same.
func norm(s string) string { return strings.ReplaceAll(s, "-", "_") }

var wantLine = regexp.MustCompile(`(?m)^\s*want (\S+) (\S+) (\S+)`)

// BootOverride is the driver_override that the next start will give to a card
// or to its audio device, "" when none.
func (h *Host) BootOverride(bdf string) string {
	ids := ""
	for _, c := range h.Cards {
		switch bdf {
		case c.BDF:
			ids = fmt.Sprintf("0x8086:0x%s:0x%s:0x%s", c.Opt.Device, c.Opt.SubVendor, c.Opt.SubDevice)
		case fmt.Sprintf("0000:%02x:00.0", c.Opt.Bus+1):
			ids = "0x8086:0xe2f7"
		}
	}
	line, i := h.bootLine(), h.bootImage()
	var scripts []string
	switch h.Opt.Platform {
	case model.TrueNAS:
		if slices.Contains(h.nas().Isolated, bdf) {
			return "vfio-pci"
		}
	case model.Unraid:
		for l := range strings.Lines(h.text("/boot/config/vfio-pci.cfg")) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "BIND="); ok && strings.Contains(v, bdf) {
				return "vfio-pci"
			}
		}
	}
	for _, s := range strings.Fields(i["scripts/init-top/ORDER"]) {
		if s == "udev" {
			break // later scripts find the card already taken
		}
		scripts = append(scripts, i["scripts/init-top/"+s])
	}
	for n, body := range i {
		if strings.Contains(n, "/hooks/pre-udev/") {
			scripts = append(scripts, body)
		}
		for _, w := range words(body) {
			if strings.HasPrefix(n, "etc/modprobe.d/") && len(w) > 2 && w[0] == "install" && w[1] == "xe" {
				scripts = append(scripts, i[strings.Trim(w[2], "/;")])
			}
		}
	}
	for _, s := range scripts {
		// The kernel takes "-" and "_" as the same; a script, only if it is written that way.
		if strings.Contains(s, `" cefiro"[-_]"gpu"[-_]"manager.off=1 "`) && slices.Contains(strings.Fields(norm(line)), "cefiro_gpu_manager.off=1") {
			continue
		}
		for _, m := range wantLine.FindAllStringSubmatch(s, -1) {
			if m[1] == bdf && ids != "" && strings.HasPrefix(ids, m[2]) {
				return m[3]
			}
		}
	}
	return strings.TrimSpace(h.text("/etc/driverctl.d/" + bdf))
}

// bootDriver is what the boot scripts left on disk make of a card. The caller
// holds the card's lock.
func (h *Host) bootDriver(c *Card) (driver, override string) {
	line, i := h.bootLine(), h.bootImage()
	var conf [][]string
	early := "" // modules loaded before the drivers of the devices
	for n, body := range i {
		if strings.HasPrefix(n, "etc/modprobe.d/") {
			conf = append(conf, words(body)...)
		}
	}
	early += i["conf/modules"]
	for _, d := range []string{"/etc/modules-load.d", "/etc/modprobe.d"} {
		for _, p := range host.Glob(h, d, "*.conf") {
			if d == "/etc/modprobe.d" {
				conf = append(conf, words(h.text(p))...)
			} else {
				early += h.text(p)
			}
		}
	}
	early = strings.ReplaceAll(early+h.text("/etc/modules"), "_", "-")

	blocked := strings.Contains(h.setting(line, conf, "xe", "force_probe"), "!"+c.Opt.Device) || slices.Contains(strings.Fields(line), "nomodeset") ||
		strings.Contains(h.setting(line, nil, "modprobe", "blacklist"), "xe") || strings.Contains(" "+line, " module_blacklist=xe")
	softdep := false
	for _, w := range conf {
		blocked = blocked || len(w) > 1 && w[0] == "blacklist" && w[1] == "xe"
		softdep = softdep || len(w) > 3 && w[0] == "softdep" && w[1] == "xe"
	}
	vfio := softdep || strings.Contains(early, "vfio-pci")

	switch o := h.BootOverride(c.BDF); {
	case o == "vfio-pci":
		if vfio || i.hasModule("vfio-pci") || h.Opt.Platform == model.TrueNAS || h.Opt.Platform == model.Unraid {
			return "vfio-pci", o
		}
		return "", o
	case o != "":
		return "", o
	case vfio && strings.Contains(h.setting(line, conf, "vfio_pci", "ids"), "8086:"+c.Opt.Device):
		return "vfio-pci", ""
	case blocked:
		return "", ""
	}
	return "xe", ""
}
