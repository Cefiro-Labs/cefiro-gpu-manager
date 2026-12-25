package platform

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// otherTime bounds each question to the tools below, which read much more than apt to answer.
const otherTime = 15 * time.Second

var (
	version = `(?:\d+:)?([\w.+~^-]{1,100})`
	// In the answers of rpm and "pacman -Q", of "dnf check-update", of "zypper list-updates"
	// and of "pacman -Qu".
	hasLine    = regexp.MustCompile(`(?m)^([\w.+-]{1,100}) ` + version + `$`)
	dnfLine    = regexp.MustCompile(`(?m)^([\w.+-]{1,100})\.(?:x86_64|noarch|aarch64)\s+` + version + `\s+\S+\s*$`)
	zypperLine = regexp.MustCompile(`<update\b[^>]*>`)
	zypperAttr = regexp.MustCompile(`\s(kind|name|edition)="([^"]{1,100})"`)
	repoHead   = regexp.MustCompile(`(?m)^\s*\[`)
	repoOff    = regexp.MustCompile(`(?mi)^\s*enabled\s*=\s*(?:0|no|false|off)\s*$`)
	pacmanLine = regexp.MustCompile(`(?m)^([\w.+-]{1,100}) \S+ -> ` + version + `$`)
)

// Fixed reports whether the system is replaced whole, and not package by package: Fedora
// CoreOS, Silverblue and the like, or MicroOS and the Micro editions of SUSE.
func Fixed(h host.Host) bool {
	return h.Exists("/run/ostree-booted") || host.HasCommand(h, "transactional-update")
}

// Rolling reports whether a system of SUSE has no versions, only the latest of everything.
func Rolling(h host.Host) bool {
	return strings.Contains(text(h, "/etc/os-release"), "tumbleweed") || strings.Contains(text(h, "/etc/os-release"), "slowroll")
}

// zypperKnows reports whether zypper has read every repository in use. What it lacks it
// downloads, also with --no-refresh.
func zypperKnows(h host.Host) bool {
	for _, p := range host.Glob(h, "/etc/zypp/repos.d", "*.repo") {
		for _, s := range repoHead.Split(text(h, p), -1)[1:] {
			alias, rest, _ := strings.Cut(s, "]")
			if !repoOff.MatchString(rest) && !h.Exists("/var/cache/zypp/solv/"+strings.ReplaceAll(alias, "/", "_")+"/solv") {
				return false
			}
		}
	}
	return true
}

// askOther fills in what the tool of the other systems knows of the packages. None of the
// questions uses the network: the answer is as old as the last time the system looked.
func (d *DriversState) askOther(ctx context.Context, h host.Host, p model.Platform, name string) {
	ctx, cancel := context.WithTimeout(ctx, 2*otherTime)
	defer cancel()
	var (
		tool  string
		names []string
		look  string // the command to look again
		offer func(names []string) (map[string]string, bool)
	)
	ask := func(name string, args ...string) (host.Result, bool) {
		r, err := h.Run(ctx, host.Cmd{Name: name, Args: args, OnHost: true, Timeout: otherTime, Safe: true})
		return r, err == nil
	}
	find := func(line *regexp.Regexp, out string) map[string]string {
		all := map[string]string{}
		for _, m := range line.FindAllStringSubmatch(out, -1) {
			name, ver := m[1], m[2]
			prev, seen := all[name]
			if !seen {
				all[name] = ver
				continue
			}
			// Prefer the running kernel when multiple kernels are installed, or the highest version.
			if d.Kernel != "" && strings.HasPrefix(d.Kernel, prev) && !strings.HasPrefix(d.Kernel, ver) {
				continue
			}
			if d.Kernel != "" && strings.HasPrefix(d.Kernel, ver) || compareVer(ver, prev) > 0 {
				all[name] = ver
			}
		}
		return all
	}
	has := func(names []string) (host.Result, bool) {
		return ask("rpm", append([]string{"-q", "--qf", `%{NAME} %{VERSION}-%{RELEASE}\n`}, names...)...)
	}
	switch p {
	case model.Fedora:
		tool, look = "dnf", "dnf check-update --refresh"
		names = []string{"intel-gpu-firmware", "linux-firmware", "kernel-core"}
		offer = func(names []string) (map[string]string, bool) {
			r, ok := ask("dnf", append([]string{"-q", "-C", "check-update"}, names...)...)
			return find(dnfLine, r.Stdout), ok && (r.Code == 0 || r.Code == 100) // 100: there are some
		}
	case model.SUSE:
		tool, look = "zypper", "zypper refresh"
		names = []string{"kernel-firmware-i915", "kernel-default"}
		offer = func([]string) (map[string]string, bool) {
			if !zypperKnows(h) {
				return nil, false
			}
			r, ok := ask("zypper", "--non-interactive", "--no-refresh", "--xmlout", "list-updates")
			all := map[string]string{}
			for _, u := range zypperLine.FindAllString(r.Stdout, -1) {
				f := map[string]string{}
				for _, m := range zypperAttr.FindAllStringSubmatch(u, -1) {
					f[m[1]] = m[2]
				}
				if f["kind"] == "package" && hasLine.MatchString(f["name"]+" "+f["edition"]) {
					all[f["name"]] = f["edition"]
				}
			}
			return all, ok && r.Code == 0 && strings.Contains(r.Stdout, "<update-status")
		}
	default:
		tool, look = "pacman", "pacman -Syu"
		names = []string{"linux-firmware-intel", "linux", "linux-lts", "linux-zen", "linux-hardened"}
		has = func(names []string) (host.Result, bool) { return ask("pacman", append([]string{"-Q"}, names...)...) }
		offer = func(names []string) (map[string]string, bool) {
			r, ok := ask("pacman", append([]string{"-Qu"}, names...)...)
			return find(pacmanLine, r.Stdout), ok && (r.Code == 0 || r.Code == 1 && strings.TrimSpace(r.Stdout+r.Stderr) == "") // 1: there are none
		}
	}
	// It fails when one of them is not installed, and still tells of the others.
	r, ok := has(names)
	installed := find(hasLine, r.Stdout)
	names = slices.DeleteFunc(names, func(n string) bool { return installed[n] == "" })
	if !ok || r.Code == 127 {
		d.say("Cefiro no ha podido preguntar a "+tool+", así que no sabe si tu sistema ofrece algo más nuevo.", "Cefiro could not ask "+tool+", so it does not know whether your system offers something newer.")
		return
	}
	if len(names) == 0 {
		d.say("No está instalado ninguno de los paquetes que suelen traer el kernel y los archivos que carga en la tarjeta, así que Cefiro no sabe si hay algo más nuevo.",
			"None of the packages that usually bring the kernel and the files it loads into the card is installed, so Cefiro does not know whether there is something newer.")
		return
	}
	newer, ok := offer(names)
	if !ok {
		d.say("El kernel y los archivos que carga en la tarjeta llegan con las actualizaciones normales de tu sistema. "+tool+" no tiene a mano la lista de lo que hay, así que Cefiro no sabe si hay algo más nuevo.",
			"The kernel and the files it loads into the card come with the normal updates of your system. "+tool+" does not have the list of what there is at hand, so Cefiro does not know whether there is something newer.")
		d.Commands = []string{look}
		return
	}
	says := tool
	if p == model.SUSE && Rolling(h) {
		says = "zypper dup"
	}
	for _, n := range names {
		k := Package{Name: n, Installed: installed[n], Candidate: installed[n], Offered: true, tool: says}
		if v := newer[n]; v != "" {
			k.Candidate = v
		}
		d.Packages = append(d.Packages, k)
	}
	d.compare(p, says)
	d.say("Es lo que "+tool+" sabía la última vez que miró.", "It is what "+tool+" knew the last time it looked.")
	switch {
	case strings.Contains(name, "Manjaro"): // it has its own tool for it
		d.Commands = []string{}
	case !d.Newer:
		d.Commands = []string{look}
	}
}
