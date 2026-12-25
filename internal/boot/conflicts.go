package boot

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// conflict is a setting that somebody else made and decides about a card.
type conflict struct {
	model.Conflict
	// makes is the mode it leads to on its own, "" when none for sure.
	makes model.Mode
	// breaks lists the modes that cannot work while it stands.
	breaks []model.Mode

	// How to set it aside: a kernel parameter to remove, a file to edit or
	// delete, or a rival to stop. None when choosing a mode already does it.
	param *param
	patch func(string) string
	drop  bool
	unit  string
	// hand tells the person what to do when it cannot be set aside from here.
	hand i18n.Text
}

var (
	hostModes = []model.Mode{model.ModeXe, model.ModeSRIOV} // those that need xe
	allModes  = []model.Mode{model.ModeXe, model.ModeSRIOV, model.ModeVFIO, model.ModeNone}
)

func except(modes []model.Mode, m model.Mode) []model.Mode {
	return slices.DeleteFunc(slices.Clone(modes), func(o model.Mode) bool { return o == m })
}

// conflicts looks for everything that decides about a card behind our back. mine
// is the mode the person chose here: what we did ourselves is not a conflict.
func (m *machine) conflicts(g *model.GPU, mine model.Mode) []conflict {
	var out []conflict
	out = append(out, m.modprobeConflicts(g)...)
	out = append(out, m.lineConflicts(g, mine)...)
	out = append(out, m.ruleConflicts(g)...)
	out = append(out, m.hookConflicts(g)...)
	out = append(out, m.unitConflicts(g)...)
	switch m.info.Platform {
	case model.TrueNAS:
		if slices.Contains(m.nas.Isolated, g.BDF) && mine != model.ModeVFIO {
			out = append(out, conflict{
				Conflict: model.Conflict{File: "TrueNAS: isolated_gpu_pci_ids", Line: g.BDF, Explain: i18n.T(
					"La tarjeta está en «Dispositivos GPU aislados» de TrueNAS: desde el arranque queda reservada para una VM y el host no la usa.",
					"The card is in TrueNAS's \"Isolated GPU Device(s)\": from boot on it is reserved for a VM and the host does not use it.")},
				makes: model.ModeVFIO, breaks: except(allModes, model.ModeVFIO),
			})
		}
	case model.Unraid:
		out = append(out, m.unraidConflicts(g, mine)...)
	}
	p := "/etc/driverctl.d/" + g.BDF
	if d, err := host.ReadString(m.h, p); err == nil && d != "" {
		makes := modeOf(d)
		breaks := except(allModes, makes)
		if makes == model.ModeXe {
			breaks = []model.Mode{model.ModeVFIO, model.ModeNone}
		}
		out = append(out, conflict{
			Conflict: model.Conflict{File: p, Line: d, Explain: i18n.F(
				"La herramienta driverctl entrega esta tarjeta a «%s» en cada arranque.",
				"The driverctl tool gives this card to \"%s\" at every boot.", d)},
			makes: makes, breaks: breaks, drop: true,
		})
	}
	return out
}

// aside comments a line out, and puts another in its place when there is one.
func aside(line, now string) func(string) string {
	return func(t string) string {
		var b strings.Builder
		for l := range strings.Lines(t) {
			if strings.TrimSpace(l) != line {
				b.WriteString(l)
				continue
			}
			b.WriteString("# disabled by cefiro-gpu-manager: " + strings.TrimRight(l, "\r\n") + "\n")
			if now != "" {
				b.WriteString(now + "\n")
			}
		}
		return b.String()
	}
}

// catches reports whether an id such as "8086:e212" or "8086:e212:8086:1114"
// takes this card.
func catches(id string, g *model.GPU) bool {
	f := strings.Split(strings.ToLower(id), ":")
	if len(f) < 2 {
		return false
	}
	for i, v := range []string{g.Vendor, g.Device, g.SubVendor, g.SubDevice} {
		if i < len(f) && f[i] != v && f[i] != "ffffffff" {
			return false
		}
	}
	return true
}

// audioID is the sound device of every card with this chip.
const audioID = "8086:e2f7"

// caught splits a list of ids into the ones that take the card and the rest.
func caught(list []string, g *model.GPU) (ours, rest []string) {
	for _, id := range list {
		if catches(id, g) {
			ours = append(ours, id)
		} else {
			rest = append(rest, id)
		}
	}
	if len(ours) > 0 && slices.Contains(rest, audioID) {
		ours = append(ours, audioID)
		rest = slices.DeleteFunc(rest, func(id string) bool { return id == audioID })
	}
	return ours, rest
}

func explainIDs(g *model.GPU) i18n.Text {
	return i18n.F("Reserva para VM todos los dispositivos con el identificador 8086:%s. Las particiones y cualquier otra tarjeta igual llevan el mismo, así que caen todas, y sin la tarjeta en xe no hay particiones.",
		"Reserves for VMs every device with the id 8086:%s. The partitions and any identical card share it, so all of them are caught, and without the card on xe there are no partitions.", g.Device)
}

var explainBlacklist = i18n.T("Impide que Linux cargue xe, el driver de la tarjeta. Sin él no hay ni monitorización, ni particiones, ni actualizaciones de firmware, y afecta también a otras gráficas Intel que lo usen.",
	"Stops Linux from loading xe, the card's driver. Without it there is no monitoring, no partitions and no firmware updates, and it also affects other Intel graphics that use it.")

func explainForceProbe(g *model.GPU) i18n.Text {
	return i18n.F("Prohíbe a xe tocar cualquier tarjeta con el identificador %s.", "Forbids xe to touch any card with the id %s.", g.Device)
}

var explainMaxVFs = i18n.T("Prohíbe repartir las tarjetas: xe dice que no admiten ninguna partición.", "Forbids splitting the cards: xe reports that they take no partitions at all.")

// modprobeFiles are the settings of the kernel modules, without ours.
func (m *machine) modprobeFiles() []string {
	seen := map[string]bool{} // the same name in an earlier directory wins
	var out []string
	for _, d := range []string{"/etc/modprobe.d", "/run/modprobe.d", "/usr/local/lib/modprobe.d", "/usr/lib/modprobe.d", "/lib/modprobe.d"} {
		for _, p := range host.Glob(m.h, d, "*.conf") {
			if n := path.Base(p); !seen[n] && n != "cefiro-gpu-manager.conf" {
				seen[n] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func (m *machine) modprobeConflicts(g *model.GPU) []conflict {
	var out []conflict
	early := m.vfioEarly()
	for _, p := range m.modprobeFiles() {
		for l := range strings.Lines(text(m.h, p)) {
			l = strings.TrimSpace(l)
			f := strings.Fields(l)
			if len(f) < 2 || f[0][0] == '#' {
				continue
			}
			c := conflict{Conflict: model.Conflict{File: p, Line: l}, breaks: hostModes, patch: aside(l, "")}
			switch module := norm(f[1]); {
			case f[0] == "options" && module == "vfio_pci":
				var kept []string
				hit := false
				for _, o := range f[2:] {
					k, vals := token(o)
					if k == "ids" {
						ours, rest := caught(vals, g)
						if hit = hit || len(ours) > 0; len(rest) == 0 {
							continue
						}
						o = "ids=" + strings.Join(rest, ",")
					}
					kept = append(kept, o)
				}
				if !hit {
					continue
				}
				if len(kept) > 0 {
					c.patch = aside(l, strings.Join(append(f[:2:2], kept...), " "))
				}
				if c.Explain = explainIDs(g); early {
					c.makes = model.ModeVFIO
				}
			case f[0] == "blacklist" && module == "xe":
				c.makes, c.Explain = model.ModeNone, explainBlacklist
			case f[0] == "install" && module == "xe":
				c.makes, c.Explain = model.ModeNone, explainBlacklist
			case f[0] == "softdep" && module == "xe" && strings.Contains(norm(l), "vfio_pci"):
				c.Explain = i18n.T("Obliga a cargar vfio-pci antes que xe. Por sí sola no reserva nada: es parte de una receta para entregar la tarjeta entera a una VM.",
					"Makes vfio-pci load before xe. On its own it reserves nothing: it is part of a recipe to hand the whole card to a VM.")
			case f[0] == "options" && module == "xe":
				var kept []string
				var blockedProbe, noVFs bool
				for _, o := range f[2:] {
					switch k, vals := token(o); {
					case k == "force_probe" && blocks(vals, g):
						blockedProbe = true
						var rest []string
						for _, v := range vals {
							if v != "!"+g.Device && v != "!*" {
								rest = append(rest, v)
							}
						}
						if len(rest) > 0 {
							kept = append(kept, "force_probe="+strings.Join(rest, ","))
						}
					case k == "max_vfs" && slices.Equal(vals, []string{"0"}):
						noVFs = true
					default:
						kept = append(kept, o)
					}
				}
				switch {
				case blockedProbe:
					c.makes, c.Explain = model.ModeNone, explainForceProbe(g)
					// hostModes already covers ModeSRIOV when noVFs is also set on this line.
				case noVFs:
					c.breaks = []model.Mode{model.ModeSRIOV}
					c.Explain = explainMaxVFs
				}
				if len(kept) > 0 {
					c.patch = aside(l, strings.Join(append(f[:2:2], kept...), " "))
				}
			}
			if !c.Explain.Empty() {
				out = append(out, c)
			}
		}
	}
	return out
}

// blocks reports whether a force_probe list forbids the card.
func blocks(vals []string, g *model.GPU) bool {
	return slices.ContainsFunc(vals, func(v string) bool { v = strings.ToLower(v); return v == "!"+g.Device || v == "!*" })
}

var (
	vfioWord = regexp.MustCompile(`(?m)^[^#\n]*\bvfio[-_]pci\b`)
	xeAside  = regexp.MustCompile(`(?m)^\s*(blacklist\s+xe\s*$|softdep\s+xe\s.*vfio[-_]pci)`)
)

// vfioEarly reports whether vfio-pci gets a card before xe does. A list of ids is
// not enough: nothing loads vfio-pci by itself.
func (m *machine) vfioEarly() bool {
	if has(m.line, param{key: "modprobe.blacklist", val: "xe"}) || has(m.line, param{key: "module_blacklist", val: "xe"}) {
		return true
	}
	// Any reservation does it, for the device it is about, and then the list counts too.
	if anyVFIO(m.held) && !has(m.line, off) || len(m.nas.Isolated) > 0 || len(devices(text(m.h, unraidVFIO), "BIND")) > 0 {
		return true
	}
	files := append([]string{"/etc/modules", "/etc/initramfs-tools/modules", "/etc/mkinitcpio.conf"}, host.Glob(m.h, "/etc/modules-load.d", "*.conf")...)
	files = append(files, host.Glob(m.h, "/etc/dracut.conf.d", "*.conf")...)
	files = append(files, host.Glob(m.h, "/etc/mkinitcpio.conf.d", "*.conf")...)
	return slices.ContainsFunc(files, func(p string) bool {
		return !strings.Contains(path.Base(p), "cefiro-gpu-manager") && vfioWord.MatchString(text(m.h, p))
	}) || slices.ContainsFunc(m.modprobeFiles(), func(p string) bool { return xeAside.MatchString(text(m.h, p)) })
}

func (m *machine) lineConflicts(g *model.GPU, mine model.Mode) []conflict {
	var out []conflict
	report := func(p param, makes model.Mode, breaks []model.Mode, why i18n.Text) {
		out = append(out, conflict{Conflict: model.Conflict{File: m.lineFile(p), Line: p.String(), Explain: why}, makes: makes, breaks: breaks, param: &p})
	}
	if ours, _ := caught(values(m.line, "vfio-pci.ids"), g); len(ours) > 0 {
		var makes model.Mode
		if m.vfioEarly() {
			makes = model.ModeVFIO
		}
		report(param{key: "vfio-pci.ids", val: strings.Join(ours, ","), list: true}, makes, hostModes, explainIDs(g))
	}
	for _, key := range []string{"modprobe.blacklist", "module_blacklist", "rd.driver.blacklist"} {
		if p := (param{key: key, val: "xe", list: true}); has(m.line, p) {
			makes := model.ModeNone
			if key == "rd.driver.blacklist" {
				makes = "" // only while the initramfs runs
			}
			report(p, makes, hostModes, explainBlacklist)
		}
	}
	for _, v := range values(m.line, "xe.force_probe") {
		// On TrueNAS and Unraid this is how we leave a card without a driver.
		if blocks([]string{v}, g) && !(mine == model.ModeNone && m.image == nil) {
			report(param{key: "xe.force_probe", val: v, list: true}, model.ModeNone, hostModes, explainForceProbe(g))
		}
	}
	if p := (param{key: "xe.max_vfs", val: "0"}); has(m.line, p) {
		report(p, "", []model.Mode{model.ModeSRIOV}, explainMaxVFs)
	}
	if p := (param{key: "nomodeset"}); has(m.line, p) {
		report(p, model.ModeNone, hostModes, i18n.T(
			"Impide que arranque xe, como cualquier otro driver gráfico. Suele quedarse puesto al instalar el sistema en modo de compatibilidad.",
			"Stops xe from starting, like any other graphics driver. It is often left behind by an installation in compatibility mode."))
	}
	if has(m.line, off) {
		breaks := except(allModes, model.ModeXe)
		if m.appliance() {
			breaks = []model.Mode{model.ModeSRIOV} // the rest does not depend on Cefiro
		}
		report(off, "", breaks, m.offText())
	}
	return out
}

var (
	ruleOverride = regexp.MustCompile(`driver_override\}?\s*=\s*"([^"]+)"`)
	drmCard      = regexp.MustCompile(`drm/card(\d+)(?:["'/\s]|$)`)
	vfioName     = regexp.MustCompile(`\bvfio[-_]pci\b`)
	// shellWrite finds the attributes that a command writes. Those it only reads or
	// looks for do nothing to the card.
	shellWrite = regexp.MustCompile(`(?:>\|?|\btee(?:\s+-\S+)*\s|\bof=)\s*(?:[^\s;|&<>()]*/)?["']?(sriov_numvfs|driver_override|unbind|bind|new_id|drivers_probe)["']?(?:[\s;|&)\x60]|$)`)
	// inner is a command whose output becomes part of another.
	inner = regexp.MustCompile("\\$\\([^()]*\\)|`[^`]*`")
	// shellBlock finds the words that open or close something in a script.
	shellBlock = regexp.MustCompile(`(?:^|[\s;&|(])(?:if|then|elif|else|fi|for|while|until|do|done|case|esac|[{}])(?:[\s;&|)]|$)`)
)

// rcLocal is the script of the person that systemd runs at the end of the boot.
const rcLocal = "/etc/rc.local"

// namesModel reports whether a text has the model of a card in it.
func namesModel(l string, g *model.GPU) bool {
	ok, _ := regexp.MatchString(`\b(?:0x)?`+g.Device+`\b`, l)
	return ok
}

// about reports whether a rule or a script, or a line of one, is about this card: it
// names its address, or no address at all and its model or its number as a graphics
// card. sure is false when there is no telling.
func (m *machine) about(l string, g *model.GPU) (yes, sure bool) {
	l = strings.ToLower(l)
	if as := loneBDF.FindAllString(l, -1); len(as) > 0 {
		return slices.Contains(as, g.BDF) || slices.Contains(as, strings.TrimPrefix(g.BDF, "0000:")), true
	}
	if namesModel(l, g) {
		return true, true
	}
	cards := drmCard.FindAllStringSubmatch(l, -1)
	maybe := len(cards) < strings.Count(l, "drm/card") // a pattern or a variable
	for _, n := range cards {
		card := "card" + n[1]
		if card == path.Base(g.Card) {
			return true, true
		}
		maybe = maybe || !m.h.Exists("/sys/class/drm/"+card)
	}
	return maybe, !maybe
}

// writes lists the attributes that a line of a script writes. A command inside
// another may be what writes, or part of the path, such as the lspci that looks for
// the card: so the line is read once more for each one that is taken out.
func writes(l string) []string {
	var out []string
	for before, n := "", 0; l != before && n < 8; n++ {
		for _, w := range shellWrite.FindAllStringSubmatch(l, -1) {
			out = append(out, w[1])
		}
		before, l = l, inner.ReplaceAllString(l, "x")
	}
	return out
}

// executable reports whether a file can be run. The start-up script only runs when
// it can: taking that permission away is how it is turned off.
func (m *machine) executable(p string) bool {
	if !m.h.Exists(p) {
		return false
	}
	s, err := ask(m.ctx, m.h, "stat", "-L", "-c", "%a", p)
	mode, bad := strconv.ParseUint(s, 8, 32)
	return err != nil || bad != nil || mode&0o111 != 0 // in doubt, it does
}

// ruleConflicts reads udev rules, sysfs settings and start-up scripts, the other
// places where people split a card or choose its driver.
func (m *machine) ruleConflicts(g *model.GPU) []conflict {
	var shell []string
	if m.rcRuns {
		shell = append(shell, rcLocal)
	}
	if m.info.Platform == model.Unraid {
		shell = append(shell, unraidGo)
	}
	cron := append([]string{"/etc/crontab", "/var/spool/cron/crontabs/root"}, host.Glob(m.h, "/etc/cron.d", "*")...)
	rules := append(host.Glob(m.h, "/etc/udev/rules.d", "*.rules"), "/etc/sysfs.conf")
	rules = append(rules, host.Glob(m.h, "/etc/sysfs.d", "*.conf")...)
	var out []conflict
	for _, p := range slices.Concat(rules, shell, cron) {
		isUdev := strings.HasSuffix(p, ".rules")
		before := ""
		var lines []string
		if isUdev {
			var cur strings.Builder
			for raw := range strings.Lines(text(m.h, p)) {
				t := strings.TrimSpace(raw)
				if cur.Len() == 0 && (t == "" || t[0] == '#') {
					continue
				}
				if strings.HasSuffix(t, "\\") {
					cur.WriteString(strings.TrimSuffix(t, "\\"))
					cur.WriteByte(' ')
					continue
				}
				cur.WriteString(t)
				lines = append(lines, cur.String())
				cur.Reset()
			}
			if cur.Len() > 0 {
				lines = append(lines, strings.TrimSpace(cur.String()))
			}
		} else {
			for raw := range strings.Lines(text(m.h, p)) {
				lines = append(lines, raw)
			}
		}
		for _, l := range lines {
			l = strings.TrimSpace(l)
			goesOn := strings.HasSuffix(before, "\\") || strings.HasSuffix(l, "\\")
			if before = l; l == "" || l[0] == '#' {
				before = "" // comments do not go on
				continue
			}
			yes, sure := m.about(l, g)
			if !yes {
				continue
			}
			wrote := writes(l)
			c := conflict{Conflict: model.Conflict{File: p, Line: l}, patch: aside(l, "")}
			if isUdev && !strings.Contains(text(m.h, p), l) {
				// Joined from multiple backslash-continued lines: leave for the user to edit cleanly.
				c.patch, c.hand = nil, byHand(p)
			}
			if slices.Contains(shell, p) {
				c.patch = aside(l, ":") // a block left without commands is a syntax error
				if goesOn || shellBlock.MatchString(l) {
					c.patch, c.hand = nil, byHand(p)
				}
			}
			reserves := vfioName.MatchString(l)
			switch o := ruleOverride.FindStringSubmatch(l); {
			case o != nil:
				c.makes = modeOf(o[1])
				c.breaks = except(allModes, c.makes)
				c.Explain = i18n.F("Una regla de udev entrega esta tarjeta a «%s» en cada arranque.", "A udev rule gives this card to \"%s\" at every boot.", o[1])
			case slices.ContainsFunc(wrote, func(w string) bool { return w != "sriov_numvfs" && w != "driver_override" }):
				if c.breaks = allModes; reserves {
					c.makes = model.ModeVFIO
				}
				c.Explain = i18n.T("Cambia la tarjeta de driver con el host ya en marcha, y eso ha llegado a colgar equipos enteros. Cefiro lo deja decidido desde el arranque.",
					"Moves the card from one driver to another with the host already running, which has hung whole machines. Cefiro settles it from boot on.")
			case slices.Contains(wrote, "driver_override") && reserves:
				c.makes, c.breaks = model.ModeVFIO, except(allModes, model.ModeVFIO)
				c.Explain = i18n.T("Reserva la tarjeta para una VM en cada arranque, por su cuenta.", "Reserves the card for a VM at every boot, on its own.")
			case slices.Contains(wrote, "sriov_numvfs") || slices.Contains(rules, p) && strings.Contains(l, "sriov_numvfs"):
				c.makes, c.breaks = model.ModeSRIOV, hostModes
				c.Explain = i18n.T("Crea particiones por su cuenta al arrancar, sin repartir la VRAM ni los turnos de GPU. El que llegue segundo fallará.",
					"Creates partitions at boot on its own, without sharing out the VRAM or the GPU time. Whoever comes second will fail.")
			default:
				continue
			}
			if !sure { // shown, and nothing else
				c = conflict{Conflict: c.Conflict}
				c.Explain = i18n.T("Decide sobre una tarjeta gráfica al arrancar, pero la nombra por un número que no me dice si es esta. No la toco. Si es esta, quita la línea a mano: se estorbaría con lo que elijas aquí.",
					"Decides about a graphics card at boot, but names it by a number that does not tell me whether it is this one. I leave it alone. If it is this one, remove the line by hand: it would get in the way of what you choose here.")
			}
			out = append(out, c)
		}
	}
	return out
}

// byHand is for a line that cannot be taken out of a script on its own.
func byHand(p string) i18n.Text {
	return i18n.F("Quitar solo esa línea dejaría %s roto, y lo que viene detrás no se ejecutaría. Ábrelo, quita esa parte entera y vuelve a elegir el modo.",
		"Removing just that line would leave %s broken, and nothing after it would run. Open it, take that whole part out and choose the mode again.", p)
}

var shells = []string{"sh", "bash", "dash", "ash", "ksh", "zsh"}

// wellWritten asks the shell of a script whether it understands it, without running it.
func (m *machine) wellWritten(script string) bool {
	sh := "sh"
	if first, _, _ := strings.Cut(script, "\n"); strings.HasPrefix(first, "#!") {
		for _, w := range strings.Fields(first[2:]) {
			if sh = path.Base(w); sh != "env" && w[0] != '-' {
				break
			}
		}
	}
	if !slices.Contains(shells, sh) {
		return false
	}
	_, err := host.Output(m.ctx, m.h, host.Cmd{Name: sh, Args: []string{"-n"}, Stdin: strings.NewReader(script), OnHost: true, Timeout: 30 * time.Second})
	return err == nil
}

// hook is a script of somebody else that runs before the real system does.
type hook struct {
	source
	undo i18n.Text // how to take it out
}

// readHooks looks for scripts that choose the driver of devices, in the initramfs
// or when a module is loaded. hookConflicts tells later which cards they take.
func (m *machine) readHooks() {
	if m.image == nil {
		return // TrueNAS and Unraid have no place for them
	}
	add := func(s source, undo i18n.Text) {
		if !strings.Contains(s.path, "cefiro-gpu-manager") && strings.Contains(s.text, "driver_override") {
			m.hooks = append(m.hooks, hook{s, undo})
		}
	}
	rebuild := m.image.rebuild.String()
	for _, d := range m.image.others {
		for _, p := range host.Glob(m.h, d, "*") {
			files := host.Glob(m.h, p, "*")
			if len(files) == 0 {
				files = []string{p}
			}
			for _, p := range files {
				add(source{p, text(m.h, p)}, i18n.F("Abre %s y quita de él esta tarjeta, o llévate el archivo a otra carpeta si no hace nada más. Después ejecuta «%s» y vuelve a elegir el modo.",
					"Open %s and take this card out of it, or move the file to another folder if it does nothing else. Then run \"%s\" and choose the mode again.", p, rebuild))
			}
		}
	}
	for _, p := range m.modprobeFiles() {
		for l := range strings.Lines(text(m.h, p)) {
			if f := strings.Fields(l); len(f) < 3 || f[0] != "install" {
				continue
			}
			for _, s := range m.scripts(l) {
				add(s, i18n.F("Lo pone en marcha %s. Quita esta tarjeta del script, o la línea «install» de ese archivo si el script no hace nada más. Después ejecuta «%s» y vuelve a elegir el modo.",
					"%s is what starts it. Take this card out of the script, or the \"install\" line out of that file if the script does nothing else. Then run \"%s\" and choose the mode again.", p, rebuild))
			}
		}
	}
}

var (
	loneBDF = regexp.MustCompile(`\b(?:[0-9a-f]{4}:)?[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b`)
	pciID   = regexp.MustCompile(`\b[0-9a-f]{4}:[0-9a-f]{4}\b`)
)

// hookConflicts picks the ones that take this card. They work with variables, so
// what counts is the whole text and not a line. They are never edited: half a
// script inside the boot image can leave the host without starting.
func (m *machine) hookConflicts(g *model.GPU) []conflict {
	var out []conflict
	for _, k := range m.hooks {
		all := strings.ToLower(plainLine(k.text))
		if !strings.Contains(all, "driver_override") || !vfioName.MatchString(all) {
			continue
		}
		c := conflict{Conflict: model.Conflict{File: k.path, Explain: i18n.T(
			"Este script reserva la tarjeta para una VM en cada arranque, antes de que xe pueda tomarla.",
			"This script reserves the card for a VM at every boot, before xe can take it.")},
			makes: model.ModeVFIO, breaks: except(allModes, model.ModeVFIO), hand: k.undo}
		for l := range strings.Lines(k.text) {
			if l = strings.TrimSpace(l); l != "" && l[0] != '#' && strings.Contains(l, "driver_override") {
				c.Line = l
				break
			}
		}
		if as := loneBDF.FindAllString(all, -1); len(as) > 0 {
			if !slices.Contains(as, g.BDF) && !slices.Contains(as, strings.TrimPrefix(g.BDF, "0000:")) {
				continue
			}
		} else if !namesModel(all, g) {
			if pciID.MatchString(all) {
				continue
			}
			c = conflict{Conflict: c.Conflict}
			c.Explain = i18n.T("Este script reserva tarjetas para VM en cada arranque, pero no nombra cuáles. No lo toco. Si también reserva esta, no quedará como elijas aquí.",
				"This script reserves cards for VMs at every boot, but does not name which ones. I leave it alone. If it reserves this one too, it will not end up the way you choose here.")
		}
		out = append(out, c)
	}
	return out
}

// scripts reads the ones that a command line runs or hands to an interpreter. It
// asks first what each path is: opening a device or a pipe can block or do
// something, and a program is not a script.
func (m *machine) scripts(cmd string) []source {
	const enough = 256 << 10
	var paths []string
	for _, w := range strings.FieldsFunc(cmd, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"';&|()<>=", r) }) {
		p := path.Clean(strings.TrimLeft(w, "-@:+!"))
		if path.IsAbs(p) && !strings.HasPrefix(p, "/dev/") && !strings.HasPrefix(p, "/proc/") && !strings.HasPrefix(p, "/sys/") && !strings.HasPrefix(p, "/run/") && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	// It fails when one is missing, and still answers about the others.
	list, _ := ask(m.ctx, m.h, "stat", append([]string{"-L", "-c", "%F|%s|%n"}, paths...)...)
	var out []source
	for l := range strings.Lines(list) {
		f := strings.SplitN(strings.TrimSpace(l), "|", 3)
		if len(f) != 3 || f[0] != "regular file" {
			continue
		}
		if n, err := strconv.Atoi(f[1]); err != nil || n > enough {
			continue
		}
		if t := text(m.h, f[2]); strings.HasPrefix(t, "#!") || strings.HasSuffix(f[2], ".sh") || t != "" && strings.IndexByte(t[:min(len(t), 512)], 0) < 0 {
			out = append(out, source{f[2], t})
		}
	}
	return out
}

// rival is a service of somebody else that creates partitions, or an init script of
// TrueNAS, which is what plays that part there.
type rival struct {
	source          // the unit, without its commands
	name   string   // how it is called on the page, and by the plans
	line   string   // the command that does it
	parts  []string // of its scripts, those that decide about some card
	vague  bool     // what it does depends on something that cannot be told from here
	// How it is told to run at boot, or not to: first the command, then in words.
	start, stop host.Cmd
	on, off     i18n.Text
}

// webUnit is the app itself, when it is installed without Docker.
const webUnit = "cefiro-gpu-manager.service"

// unitNote is a comment, which may be in the middle of a command that goes on.
var unitNote = regexp.MustCompile(`(?m)^[ \t]*[#;].*\n`)

var execLine = regexp.MustCompile(`(?m)^\s*Exec(?:Condition|Start|StartPre|StartPost)\s*=.*$`)

func (m *machine) readRivals() {
	for _, p := range host.Glob(m.h, unitDir, "*.service") {
		name := path.Base(p)
		if name == Unit || name == webUnit {
			continue
		}
		on := m.enabled(name)
		if !on && !strings.HasPrefix(name, "arc-") {
			continue
		}
		unit := strings.ReplaceAll(unitNote.ReplaceAllString(text(m.h, p), ""), "\\\n", " ")
		r := rival{source: source{p, uncommented(execLine.ReplaceAllString(unit, ""))}, name: name,
			start: onHost("systemctl", "enable", name), stop: onHost("systemctl", "disable", name),
			on: i18n.F("systemctl enable %s", "systemctl enable %s", name), off: i18n.F("con «systemctl disable %s»", "with \"systemctl disable %s\"", name)}
		r.vague = depend.MatchString(unit)
		for _, l := range execLine.FindAllString(unit, -1) {
			m.runs(&r, l)
		}
		if !on {
			m.idle = append(m.idle, r)
		} else if r.line != "" {
			m.rivals = append(m.rivals, r)
		}
	}
	for _, s := range m.nas.others {
		does := s.Command
		if s.Type == "SCRIPT" {
			does = s.Script
		}
		if does == "" {
			continue
		}
		name := fmt.Sprintf("TrueNAS Init Script %d", s.ID)
		if files := m.scripts(does); len(files) > 0 {
			name = path.Base(files[0].path) + " (" + name + ")"
		}
		set := func(on bool) host.Cmd {
			return onHost("midclt", "call", "initshutdownscript.update", strconv.Itoa(s.ID), jsonText(map[string]any{"enabled": on}))
		}
		const where = "System → Advanced Settings → Init/Shutdown Scripts"
		r := rival{source: source{path: name}, name: name, start: set(true), stop: set(false),
			on: i18n.F("actívalo en «%s»", "enable it in \"%s\"", where), off: i18n.F("en «%s»", "in \"%s\"", where)}
		if m.runs(&r, does); r.line == "" {
			continue
		}
		if s.Enabled {
			m.rivals = append(m.rivals, r)
		} else {
			m.idle = append(m.idle, r)
		}
	}
}

// runs adds a command to what a rival does, with the part of each script that it calls.
func (m *machine) runs(r *rival, command string) {
	parts := []string{uncommented(command)}
	does := parts[0]
	if c := shellC.FindStringSubmatchIndex(does); c != nil { // sh -c '...'
		quote, end := does[c[2]], c[3]
		for end < len(does) && does[end] != quote {
			if does[end] == '\\' && quote == '"' {
				end++
			}
			end++
		}
		if end < len(does) {
			before, after := does[:c[0]], does[end+1:]
			parts = []string{does[c[3]:end], before, strings.TrimLeft(after, "; ")}
			r.vague = r.vague || !oneRun.MatchString(before) || !redirects.MatchString(after)
		}
	}
	for _, s := range m.scripts(command) {
		t := uncommented(s.text)
		args, known := given(command, s.path)
		if !known {
			args = []string{""}
		}
		for _, a := range args {
			p, ok := part(t, a, known)
			parts = append(parts, p)
			r.vague = r.vague || !ok
		}
		// Every time that it is run counts.
		runs := strings.Split(uncommented(command), s.path)
		for i, before := range runs[:len(runs)-1] {
			if i > 0 { // after the one before, with its arguments
				_, next, found := strings.Cut(before, ";")
				if before = next; !found || strings.ContainsAny(strings.Split(runs[i], ";")[0], "&|") {
					before = "?"
				}
			}
			r.vague = r.vague || !oneRun.MatchString(before)
		}
		r.vague = r.vague || len(runs) == 1
	}
	for _, p := range parts {
		if len(changes(p)) > 0 {
			r.parts = append(r.parts, p)
			if r.line == "" {
				r.line = strings.TrimSpace(command)
			}
		}
	}
}

// rival finds one by its name.
func (m *machine) rival(name string) rival {
	i := slices.IndexFunc(m.rivals, func(r rival) bool { return r.name == name })
	if i < 0 {
		return rival{name: name}
	}
	return m.rivals[i]
}

// unitConflicts finds the rivals that split the card, like the arc-sriov.service
// that owners wrote before this app existed.
func (m *machine) unitConflicts(g *model.GPU) []conflict {
	var out []conflict
	for _, r := range m.rivals {
		name := r.name
		makes, sure := m.does(r, g)
		c := conflict{Conflict: model.Conflict{File: r.path, Line: r.line}}
		switch {
		case makes == "":
			continue
		case !sure && makes == model.ModeVFIO:
			c.Explain = i18n.T(
				name+" puede quitarle la tarjeta a xe en cada arranque para dársela a una VM, pero no he podido comprobarlo. No lo toco. Si lo hace, desactívalo a mano "+r.off.ES+": pasarla de un driver a otro con el host ya en marcha ha llegado a colgar equipos enteros.",
				name+" may take the card away from xe at every boot to give it to a VM, but I could not check it. I leave it alone. If it does, disable it by hand "+r.off.EN+": moving it from one driver to another with the host already running has hung whole machines.")
		case !sure:
			c.Explain = i18n.T(
				name+" puede crear particiones en esta tarjeta al arrancar, pero no he podido comprobarlo. No lo toco, porque podría ser de otra, como una de red, o hacer algo más. Si es de esta, desactívalo a mano "+r.off.ES+": se estorbaría con lo que elijas aquí.",
				name+" may create partitions on this card at boot, but I could not check it. I leave it alone, because it could be for another one, such as a network card, or do something else. If it is for this one, disable it by hand "+r.off.EN+": it would get in the way of what you choose here.")
		case makes == model.ModeVFIO:
			c.makes, c.breaks, c.unit = makes, allModes, name
			c.Explain = i18n.F("%s le quita la tarjeta a xe en cada arranque para dársela a una VM, con el host ya en marcha, y eso ha llegado a colgar equipos enteros. Cefiro lo deja decidido desde el arranque.",
				"%s takes the card away from xe at every boot to give it to a VM, with the host already running, which has hung whole machines. Cefiro settles it from boot on.", name)
		default:
			c.makes, c.breaks, c.unit = makes, allModes, name
			c.Explain = i18n.F("%s reparte la tarjeta en cada arranque con su propia configuración, y para eso la pasa a xe aunque la hayas reservado. Con Cefiro haciendo lo mismo, el segundo en llegar fallaría.",
				"%s splits the card at every boot with settings of its own, and moves it to xe to do so even if you have reserved it. With Cefiro doing the same, whoever comes second would fail.", name)
		}
		out = append(out, c)
	}
	return out
}

const (
	unraidVFIO  = "/boot/config/vfio-pci.cfg"
	unraidSRIOV = "/boot/config/sriov.cfg"
)

// devices splits a line such as "BIND=0000:03:00.0|8086:e212 ..." of Unraid.
func devices(t, key string) []string {
	for l := range strings.Lines(t) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
			return strings.Fields(strings.Trim(v, `"`))
		}
	}
	return nil
}

// without removes the entries of some addresses, and the whole text with the last.
func without(t, key string, bdfs ...string) string {
	left := slices.DeleteFunc(devices(t, key), func(d string) bool {
		return slices.ContainsFunc(bdfs, func(b string) bool { return b != "" && slices.Contains(strings.Split(d, "|"), b) })
	})
	if len(left) == 0 {
		return ""
	}
	return key + "=" + strings.Join(left, " ") + "\n"
}

func (m *machine) unraidConflicts(g *model.GPU, mine model.Mode) []conflict {
	var out []conflict
	names := func(d string) bool { return slices.Contains(strings.Split(d, "|"), g.BDF) }
	for _, d := range devices(text(m.h, unraidVFIO), "BIND") {
		if names(d) && mine != model.ModeVFIO {
			out = append(out, conflict{Conflict: model.Conflict{File: unraidVFIO, Line: d, Explain: i18n.T(
				"La tarjeta está marcada en Herramientas → Dispositivos del sistema de Unraid para quedar reservada para una VM desde el arranque.",
				"The card is ticked in Unraid's Tools → System Devices to be reserved for a VM from boot.")},
				makes: model.ModeVFIO, breaks: except(allModes, model.ModeVFIO)})
		}
	}
	for _, d := range devices(text(m.h, unraidSRIOV), "VFS") {
		if names(d) {
			out = append(out, conflict{Conflict: model.Conflict{File: unraidSRIOV, Line: d, Explain: i18n.T(
				"Unraid crea particiones por su cuenta al arrancar, sin repartir la VRAM ni los turnos de GPU. El que llegue segundo fallará.",
				"Unraid creates partitions at boot on its own, without sharing out the VRAM or the GPU time. Whoever comes second will fail.")},
				makes: model.ModeSRIOV, breaks: hostModes,
				patch: func(t string) string { return without(t, "VFS", g.BDF) }})
		}
	}
	return out
}

func jsonText(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // plain data: cannot happen
	}
	return string(b)
}

// clear sets aside what prevents a mode, and returns what it was.
func (c *change) clear(g *model.GPU, mine, mode model.Mode) []conflict {
	var hit []conflict
	scripts := map[string]int{} // edited here, with one of the lines taken out
	title := i18n.T("Aparta un ajuste que lo impediría", "Sets aside a setting that would prevent it")
	for _, k := range c.m.conflicts(g, mine) {
		if !slices.Contains(k.breaks, mode) {
			continue
		}
		hit = append(hit, k)
		if c.setAside(title, k); k.File == rcLocal || k.File == unraidGo {
			scripts[k.File] = len(hit) - 1
		}
	}
	for _, f := range c.files {
		if i, ok := scripts[f.path]; ok && !c.m.wellWritten(f.content) {
			hit[i].hand = byHand(f.path)
		}
	}
	return hit
}

// setAside takes out a setting of somebody else, when that can be done from here.
func (c *change) setAside(title i18n.Text, k conflict) {
	switch {
	case k.param != nil && k.param.list:
		// One by one: the parameter may be there several times, with a few in each.
		for v := range strings.SplitSeq(k.param.val, ",") {
			c.edits = append(c.edits, edit{param{key: k.param.key, val: v, list: true}, false})
		}
	case k.param != nil:
		c.edits = append(c.edits, edit{*k.param, false})
	case k.unit != "":
		c.units = append(c.units, k.unit)
	case k.drop:
		c.gone = append(c.gone, k.File)
	case k.patch != nil:
		c.patch(title, k.File, k.patch)
		// The images carry a copy of the settings of the kernel modules and of udev.
		c.image = c.image || c.m.image != nil && k.File != rcLocal && !strings.HasPrefix(k.File, "/etc/cron") && !strings.HasPrefix(k.File, "/var/")
	}
}

// audioOf is the sound device of a card, checked to be one.
func (m *machine) audioOf(g *model.GPU) string {
	if g.Audio == "" || !pci.IsBDF(g.Audio) {
		return ""
	}
	return g.Audio
}
