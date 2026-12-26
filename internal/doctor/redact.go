package doctor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// redactor removes what identifies a person or a network. It works in two ways:
// it looks for the names this very host uses, and for the shape of addresses,
// serial numbers and secrets. Technical data that has the same shape as a secret
// (the SHA-256 of a firmware image) is kept only when it is known.
type redactor struct {
	names  []secretName
	guests map[string]string // guest name, lower case: what to write instead
	// called finds any of them where the sentence says that it is one: "VM pc". There no
	// name is too short, nor too common.
	called *regexp.Regexp
	// whole are the names that a shape would cut in two: "web 192.168.1.5".
	whole []secretName
	keep  map[string]bool
}

type secretName struct {
	re      *regexp.Regexp
	instead string
	inside  bool // replace it even inside a longer word
}

// common are names that identify nobody, and that would make the report
// unreadable if they were removed from every sentence. The fields that hold a
// name are always emptied, whatever the name is.
var common = map[string]bool{}

func init() {
	for w := range strings.FieldsSeq(`xe vfio pci pcie intel amd nvidia arc pro b50 b60 b65 b70 b580 b570 gpu gpus card cards vga drm dri mei iommu
		root pve proxmox truenas unraid tower debian ubuntu fedora arch linux windows win win10 win11 kernel driver drivers host server guest guests
		vm vms vf vfs pf container containers docker podman lxc kvm qemu libvirt admin user users test localhost localdomain local lan home
		firmware fwcode fwdata opromcode opromdata memory vram none auto on off yes no the and for with from this that not are you has can una uno los las del por con que para
		video render media data system boot cefiro manager cefiro-gpu-manager golden public idle live asleep ok info warn fail main name kind node
		sysfs debugfs mixed sriov upgrade same older sidegrade incompatible process grub integrity manual full base
		administrator virtual environment account service mail web www nobody`) {
		common[w] = true
	}
}

func newRedactor(h host.Host, in Input) *redactor {
	r := &redactor{guests: map[string]string{}, keep: map[string]bool{"0.0.0.0": true, "127.0.0.1": true}}
	for _, f := range in.Firmware {
		if f == nil {
			continue
		}
		r.keep[f.IGSC], r.keep[f.Fwupd.Version] = true, true
		if f.Profile != nil {
			r.keep[f.Profile.SHA256] = true
		}
		for _, c := range f.Candidates {
			if c.Image != nil {
				r.keep[c.Image.SHA256] = true
			}
		}
	}

	for _, s := range serials(h) {
		// Boards without one say "Unknown", or a row of zeros.
		if len(s) >= 5 && strings.ContainsAny(s, "0123456789") && strings.Trim(s, s[:1]) != "" {
			r.add(s, "[serial]", true)
		}
	}
	for _, n := range hostNames(h, in.State) {
		r.add(n, "[host]", false)
	}
	for _, n := range userNames(h) {
		r.add(n, "[user]", false)
	}
	names, quoted := guestNames(h, in.State), []string{}
	for i, n := range names {
		alias := fmt.Sprintf("[guest %d]", i+1)
		r.guests[strings.ToLower(n)] = alias
		quoted = append(quoted, regexp.QuoteMeta(n))
		if had := len(r.names); r.shapes(n) != n {
			r.add(n, alias, false)
			r.whole = append(r.whole, r.names[had:]...)
		} else {
			r.add(n, alias, false)
		}
	}
	// Longer names first: "nas-ruben" before "ruben".
	longer := func(a, b secretName) int { return len(b.re.String()) - len(a.re.String()) }
	slices.SortStableFunc(r.names, longer)
	slices.SortStableFunc(r.whole, longer)
	if len(quoted) > 0 {
		slices.SortStableFunc(quoted, func(a, b string) int { return len(b) - len(a) })
		r.called = regexp.MustCompile(`(?i)\b(VM|contenedor|container) (` + strings.Join(quoted, "|") + `)([^\p{L}\p{N}_-]|$)`)
	}
	return r
}

// unaccented turns a name into what its owner types where accents are a problem.
var unaccented = strings.NewReplacer("á", "a", "à", "a", "ä", "a", "â", "a", "ã", "a", "å", "a", "é", "e", "è", "e", "ë", "e", "ê", "e", "í", "i", "ì", "i", "ï", "i", "î", "i",
	"ó", "o", "ò", "o", "ö", "o", "ô", "o", "õ", "o", "ø", "o", "ú", "u", "ù", "u", "ü", "u", "û", "u", "ñ", "n", "ç", "c",
	"Á", "A", "É", "E", "Í", "I", "Ó", "O", "Ú", "U", "Ü", "U", "Ñ", "N", "Ç", "C", "Ö", "O", "Ä", "A", "Å", "A", "Ø", "O")

// add hides a name. Short ones only where they stand as a word: "ana" is also in
// "manager".
func (r *redactor) add(name, instead string, serial bool) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) < 3 || common[strings.ToLower(name)] || !serial && !strings.ContainsFunc(name, unicode.IsLetter) {
		return
	}
	forms := []string{name, unaccented.Replace(name)}
	for _, n := range forms[:2] {
		forms = append(forms, strings.ReplaceAll(n, "-", "--")) // as LVM writes it in /dev/mapper
	}
	slices.Sort(forms)
	for _, n := range slices.Compact(forms) {
		r.names = append(r.names, secretName{regexp.MustCompile("(?i)" + regexp.QuoteMeta(n)), instead, serial || utf8.RuneCountInString(n) >= 5})
	}
}

func lines(h host.Host, p string) []string {
	s, err := host.ReadString(h, p)
	if err != nil {
		return nil
	}
	return strings.Split(s, "\n")
}

func serials(h host.Host) (out []string) {
	for _, f := range []string{"board_serial", "product_serial", "chassis_serial", "product_uuid", "board_asset_tag", "chassis_asset_tag"} {
		s, _ := host.ReadString(h, "/sys/class/dmi/id/"+f)
		l := strings.ToLower(s)
		if !strings.Contains(l, "default") && !strings.Contains(l, "o.e.m") && !strings.Contains(l, "specified") && !strings.Contains(l, "not ") {
			out = append(out, s)
		}
	}
	for _, f := range []string{"/etc/machine-id", "/proc/sys/kernel/random/boot_id"} {
		s, _ := host.ReadString(h, f)
		out = append(out, s)
	}
	return out
}

func hostNames(h host.Host, st *model.State) (out []string) {
	if st != nil {
		out = append(out, st.Host.Hostname)
	}
	for _, f := range []string{"/etc/hostname", "/proc/sys/kernel/hostname", "/proc/sys/kernel/domainname", "/etc/mailname"} {
		s, _ := host.ReadString(h, f)
		out = append(out, s)
	}
	for _, l := range lines(h, "/etc/hosts") {
		l, _, _ = strings.Cut(l, "#")
		if f := strings.Fields(l); len(f) > 1 {
			for _, n := range f[1:] {
				if !strings.HasPrefix(n, "ip6-") {
					out = append(out, n)
				}
			}
		}
	}
	for _, l := range lines(h, "/etc/resolv.conf") {
		if f := strings.Fields(l); len(f) > 1 && (f[0] == "search" || f[0] == "domain") {
			out = append(out, f[1:]...)
		}
	}
	nodes, _ := h.ReadDir("/etc/pve/nodes")
	out = append(out, nodes...)
	for _, n := range slices.Clone(out) { // "nas.example.org" also hides "nas" and "example"
		if labels := strings.Split(strings.Trim(n, "."), "."); len(labels) > 1 {
			out = append(out, labels[:len(labels)-1]...)
			if len(labels) > 2 {
				out = append(out, strings.Join(labels[1:], "."))
			}
		}
	}
	return out
}

func userNames(h host.Host) (out []string) {
	for _, l := range lines(h, "/etc/passwd") {
		f := strings.Split(l, ":")
		if len(f) < 6 {
			continue
		}
		if uid, err := strconv.Atoi(f[2]); err != nil || uid < 1000 || uid >= 65000 {
			continue
		}
		full, _, _ := strings.Cut(f[4], ",")
		out = append(out, f[0], full, path.Base(f[5]))
		out = append(out, strings.Fields(full)...)
	}
	for _, l := range lines(h, "/etc/pve/user.cfg") {
		if f := strings.Split(l, ":"); len(f) > 1 && f[0] == "user" {
			n, _, _ := strings.Cut(f[1], "@")
			out = append(out, n)
			if len(f) > 6 {
				out = append(out, f[4], f[5]) // first and last name
			}
		}
	}
	homes, _ := h.ReadDir("/home")
	return append(out, homes...)
}

func guestNames(h host.Host, st *model.State) []string {
	seen := map[string]string{}
	add := func(n string) {
		if n = strings.TrimSpace(n); n != "" {
			seen[strings.ToLower(n)] = n
		}
	}
	users := func(us []model.User) {
		for _, u := range us {
			if u.Kind == "vm" || u.Kind == "container" {
				add(u.Name)
				if named(u.ID) {
					add(u.ID)
				}
			}
		}
	}
	if st != nil {
		for _, g := range st.GPUs {
			if g == nil {
				continue
			}
			users(g.Users)
			for _, v := range g.VFs {
				add(v.Label)
				users(v.Users)
			}
			if d := g.SRIOV.Desired; d != nil {
				for _, v := range d.VFs {
					add(v.Label)
				}
			}
		}
	}
	for dir, key := range map[string]string{pveGuests: "name:", "/etc/pve/lxc": "hostname:"} {
		for _, f := range host.Glob(h, dir, "*.conf") {
			for _, l := range lines(h, f) {
				if n, found := strings.CutPrefix(l, key); found {
					add(n)
				}
			}
		}
	}
	for _, d := range guests.Domains(h) {
		add(d.ID)
		add(d.Name)
	}
	for _, f := range host.Glob(h, "/var/log/libvirt/qemu", "*.log") { // also of those that are gone
		add(strings.TrimSuffix(path.Base(f), ".log"))
	}
	var out []string
	for _, k := range sortedKeys(seen) {
		out = append(out, seen[k])
	}
	return out
}

// named tells whether a guest's identifier is a name, and not the number Proxmox gives.
func named(id string) bool { return strings.Trim(id, "0123456789") != "" }

var (
	pemBlock  = regexp.MustCompile(`(?s)-----BEGIN [^-]+-----.*?(?:-----END [^-]+-----|$)`)
	urlUser   = regexp.MustCompile(`://[^/\s@"']+@`)
	bearer    = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	labelled  = regexp.MustCompile(`(?i)([A-Za-z0-9_.-]*(?:pass(?:word|wd|phrase|code)?|secret|token|api[_-]?key|private[_-]?key|psk|credentials?|cookie|sessionid|authorization))(["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	loginName = regexp.MustCompile(`(?i)\b(user(?:name)?|login)(["']?=)("[^"]*"|'[^']*'|[^\s,;]+)`)
	serialNo  = regexp.MustCompile(`(?i)\b(serial(?:[ _-]?(?:number|num|no))?\.?|s/n|sn|asset[ _-]?tag|wwn|wwid|device_uid)(?:(["']?\s*[:=#]\s*)(?:"[^"]*"|'[^']*'|[^\s,;]+)|(\s+)[A-Za-z0-9-]*[0-9][A-Za-z0-9-]*)`)
	diskPath  = regexp.MustCompile(`(/dev/(?:disk/by-[a-z-]+|zvol)/)[^\s"',;]+`)
	iscsiName = regexp.MustCompile(`(?i)\biqn\.\d{4}-\d\d\.[^\s"',;]+`)
	// qemuGuest is how QEMU is told what a guest is called, also one that is gone.
	qemuGuest = regexp.MustCompile(`(^|\s)(-name\s+)(?:(["'](?:guest=)?)[^,"'\n]+|(guest=)?[^\s,"']+)`)
	// virtGuest is how libvirt names the one that something has happened to.
	virtGuest = regexp.MustCompile(`\(vm='.*?'\)`)
	quotedDir = regexp.MustCompile(`(["'])/(home|Users|root|mnt|media|srv)/[^"'\n]*(["'])`)
	// A directory may have a space in its name: "/home/ana/My Files/x".
	homePath      = regexp.MustCompile(`/(home|Users|root|mnt|media|srv)/(?:\\.|[^\s"'<>|,;:)])+(?:(?: [^\s"'<>|,;:)/=]+){1,2}/(?:\\.|[^\s"'<>|,;:)])*)*`)
	tildePath     = regexp.MustCompile(`(^|[\s"'=:])~[A-Za-z_][A-Za-z0-9._-]*`)
	mailLike      = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*(?:![\p{L}\p{N}._-]+)?`)
	localName     = regexp.MustCompile(`(?i)(^|[^/\w.-]|//)[a-z0-9-]+(?:\.[a-z0-9-]+)*\.(?:local|lan|home|internal|localdomain|intranet|home\.arpa|ts\.net|duckdns\.org)\b`)
	uuidForm      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}\b`)
	macForm       = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{2}[:-]){5,}[0-9a-f]{2}\b|\b[0-9a-f]{4}\.[0-9a-f]{4}\.[0-9a-f]{4}\b`)
	macInName     = regexp.MustCompile(`(?i)\b((?:en|wl|ww)x|(?:mac|hwaddr|ether)[ =:]+)[0-9a-f]{12}\b`)
	colons        = regexp.MustCompile(`[0-9A-Fa-f]*:[0-9A-Fa-f:.]*[0-9A-Fa-f:](?:%[A-Za-z0-9._-]+)?`)
	versionPrefix = regexp.MustCompile(`(?i)\b(?:version|versión|oprom|fwdata|fwcode|firmware)[: ]+$`)
	dotted        = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)
	dashedIP      = regexp.MustCompile(`\b(?:10-[0-9]{1,3}|192-168|172-(?:1[6-9]|2[0-9]|3[01]))(?:-[0-9]{1,3}){2}\b`)
	guestForm     = regexp.MustCompile(`\bVM (\d+) \([^()\n]*\)`) // as Proxmox's own people write it
	// programs are what the person runs, as the kernel names it when something goes wrong.
	programWithSpaces = regexp.MustCompile(`(Killed process \d+ \(|INFO: task |\bComm: |Timedout job: [^\n]*? in |\b(?:el proceso|proceso|process) )([^\n():\[\]]{1,64}?)(\)|:\d+| Tainted| \[\d+\]| \(PID \d+\)|\. No se)`)
	programs          = regexp.MustCompile(`(Timedout job: .*? in |Killed process \d+ \(|INFO: task |\bComm: |\btask "?|\bstuck for \d+s! \[|\bprocess )([^\s"():\[\],]+)`)
	plain             = regexp.MustCompile(`^(?:kvm|qemu.*|CPU.*|Xorg|Xwayland|kworker.*|systemd.*|swapper.*|no|xe.*|cefiro.*|name|is|has)$`)
	// startLine is how the kernel was started: only what matters to the card stays.
	startLine    = regexp.MustCompile(`(?m)((?:Kernel c|C)ommand line: |^(?:cmdline: |kernel_extra_options: |(?:/etc/kernel/cmdline|/etc/cmdline\.d/[^\s:]+): |/boot/grub/grub\.cfg:\s*linux\s+\S+\s+)|(?:^|^[^\n:]+:\s*)(?:options |append ))(.*)`)
	modprobeLine = regexp.MustCompile(`^(?:vfio[\w-]*|xe|i915|kvm[\w-]*|snd_hda_intel|drm)\s`)
	grubLine     = regexp.MustCompile(`(?m)((?:^|:\s*)GRUB_CMDLINE_LINUX\w*=)(?:(")([^"\n]*)(")|(')([^'\n]*)(')|([^\n]*))`)
	ourOption    = regexp.MustCompile(`^(?:pci|iommu|intel_iommu|amd_iommu|mem_encrypt|xe\.\w+|i915\.\w+|vfio[\w.-]*|kvm[\w.-]*|quiet|cefiro-gpu-manager\.\w+)(?:=|$)`)
	tokenLike    = regexp.MustCompile(`[A-Za-z0-9+/]{30,}={1,2}|[A-Za-z0-9_+-]{20,}`)
)

// Redact removes from a text what tells who the person is, as in the report.
func Redact(ctx context.Context, h host.Host, in Input, text string) (string, error) {
	r := within(ctx, func() *redactor { return newRedactor(h, in) })
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r == nil { // without the names there is nothing to remove them with
		return "", errSlow
	}
	return r.text(text), nil
}

var errSlow = i18n.Err("El sistema ha tardado demasiado en contestar, así que no se ha podido preparar el informe. Inténtalo otra vez.", "The system took too long to answer, so the report could not be prepared. Try again.")

func filterCmdline(s string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(s), func(w string) bool { return !ourOption.MatchString(w) }), " ")
}

// text cleans free text. The shapes go before the names: a name replaced in the
// middle of an address would leave the rest of it in sight. The guests that contain
// one of those shapes go before.
func (r *redactor) text(s string) string {
	s = programWithSpaces.ReplaceAllStringFunc(s, func(m string) string {
		f := programWithSpaces.FindStringSubmatch(m)
		if plain.MatchString(f[2]) {
			return m
		}
		return f[1] + "[program]" + f[3]
	})
	s = programs.ReplaceAllStringFunc(s, func(m string) string {
		f := programs.FindStringSubmatch(m)
		if plain.MatchString(f[2]) {
			return m
		}
		return f[1] + "[program]"
	})
	s = startLine.ReplaceAllStringFunc(s, func(m string) string {
		f := startLine.FindStringSubmatch(m)
		if strings.Contains(f[1], "modprobe.d/") || strings.HasSuffix(f[1], "options ") && modprobeLine.MatchString(f[2]) {
			return m
		}
		return f[1] + filterCmdline(f[2])
	})
	s = grubLine.ReplaceAllStringFunc(s, func(m string) string {
		f := grubLine.FindStringSubmatch(m)
		switch {
		case f[2] != "":
			return f[1] + f[2] + filterCmdline(f[3]) + f[4]
		case f[5] != "":
			return f[1] + f[5] + filterCmdline(f[6]) + f[7]
		default:
			return f[1] + filterCmdline(f[8])
		}
	})
	if r.called != nil {
		s = r.called.ReplaceAllStringFunc(s, func(m string) string {
			f := r.called.FindStringSubmatch(m)
			return f[1] + " " + r.guests[strings.ToLower(f[2])] + f[3]
		})
	}
	for _, n := range r.whole {
		s = replaceWord(s, n)
	}
	s = r.shapes(s)
	for _, n := range r.names {
		s = replaceWord(s, n)
	}
	s = guestForm.ReplaceAllStringFunc(s, func(m string) string {
		if strings.Contains(m, "([guest ") {
			return m
		}
		return guestForm.ReplaceAllString(m, "VM $1 ([guest])")
	})
	return tokenLike.ReplaceAllStringFunc(s, func(m string) string {
		if r.keep[m] || !looksRandom(m) {
			return m
		}
		return "[secret]"
	})
}

// shapes removes what is recognised by its form.
func (r *redactor) shapes(s string) string {
	s = pemBlock.ReplaceAllString(s, "[secret]")
	s = urlUser.ReplaceAllString(s, "://[secret]@")
	s = bearer.ReplaceAllString(s, "$1 [secret]")
	s = labelled.ReplaceAllString(s, "$1$2[secret]")
	s = loginName.ReplaceAllString(s, "$1$2[user]")
	s = serialNo.ReplaceAllString(s, "$1$2$3[serial]")
	s = diskPath.ReplaceAllString(s, "$1[disk]")
	s = iscsiName.ReplaceAllString(s, "[iscsi]")
	s = qemuGuest.ReplaceAllString(s, "$1$2$3$4[guest]")
	s = virtGuest.ReplaceAllString(s, "(vm='[guest]')")
	s = quotedDir.ReplaceAllString(s, "$1/$2/[path]$3")
	s = homePath.ReplaceAllString(s, "/$1/[path]")
	s = tildePath.ReplaceAllString(s, "$1~[user]")
	s = mailLike.ReplaceAllString(s, "[user]")
	s = localName.ReplaceAllString(s, "$1[host]")
	s = uuidForm.ReplaceAllStringFunc(s, r.unlessKnown("[uuid]"))
	s = macForm.ReplaceAllString(s, "[mac]")
	s = macInName.ReplaceAllString(s, "$1[mac]")
	// The dotted ones first: "ip=10.0.0.2::10.0.0.1:..." also reads as an IPv6.
	// Do not redact dotted versions explicitly identified as such.
	var pos int
	original := s
	s = dotted.ReplaceAllStringFunc(s, func(m string) string {
		start := pos + strings.Index(original[pos:], m)
		pos = start + len(m)
		if versionPrefix.MatchString(original[max(0, start-48):start]) {
			return m
		}
		f := strings.Split(m, ".")
		if r.keep[m] || len(f) != 4 && len(f) != 5 || slices.ContainsFunc(f[:4], func(p string) bool { return len(p) > 3 }) {
			return m
		}
		return "[ip]"
	})
	var b strings.Builder
	pos = 0
	for _, pair := range colons.FindAllStringIndex(s, -1) {
		i, j := pair[0], pair[1]
		m := s[i:j]
		// A run embedded in a qualified identifier is not an IPv6 literal.
		if strings.Count(m, ":") == 2 && (i > 0 && isLetter(s[i-1]) || j < len(s) && isLetter(s[j])) {
			continue
		}
		b.WriteString(s[pos:i])
		b.WriteString(hideIPv6(m))
		pos = j
	}
	b.WriteString(s[pos:])
	s = b.String()
	return dashedIP.ReplaceAllString(s, "[ip]")
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// hideIPv6 looks for an address in a run of groups separated by colons, which may
// have something else stuck to it: "host:fe80::1:". A PCI address or a time has
// too few groups to be one.
func hideIPv6(m string) string {
	if strings.Count(m, ":") < 7 && !strings.Contains(m, "::") || len(m) > 200 {
		return m
	}
	for i := range m {
		if i > 0 && m[i-1] != ':' {
			continue
		}
		for j := len(m); j > i+2; j-- {
			if a, err := netip.ParseAddr(m[i:j]); err == nil && a.Is6() {
				return m[:i] + "[ip]" + hideIPv6(m[j:])
			}
		}
	}
	return m
}

func (r *redactor) unlessKnown(instead string) func(string) string {
	return func(m string) string {
		if r.keep[m] {
			return m
		}
		return instead
	}
}

// looksRandom tells a token from a long identifier: long hexadecimal, or a mix
// of kinds of characters that no option name has.
func looksRandom(s string) bool {
	var lower, upper, digit, hex int
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z':
			lower++
		case c >= 'A' && c <= 'Z':
			upper++
		case c >= '0' && c <= '9':
			digit++
		}
		if strings.ContainsRune("0123456789abcdefABCDEF", c) {
			hex++
		}
	}
	if hex == len(s) {
		return len(s) >= 32
	}
	if lower > 0 && upper > 0 && digit > 0 {
		return true
	}
	// Of a single case, words joined by dashes and address ranges look the same.
	return digit > 0 && !strings.ContainsAny(s, "_-") && (lower == 0 || len(s) >= 24 && digit > 5)
}

// replaceWord replaces a name where it stands as a word. Digits do not make it
// another word: "ruben2" still gives the name away.
func replaceWord(s string, n secretName) string {
	var b strings.Builder
	from := 0
	for _, m := range n.re.FindAllStringIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		after, _ := utf8.DecodeRuneInString(s[m[1]:])
		if !n.inside && (unicode.IsLetter(before) || unicode.IsLetter(after)) {
			continue
		}
		b.WriteString(s[from:m[0]])
		b.WriteString(n.instead)
		from = m[1]
	}
	return b.String() + s[from:]
}

// json writes v without personal data. The fields that hold a name are replaced
// whole; every other string goes through text.
func (r *redactor) json(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var tree any
	if err := d.Decode(&tree); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err = e.Encode(r.walk(tree))
	return out.Bytes(), err
}

func (r *redactor) walk(v any) any {
	switch v := v.(type) {
	case string:
		return r.text(v)
	case []any:
		for i := range v {
			v[i] = r.walk(v[i])
		}
	case map[string]any:
		kind, _ := v["kind"].(string)
		guest := kind == "vm" || kind == "container"
		_, hasPID := v["pid"]
		_, firmware := v["protected"]
		process := kind == "process" || !guest && hasPID
		if id, _ := v["id"].(string); guest && named(id) {
			name, _ := v["name"].(string)
			v["id"] = cmp.Or(r.guests[strings.ToLower(name)], r.guests[strings.ToLower(id)], "[guest]")
		}
		for k, x := range v {
			s, is := x.(string)
			switch {
			case is && s != "" && k == "hostname":
				v[k] = "[host]"
			case is && s != "" && k == "cmdline":
				v[k] = r.text(filterCmdline(s))
			case is && s != "" && (k == "label" && !firmware || k == "name" && guest):
				if v[k] = r.guests[strings.ToLower(strings.TrimSpace(s))]; v[k] == "" {
					v[k] = "[guest]"
				}
			case is && s != "" && k == "name" && process:
				if plain.MatchString(s) {
					v[k] = r.text(s)
				} else {
					v[k] = "[program]"
				}
			default:
				v[k] = r.walk(x)
			}
		}
	}
	return v
}
