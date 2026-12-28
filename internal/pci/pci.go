// Package pci finds Battlemage cards on the bus and reads what the bus knows
// about them, whichever driver they are bound to.
package pci

import (
	"encoding/binary"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// Root is where sysfs lists the PCI devices.
const Root = "/sys/bus/pci/devices"

// Dev is the sysfs path of a device or of something inside it.
func Dev(bdf string, elem ...string) string {
	return path.Join(append([]string{Root, bdf}, elem...)...)
}

// Spec describes a card model.
type Spec struct {
	Model string
	Chip  string // "G21", "G31"
	VRAM  int64
	TDP   int
	// Pro models are the ones this app is made for. The gaming ones share the
	// chip and the driver, and are shown too.
	Pro bool
}

const gib = int64(1) << 30

// Specs by PCI device id. Nobody says which card e210 is: its figures are the B60's.
var Specs = map[string]Spec{
	"e20b": {"Arc B580", "G21", 12 * gib, 190, false},
	"e20c": {"Arc B570", "G21", 10 * gib, 150, false},
	"e210": {"Arc (Battlemage G21)", "G21", 24 * gib, 200, true},
	"e211": {"Arc Pro B60", "G21", 24 * gib, 200, true},
	"e212": {"Arc Pro B50", "G21", 16 * gib, 70, true},
	// Both Arc Pro B65 (200 W, 2400 MHz) and Arc Pro B65 Super (260 W reference,
	// up to 280-302 W on partner boards, up to 2750 MHz) use device id e222.
	"e222": {"Arc Pro B65", "G31", 32 * gib, 200, true},
	"e223": {"Arc Pro B70", "G31", 32 * gib, 230, true},
}

const (
	b65Device      = "e222"
	b65SuperModel  = "Arc Pro B65 Super"
	b65SuperTDP    = 260
	b65SuperMinW   = 250  // above standard B65 boards (200 W, up to 240 W in FWDATA)
	b65SuperMaxW   = 500  // below the 8x-misscaled values of the xe power cap bug
	b65SuperMinRP0 = 2650 // MHz; standard B65 boosts to 2400 MHz, Super up to 2750 MHz
)

// id reads a "0x8086" attribute as "8086".
func id(h host.Host, bdf, attr string) string {
	s, _ := host.ReadString(h, Dev(bdf, attr))
	return strings.ToLower(strings.TrimPrefix(s, "0x"))
}

// ID reads vendor, device and subsystem ids, without the 0x.
func ID(h host.Host, bdf string) (vendor, device, subVendor, subDevice string) {
	return id(h, bdf, "vendor"), id(h, bdf, "device"), id(h, bdf, "subsystem_vendor"), id(h, bdf, "subsystem_device")
}

// Driver is the driver a device is bound to, "" when none.
func Driver(h host.Host, bdf string) string { return host.LinkBase(h, Dev(bdf, "driver")) }

// Override reads driver_override; the kernel writes "(null)" when it is unset.
func Override(h host.Host, bdf string) string {
	s, _ := host.ReadString(h, Dev(bdf, "driver_override"))
	if s == "(null)" {
		return ""
	}
	return s
}

// Group is the IOMMU group, "" without an IOMMU.
func Group(h host.Host, bdf string) string { return host.LinkBase(h, Dev(bdf, "iommu_group")) }

// GroupPeers lists the other devices of the IOMMU group, leaving bridges out.
func GroupPeers(h host.Host, bdf string) []string {
	names, _ := h.ReadDir(Dev(bdf, "iommu_group/devices"))
	var out []string
	for _, n := range names {
		if n != bdf && !strings.HasPrefix(id(h, n, "class"), "0604") {
			out = append(out, n)
		}
	}
	return out
}

// IsVF reports whether a device is a virtual function.
func IsVF(h host.Host, bdf string) bool { return h.Exists(Dev(bdf, "physfn")) }

// Region is a line of a device's resource file. A size of 0 means unused.
type Region struct{ Start, Size int64 }

// Regions parses the resource file. Index 2 is the VRAM window of a card or VF;
// on the card, index 9 is the space reserved for the windows of all its VFs.
func Regions(h host.Host, bdf string) []Region {
	s, err := host.ReadString(h, Dev(bdf, "resource"))
	if err != nil {
		return nil
	}
	var out []Region
	for l := range strings.Lines(s) {
		f := strings.Fields(l)
		var r Region
		if len(f) >= 2 {
			a, _ := strconv.ParseUint(f[0], 0, 64)
			b, _ := strconv.ParseUint(f[1], 0, 64)
			if b > a {
				r = Region{int64(a), int64(b - a + 1)}
			}
		}
		out = append(out, r)
	}
	return out
}

func region(r []Region, i int) int64 {
	if i < len(r) {
		return r[i].Size
	}
	return 0
}

// Config gives access to the PCI configuration space of a device.
type Config []byte

// ReadConfig reads it. Only root gets more than the first 64 bytes.
func ReadConfig(h host.Host, bdf string) Config {
	b, _ := h.ReadFile(Dev(bdf, "config"))
	return b
}

func (c Config) u16(o int) int {
	if o < 0 || o+2 > len(c) {
		return 0
	}
	return int(binary.LittleEndian.Uint16(c[o:]))
}

func (c Config) u32(o int) uint32 {
	if o < 0 || o+4 > len(c) {
		return 0
	}
	return binary.LittleEndian.Uint32(c[o:])
}

// Cap finds a classic capability, or 0.
func (c Config) Cap(want int) int {
	if len(c) < 256 {
		return 0
	}
	for p, n := int(c[0x34])&^3, 0; p >= 0x40 && n < 48; n++ {
		if int(c[p]) == want {
			return p
		}
		p = int(c[p+1]) &^ 3
	}
	return 0
}

// ExtCap finds an extended capability, or 0.
func (c Config) ExtCap(want int) int {
	for p, n := 0x100, 0; p >= 0x100 && p+4 <= len(c) && n < 96; n++ {
		v := c.u32(p)
		if v == 0 || v == 0xffffffff {
			return 0
		}
		if int(v&0xffff) == want {
			return p
		}
		p = int(v >> 20)
	}
	return 0
}

// PCI capability ids.
const (
	capExpress = 0x10
	capATS     = 0x0f
	capSRIOV   = 0x10
)

// TotalVFs is what the card's firmware declares, whatever the driver allows.
func (c Config) TotalVFs() int {
	if p := c.ExtCap(capSRIOV); p > 0 {
		return c.u16(p + 0x0e)
	}
	return 0
}

// ATS is "on", "off" or "" when it cannot be told.
func (c Config) ATS() string {
	p := c.ExtCap(capATS)
	switch {
	case p == 0:
		return ""
	case c.u16(p+6)&0x8000 != 0:
		return "on"
	}
	return "off"
}

// ASPM is the power saving enabled on the device's link.
func (c Config) ASPM() string {
	p := c.Cap(capExpress)
	if p == 0 {
		return ""
	}
	return [...]string{"off", "L0s", "L1", "L0s L1"}[c.u16(p+0x10)&3]
}

// Ancestors lists the bridges above a device, from the root port down.
func Ancestors(h host.Host, bdf string) []string {
	t, err := h.Readlink(Dev(bdf))
	if err != nil {
		return nil
	}
	var out []string
	for p := range strings.SplitSeq(t, "/") {
		if IsBDF(p) && p != bdf {
			out = append(out, p)
		}
	}
	return out
}

// IsBDF validates "0000:03:00.0". Nothing else may reach a sysfs path.
func IsBDF(s string) bool {
	if len(s) != 12 || s[4] != ':' || s[7] != ':' || s[10] != '.' {
		return false
	}
	for i, c := range s {
		if i == 4 || i == 7 || i == 10 {
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s[11] <= '7'
}

// VF returns the address of VF n (from 1), "" when it is not enabled.
func VF(h host.Host, bdf string, n int) string {
	return host.LinkBase(h, Dev(bdf, "virtfn"+strconv.Itoa(n-1)))
}

// Render is the device's render node, "" without a graphics driver.
func Render(h host.Host, bdf string) string { return drmNode(h, bdf, "renderD*") }

// renderPath is its other name, the one that goes by the slot.
func renderPath(h host.Host, bdf string) string {
	if p := "/dev/dri/by-path/pci-" + bdf + "-render"; h.Exists(p) {
		return p
	}
	return ""
}

func drmNode(h host.Host, bdf, pattern string) string {
	if g := host.Glob(h, Dev(bdf, "drm"), pattern); len(g) > 0 {
		return "/dev/dri/" + path.Base(g[0])
	}
	return ""
}

// MEI finds the card's firmware channel. On Intel hosts /dev/mei0 is usually the
// platform's own management engine, so the name proves nothing.
func MEI(h host.Host, bdf string) string {
	for _, p := range host.Glob(h, "/sys/class/mei", "mei*") {
		if kind, _ := host.ReadString(h, p+"/kind"); kind != "gscfi" {
			continue
		}
		if t, err := h.Readlink(p); err == nil && strings.Contains(t, "/"+bdf+"/") {
			return "/dev/" + path.Base(p)
		}
	}
	return ""
}

// Discover lists the Battlemage cards in bus order.
func Discover(h host.Host) []*model.GPU {
	return discover(h, nil, nil)
}

func discover(h host.Host, cache *VariantCache, bootPower func(*model.GPU) float64) []*model.GPU {
	names, _ := h.ReadDir(Root)
	slices.Sort(names)
	var out []*model.GPU
	for _, bdf := range names {
		if IsBDF(bdf) && id(h, bdf, "vendor") == "8086" {
			if _, ok := Specs[id(h, bdf, "device")]; ok && !IsVF(h, bdf) {
				if cache != nil {
					out = append(out, cache.read(h, bdf, bootPower))
				} else {
					out = append(out, Read(h, bdf))
				}
			}
		}
	}
	return out
}

// Read describes one card. SRIOV, Users and the provisioning of each VF are
// filled in by other packages.
func Read(h host.Host, bdf string) *model.GPU {
	g, _, _ := readGPU(h, bdf, true)
	return g
}

func readGPU(h host.Host, bdf string, probePower bool) (g *model.GPU, fixedPower, powerDisabled bool) {
	g = &model.GPU{BDF: bdf, GroupPeers: []string{}, VFs: []*model.VF{}, Users: []model.User{}}
	g.Vendor, g.Device, g.SubVendor, g.SubDevice = ID(h, bdf)
	s := Specs[g.Device]
	g.Model, g.Chip, g.VRAMBytes, g.TDPWatts = s.Model, s.Chip, s.VRAM, s.TDP
	g.Maker, g.Board = Board(g.Device, g.SubVendor, g.SubDevice)
	g.Driver, g.Override = Driver(h, bdf), Override(h, bdf)
	g.BootVGA = host.ReadIntOr(h, Dev(bdf, "boot_vga"), 0) == 1
	g.Runtime, _ = host.ReadString(h, Dev(bdf, "power/runtime_status"))
	g.PowerControl, _ = host.ReadString(h, Dev(bdf, "power/control"))
	g.IOMMUGroup = Group(h, bdf)
	g.GroupPeers = append(g.GroupPeers, GroupPeers(h, bdf)...)

	r := Regions(h, bdf)
	g.PFBar, g.VFWindow = region(r, 2), region(r, 9)
	g.ReBAR = g.PFBar >= g.VRAMBytes*3/4 && g.PFBar > 256<<20
	c := ReadConfig(h, bdf)
	g.ATS, g.HWTotalVFs = c.ATS(), c.TotalVFs()

	for _, a := range Ancestors(h, bdf) {
		if v, d, _, _ := ID(h, a); v == "8086" && d == "e2ff" {
			g.Upstream = a
			break
		}
	}
	link := g.Upstream
	if link == "" {
		link = bdf
	}
	g.Link = Link(h, link)
	g.ASPM = ReadConfig(h, link).ASPM()
	if g.Upstream != "" {
		g.Audio = audio(h, g.Upstream)
	}
	g.Card, g.Render, g.MEI = drmNode(h, bdf, "card*"), Render(h, bdf), MEI(h, bdf)
	g.RenderPath = renderPath(h, bdf)

	g.TotalVFs = int(host.ReadIntOr(h, Dev(bdf, "sriov_totalvfs"), 0))
	for n := 1; ; n++ {
		vf := VF(h, bdf, n)
		if vf == "" {
			break
		}
		g.VFs = append(g.VFs, &model.VF{
			N: n, BDF: vf, Driver: Driver(h, vf), Override: Override(h, vf), IOMMUGroup: Group(h, vf),
			Bar: region(Regions(h, vf), 2), Render: Render(h, vf), VRAM: -1, Users: []model.User{},
		})
	}
	// Counted from the links: reading sriov_numvfs waits for whoever is writing it.
	g.NumVFs = len(g.VFs)
	if s, err := host.ReadString(h, Dev(bdf, "survivability_mode")); err == nil {
		if g.Survivability = s; s != "Runtime" {
			g.Survivability = "Boot"
		}
	}
	fixedPower, powerDisabled = detectB65Super(h, g, probePower)
	return g, fixedPower, powerDisabled
}

// powerOffWait matches telemetry's backoff after reading a disabled power limit,
// because xe logs a kernel message on every read of a disabled limit.
const powerOffWait = 10 * time.Minute

type cachedVariant struct {
	subVendor, subDevice string
	model                string
	tdp                  int
}

// VariantCache keeps per-card B65/B65 Super observations across periodic reads
// so a sleeping or vfio-bound card keeps its identity, a pre-7.5 lowered cap
// keeps a partner board's higher TBP, and a disabled power limit is not polled
// on every refresh. The zero value is ready to use.
type VariantCache struct {
	mu       sync.Mutex
	live     map[string]cachedVariant
	powerOff map[string]time.Time
}

// Discover lists the Battlemage cards in bus order, applying remembered B65
// Super state and backing off disabled hwmon power limits between refreshes.
func (v *VariantCache) Discover(h host.Host, bootPower func(*model.GPU) float64) []*model.GPU {
	return discover(h, v, bootPower)
}

func (v *VariantCache) read(h host.Host, bdf string, bootPower func(*model.GPU) float64) *model.GPU {
	now := time.Now()
	v.mu.Lock()
	offAt := v.powerOff[bdf]
	prev, hasPrev := v.live[bdf]
	v.mu.Unlock()

	probePower := offAt.IsZero() || now.Sub(offAt) > powerOffWait
	g, fixedPower, powerDisabled := readGPU(h, bdf, probePower)
	if g.Device != b65Device {
		return g
	}

	canProbe := canProbeB65(g)
	var prevGPU *model.GPU
	if hasPrev {
		prevGPU = &model.GPU{
			BDF:       bdf,
			Device:    b65Device,
			SubVendor: prev.subVendor,
			SubDevice: prev.subDevice,
			Model:     prev.model,
			TDPWatts:  prev.tdp,
		}
	}

	if canProbe {
		v.mu.Lock()
		if v.live == nil {
			v.live = map[string]cachedVariant{}
		}
		if v.powerOff == nil {
			v.powerOff = map[string]time.Time{}
		}
		if powerDisabled {
			v.powerOff[bdf] = now
		} else if probePower {
			delete(v.powerOff, bdf)
		}
		liveTDP := g.TDPWatts
		if g.Model == b65SuperModel && !fixedPower && sameB65Super(g, prevGPU) && prev.tdp > liveTDP {
			liveTDP = prev.tdp
		}
		v.live[bdf] = cachedVariant{
			subVendor: g.SubVendor,
			subDevice: g.SubDevice,
			model:     g.Model,
			tdp:       liveTDP,
		}
		v.mu.Unlock()
	}

	var bootW float64
	if bootPower != nil {
		bootW = bootPower(g)
	}
	rememberVariant(g, prevGPU, bootW, fixedPower)
	return g
}

func canProbeB65(g *model.GPU) bool {
	if g == nil || g.Device != b65Device || g.Driver != "xe" || g.Survivability != "" {
		return false
	}
	switch g.Runtime {
	case "suspended", "suspending", "resuming":
		return false
	}
	return true
}

func sameB65Super(g, prev *model.GPU) bool {
	return prev != nil && prev.BDF == g.BDF && prev.Device == g.Device &&
		prev.SubVendor == g.SubVendor && prev.SubDevice == g.SubDevice && prev.Model == b65SuperModel
}

// b65Power reads the card's board power ceiling in W from xe's hwmon. It
// prefers powerN_max (PL1, sustained board power) over powerN_cap_max /
// powerN_cap (PL2, burst limit) so a standard B65 with a higher burst cap is
// not mistaken for a B65 Super. fixed reports that the value came from
// powerN_cap_max (kernel 7.5+ boot ceiling), which ignores user-lowered caps.
// disabled reports that an attribute exists and read as 0.
func b65Power(h host.Host, bdf string) (watts float64, fixed, disabled bool) {
	for _, hw := range host.Glob(h, Dev(bdf, "hwmon"), "hwmon*") {
		if n, err := host.ReadString(h, hw+"/name"); err == nil && n != "xe" {
			continue
		}
		for _, l := range host.Glob(h, hw, "power*_label") {
			if s, _ := host.ReadString(h, l); s != "card" {
				continue
			}
			base := strings.TrimSuffix(l, "_label")
			if p := base + "_max"; h.Exists(p) {
				uw, err := host.ReadInt(h, p)
				if err == nil && uw > 0 {
					if w := float64(uw) / 1e6; w <= b65SuperMaxW {
						return w, false, false
					}
					return 0, false, false
				}
				if err == nil && uw == 0 {
					disabled = true
				}
			}
			if p := base + "_cap_max"; h.Exists(p) {
				uw, err := host.ReadInt(h, p)
				if err == nil && uw > 0 {
					if w := float64(uw) / 1e6; w <= b65SuperMaxW {
						return w, true, false
					}
				} else if err == nil && uw == 0 {
					// PL2 was disabled at boot; do not probe powerN_cap.
					return 0, false, true
				}
			}
			if p := base + "_cap"; h.Exists(p) {
				uw, err := host.ReadInt(h, p)
				if err == nil && uw > 0 {
					if w := float64(uw) / 1e6; w <= b65SuperMaxW {
						return w, false, false
					}
					return 0, false, false
				}
				if err == nil && uw == 0 {
					disabled = true
				}
			}
		}
	}
	return 0, false, disabled
}

// detectB65Super tells an Arc Pro B65 Super apart from a standard B65. Both
// share PCI device ID 8086:e222; the Super raises boost clocks (up to 2750 MHz)
// and board power (260 W reference, up to 280-302 W on partner cards). It only
// probes xe sysfs while the card is awake, so it never wakes a sleeping GPU or
// interrupts a suspend in progress.
func detectB65Super(h host.Host, g *model.GPU, probePower bool) (fixedPower, powerDisabled bool) {
	if !canProbeB65(g) {
		return false, false
	}
	rp0 := host.ReadIntOr(h, Dev(g.BDF, "tile0/gt0/freq0/rp0_freq"), 0)
	var capW float64
	if probePower {
		capW, fixedPower, powerDisabled = b65Power(h, g.BDF)
	}
	if rp0 < b65SuperMinRP0 && capW < b65SuperMinW {
		return fixedPower, powerDisabled
	}
	g.Model = b65SuperModel
	g.TDPWatts = b65SuperTDP
	if capW > b65SuperTDP {
		g.TDPWatts = int(math.Round(capW))
	}
	return fixedPower, powerDisabled
}

// RememberVariant keeps a B65 Super's model and TDP when xe cannot be queried
// (while the card is suspended, transitioning power state, in survivability
// mode, or bound to another driver), or when a pre-7.5 kernel hides a partner
// board's higher TBP behind a user-lowered power cap.
func RememberVariant(g, prev *model.GPU, bootPowerW float64) {
	rememberVariant(g, prev, bootPowerW, false)
}

func rememberVariant(g, prev *model.GPU, bootPowerW float64, fixedPower bool) {
	if g == nil || g.Device != b65Device {
		return
	}
	samePrev := sameB65Super(g, prev)
	if !canProbeB65(g) {
		if g.Model != b65SuperModel {
			if samePrev {
				g.Model, g.TDPWatts = prev.Model, prev.TDPWatts
			}
			if bootPowerW >= b65SuperMinW && bootPowerW <= b65SuperMaxW {
				g.Model = b65SuperModel
				if w := max(b65SuperTDP, int(math.Round(bootPowerW))); w > g.TDPWatts {
					g.TDPWatts = w
				}
			}
			return
		}
	}
	if g.Model != b65SuperModel || fixedPower {
		return
	}
	if samePrev && prev.TDPWatts > g.TDPWatts {
		g.TDPWatts = prev.TDPWatts
	}
	if bootPowerW >= b65SuperMinW && bootPowerW <= b65SuperMaxW {
		if w := max(b65SuperTDP, int(math.Round(bootPowerW))); w > g.TDPWatts {
			g.TDPWatts = w
		}
	}
}

// Link reads the PCIe link of a port.
func Link(h host.Host, bdf string) model.LinkInfo {
	speed := func(a string) string {
		s, _ := host.ReadString(h, Dev(bdf, a))
		return strings.TrimSuffix(s, " PCIe")
	}
	return model.LinkInfo{
		Speed: speed("current_link_speed"), MaxSpeed: speed("max_link_speed"),
		Width:    int(host.ReadIntOr(h, Dev(bdf, "current_link_width"), 0)),
		MaxWidth: int(host.ReadIntOr(h, Dev(bdf, "max_link_width"), 0)),
	}
}

// audio finds the sound device behind the card's own switch.
func audio(h host.Host, upstream string) string {
	names, _ := h.ReadDir(Root)
	for _, n := range names {
		if strings.HasPrefix(id(h, n, "class"), "0403") {
			if t, err := h.Readlink(Dev(n)); err == nil && strings.Contains(t, "/"+upstream+"/") {
				return n
			}
		}
	}
	return ""
}
