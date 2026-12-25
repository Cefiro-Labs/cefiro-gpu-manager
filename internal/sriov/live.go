package sriov

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

const (
	mib = int64(1) << 20
	// page is what xe rounds a quota up to.
	page = 2 * mib
	// spare is the least that must stay with the host. The driver only respects it
	// when it does the sharing itself: with explicit quotas it is up to us.
	spare = 128 * mib

	quantum = "exec_quantum_ms"
	timeout = "preempt_timeout_us"

	// The card's firmware silently clamps to these, while the kernel still reads
	// back what was asked for.
	maxQuantumMS = 100_000
	maxTimeoutUS = 100_000_000

	// The turns to assume when the real ones cannot be known. Never 0, which means
	// without limit; these are the ones xe itself uses since 7.2.
	usualQuantumMS = 16
	usualTimeoutUS = 16_000
)

// port is the way this kernel offers to share out a card.
type port struct {
	h      host.Host
	bdf    string
	method string // as in model.SRIOVState
	quotas bool   // the VRAM of each VF can be read and set
	sched  bool   // and so can the turns
	locked bool   // Secure Boot lockdown: debugfs is out of reach
}

func (p port) debug(elem string) string { return "/sys/kernel/debug/dri/" + p.bdf + "/" + elem }

// name of a function in the driver's files: 0 is the host.
func name(fn int) string {
	if fn == 0 {
		return "pf"
	}
	return "vf" + strconv.Itoa(fn)
}

// detect looks for files, never at the version: the ABI documentation names the
// wrong kernel for vram_quota, and distributions backport.
func detect(h host.Host, bdf string) port {
	p := port{h: h, bdf: bdf}
	switch {
	case h.Exists(pci.Dev(bdf, "sriov_admin/vf1/profile/vram_quota")):
		p.method = "sysfs"
	case h.Exists(pci.Dev(bdf, "sriov_admin")):
		p.method = "mixed"
	default:
		p.method = "debugfs"
	}
	lock, err := host.ReadString(h, "/sys/kernel/security/lockdown")
	if err != nil && h.Info().Container {
		lock, err = host.ReadString(h, "/proc/1/root/sys/kernel/security/lockdown")
	}
	p.locked = err == nil && lock != "" && !strings.Contains(lock, "[none]")
	_, err = host.ReadInt(h, p.quota(1))
	p.quotas = err == nil && (p.method == "sysfs" || !p.locked)
	// By existence: while the GTs differ they cannot be read, but they can be set.
	p.sched = len(p.turns(0, quantum)) > 0 && h.Exists(p.turns(0, quantum)[0]) && (p.method != "debugfs" || !p.locked)
	return p
}

// quota is the file with the VRAM of a VF.
func (p port) quota(vf int) string {
	if p.method == "sysfs" {
		return pci.Dev(p.bdf, "sriov_admin", name(vf), "profile/vram_quota")
	}
	if f := p.debug("sriov/" + name(vf) + "/tile0/vram_quota"); p.h.Exists(f) {
		return f
	}
	return p.debug("gt0/" + name(vf) + "/lmem_quota")
}

// turns are the files with the quantum or the timeout of a function. In debugfs
// each GT has its own, and both must match.
func (p port) turns(fn int, attr string) []string {
	if p.method != "debugfs" {
		return []string{pci.Dev(p.bdf, "sriov_admin", name(fn), "profile", attr)}
	}
	var out []string
	for _, gt := range host.Glob(p.h, p.debug(""), "gt[0-9]*") {
		if f := gt + "/" + name(fn) + "/" + attr; p.h.Exists(f) {
			out = append(out, f)
		}
	}
	return out
}

// turn reads a quantum or a timeout: -1 when it cannot be read or the GTs differ.
func (p port) turn(fn int, attr string) int {
	v := int64(-1)
	for i, f := range p.turns(fn, attr) {
		n := host.ReadIntOr(p.h, f, -1)
		if n < 0 || i > 0 && n != v {
			return -1
		}
		v = n
	}
	return int(v)
}

// restore is the switch back to automatic sharing ("" when there is none). Any
// write to debugfs from 6.19 on leaves that mode: from then on the driver gives
// new VFs nothing, and takes nothing back when they go.
func (p port) restore() string {
	if f := p.debug("sriov/restore_auto_provisioning"); !p.locked && p.h.Exists(f) {
		return f
	}
	return ""
}

// live is a card and its sharing as they are now. Index 0 is the host.
type live struct {
	port
	g      *model.GPU
	vram   []int64
	eq, pt []int
	// broken lists VFs enabled without address space or contexts: they cannot work.
	// It happens when quotas were written through debugfs before creating them.
	broken []int
	// parked lists VFs that are not enabled and still hold VRAM.
	parked []int
	usable int64
	guess  bool // usable is an estimate
	window []int64
}

// turnsOf is what a function has, for showing and saving. Where turn cannot tell,
// it is what the first GT has: unknown must never pass for "no limit".
func (l *live) turnsOf(fn int) (eq, pt int, differ bool) {
	if !l.sched {
		return 0, 0, false
	}
	first := func(v int, attr string, usual int64) int {
		if v >= 0 {
			return v
		}
		differ = true
		return int(max(0, host.ReadIntOr(l.h, l.debug("gt0/"+name(fn)+"/"+attr), usual)))
	}
	eq = first(l.eq[fn], quantum, usualQuantumMS)
	pt = first(l.pt[fn], timeout, usualTimeoutUS)
	return eq, pt, differ
}

// look reads the sharing of a card already described by pci and guests.
func look(h host.Host, g *model.GPU) *live {
	l := &live{port: detect(h, g.BDF), g: g}
	l.usable, l.guess = usable(h, g)
	l.window = windows(h, g)
	for fn := 0; fn <= len(g.VFs); fn++ {
		vram, eq, pt := int64(-1), -1, -1
		if fn > 0 && l.quotas {
			vram = host.ReadIntOr(h, l.quota(fn), -1)
		}
		if l.sched {
			eq, pt = l.turn(fn, quantum), l.turn(fn, timeout)
		}
		l.vram, l.eq, l.pt = append(l.vram, vram), append(l.eq, eq), append(l.pt, pt)
		if fn > 0 && host.ReadIntOr(h, l.debug("gt0/"+name(fn)+"/ggtt_quota"), -1) == 0 {
			l.broken = append(l.broken, fn)
		}
	}
	for fn := len(g.VFs) + 1; l.quotas && fn <= g.TotalVFs; fn++ {
		if host.ReadIntOr(h, l.quota(fn), 0) > 0 {
			l.parked = append(l.parked, fn)
		}
	}
	return l
}

// read describes a card from scratch, guests included. It asks the driver who
// has each device open, because decisions depend on it.
func read(h host.Host, bdf string) *live {
	g := pci.Read(h, bdf)
	guests.FillExact(h, []*model.GPU{g})
	return look(h, g)
}

// usable is the VRAM the driver can hand out, a little under the nominal size.
func usable(h host.Host, g *model.GPU) (n int64, guess bool) {
	for _, f := range []string{"tile0/vram_mm", "vram0_mm"} {
		s, _ := host.ReadString(h, "/sys/kernel/debug/dri/"+g.BDF+"/"+f)
		for l := range strings.Lines(s) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "size:"); ok {
				if n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64); n > 0 {
					return n, false
				}
			}
		}
	}
	// This one goes through the driver and would wake a sleeping card.
	if g.Render != "" && g.Runtime != "suspended" {
		if n, _, err := h.VRAMUse(g.Render); err == nil && n > 0 {
			return n, false
		}
	}
	return (g.VRAMBytes - g.VRAMBytes/200) / page * page, true
}

// windows predicts the VRAM window of each VF for 1 to TotalVFs of them. The
// space was reserved at boot; the driver gives each VF the largest size its
// hardware has that fits in an equal part.
func windows(h host.Host, g *model.GPU) []int64 {
	sizes := vfBarSizes(pci.ReadConfig(h, g.BDF))
	if sizes == 0 {
		top := bits.Len64(uint64(g.VRAMBytes-1)) - 20 // the next power of two
		sizes = 1<<(max(top, 0)+1) - 1
	}
	out := make([]int64, 0, g.TotalVFs)
	for n := range g.TotalVFs {
		each := uint64(g.VFWindow / int64(n+1) / mib)
		fit := uint64(sizes) & (1<<bits.Len64(each) - 1)
		var w int64
		if fit > 0 {
			w = mib << (bits.Len64(fit) - 1)
		}
		out = append(out, w)
	}
	return out
}

// vfBarSizes reads the sizes that the VRAM window of a VF accepts, bit 0 being
// 1 MiB. It is the VF Resizable BAR capability; 0 when it cannot be read.
func vfBarSizes(c pci.Config) uint32 {
	const (
		capVFReBAR = 0x24
		vramBAR    = 2
	)
	p := c.ExtCap(capVFReBAR)
	if p == 0 || p+12 > len(c) {
		return 0
	}
	n := int((binary.LittleEndian.Uint32(c[p+8:]) >> 5) & 7)
	if n == 0 {
		n = 1
	} else if n > 6 {
		n = 6
	}
	for i := 0; i < n && p+12 <= len(c); i, p = i+1, p+8 {
		if ctrl := binary.LittleEndian.Uint32(c[p+8:]); ctrl&7 == vramBAR {
			return binary.LittleEndian.Uint32(c[p+4:]) >> 4
		}
	}
	return 0
}

// support says whether the card can be split now, and if not, why.
func support(h host.Host, g *model.GPU) (bool, i18n.Text) {
	switch r := pci.Regions(h, g.BDF); {
	case g.Survivability != "":
		return false, i18n.T("La tarjeta está en modo de recuperación de firmware: hasta repararlo no hace nada más.",
			"The card is in firmware recovery mode: it does nothing else until that is repaired.")
	case strings.Contains(g.Driver, "vfio"):
		return false, i18n.T("La tarjeta entera está reservada para una VM. Para repartirla tiene que arrancar con el driver xe: cámbialo en Arranque y reinicia.",
			"The whole card is reserved for one VM. To split it, it has to start with the xe driver: change it in Boot and restart.")
	case g.Driver != "xe":
		return false, i18n.T("Ningún driver maneja la tarjeta. Para repartirla hace falta xe: elígelo en Arranque y reinicia.",
			"No driver is running the card. Splitting it needs xe: choose it in Boot and restart.")
	case g.HWTotalVFs == 0 && g.TotalVFs == 0:
		return false, i18n.T("El firmware de esta tarjeta no ofrece SR-IOV, la función que la divide en varias. Depende de los datos de firmware (FWDATA): mira en Firmware si hay una versión que lo traiga.",
			"The firmware of this card does not offer SR-IOV, the feature that splits it. It depends on the firmware data (FWDATA): see in Firmware whether some version has it.")
	case g.TotalVFs == 0:
		return false, i18n.F("La tarjeta admite %d particiones, pero el driver no ofrece ninguna. Hace falta Linux 6.17 o posterior, y que no esté puesta la opción xe.max_vfs=0.",
			"The card can have %d partitions, but the driver offers none. It needs Linux 6.17 or later, and the option xe.max_vfs=0 must not be set.", g.HWTotalVFs)
	case len(r) > 9 && (r[9].Size == 0 || r[9].Start == 0):
		return false, i18n.T("La placa base no reservó espacio de direcciones para las particiones. En la BIOS, activa «SR-IOV», «Above 4G Decoding» y «Resizable BAR».",
			"The motherboard did not reserve address space for the partitions. In the BIOS, turn on \"SR-IOV\", \"Above 4G Decoding\" and \"Resizable BAR\".")
	}
	return true, i18n.Text{}
}

// limits explains what cannot be adjusted on a card that can be split.
func (l *live) limits() i18n.Text {
	switch {
	case l.quotas && l.sched:
		return i18n.Text{}
	case l.locked:
		return i18n.T("Con Secure Boot, este kernel no deja elegir la VRAM de cada partición: la reparte él a partes iguales. Se puede desde Linux 7.1, o desactivando Secure Boot.",
			"With Secure Boot, this kernel does not let the VRAM of each partition be chosen: it shares it out equally. It is possible from Linux 7.1 on, or with Secure Boot off.")
	}
	return i18n.T("No llego a /sys/kernel/debug, donde este kernel guarda el reparto de VRAM, así que la reparte él a partes iguales. Si usas Docker, el contenedor tiene que ser privilegiado.",
		"/sys/kernel/debug, where this kernel keeps the VRAM shares, is out of reach, so it shares the VRAM out equally. If you use Docker, the container has to be privileged.")
}

// automatic is about what the driver gives each of n VFs by itself on kernels
// where the VRAM cannot be chosen.
func (l *live) automatic(n int) int64 {
	return max(0, l.usable-spare) / int64(n) / page * page
}

// diff is what separates a card from a configuration.
type diff struct {
	create bool  // the number of VFs differs, or the ones there do not work
	vram   []int // VFs with another quota
	sched  []int // functions with other turns; 0 is the host
	driver []int // VFs meant for something else
}

func (d diff) none() bool {
	return !d.create && len(d.vram)+len(d.sched)+len(d.driver) == 0
}

func (l *live) diff(c model.SRIOVConfig) (d diff) {
	if len(l.g.VFs) != len(c.VFs) || len(l.broken) > 0 {
		d.create = true
	}
	for fn := 0; fn <= min(len(l.g.VFs), len(c.VFs)); fn++ {
		eq, pt := turns(c, fn)
		if l.sched && (l.eq[fn] != eq || l.pt[fn] != pt) {
			d.sched = append(d.sched, fn)
		}
		if fn == 0 {
			continue
		}
		if l.quotas && l.vram[fn] != roundUp(c.VFs[fn-1].VRAMMiB*mib) {
			d.vram = append(d.vram, fn)
		}
		if use(l.g.VFs[fn-1].Driver) != c.VFs[fn-1].Driver {
			d.driver = append(d.driver, fn)
		}
	}
	return d
}

func roundUp(n int64) int64 { return (n + page - 1) / page * page }

// turns of a function in a configuration.
func turns(c model.SRIOVConfig, fn int) (eq, pt int) {
	if fn == 0 {
		return c.HostQuantumMS, c.HostTimeoutUS
	}
	return c.VFs[fn-1].QuantumMS, c.VFs[fn-1].TimeoutUS
}

// use translates a driver to what VFConfig.Driver says. xe-vfio-pci is the
// variant of vfio-pci that some kernels choose for these cards.
func use(driver string) string {
	switch driver {
	case "":
		return "none"
	case "xe-vfio-pci":
		return "vfio-pci"
	}
	return driver
}

// Noted marks a split as saved by Cefiro on its own. The mark goes away when the person
// applies the split.
func Noted(c model.SRIOVConfig) *model.SRIOVConfig {
	c.VFs, c.Noted = slices.Clone(c.VFs), true
	return &c
}

// Same tells whether two splits give each VF, and the host, the same VRAM and turns. The
// drivers and the names do not count.
func Same(a, b model.SRIOVConfig) bool {
	a, err := normalize(a)
	b, err2 := normalize(b)
	if err != nil || err2 != nil || len(a.VFs) != len(b.VFs) {
		return false
	}
	for i := range a.VFs {
		a.VFs[i].Driver, a.VFs[i].Label = b.VFs[i].Driver, b.VFs[i].Label
	}
	return a.HostQuantumMS == b.HostQuantumMS && a.HostTimeoutUS == b.HostTimeoutUS && slices.Equal(a.VFs, b.VFs)
}

// Fill sets g.SRIOV and, on each enabled VF, VRAM, QuantumMS, TimeoutUS and
// Label. guests.Fill has run before.
func Fill(h host.Host, g *model.GPU, saved *config.Card) {
	s := model.SRIOVState{BarFor: []int64{}, Drift: []i18n.Text{}}
	defer func() { g.SRIOV = s }()
	if saved != nil && saved.SRIOV != nil {
		c := *saved.SRIOV
		c.VFs = append([]model.VFConfig{}, c.VFs...)
		s.Desired = &c
		s.Unused = saved.Staged != "" && saved.Staged == host.BootID(h)
		s.Staged = s.Unused && saved.Mode == model.ModeSRIOV
		// Once Cefiro makes the VFs, it is a split like any other.
		s.Desired.Noted = c.Noted && saved.Mode != model.ModeSRIOV
		for i, v := range g.VFs {
			if i < len(c.VFs) {
				v.Label = c.VFs[i].Label
			}
		}
	}
	if s.Supported, s.Reason = support(h, g); !s.Supported {
		s.UsableVRAM, s.Estimated = usable(h, g)
		s.Other = s.Unused && len(g.VFs) > 0
		return
	}
	l := look(h, g)
	s.UsableVRAM, s.Estimated = l.usable, l.guess
	s.Method, s.CanVRAM, s.CanSched, s.Reason = l.method, l.quotas, l.sched, l.limits()
	s.BarFor = append(s.BarFor, l.window...)
	s.PFQuantumMS, s.PFTimeoutUS, s.TurnsDiffer = l.turnsOf(0)
	for i, v := range g.VFs {
		var differ bool
		v.VRAM = l.vram[i+1]
		v.QuantumMS, v.TimeoutUS, differ = l.turnsOf(i + 1)
		s.TurnsDiffer = s.TurnsDiffer || differ
	}
	// Someone who chose to use the card whole keeps the split for another day.
	whole := saved != nil && saved.Mode != "" && saved.Mode != model.ModeSRIOV && len(g.VFs) == 0
	if s.Desired != nil && !whole && !s.Unused {
		s.Drift = append(s.Drift, l.drift(*s.Desired)...)
	}
	s.Broken = len(l.broken) > 0
	s.Other = s.Desired != nil && len(g.VFs) > 0 && l.another(*s.Desired)
}

// another tells whether the VFs there are differ from a split in number, memory or turns.
func (l *live) another(c model.SRIOVConfig) bool {
	noted := c.Noted
	c, err := normalize(c)
	if err != nil || len(l.g.VFs) != len(c.VFs) {
		return true
	}
	d := l.diff(c)
	return len(d.vram) > 0 || slices.ContainsFunc(d.sched, func(fn int) bool { return !noted || !l.sameTurns(c, fn) })
}

// sameTurns reports whether a function has the turns of a split at least in the unit for
// graphics, which is all that some scripts set.
func (l *live) sameTurns(c model.SRIOVConfig, fn int) bool {
	eq, pt := turns(c, fn)
	a, b, _ := l.turnsOf(fn)
	return a == eq && b == pt
}

// Current is the split that a card has now, as a configuration that can be
// saved: people arrive with one made by a script of their own. It is nil when
// there is none, or when it cannot be read whole. Fill has run before.
func Current(g *model.GPU) *model.SRIOVConfig {
	if len(g.VFs) == 0 || !g.SRIOV.Supported {
		return nil
	}
	c := model.SRIOVConfig{HostQuantumMS: g.SRIOV.PFQuantumMS, HostTimeoutUS: g.SRIOV.PFTimeoutUS}
	for _, v := range g.VFs {
		if v.VRAM <= 0 {
			return nil
		}
		c.VFs = append(c.VFs, model.VFConfig{VRAMMiB: v.VRAM / mib, QuantumMS: v.QuantumMS, TimeoutUS: v.TimeoutUS, Driver: use(v.Driver), Label: v.Label})
	}
	if c, err := normalize(c); err == nil {
		return &c
	}
	return nil
}

// drift tells in words how the card differs from what was saved. A split that was only
// noted down comes from a script that makes the VFs again its own way: which driver each
// one has depends on the VMs that have run since, and its turns may go to one GT only.
func (l *live) drift(c model.SRIOVConfig) (out []i18n.Text) {
	noted := c.Noted
	c, err := normalize(c)
	if err != nil {
		return []i18n.Text{i18n.T("El reparto guardado tiene valores que no valen. Vuelve a aplicarlo.", "The saved sharing has invalid values. Apply it again.")}
	}
	d := l.diff(c)
	if have, want := len(l.g.VFs), len(c.VFs); have != want {
		return []i18n.Text{msg("Guardaste un reparto en %s y ahora mismo hay %d.", "You saved a split into %s, and right now there are %d.", i18n.Partitions(want), have)}
	}
	for _, n := range d.vram {
		out = append(out, msg("La partición %d tiene %s de VRAM y guardaste %s.", "Partition %d has %s of VRAM and you saved %s.", n, Size(l.vram[n]), Size(c.VFs[n-1].VRAMMiB*mib)))
	}
	for _, fn := range d.sched {
		eq, pt := turns(c, fn)
		if noted && l.sameTurns(c, fn) {
			continue
		}
		out = append(out, msg("%s tiene %s y guardaste %s.", "%s has %s and you saved %s.", function(fn), turnText(l.eq[fn], l.pt[fn]), turnText(eq, pt)))
	}
	for _, n := range d.driver {
		v := l.g.VFs[n-1]
		// Hypervisors move a VF to vfio while the VM runs, and that is fine.
		if noted || use(v.Driver) == "vfio-pci" && slices.ContainsFunc(v.Users, func(u model.User) bool { return u.Running }) {
			continue
		}
		out = append(out, msg("La partición %d está %s y la guardaste %s.", "Partition %d is %s and you saved it %s.", n, purpose(v.Driver), purpose(c.VFs[n-1].Driver)))
	}
	return out
}

// digest identifies everything a plan depends on. Who runs only matters on the
// VFs it touches: the rest come and go while it is being reviewed.
func (l *live) digest(touched []int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %d %v %v %v %v %v %t %t", l.g.Driver, l.method, l.g.TotalVFs, l.vram, l.eq, l.pt, l.broken, l.parked, l.quotas, l.sched)
	for _, v := range l.g.VFs {
		fmt.Fprintf(&b, "|%s %s %s", v.BDF, v.Driver, v.IOMMUGroup)
		if slices.Contains(touched, v.N) {
			fmt.Fprint(&b, model.Names(running(v.Users)))
		}
	}
	return b.String()
}
