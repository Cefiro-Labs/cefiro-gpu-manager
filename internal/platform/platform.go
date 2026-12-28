// Package platform tells which system the host runs, and how its own tools do
// what Cefiro leaves to the person. Everything else in Cefiro speaks of virtual
// machines in general: what only holds for one hypervisor is said only there.
package platform

import (
	"regexp"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

var (
	pveVersion = regexp.MustCompile(`(?s)sub version\b[^}]*?return '([\w.~-]+)'`)
	osField    = regexp.MustCompile(`(?m)^(\w+)=["']?([^"'\n]*)["']?$`)
)

func debianKernel(h host.Host) string {
	r, _ := Kernel(h, 0, 0)
	if strings.Contains(r, "arm64") || strings.Contains(r, "aarch64") {
		return "linux-image-arm64"
	}
	return "linux-image-amd64"
}

// compareVer compares version strings numerically by digit runs.
func compareVer(a, b string) int {
	for i, j := 0, 0; i < len(a) || j < len(b); {
		da := i < len(a) && a[i] >= '0' && a[i] <= '9'
		db := j < len(b) && b[j] >= '0' && b[j] <= '9'
		if da && db {
			i0, j0 := i, j
			for i < len(a) && a[i] >= '0' && a[i] <= '9' {
				i++
			}
			for j < len(b) && b[j] >= '0' && b[j] <= '9' {
				j++
			}
			na, _ := strconv.Atoi(a[i0:i])
			nb, _ := strconv.Atoi(b[j0:j])
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			continue
		}
		if i >= len(a) {
			return -1
		}
		if j >= len(b) {
			return 1
		}
		if a[i] != b[j] {
			if a[i] < b[j] {
				return -1
			}
			return 1
		}
		i++
		j++
	}
	return 0
}

func text(h host.Host, p string) string { b, _ := h.ReadFile(p); return string(b) }

// Detect returns the platform and its name with the version.
func Detect(h host.Host) (model.Platform, string) {
	f := map[string]string{}
	for _, m := range osField.FindAllStringSubmatch(text(h, "/etc/os-release"), -1) {
		f[m[1]] = m[2]
	}
	name := f["PRETTY_NAME"]
	like := " " + f["ID"] + " " + f["ID_LIKE"] + " "
	is := func(ids ...string) bool {
		for _, id := range ids {
			if strings.Contains(like, " "+id+" ") {
				return true
			}
		}
		return false
	}
	switch {
	case h.Exists("/usr/bin/pveversion"):
		if m := pveVersion.FindStringSubmatch(text(h, "/usr/share/perl5/PVE/pvecfg.pm")); m != nil {
			return model.Proxmox, "Proxmox VE " + m[1]
		}
		return model.Proxmox, "Proxmox VE (" + name + ")"
	case h.Exists("/usr/bin/midclt"):
		return model.TrueNAS, strings.TrimSpace("TrueNAS " + strings.TrimSpace(text(h, "/etc/version")))
	case h.Exists("/etc/unraid-version"):
		_, v, _ := strings.Cut(text(h, "/etc/unraid-version"), `"`)
		v, _, _ = strings.Cut(v, `"`)
		return model.Unraid, strings.TrimSpace("Unraid " + v)
	case is("debian", "ubuntu"):
		return model.Debian, name
	case is("fedora", "rhel", "centos"):
		return model.Fedora, name
	case is("suse", "opensuse", "sles", "opensuse-leap", "opensuse-tumbleweed"):
		return model.SUSE, name
	case is("arch"):
		return model.Arch, name
	}
	return model.OtherOS, name
}

// Assign tells where to give a PCI device to a virtual machine here.
func Assign(h host.Host) i18n.Text {
	switch p, _ := Detect(h); {
	case p == model.Proxmox:
		return i18n.T("En Proxmox: Hardware → Añadir → Dispositivo PCI, con «PCI-Express» marcado y sin marcar «Todas las funciones».",
			"On Proxmox: Hardware → Add → PCI Device, with \"PCI-Express\" ticked and \"All Functions\" not ticked.")
	case p == model.TrueNAS:
		return i18n.T("En TrueNAS: abre los dispositivos de la VM y añade uno de tipo «PCI Passthrough Device».",
			"On TrueNAS: open the VM's devices and add one of type \"PCI Passthrough Device\".")
	case p == model.Unraid:
		return i18n.T("En Unraid: edita la VM y búscalo en «Graphics Card» o en «Other PCI Devices».",
			"On Unraid: edit the VM and look for it under \"Graphics Card\" or \"Other PCI Devices\".")
	case h.Exists("/var/lib/incus"):
		return i18n.T("En Incus: «incus config device add VM NOMBRE pci address=DIRECCIÓN».",
			"On Incus: \"incus config device add VM NAME pci address=ADDRESS\".")
	}
	return i18n.T("En virt-manager: Agregar hardware → Dispositivo PCI del host.", "In virt-manager: Add Hardware → PCI Host Device.")
}

// Fwupd tells how to run fwupd on a host that does not have it, and nothing on one
// that does.
func Fwupd(p model.Platform, installed bool) i18n.Text {
	switch {
	case installed:
		return i18n.Text{}
	case p == model.TrueNAS || p == model.Unraid:
		return i18n.T("Este sistema no trae fwupd ni está pensado para instalarle programas: arranca el equipo con otro Linux desde un USB y hazlo allí.",
			"This system does not come with fwupd and is not meant to have programs installed: start the machine with another Linux from a USB drive and do it there.")
	}
	return i18n.T("Este sistema no tiene fwupd: instálalo antes.", "This system does not have fwupd: install it first.")
}

// FwupdSince tells which fwupd is the first that knows a card, for those that the ones
// in many systems do not know yet.
func FwupdSince(device string) i18n.Text {
	if device != "e222" && device != "e223" {
		return i18n.Text{}
	}
	return i18n.T("Para la B65, la B65 Super y la B70 hace falta fwupd 2.1.4 o posterior: míralo con «fwupdmgr --version».", "The B65, the B65 Super and the B70 take fwupd 2.1.4 or later: see yours with \"fwupdmgr --version\".")
}

// CanSplitGroups reports whether the kernel of the platform knows pcie_acs_override,
// which is not in the official one.
func CanSplitGroups(p model.Platform) bool { return p == model.Proxmox || p == model.Unraid }

// SplitGroups tells about the last resort for devices that share a group, where
// there is one.
func SplitGroups(p model.Platform) i18n.Text {
	if !CanSplitGroups(p) {
		return i18n.Text{}
	}
	return i18n.T("Queda un último recurso, el parámetro «pcie_acs_override=downstream,multifunction», que separa los grupos a costa de seguridad entre máquinas.",
		"There is a last resort, the \"pcie_acs_override=downstream,multifunction\" parameter, which splits the groups at the expense of security between machines.")
}

var release = regexp.MustCompile(`^(\d+)\.(\d+)`)

// Kernel returns the running kernel and whether it is at least major.minor.
func Kernel(h host.Host, major, minor int) (string, bool) {
	r, _ := host.ReadString(h, "/proc/sys/kernel/osrelease")
	m := release.FindStringSubmatch(r)
	if m == nil {
		return r, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	return r, a > major || a == major && b >= minor
}

var early = regexp.MustCompile(`^6\.1[01]\b`)

// firstKernel is the first Linux whose xe knows each card.
var firstKernel = map[string][2]int{
	"e20b": {6, 12}, "e20c": {6, 12}, "e212": {6, 12},
	"e210": {6, 15}, "e211": {6, 15},
	"e222": {6, 17}, "e223": {6, 17},
}

// TooOld reports whether the running kernel came out before xe knew a card, and
// which one is the first that does.
func TooOld(h host.Host, device string) (major, minor int, old bool) {
	first, known := firstKernel[device]
	r, enough := Kernel(h, first[0], first[1])
	return first[0], first[1], known && !enough && release.MatchString(r) && !knows(h, r, device)
}

// knows reports whether the xe of a kernel says that it takes a card. Some systems, like
// Red Hat's, keep the number of an old Linux and put newer drivers in it.
func knows(h host.Host, release, device string) bool {
	if early.MatchString(release) && firstKernel[device] == [2]int{6, 12} {
		return false // there xe lists them, but only takes them with force_probe
	}
	return regexp.MustCompile(`(?mi)^alias pci:v00008086d0000` + device + `\S* xe$`).MatchString(text(h, "/lib/modules/"+strings.TrimSpace(release)+"/modules.alias"))
}

// Older explains that the running kernel is older than a card and what to do about it.
// It returns nothing when it is not.
func Older(h host.Host, device string) (why, fix i18n.Text) {
	major, minor, old := TooOld(h, device)
	if !old {
		return why, fix
	}
	r, _ := Kernel(h, major, minor)
	why = i18n.F("Tu kernel, el %s, es anterior a esta tarjeta: xe la conoce desde Linux %d.%d.", "Your kernel, %s, is older than this card: xe knows it since Linux %d.%d.", r, major, minor)
	fix, _, commands := NewerKernel(h, major, minor)
	if len(commands) > 0 {
		l := strings.Join(commands, "; ") // not "&&": see Install
		fix = i18n.T(fix.ES+" Órdenes: «"+l+"».", fix.EN+" Commands: \""+l+"\".")
	}
	return why, fix
}

// NewerKernel tells how to get a kernel of at least a version here, more about it for
// whoever asks, and with which commands. What each system offers is as of December 2026.
func NewerKernel(h host.Host, major, minor int) (how, why i18n.Text, commands []string) {
	p, name := Detect(h)
	has := [2]int{7, 3}
	how = i18n.T("Actualiza el kernel con las herramientas de tu sistema y reinicia. Si tu versión del sistema no llega a ese kernel, hace falta una más nueva.",
		"Update the kernel with your system's tools and reboot. If your version of the system does not reach that kernel, it takes a newer one.")
	usual := func(system string, l ...string) {
		how = i18n.F("En %s llega con las actualizaciones normales. Después, reinicia.", "On %s it comes with the normal updates. Reboot afterwards.", system)
		commands = l
	}
	if Fixed(h) {
		p = model.OtherOS // the commands of the others do not work there
	}
	f := text(h, "/etc/os-release")
	switch p {
	case model.Proxmox:
		has = [2]int{7, 0}
		usual("Proxmox", "apt update", "apt install proxmox-default-kernel")
		seven := strings.HasPrefix(name, "Proxmox VE 7") || strings.Contains(f, "VERSION_CODENAME=bullseye")
		eight := strings.HasPrefix(name, "Proxmox VE 8") || strings.Contains(f, "VERSION_CODENAME=bookworm")
		if eight && major == 6 && minor <= 14 {
			how, commands = i18n.T("En Proxmox VE 8 hay uno más nuevo aparte. Después, reinicia. Para ajustar el consumo hará falta Proxmox VE 9.",
				"Proxmox VE 8 has a newer one apart. Reboot afterwards. Adjusting the power will take Proxmox VE 9."), []string{"apt update", "apt install proxmox-kernel-6.14"}
		} else if seven || eight {
			how, commands = i18n.T("Tu versión de Proxmox VE no ofrece un kernel tan nuevo: hay que pasar antes a Proxmox VE 9, con la guía oficial de actualización.",
				"Your version of Proxmox VE does not offer a kernel this new: move to Proxmox VE 9 first, with the official upgrade guide."), nil
		}
	case model.TrueNAS:
		has = [2]int{6, 18}
		how = i18n.T("En TrueNAS el kernel viene con el sistema: hace falta TrueNAS 27.0.1 o posterior. En diciembre de 2026, «System → Update» solo lo ofrece con el perfil «Early Adopter».",
			"On TrueNAS the kernel comes with the system: it takes TrueNAS 27.0.1 or later. In December 2026 \"System → Update\" only offers it with the \"Early Adopter\" profile.")
		if major == 6 && minor <= 12 {
			how = i18n.T("En TrueNAS el kernel viene con el sistema: actualízalo en «System → Update», a TrueNAS 25.10 o posterior.",
				"On TrueNAS the kernel comes with the system: update it in \"System → Update\", to TrueNAS 25.10 or later.")
		}
	case model.Unraid:
		has = [2]int{6, 18}
		how = i18n.T("En Unraid el kernel viene con el sistema: «Tools → Update OS».", "On Unraid the kernel comes with the system: \"Tools → Update OS\".")
	case model.Debian:
		switch {
		case strings.Contains(name, "Ubuntu 24.04"):
			has = [2]int{7, 0}
			how, commands = i18n.T("En Ubuntu 24.04 hay uno más nuevo aparte. Después, reinicia.", "Ubuntu 24.04 has a newer one apart. Reboot afterwards."), []string{"apt update", "apt install --install-recommends linux-generic-hwe-24.04"}
		case strings.Contains(name, "Ubuntu 26.04"):
			has = [2]int{7, 0}
			usual("Ubuntu 26.04", "apt update", "apt install linux-generic")
		case strings.Contains(f, "VERSION_CODENAME=trixie"):
			how, commands = i18n.T("En Debian 13 está en «trixie-backports», un repositorio que hay que añadir antes, junto con los archivos que el kernel carga en la tarjeta. Después, reinicia.",
				"On Debian 13 it is in \"trixie-backports\", a repository that has to be added first, along with the files that the kernel loads into the card. Reboot afterwards."),
				[]string{backports, "apt update", "apt install -t trixie-backports " + debianKernel(h) + " firmware-intel-graphics"}
		}
	case model.Fedora:
		if strings.Contains(name, "Fedora") {
			usual("Fedora", "dnf upgrade --refresh")
			break
		}
		// They keep the number of an old Linux, and put the drivers of newer ones in it.
		how = i18n.T("Red Hat y los sistemas derivados conservan el número de un Linux antiguo y le añaden drivers nuevos. En diciembre de 2026, las versiones 9.9 y 10.3 ya conocían la B50, la B60, la B65, la B65 Super y la B70. Actualiza el sistema y reinicia: Cefiro mira lo que trae tu kernel, no solo su número.",
			"Red Hat and the systems derived from it keep the number of an old Linux and add newer drivers to it. In December 2026, versions 9.9 and 10.3 already knew the B50, the B60, the B65, the B65 Super and the B70. Update the system and reboot: Cefiro looks at what your kernel brings, not only at its number.")
		commands = []string{"dnf upgrade --refresh"}
		has = [2]int{6, 17} // what the cards take
	case model.SUSE:
		if Rolling(h) {
			usual("openSUSE", "zypper refresh", "zypper dup")
			break
		}
		if major == 6 && minor <= 12 {
			how = i18n.T("Hace falta la versión 16 de tu sistema, que trae Linux 6.12.", "It takes version 16 of your system, which brings Linux 6.12.")
			break
		}
		how = i18n.T("openSUSE Leap 16 y SUSE Linux Enterprise 16 se quedan en Linux 6.12. El repositorio «Kernel:stable:Backport» de openSUSE tiene uno más nuevo, pero sin el soporte normal del sistema. openSUSE Tumbleweed sí lo trae.",
			"openSUSE Leap 16 and SUSE Linux Enterprise 16 stay on Linux 6.12. The \"Kernel:stable:Backport\" repository of openSUSE has a newer one, but without the normal support of the system. openSUSE Tumbleweed does bring it.")
	case model.Arch:
		if !strings.Contains(name, "Manjaro") { // which has its own tool for it
			usual("Arch", "pacman -Syu")
		}
	}
	if major < has[0] || major == has[0] && minor <= has[1] {
		return how, why, commands
	}
	soon := i18n.F("En diciembre de 2026 tu sistema aún no ofrecía Linux %d.%d.", "In December 2026 your system did not offer Linux %d.%d yet.", major, minor)
	if major == 7 && minor == 5 {
		soon = i18n.T("En diciembre de 2026 aún no había salido.", "In December 2026 it was not out yet.")
		why = i18n.T("Linux 7.5 se espera hacia finales de febrero de 2027. Cada sistema tarda algo más en ofrecerlo, y puede hacer falta una versión más nueva del tuyo.",
			"Linux 7.5 is expected around the end of February 2027. Each system takes a little longer to offer it, and a newer version of yours may be needed.")
	}
	return i18n.T(soon.ES+" Cuando lo tengas, Cefiro lo detecta solo.", soon.EN+" Once you have it, Cefiro notices by itself."), why, nil
}
