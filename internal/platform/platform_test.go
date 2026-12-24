package platform

import (
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
)

// What each system offers for a kernel that it may lack.
func TestNewerKernel(t *testing.T) {
	system := func(p model.Platform, release string) *sim.Host {
		h := sim.New(sim.Options{Platform: p})
		if release != "" {
			h.Set("/etc/os-release", release)
		}
		return h
	}
	pve := func(v, codename string) *sim.Host {
		h := system(model.Proxmox, "PRETTY_NAME=\"Debian GNU/Linux\"\nID=debian\nVERSION_CODENAME="+codename+"\n")
		h.Set("/usr/share/perl5/PVE/pvecfg.pm", "sub version {\n    return '"+v+"';\n}\n")
		return h
	}
	unread := pve("9.1.2", "bookworm")
	unread.Remove("/usr/share/perl5/PVE/pvecfg.pm")
	fixed := system(model.SUSE, "")
	fixed.Set("/usr/sbin/transactional-update", "")
	for name, c := range map[string]struct {
		h            *sim.Host
		major, minor int
		says         string
		command      string // the last one
	}{
		"Proxmox 9":                 {pve("9.1.2", "trixie"), 6, 17, "normal updates", "apt install proxmox-default-kernel"},
		"Proxmox 9, fan":            {pve("9.1.2", "trixie"), 7, 5, "February 2027", ""},
		"Proxmox 8":                 {pve("8.4.14", "bookworm"), 6, 17, "move to Proxmox VE 9", ""},
		"Proxmox 8, for the B50":    {pve("8.4.14", "bookworm"), 6, 12, "Adjusting the power will take Proxmox VE 9", "apt install proxmox-kernel-6.14"},
		"Proxmox 7":                 {pve("7.4.1", "bullseye"), 6, 12, "move to Proxmox VE 9", ""},
		"Proxmox 8, version unread": {unread, 6, 17, "move to Proxmox VE 9", ""},
		"TrueNAS":                   {system(model.TrueNAS, ""), 6, 17, "Early Adopter", ""},
		"TrueNAS, to know the B50":  {system(model.TrueNAS, ""), 6, 12, "25.10", ""},
		"Unraid":                    {system(model.Unraid, ""), 6, 18, "Update OS", ""},
		"Debian 12":                 {system(model.Debian, "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\nVERSION_CODENAME=bookworm\n"), 6, 17, "takes a newer one", ""},
		"Debian 13":                 {system(model.Debian, "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_CODENAME=trixie\n"), 6, 17, "trixie-backports", "apt install -t trixie-backports linux-image-amd64 firmware-intel-graphics"},
		"Ubuntu 24.04":              {system(model.Debian, "PRETTY_NAME=\"Ubuntu 24.04.4 LTS\"\nID=ubuntu\nID_LIKE=debian\nVERSION_CODENAME=noble\n"), 6, 17, "newer one apart", "apt install --install-recommends linux-generic-hwe-24.04"},
		"Fedora":                    {system(model.Fedora, "PRETTY_NAME=\"Fedora Linux 43\"\nID=fedora\n"), 6, 18, "normal updates", "dnf upgrade --refresh"},
		"RHEL":                      {system(model.Fedora, "PRETTY_NAME=\"Red Hat Enterprise Linux 10\"\nID=rhel\n"), 6, 17, "add newer drivers", "dnf upgrade --refresh"},
		"RHEL, fan":                 {system(model.Fedora, "PRETTY_NAME=\"Red Hat Enterprise Linux 10\"\nID=rhel\n"), 7, 5, "February 2027", ""},
		"RHEL 9, for the B50":       {system(model.Fedora, "PRETTY_NAME=\"AlmaLinux 9.9\"\nID=almalinux\nID_LIKE=\"rhel centos fedora\"\n"), 6, 12, "versions 9.9 and 10.3", "dnf upgrade --refresh"},
		"Tumbleweed":                {system(model.SUSE, ""), 6, 18, "normal updates", "zypper dup"},
		"Tumbleweed, fan":           {system(model.SUSE, ""), 7, 5, "February 2027", ""},
		"Leap 16":                   {system(model.SUSE, leap), 6, 17, "stay on Linux 6.12", ""},
		"Leap 16, fan":              {system(model.SUSE, leap), 7, 5, "February 2027", ""},
		"Leap 15, for the B50":      {system(model.SUSE, leap), 6, 12, "version 16", ""},
		"MicroOS":                   {fixed, 6, 18, "your system's tools", ""},
		"Ubuntu 26.04":              {system(model.Debian, noble26), 7, 0, "normal updates", "apt install linux-generic"},
		"EndeavourOS":               {system(model.Arch, "PRETTY_NAME=EndeavourOS\nID=endeavouros\nID_LIKE=arch\n"), 6, 18, "normal updates", "pacman -Syu"},
		"Manjaro":                   {system(model.Arch, "PRETTY_NAME=\"Manjaro Linux\"\nID=manjaro\nID_LIKE=arch\n"), 6, 18, "your system's tools", ""},
	} {
		how, why, commands := NewerKernel(c.h, c.major, c.minor)
		last := ""
		if len(commands) > 0 {
			last = commands[len(commands)-1]
		}
		if !strings.Contains(how.EN+why.EN, c.says) || last != c.command || how.ES == "" || strings.Contains(how.ES+how.EN, "%!") {
			t.Errorf("%s: %q %q", name, how.EN, commands)
		}
	}
}

func TestTooOld(t *testing.T) {
	h := sim.New(sim.Options{})
	for _, c := range []struct {
		device, kernel string
		old            bool
	}{
		{"e212", "6.8.12-9-pve", true}, {"e212", "6.12.41+deb13-amd64", false}, {"e211", "6.12.41+deb13-amd64", true}, {"e211", "6.15.0", false},
		{"e223", "6.16.3", true}, {"e223", "7.0.14-1-pve", false}, {"ffff", "5.4.0", false}, {"e212", "", false},
	} {
		h.Set("/proc/sys/kernel/osrelease", c.kernel+"\n")
		if _, _, old := TooOld(h, c.device); old != c.old {
			t.Errorf("%s on %q: %t", c.device, c.kernel, old)
		}
		if why, fix := Older(h, c.device); why.Empty() == c.old || fix.Empty() == c.old || strings.Contains(fix.EN, "&&") {
			t.Errorf("%s on %q: %q %q", c.device, c.kernel, why.EN, fix.EN)
		}
	}
}

// Red Hat keeps the number of its kernel and puts newer drivers in it.
func TestBackportedDriver(t *testing.T) {
	const r = "5.14.0-741.el9.x86_64"
	h := sim.New(sim.Options{Platform: model.Fedora})
	h.Set("/proc/sys/kernel/osrelease", r+"\n")
	for alias, old := range map[string]bool{
		"alias pci:v00008086d0000E212sv*sd*bc03sc*i* xe\n": false, "alias pci:v00008086d0000E20Bsv*sd*bc03sc*i* xe\n": true, "alias pci:v00008086d0000E212sv*sd*bc03sc*i* other\n": true, "": true,
	} {
		h.Set("/lib/modules/"+r+"/modules.alias", "alias a b\n"+alias)
		if _, _, got := TooOld(h, "e212"); got != old {
			t.Errorf("%q: %t", alias, got)
		}
	}
}

// Linux 6.11 lists the first cards, but its xe only takes them with force_probe.
func TestListedButNotTaken(t *testing.T) {
	h := sim.New(sim.Options{})
	for r, old := range map[string]bool{"6.11.0-29-generic": true, "6.10.3": true, "6.4.0-150700.53-default": false} {
		h.Set("/proc/sys/kernel/osrelease", r+"\n")
		h.Set("/lib/modules/"+r+"/modules.alias", "alias pci:v00008086d0000E212sv*sd*bc03sc*i* xe\n")
		if _, _, got := TooOld(h, "e212"); got != old {
			t.Errorf("%s: %t", r, got)
		}
	}
}

func TestDetect(t *testing.T) {
	for id, want := range map[string]model.Platform{
		"ID=\"sles\"\nID_LIKE=\"suse opensuse\"\n": model.SUSE, "ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n": model.SUSE, "ID=\"opensuse-tumbleweed\"\nID_LIKE=\"opensuse suse\"\n": model.SUSE,
		"ID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n": model.Fedora, "ID=\"centos\"\nID_LIKE=\"rhel fedora\"\n": model.Fedora, "ID=\"rhel\"\nID_LIKE=\"fedora\"\n": model.Fedora, "ID=fedora\n": model.Fedora,
		"ID=ubuntu\nID_LIKE=debian\n": model.Debian, "ID=debian\n": model.Debian, "ID=cachyos\nID_LIKE=arch\n": model.Arch, "ID=void\n": model.OtherOS,
	} {
		h := sim.New(sim.Options{Platform: model.OtherOS})
		h.Set("/etc/os-release", "PRETTY_NAME=\"X 1\"\n"+id)
		if p, name := Detect(h); p != want || name != "X 1" {
			t.Errorf("%q: %s %q", id, p, name)
		}
	}
}

func TestFwupd(t *testing.T) {
	for _, c := range []struct {
		p         model.Platform
		installed bool
		want      string
	}{{model.TrueNAS, false, "USB"}, {model.Unraid, false, "USB"}, {model.Debian, false, "instálalo"}, {model.Proxmox, true, ""}} {
		if got := Fwupd(c.p, c.installed); !strings.Contains(got.ES, c.want) || got.Empty() != (c.want == "") {
			t.Errorf("%s: %q", c.p, got.ES)
		}
	}
}
