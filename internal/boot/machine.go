package boot

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
)

// Unit is the systemd service that prepares the cards before the guests start.
const Unit = "cefiro-gpu-manager-provision.service"

const (
	unitDir  = "/etc/systemd/system"
	unitPath = unitDir + "/" + Unit
)

// off is the way out when the host starts without a screen: added by hand from
// the boot menu, it makes everything that Cefiro does at boot stand aside. What
// TrueNAS and Unraid do for us it cannot stop.
var off = param{key: "cefiro-gpu-manager.off", val: "1"}

// machine is how a host starts, read once.
type machine struct {
	ctx    context.Context
	h      host.Host
	info   model.HostInfo
	gpus   []*model.GPU
	loader string // as in model.BootState
	image  *imageTool
	line   string // kernel command line of the next boot
	// held are the devices reserved in the initramfs by Cefiro.
	held   []entry
	nas    nasState
	svc    service
	rivals []rival // those that run at boot
	idle   []rival // those that no longer do
	hooks  []hook
	rcRuns bool // the start-up script runs at boot
	seen   Seen
}

// Seen is what the kernel's log has told about this machine.
type Seen struct {
	// Hang: the IOMMU has waited in vain for a card, as before the whole host hangs.
	Hang bool
	// NoRoom: there were no addresses left for the partitions.
	NoRoom bool
}

// service is the boot service as it is installed.
type service struct {
	dir, bin  string
	installed bool
	enabled   bool
	cfg       *config.Config // what it will apply
}

// nasState is what TrueNAS's middleware keeps.
type nasState struct {
	Options  string     `json:"kernel_extra_options"`
	Isolated []string   `json:"isolated_gpu_pci_ids"`
	script   *nasScript // ours
	others   []nasScript
	err      error
}

// nasScript is one of TrueNAS's init scripts.
type nasScript struct {
	ID      int    `json:"id"`
	Type    string `json:"type"` // COMMAND or SCRIPT
	Command string `json:"command"`
	Script  string `json:"script"` // the file, when it is one
	When    string `json:"when"`
	Comment string `json:"comment"`
	Enabled bool   `json:"enabled"`
}

func read(ctx context.Context, h host.Host, info model.HostInfo, gpus []*model.GPU) *machine {
	m := &machine{ctx: ctx, h: h, info: info, gpus: gpus}
	if info.Problem != "" {
		return m
	}
	if info.Platform == model.TrueNAS {
		m.readNAS()
	}
	m.loader = findLoader(h, info)
	m.image = findImageTool(h, info)
	m.line = m.nextLine()
	if m.image != nil {
		m.held = parseEntries(text(h, m.image.script))
	}
	m.readService()
	m.readRivals()
	m.readHooks()
	m.rcRuns = m.executable(rcLocal)
	return m
}

// appliance reports whether the system reserves the cards by itself, with a
// setting of its own that we only fill in.
func (m *machine) appliance() bool {
	return m.info.Platform == model.TrueNAS || m.info.Platform == model.Unraid
}

// ask runs a command that only reads.
func ask(ctx context.Context, h host.Host, name string, args ...string) (string, error) {
	return host.Output(ctx, h, host.Cmd{Name: name, Args: args, OnHost: true, Timeout: 30 * time.Second})
}

func (m *machine) midclt(out any, args ...string) error {
	s, err := ask(m.ctx, m.h, "midclt", append([]string{"call"}, args...)...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(s), out)
}

func (m *machine) readNAS() {
	if m.nas.err = m.midclt(&m.nas, "system.advanced.config"); m.nas.err == nil {
		m.readScript()
	}
}

func (m *machine) readScript() {
	var all []nasScript
	if m.nas.err = m.midclt(&all, "initshutdownscript.query"); m.nas.err != nil {
		return
	}
	m.nas.script, m.nas.others = nil, nil
	for i, s := range all {
		if s.Comment == nasComment {
			m.nas.script = &all[i]
		} else if s.When != "SHUTDOWN" {
			m.nas.others = append(m.nas.others, s)
		}
	}
}

// nasComment identifies our init script in TrueNAS's list.
const nasComment = "cefiro-gpu-manager"

// unraidDir survives on the USB drive. The app's own directory does not serve:
// it is usually on the array, which is not there yet when the service runs.
const unraidDir = "/boot/config/cefiro-gpu-manager"

func (m *machine) readService() {
	s := &m.svc
	s.dir, s.bin = "/etc/cefiro-gpu-manager", "/usr/local/sbin/cefiro-gpu-manager"
	switch m.info.Platform {
	case model.TrueNAS:
		s.dir, s.bin = "", ""
		if m.nas.script != nil {
			if bin, _, ok := strings.Cut(m.nas.script.Command, " "); ok {
				s.dir, s.bin = path.Dir(bin), bin
			}
			s.installed, s.enabled = true, m.nas.script.Enabled
		}
	case model.Unraid:
		s.dir, s.bin = unraidDir, unraidDir+"/cefiro-gpu-manager"
		s.installed = strings.Contains(text(m.h, unraidGo), goBegin)
		s.enabled = s.installed
	default:
		s.installed = m.h.Exists(unitPath)
		s.enabled = s.installed && m.enabled(Unit)
	}
	if s.installed && s.dir != "" {
		s.cfg, _ = config.Parse([]byte(text(m.h, s.dir+"/config.json")))
	}
}

// enabled looks for the links that systemd leaves for a unit.
func (m *machine) enabled(unit string) bool {
	for _, d := range host.Glob(m.h, unitDir, "*.*") {
		if strings.HasSuffix(d, ".wants") || strings.HasSuffix(d, ".requires") {
			if _, err := m.h.Readlink(d + "/" + unit); err == nil {
				return true
			}
		}
	}
	return false
}

// loaderInfo is an EFI variable where the loader leaves its name.
const loaderInfo = "/sys/firmware/efi/efivars/LoaderInfo-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f"

func findLoader(h host.Host, info model.HostInfo) string {
	switch info.Platform {
	case model.TrueNAS:
		return "truenas"
	case model.Unraid:
		return "unraid"
	}
	name := strings.ReplaceAll(sys(h, loaderInfo), "\x00", "") // UTF-16
	other := h.Exists("/etc/kernel/cmdline") || len(entryFiles(h)) > 0 || len(host.Glob(h, "/etc/cmdline.d", "*.conf")) > 0
	switch grub := h.Exists("/etc/default/grub"); {
	case strings.Contains(name, "systemd-boot"):
		return "systemd-boot"
	// /etc/default/grub is also there on hosts that start with something else.
	// GRUB announces itself in the command line.
	case grub && (!other || strings.Contains(info.Cmdline, "BOOT_IMAGE=")):
		return "grub"
	case other:
		return "systemd-boot"
	}
	return ""
}

// entryFiles are the boot entries in the format of the Boot Loader Specification,
// oldest kernel first, without the rescue ones.
func entryFiles(h host.Host) []string {
	for _, d := range []string{"/boot/loader/entries", "/efi/loader/entries", "/boot/efi/loader/entries"} {
		if f := host.Glob(h, d, "*.conf"); len(f) > 0 {
			f = slices.DeleteFunc(f, func(p string) bool {
				return strings.Contains(p, "rescue") || strings.Contains(p, "fallback")
			})
			slices.SortFunc(f, comparePathVer)
			return f
		}
	}
	return nil
}

// comparePathVer compares paths with natural numeric ordering (so 6.17 > 6.9).
func comparePathVer(a, b string) int {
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

func grubConfig(h host.Host) string {
	for _, p := range []string{"/boot/grub/grub.cfg", "/boot/grub2/grub.cfg"} {
		if h.Exists(p) {
			return p
		}
	}
	for _, d := range host.Glob(h, "/boot/efi/EFI", "*") {
		if p := d + "/grub.cfg"; h.Exists(p) {
			return p
		}
	}
	return ""
}

func grubEnvOpts(h host.Host) string {
	for _, p := range []string{"/boot/grub2/grubenv", "/boot/grub/grubenv"} {
		for l := range strings.Lines(text(h, p)) {
			if v, ok := strings.CutPrefix(strings.TrimRight(l, "\r\n"), "kernelopts="); ok {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

func grubbyDefault(ctx context.Context, h host.Host) string {
	if ctx == nil {
		ctx = context.Background()
	}
	s, err := host.Output(ctx, h, host.Cmd{Name: "grubby", Args: []string{"--info=DEFAULT"}, OnHost: true, Safe: true, Timeout: 10 * time.Second})
	if err != nil {
		return ""
	}
	for l := range strings.Lines(s) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "args="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

// optionsAt finds where the parameters begin in a line of a boot menu, or -1.
// key is the first word of the line; skip, how many words follow before them.
func optionsAt(line string, skip int, keys ...string) int {
	f := strings.Fields(line)
	if len(f) <= skip || !slices.Contains(keys, strings.ToLower(f[0])) {
		return -1
	}
	at := 0
	for _, w := range f[:1+skip] {
		at += strings.Index(line[at:], w) + len(w)
	}
	for at < len(line) && (line[at] == ' ' || line[at] == '\t') {
		at++
	}
	return at
}

func grubLine(l string) int  { return optionsAt(l, 1, "linux", "linuxefi", "linux16") }
func entryLine(l string) int { return optionsAt(l, 0, "options") }

// syslinuxLine picks the menu entries that start Unraid. The safe mode ones are
// left alone, as a way back.
func syslinuxLine(l string) int {
	if strings.Contains(l, "unraidsafemode") || !strings.Contains(l, "bzroot") {
		return -1
	}
	return optionsAt(l, 0, "append")
}

func unraidGrubLine(l string) int {
	if strings.Contains(l, "unraidsafemode") || !strings.Contains(l, "bzimage") {
		return -1
	}
	return grubLine(l)
}

const (
	syslinuxCfg = "/boot/syslinux/syslinux.cfg"
	unraidGrub  = "/boot/grub/grub.cfg"
)

// first returns the parameters of the first line that pick chooses.
func first(text string, pick func(string) int) (string, bool) {
	for l := range strings.Lines(text) {
		if at := pick(l); at >= 0 {
			return strings.TrimSpace(l[at:]), true
		}
	}
	return "", false
}

// nextLine is the command line that the next boot will use, or the current one
// when it cannot be read.
func (m *machine) nextLine() string {
	h := m.h
	switch m.loader {
	case "truenas":
		// TrueNAS writes its own parameters and adds the ones it is given.
		own := []string{}
		for _, t := range strings.Fields(m.info.Cmdline) {
			if slices.Contains(nasOwn, t) {
				own = append(own, t)
			}
		}
		return strings.TrimSpace(strings.Join(own, " ") + " " + m.nas.Options)
	case "unraid":
		if l, ok := first(text(h, unraidGrub), unraidGrubLine); ok {
			return l
		}
		if l, ok := first(text(h, syslinuxCfg), syslinuxLine); ok {
			return l
		}
	case "grub":
		if !m.usesGrubby() {
			if l, ok := first(text(h, grubConfig(h)), grubLine); ok {
				return l
			}
		}
	}
	if m.usesGrubby() {
		if l := grubbyDefault(m.ctx, h); l != "" {
			return l
		}
	}
	if m.loader != "grub" || m.usesGrubby() {
		if f := entryFiles(h); len(f) > 0 {
			if l, ok := first(text(h, f[len(f)-1]), entryLine); ok {
				if strings.Contains(l, "$kernelopts") {
					if opts := grubEnvOpts(h); opts != "" {
						l = strings.TrimSpace(strings.ReplaceAll(l, "$kernelopts", opts))
					}
				}
				return l
			}
		}
		var parts []string
		for _, p := range m.lineFiles() {
			if l := plainLine(text(h, p)); l != "" {
				parts = append(parts, l)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return m.info.Cmdline
}

// nasOwn are the parameters that TrueNAS always sets.
var nasOwn = []string{"intel_iommu=on", "amd_iommu=on", "iommu=pt"}

func (m *machine) usesGrubby() bool {
	return m.loader == "grub" && host.HasCommand(m.h, "grubby") && len(entryFiles(m.h)) > 0
}

// lineFiles are the files that hold just the command line, for the kernels or
// unified images installed from now on.
func (m *machine) lineFiles() []string {
	if f := host.Glob(m.h, "/etc/cmdline.d", "*.conf"); len(f) > 0 {
		return f
	}
	if m.h.Exists("/etc/kernel/cmdline") {
		return []string{"/etc/kernel/cmdline"}
	}
	return nil
}

// plainLine is the text of such a file without its comments.
func plainLine(t string) string {
	var out []string
	for l := range strings.Lines(t) {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			out = append(out, l)
		}
	}
	return strings.Join(out, " ")
}

// grubFiles are the sources of GRUB's configuration, in the order they apply.
func (m *machine) grubFiles() []source {
	out := []source{{"/etc/default/grub", text(m.h, "/etc/default/grub")}}
	for _, p := range host.Glob(m.h, "/etc/default/grub.d", "*.cfg") {
		out = append(out, source{p, text(m.h, p)})
	}
	return out
}

// lineFile names the file where a parameter of the next boot is written.
func (m *machine) lineFile(p param) string {
	switch m.loader {
	case "truenas":
		return "TrueNAS: kernel_extra_options"
	case "unraid":
		return syslinuxCfg
	case "grub":
		for _, f := range m.grubFiles() {
			for _, name := range []string{grubAll, grubDefault} {
				vs, _ := assignments(f.text, name)
				if slices.ContainsFunc(vs, func(v value) bool { return has(f.text[v.from:v.to], p) }) {
					return f.path
				}
			}
		}
	}
	for _, f := range append(m.lineFiles(), entryFiles(m.h)...) {
		if has(plainLine(text(m.h, f)), p) {
			return f
		}
	}
	return "/etc/default/grub"
}

// entry is a device reserved at boot.
type entry struct {
	bdf, ids, driver string
	// owner is the card, on the line of its audio device.
	owner string
}

var entryLineRE = regexp.MustCompile(`(?m)^\s*want (\S+) (\S+) (\S+)(?: # audio of (\S+))?\s*$`)

func parseEntries(script string) []entry {
	var out []entry
	for _, m := range entryLineRE.FindAllStringSubmatch(script, -1) {
		out = append(out, entry{m[1], m[2], m[3], m[4]})
	}
	return out
}

// ids identifies a card in the script: "0x8086:0xe212:0x8086:0x1114".
func ids(g *model.GPU) string {
	return "0x" + g.Vendor + ":0x" + g.Device + ":0x" + g.SubVendor + ":0x" + g.SubDevice
}

func modeOf(driver string) model.Mode {
	switch driver {
	case "xe":
		return model.ModeXe
	case "":
		return ""
	case "none":
		return model.ModeNone
	}
	return model.ModeVFIO
}

// now is the mode in force.
func now(g *model.GPU) model.Mode {
	switch {
	case g.Driver == "":
		return model.ModeNone
	case g.Driver != "xe":
		return model.ModeVFIO
	case g.NumVFs > 0:
		return model.ModeSRIOV
	}
	return model.ModeXe
}

// next is what the settings on disk will make of a card, ours or not.
func (m *machine) next(g *model.GPU) model.Mode {
	if m.info.Problem != "" {
		return now(g)
	}
	stopped := has(m.line, off)
	if !stopped {
		for _, e := range m.held {
			if e.bdf == g.BDF && strings.HasPrefix(ids(g), e.ids) {
				return modeOf(e.driver)
			}
		}
	}
	// Being reserved beats having xe forbidden, and this beats being split.
	mode := model.ModeXe
	order := []model.Mode{model.ModeXe, model.ModeSRIOV, model.ModeNone, model.ModeVFIO}
	for _, c := range m.conflicts(g, "") {
		if slices.Index(order, c.makes) > slices.Index(order, mode) {
			mode = c.makes
		}
	}
	if mode == model.ModeVFIO || mode == model.ModeNone {
		return mode
	}
	if !stopped && m.svc.enabled && m.svc.cfg != nil {
		if c := m.svc.cfg.Cards[g.BDF]; c != nil && c.Matches(g) && c.Mode == model.ModeSRIOV {
			return model.ModeSRIOV
		}
	}
	return mode
}

// stale reports whether the card of a reservation is no longer at that address.
// A sound device goes with its card, because all of them have the same id.
func (m *machine) stale(e entry) bool {
	if e.owner != "" {
		return !slices.ContainsFunc(m.held, func(o entry) bool { return o.owner == "" && o.bdf == e.owner && !m.stale(o) })
	}
	v, d, sv, sd := pci.ID(m.h, e.bdf)
	return !strings.HasPrefix("0x"+v+":0x"+d+":0x"+sv+":0x"+sd, e.ids)
}

// leftBehind lists those reservations, without the sound devices.
func (m *machine) leftBehind() []model.StaleEntry {
	out := []model.StaleEntry{}
	for _, e := range m.held {
		if f := strings.Split(strings.ReplaceAll(e.ids, "0x", ""), ":"); e.owner == "" && m.stale(e) {
			s := model.StaleEntry{BDF: e.bdf, IDs: strings.Join(f, ":"), Mode: modeOf(e.driver)}
			if len(f) == 4 {
				s.IDs = f[0] + ":" + f[1] + "/" + f[2] + ":" + f[3]
			}
			out = append(out, s)
		}
	}
	return out
}

// twins are the other cards sharing this PCI device ID.
func (m *machine) twins(g *model.GPU) []string {
	var out []string
	for _, o := range m.gpus {
		if o.BDF != g.BDF && o.Device == g.Device {
			out = append(out, o.BDF)
		}
	}
	return out
}

// twinModels lists the distinct model names of the other cards sharing g's PCI
// device ID, and reports whether any differs from g.Model (as with B65 and B65
// Super on 8086:e222).
func (m *machine) twinModels(g *model.GPU) (models []string, mixed bool) {
	for _, o := range m.gpus {
		if o.BDF == g.BDF || o.Device != g.Device {
			continue
		}
		if !slices.Contains(models, o.Model) {
			models = append(models, o.Model)
		}
		if o.Model != g.Model {
			mixed = true
		}
	}
	return models, mixed
}

// why explains what prevents Cefiro from managing how this host starts.
func (m *machine) why() i18n.Text {
	switch {
	case m.info.Problem != "":
		return i18n.T("El contenedor no llega al host. Necesita «privileged: true» y «pid: host» en su configuración.",
			"The container cannot reach the host. It needs \"privileged: true\" and \"pid: host\" in its configuration.")
	case m.info.Virtual != "":
		return i18n.F("Esto no es el equipo físico, sino algo que corre dentro de él (%s). El driver de la tarjeta al arrancar se decide en el host: instala Cefiro allí.",
			"This is not the physical machine but something running inside it (%s). Which driver takes the card at boot is decided on the host: install Cefiro there.", m.info.Virtual)
	case m.nas.err != nil:
		return i18n.F("TrueNAS no responde a las consultas de configuración (midclt): %s", "TrueNAS is not answering configuration queries (midclt): %s", m.nas.err.Error())
	case m.h.Exists("/run/ostree-booted"):
		return i18n.T("Este sistema es inmutable (rpm-ostree) y guarda el arranque de otra manera, que Cefiro no maneja todavía. La monitorización y el resto de funciones sí sirven.",
			"This is an immutable system (rpm-ostree). It stores its boot settings in a way Cefiro does not handle yet. Monitoring and everything else do work.")
	case platform.Fixed(m.h):
		return i18n.T("Este sistema es de solo lectura y se actualiza entero (transactional-update). Cefiro todavía no sabe cambiar su arranque. La monitorización y el resto de funciones sí sirven.",
			"This system is read-only and is updated whole (transactional-update). Cefiro cannot change how it starts yet. Monitoring and everything else do work.")
	case m.info.Platform == model.SUSE && (m.loader == "systemd-boot" || len(entryFiles(m.h)) > 0):
		return i18n.T("Este sistema arranca con las entradas que gestiona sdbootutil, y Cefiro todavía no sabe cambiarlas: en SUSE solo maneja el GRUB de siempre. La monitorización y el resto de funciones sí sirven.",
			"This system starts from the entries that sdbootutil manages, and Cefiro cannot change them yet: on SUSE it only handles the usual GRUB. Monitoring and everything else do work.")
	case m.loader == "" || m.image == nil && !m.appliance():
		return i18n.T("No reconozco cómo arranca este sistema: hace falta GRUB o systemd-boot, y initramfs-tools, dracut o mkinitcpio. La monitorización y el resto de funciones sí sirven.",
			"I do not recognise how this system starts: it takes GRUB or systemd-boot, and initramfs-tools, dracut or mkinitcpio. Monitoring and everything else do work.")
	}
	return i18n.Text{}
}

// find returns a card by address, as it is now.
func (m *machine) find(bdf string) *model.GPU {
	for _, g := range m.gpus {
		if g.BDF == bdf {
			return g
		}
	}
	return nil
}

// audioIDs identifies the sound device of a card.
func (m *machine) audioIDs(bdf string) string {
	v, d, _, _ := pci.ID(m.h, bdf)
	return "0x" + v + ":0x" + d
}
