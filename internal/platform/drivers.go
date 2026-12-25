package platform

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// DriversState is what the host itself brings for the cards: the kernel, with its xe, and
// the files that xe loads into them at every boot. Nothing of it is Cefiro's to download.
type DriversState struct {
	Kernel string `json:"kernel"` // the running one
	// Separate is the version of Intel's own xe, as "v7.3.38_261118.23". It is "" with
	// the xe of the kernel.
	Separate string `json:"separate"`
	// Packages are the installed ones that the cards depend on. There are none where the
	// system could not be asked.
	Packages []Package `json:"packages"`
	// Newer: the system has a newer version of some package on offer. When it is false
	// there may still be one that nobody knows of: How tells.
	Newer    bool      `json:"newer"`
	How      i18n.Text `json:"how"`
	Commands []string  `json:"commands"`
}

// Package is a package of the system that the cards depend on.
type Package struct {
	Name      string `json:"name"`
	Installed string `json:"installed"`
	Candidate string `json:"candidate"` // what the system would install now, "" if nothing
	Offered   bool   `json:"-"`         // some repository of the host has it: otherwise its tool cannot tell
	tool      string // the one that knows of it: apt, dnf, zypper or pacman
}

// Newer reports whether the system offers another version than the installed one. A tool only
// goes back to an older one when its owner has told it to.
func (p Package) Newer() bool { return p.Candidate != "" && p.Candidate != p.Installed }

// Says tells what its tool knows of the package.
func (p Package) Says() i18n.Text {
	switch {
	case p.Newer():
		return i18n.F("Tu sistema ya ofrece la versión %[1]s de «%[2]s»; la instalada es la %[3]s.", "Your system already offers version %[1]s of \"%[2]s\"; the installed one is %[3]s.", p.Candidate, p.Name, p.Installed)
	case !p.Offered:
		return i18n.F("Ningún repositorio de este equipo ofrece «%s», así que %s no puede decir si hay una versión más nueva.", "No repository of this machine offers \"%s\", so %s cannot tell whether there is a newer version.", p.Name, p.tool)
	}
	return i18n.F("%s no propone ninguna versión de «%s» más nueva que la instalada, la %s.", "%s proposes no version of \"%s\" newer than the installed one, %s.", p.tool, p.Name, p.Installed)
}

// Update is the command that brings the package up to date, and Reinstall the one that
// puts its files again.
func (p Package) Update() string { return update(p.tool, p.Name) }

func (p Package) Reinstall() string {
	switch p.tool {
	case "dnf":
		return remade("dnf reinstall "+p.Name, p.Name)
	case "zypper", "zypper dup":
		return "zypper install --force " + p.Name
	case "pacman":
		return "pacman -S " + p.Name
	}
	return Install("--reinstall", p.Name)
}

// Tool is the name of the one that manages the package.
func (p Package) Tool() string { return p.tool }

// Files returns the package with the files that xe loads into the card, if its tool knows it.
func (d *DriversState) Files() (Package, bool) {
	i := slices.IndexFunc(d.Packages, func(p Package) bool { return strings.Contains(p.Name, "firmware") })
	if i < 0 {
		return Package{}, false
	}
	return d.Packages[i], true
}

const (
	// aptTime bounds all that apt is asked. Without its cache it reads the lists every time.
	aptTime = 4 * time.Second
	// aptOld is the age from which the lists may not say what there is today.
	aptOld = 7 * 24 * time.Hour

	// backports adds the repository where Debian 13 has what came out after it.
	backports = "echo 'deb http://deb.debian.org/debian trixie-backports main non-free-firmware' > /etc/apt/sources.list.d/cefiro-gpu-manager-backports.list"
)

var (
	separate  = regexp.MustCompile(`\bxebr_([\w.+-]{1,64})`)
	versionID = regexp.MustCompile(`(?m)^VERSION_ID="?(\d\d\.\d\d)"?$`)
	// In the answer of "apt-cache policy": a version, and a place where there is one.
	policyLine = regexp.MustCompile(`^  (Installed|Candidate): ([\w.+:~-]{1,100})$`)
	policyRepo = regexp.MustCompile(`^ {6,}-?\d+ (\S+)`)
)

// Drivers tells what drives the cards on the host, and whether the system itself has
// something newer. It only reads, and it does not use the network.
func Drivers(ctx context.Context, h host.Host) *DriversState {
	d := &DriversState{Packages: []Package{}, Commands: []string{}}
	d.Kernel, _ = host.ReadString(h, "/proc/sys/kernel/osrelease")
	if m := separate.FindStringSubmatch(text(h, "/sys/module/xe/version")); m != nil {
		d.Separate = m[1]
	}
	p, name := Detect(h)
	switch p {
	case model.Proxmox, model.Debian:
		d.askApt(ctx, h, p)
		return d
	case model.Fedora, model.SUSE, model.Arch:
		if !Fixed(h) {
			d.askOther(ctx, h, p, name)
			return d
		}
	case model.TrueNAS:
		d.How = i18n.T("En TrueNAS, el kernel y los archivos que carga en la tarjeta vienen con el sistema: se actualizan en «System → Update».",
			"On TrueNAS the kernel and the files it loads into the card come with the system: they are updated in \"System → Update\".")
	case model.Unraid:
		d.How = i18n.T("En Unraid, el kernel y los archivos que carga en la tarjeta vienen con el sistema: se actualizan en «Tools → Update OS».",
			"On Unraid the kernel and the files it loads into the card come with the system: they are updated in \"Tools → Update OS\".")
	}
	if d.How.Empty() {
		d.How = i18n.T("El kernel y los archivos que carga en la tarjeta llegan con las actualizaciones normales de tu sistema. Después, reinicia con las VM apagadas.",
			"The kernel and the files it loads into the card come with the normal updates of your system. Restart afterwards, with the VMs shut down.")
	}
	d.say("Cefiro no comprueba en este sistema si hay algo más nuevo.", "Cefiro does not check on this system whether there is something newer.")
	return d
}

// say adds a sentence.
func (d *DriversState) say(es, en string) {
	d.How = i18n.T(strings.TrimSpace(d.How.ES+" "+es), strings.TrimSpace(d.How.EN+" "+en))
}

// askApt fills in what apt knows of the packages, from the lists that it already has.
func (d *DriversState) askApt(ctx context.Context, h host.Host, p model.Platform) {
	ctx, cancel := context.WithTimeout(ctx, aptTime)
	defer cancel()
	names := packages(h, p)
	// Without these options apt writes its cache when it finds it out of date.
	out, err := host.Output(ctx, h, host.Cmd{Name: "apt-cache", OnHost: true, Timeout: aptTime,
		Args: append([]string{"-o", "Dir::Cache::pkgcache=", "-o", "Dir::Cache::srcpkgcache=", "policy"}, names...)})
	if err != nil {
		d.say("Cefiro no ha podido preguntar a apt, así que no sabe si tu sistema ofrece algo más nuevo.", "Cefiro could not ask apt, so it does not know whether your system offers something newer.")
		return
	}
	if d.Packages = policy(out, names); len(d.Packages) == 0 {
		d.say("No está instalado ninguno de los paquetes que suelen traer el kernel y los archivos que carga en la tarjeta, así que Cefiro no sabe si hay algo más nuevo.",
			"None of the packages that usually bring the kernel and the files it loads into the card is installed, so Cefiro does not know whether there is something newer.")
		return
	}
	for i := range d.Packages {
		d.Packages[i].tool = "apt"
	}
	d.compare(p, "apt")
	if at := asked(ctx, h); !at.IsZero() && time.Since(at) > aptOld {
		day := at.Format(time.DateOnly)
		d.say("Es lo que apt sabía el "+day+", la última vez que miró.", "It is what apt knew on "+day+", the last time it looked.")
		if !d.Newer {
			d.Commands = []string{"apt update"}
		}
	}
}

// compare tells which packages have something newer, and of which ones their tool cannot tell.
func (d *DriversState) compare(p model.Platform, tool string) {
	var newer, lost []string
	for _, k := range d.Packages {
		switch {
		case k.Newer():
			newer = append(newer, k.Name)
		case !k.Offered:
			lost = append(lost, k.Name)
		}
	}
	d.Newer = len(newer) > 0
	switch {
	case d.Newer:
		q := quoted(newer, " y ", " and ")
		d.say("Tu sistema ya ofrece una versión más nueva de "+q.ES+". Instálala y reinicia con las VM apagadas. No tiene que ver con el firmware que se graba en la tarjeta.",
			"Your system already offers a newer version of "+q.EN+". Install it and restart with the VMs shut down. It is unrelated to the firmware written in the card.")
		d.Commands = []string{update(tool, newer...)}
	case len(lost) < len(d.Packages):
		d.say(tool+" no propone nada más nuevo que lo instalado.", tool+" proposes nothing newer than what is installed.")
	}
	if len(lost) > 0 {
		q := quoted(lost, " ni ", " or ")
		d.say("Ningún repositorio de este equipo ofrece "+q.ES+", así que "+tool+" no puede decir si hay una versión más nueva.", "No repository of this machine offers "+q.EN+", so "+tool+" cannot tell whether there is a newer version.")
		if p == model.Proxmox {
			d.say("Sin suscripción, hace falta el repositorio «pve-no-subscription».", "Without a subscription, it takes the \"pve-no-subscription\" repository.")
		}
	}
}

func quoted(names []string, y, and string) i18n.Text {
	var es, en []string
	for _, n := range names {
		es, en = append(es, "«"+n+"»"), append(en, `"`+n+`"`)
	}
	return i18n.T(i18n.And(es, y), i18n.And(en, and))
}

// update is the command that brings packages up to date with a tool.
func update(tool string, names ...string) string {
	l := strings.Join(names, " ")
	switch tool {
	case "dnf":
		if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "kernel") }) {
			l = "" // one part of the kernel alone would start without the drivers of the others
		}
		return remade(strings.TrimSpace("dnf upgrade --refresh "+l), names...)
	case "zypper":
		return "zypper refresh; zypper update " + l
	case "zypper dup": // there, updating packages one by one is not supported
		return "zypper refresh; zypper dup"
	case "pacman": // the same
		return "pacman -Syu"
	}
	return Install("--only-upgrade", names...)
}

// remade adds to a command of dnf the step that puts new files in the boot image, which it
// only does by itself for a new kernel. xe loads its files from there when it starts early.
func remade(command string, names ...string) string {
	if slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, "firmware") }) {
		command += "; dracut -f --regenerate-all"
	}
	return command
}

// Install is the command that brings packages of apt up to date, with one of its options.
// Its parts go on whatever happens to the one before: "apt update" fails on a Proxmox that
// has a repository without its subscription, and the rest works all the same.
func Install(option string, names ...string) string {
	line := "apt update; apt install " + option + " " + strings.Join(names, " ")
	if slices.Contains(names, "pve-firmware") { // it does not put its files in the boot image by itself
		line += "; update-initramfs -u -k all"
	}
	return line
}

// packages are the names that the files for the card and the kernel may have here, the
// files first.
func packages(h host.Host, p model.Platform) []string {
	if p == model.Proxmox {
		// The default kernel only moves on to another series: the updates of each series
		// come in its own package.
		r, _ := Kernel(h, 0, 0)
		return []string{"pve-firmware", "proxmox-default-kernel", "proxmox-kernel-" + release.FindString(r)}
	}
	l := []string{"firmware-intel-graphics", "linux-firmware-intel-graphics", "linux-firmware", "linux-image-amd64", "linux-image-arm64", "linux-generic"}
	if m := versionID.FindStringSubmatch(text(h, "/etc/os-release")); m != nil {
		l = append(l, "linux-generic-hwe-"+m[1])
	}
	return l
}

// policy reads the answer of "apt-cache policy": which of the packages are installed, in
// the order they were asked for.
func policy(out string, names []string) []Package {
	all := map[string]*Package{}
	p := &Package{}
	for l := range strings.Lines(out) {
		l = strings.TrimRight(l, "\r\n")
		if name, head := strings.CutSuffix(l, ":"); head && l[0] != ' ' {
			p = &Package{Name: name}
			all[name] = p
		} else if m := policyLine.FindStringSubmatch(l); m != nil { // "(none)" does not match
			if m[1] == "Installed" {
				p.Installed = m[2]
			} else {
				p.Candidate = m[2]
			}
		} else if m := policyRepo.FindStringSubmatch(l); m != nil {
			p.Offered = p.Offered || m[1] != "/var/lib/dpkg/status"
		}
	}
	list := []Package{}
	for _, n := range names {
		if p := all[n]; p != nil && p.Installed != "" {
			list = append(list, *p)
		}
	}
	return list
}

// asked is when apt last looked for news, the zero time when that is not known. The lists
// keep the dates of the server and their directory changes only when they do, but the one
// where it downloads changes every time.
func asked(ctx context.Context, h host.Host) time.Time {
	const lists = "/var/lib/apt/lists"
	// It complains when one of them is missing, and tells of the other.
	s, _ := host.Output(ctx, h, host.Cmd{Name: "stat", Args: []string{"-L", "-c", "%Y", lists, lists + "/partial"}, OnHost: true, Timeout: aptTime})
	var last int64
	for f := range strings.FieldsSeq(s) {
		n, _ := strconv.ParseInt(f, 10, 64)
		last = max(last, n)
	}
	if last == 0 {
		return time.Time{}
	}
	return time.Unix(last, 0)
}

// NewerFiles tells how to get newer files for xe to load into the card (GuC, HuC and DMC)
// here, and with which command. What each system offers is as of December 2026.
func NewerFiles(h host.Host) (how i18n.Text, command string) {
	p, name := Detect(h)
	f := text(h, "/etc/os-release")
	pkg := func(es, en string) i18n.Text {
		return i18n.T("Actualiza en el host el paquete "+es+" y reinicia.", "Update the "+en+" package on the host and restart.")
	}
	if Fixed(h) {
		return i18n.T("En tu sistema estos archivos vienen con todo lo demás: actualízalo entero con su propia herramienta y reinicia.", "On your system these files come with everything else: update it whole with its own tool and restart."), ""
	}
	switch p {
	case model.TrueNAS:
		return i18n.T("Actualiza TrueNAS, que trae estos archivos con el sistema (la 27.0.0 salió sin ellos; la 27.0.1 los trae). Después reinicia.", "Update TrueNAS, which ships these files with the system (27.0.0 came out without them; 27.0.1 has them). Then restart."), ""
	case model.Unraid:
		return i18n.T("Actualiza Unraid, que trae estos archivos con el sistema. Después reinicia.", "Update Unraid, which ships these files with the system. Then restart."), ""
	case model.SUSE:
		return pkg("«kernel-firmware-i915»", "\"kernel-firmware-i915\""), ""
	case model.Fedora:
		return pkg("«intel-gpu-firmware» (o «linux-firmware», según la versión)", "\"intel-gpu-firmware\" (or \"linux-firmware\", depending on the version)"), ""
	case model.Arch:
		return pkg("«linux-firmware-intel»", "\"linux-firmware-intel\""), ""
	case model.Proxmox:
		how = i18n.T("Actualiza en el host el paquete «pve-firmware», rehaz la imagen de arranque y reinicia con las VM apagadas.", "Update the \"pve-firmware\" package on the host, rebuild the boot image and restart with the VMs shut down.")
		if strings.Contains(f, "VERSION_CODENAME=bookworm") {
			how = i18n.T(how.ES+" En diciembre de 2026 Proxmox VE 8 no pasaba de la 3.16-3: para una más nueva hace falta Proxmox VE 9.", how.EN+" In December 2026 Proxmox VE 8 did not go beyond 3.16-3: a newer one takes Proxmox VE 9.")
		}
		return how, Install("--only-upgrade", "pve-firmware")
	case model.Debian:
		switch {
		case strings.Contains(name, "Ubuntu 24.04"):
			return i18n.T("Estos archivos vienen en el paquete «linux-firmware-intel-graphics». En diciembre de 2026 Ubuntu 24.04 no tenía una versión más nueva: hace falta Ubuntu 26.04.", "These files come in the \"linux-firmware-intel-graphics\" package. In December 2026 Ubuntu 24.04 did not have a newer version: it takes Ubuntu 26.04."), ""
		case strings.Contains(f, "ubuntu"):
			return pkg("«linux-firmware-intel-graphics»", "\"linux-firmware-intel-graphics\""), "apt update; apt install linux-firmware-intel-graphics"
		case strings.Contains(f, "VERSION_CODENAME=trixie"):
			return i18n.T("En Debian 13 los más nuevos están en el paquete «firmware-intel-graphics» de «trixie-backports», un repositorio que hay que añadir antes. Después, reinicia.",
				"On Debian 13 the newer ones are in the \"firmware-intel-graphics\" package of \"trixie-backports\", a repository that has to be added first. Restart afterwards."), backports + "; apt update; apt install -t trixie-backports firmware-intel-graphics"
		}
		return pkg("«firmware-intel-graphics»", "\"firmware-intel-graphics\""), "apt update; apt install firmware-intel-graphics"
	}
	return pkg("«linux-firmware»", "\"linux-firmware\""), ""
}
