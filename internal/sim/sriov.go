package sim

import (
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/pci"
)

// SR is the SR-IOV state of a card. Index 0 of the slices is the PF.
type SR struct {
	NumVFs int
	// Custom: a debugfs write switched off automatic provisioning.
	Custom bool
	VRAM   [64]int64
	// EQ and PT of the primary GT; the media GT keeps its own, and only debugfs
	// can make them differ.
	EQ, PT           [64]int64
	MediaEQ, MediaPT [64]int64
	// GGTT marks the VFs that were given address space, contexts and doorbells.
	GGTT [64]bool
	// NoResources: some enabled VF has none of that, and cannot work.
	NoResources bool
}

// release forgets what a VF was given.
func (sr *SR) release(k int) {
	sr.VRAM[k], sr.GGTT[k] = 0, false
	sr.sched(k, 0, 0)
}

// sched sets the turns of a function in both GTs.
func (sr *SR) sched(k int, eq, pt int64) {
	sr.EQ[k], sr.PT[k], sr.MediaEQ[k], sr.MediaPT[k] = eq, pt, eq, pt
}

// inherits reports whether nobody has set the turns of a function.
func (sr *SR) inherits(k int) bool {
	return sr.EQ[k] == 0 && sr.PT[k] == 0 && sr.MediaEQ[k] == 0 && sr.MediaPT[k] == 0
}

const (
	// spare is what the driver keeps for the host in automatic provisioning.
	spare = 128 * mib
	// hostUse is what xe itself takes: with it, the automatic shares of a B50 are
	// the ones people report (2 of 8076 MiB, 4 of 4038 MiB).
	hostUse = 24 * mib
)

// Usable is the VRAM the driver manages: a little less than the nominal size.
func (c *Card) Usable() int64 {
	v := pci.Specs[c.Opt.Device].VRAM
	return v - v/200/(2*mib)*(2*mib)
}

func (c *Card) free() int64 {
	f := c.Usable() - hostUse
	for _, q := range c.SR.VRAM {
		f -= q
	}
	return f
}

func (c *Card) maxVFs() int {
	total := c.Running.Data.VFs
	line, _ := host.ReadString(c.h, "/proc/cmdline")
	for _, arg := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(arg, "xe.max_vfs="); ok {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				total = min(n, c.Running.Data.VFs)
			}
		}
	}
	return total
}

func (c *Card) setTotalVFs(n int) {
	c.h.Set(c.real(c.BDF)+"/sriov_totalvfs", strconv.Itoa(n)+"\n")
}

// addSRIOV creates the files of the PCI core.
func (c *Card) addSRIOV() {
	h, real := c.h, c.real(c.BDF)
	if c.Running.Data.VFs == 0 {
		return
	}
	n := 0
	if c.Driver == "xe" {
		n = c.maxVFs()
	}
	c.setTotalVFs(n)
	h.Set(real+"/sriov_offset", "1\n")
	h.Set(real+"/sriov_stride", "1\n")
	h.Attr(real+"/sriov_drivers_autoprobe", "1\n")
	h.Hook(real+"/sriov_numvfs", func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return strconv.Itoa(c.SR.NumVFs) + "\n"
	}, func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil {
			return syscall.EINVAL
		}
		return c.setNumVFs(n)
	})
}

func (c *Card) setNumVFs(n int) error {
	c.mu.Lock()
	cur := c.SR.NumVFs
	driver := c.Driver
	c.mu.Unlock()
	switch {
	case n == cur:
		return nil
	case n < 0 || n > c.maxVFs():
		return syscall.ERANGE
	case driver != "xe":
		return syscall.ENOENT
	case n > 0 && cur > 0:
		return syscall.EBUSY
	}
	if n == 0 {
		for k := 1; k <= cur; k++ {
			if c.h.held(c.VFAddr(k)) {
				return host.ErrStuck
			}
		}
		c.disable()
		return nil
	}
	return c.enable(n)
}

func (c *Card) enable(n int) error {
	h := c.h
	auto := h.ReadAutoprobe(c)
	c.mu.Lock()
	sr := &c.SR
	preset := false
	for k := 1; k <= n; k++ {
		preset = preset || sr.VRAM[k] > 0
	}
	provision := !sr.Custom
	switch {
	case sr.Custom:
	case preset && !h.atLeast(6, 19):
		provision = false // a quota set by hand cancels everything automatic
	case preset && !h.atLeast(7, 1):
		c.mu.Unlock()
		return errors.New("structure needs cleaning")
	case !preset:
		each := (c.free() - spare) / int64(n) / (2 * mib) * (2 * mib)
		if each <= 0 {
			c.mu.Unlock()
			return syscall.ENOSPC
		}
		if h.atLeast(7, 1) {
			fair := (c.Usable() - spare) >> 30 << 30 / int64(n+1)
			each = min(each, int64(1)<<(bits.Len64(uint64(fair))-1))
		}
		for k := 1; k <= n; k++ {
			sr.VRAM[k] = each
		}
	}
	def := provision && h.atLeast(7, 2)
	for k := 0; k <= n; k++ {
		def = def && sr.inherits(k)
	}
	sr.NoResources = false
	for k := 0; k <= n; k++ {
		if def {
			sr.sched(k, 16, 16000)
		}
		if k > 0 {
			sr.GGTT[k] = sr.GGTT[k] || provision
			sr.NoResources = sr.NoResources || !sr.GGTT[k]
		}
	}
	sr.NumVFs = n
	c.mu.Unlock()

	bar := c.vfBar(n)
	for k := 1; k <= n; k++ {
		bdf := c.VFAddr(k)
		real := c.real(bdf)
		c.function(real, k)
		h.Set(real+"/resource", resource(map[int]int64{0: 16 * mib, 2: bar}, int64(c.Opt.Bus)<<40|int64(k)<<34))
		h.Link(real+"/physfn", "../"+c.BDF)
		h.Link(fmt.Sprintf("%s/virtfn%d", c.real(c.BDF), k-1), "../"+bdf)
		h.Hook(real+"/reset", nil, func(string) error { return nil })
		if h.atLeast(6, 19) {
			h.Link(fmt.Sprintf("%s/sriov_admin/vf%d/device", c.real(c.BDF), k), real)
		}
		if auto {
			h.bind(bdf, "xe")
		}
	}
	h.log.add(c.divided(time.Now())...)
	return nil
}

// ReadAutoprobe tells whether new VFs get a driver by themselves.
func (h *Host) ReadAutoprobe(c *Card) bool {
	return host.ReadIntOr(h, c.real(c.BDF)+"/sriov_drivers_autoprobe", 1) == 1
}

func (c *Card) disable() {
	h := c.h
	c.mu.Lock()
	n := c.SR.NumVFs
	h.say(6, c.BDF, "xe %s: [drm] PF: Disabled %d VFs", c.BDF, n)
	c.SR.NumVFs = 0
	c.SR.NoResources = false
	if !c.SR.Custom {
		for k := 1; k <= n; k++ {
			c.SR.release(k)
		}
		if h.atLeast(7, 2) {
			c.SR.sched(0, 0, 0)
		}
	}
	c.mu.Unlock()
	for k := 1; k <= n; k++ {
		bdf := c.VFAddr(k)
		real := c.real(bdf)
		if d := host.LinkBase(h, real+"/driver"); d != "" {
			h.Drop("/sys/bus/pci/drivers/" + d + "/" + bdf)
		}
		h.Drop("/dev/vfio/" + host.LinkBase(h, real+"/iommu_group"))
		h.Drop(fmt.Sprintf("/sys/kernel/iommu_groups/%d/devices/%s", c.group(k), bdf))
		h.Drop(real)
		h.Drop("/sys/bus/pci/devices/" + bdf)
		h.Drop(fmt.Sprintf("%s/virtfn%d", c.real(c.BDF), k-1))
		h.Drop(fmt.Sprintf("%s/sriov_admin/vf%d/device", c.real(c.BDF), k))
	}
}

// setVRAM gives a VF its quota, rounded up to 2 MiB.
func (c *Card) setVRAM(k int, v string) error {
	q, err := strconv.ParseInt(v, 0, 64)
	if err != nil || q < 0 {
		return syscall.EINVAL
	}
	q = (q + 2*mib - 1) / (2 * mib) * (2 * mib)
	if c.h.held(c.VFAddr(k)) || host.LinkBase(c.h, c.real(c.VFAddr(k))+"/driver") == "xe" {
		return syscall.EIO // the firmware refuses while the VF runs
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.SR.VRAM[k] = 0
	if q > c.free() {
		return syscall.ENOSPC // and the VF is left with nothing, as in the driver
	}
	c.SR.VRAM[k] = q
	return nil
}

// number is an attribute that keeps the same value in several places, as sysfs
// does with both GTs. When they differ the kernel answers EUCLEAN: here, nothing.
func (c *Card) number(ps ...*int64) (func() string, func(string) error) {
	return func() string {
			c.mu.Lock()
			defer c.mu.Unlock()
			for _, p := range ps {
				if *p != *ps[0] {
					return ""
				}
			}
			return strconv.FormatInt(*ps[0], 10) + "\n"
		},
		func(v string) error {
			n, err := strconv.ParseInt(v, 0, 64)
			if err != nil || n < 0 || n > 1<<32-1 {
				return syscall.EINVAL
			}
			c.mu.Lock()
			for _, p := range ps {
				*p = n
			}
			c.mu.Unlock()
			return nil
		}
}

// addSRIOVDriver creates xe's own SR-IOV files. The turns are in sysfs from 6.19,
// the VRAM from 7.1; before that, only debugfs has them.
func (c *Card) addSRIOVDriver() {
	h, total := c.h, c.maxVFs()
	c.setTotalVFs(total)
	dbg := "/sys/kernel/debug/dri/" + c.BDF
	admin := c.real(c.BDF) + "/sriov_admin/"
	custom := func(f func(string) error) func(string) error {
		return func(v string) error {
			if h.Opt.Lockdown {
				return syscall.EPERM
			}
			if h.atLeast(6, 19) {
				c.mu.Lock()
				c.SR.Custom = true
				c.mu.Unlock()
			}
			return f(v)
		}
	}
	guard := func(f func() string) func() string {
		return func() string {
			if h.Opt.Lockdown {
				return ""
			}
			return f()
		}
	}
	h.Hook(dbg+"/forcewake_all", func() string { return "" }, nil)
	mm := "/vram0_mm"
	if h.atLeast(7, 0) {
		mm = "/tile0/vram_mm"
	}
	// Mode 0444: lockdown lets it be read.
	h.Hook(dbg+mm, func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return fmt.Sprintf("  use_type: 1\n  use_tt: 0\n  size: %d\n  usage: %d\n", c.Usable(), c.Usable()-c.free())
	}, nil)
	sr := &c.SR
	for k := 0; k <= total; k++ {
		name := "vf" + strconv.Itoa(k)
		if k == 0 {
			name = "pf"
		}
		vR, _ := c.number(&sr.VRAM[k])
		vW := func(v string) error { return c.setVRAM(k, v) }
		if h.atLeast(6, 19) {
			eqR, eqW := c.number(&sr.EQ[k], &sr.MediaEQ[k])
			ptR, ptW := c.number(&sr.PT[k], &sr.MediaPT[k])
			p := admin + name + "/profile"
			h.Hook(p+"/exec_quantum_ms", eqR, eqW)
			h.Hook(p+"/preempt_timeout_us", ptR, ptW)
			if k == 0 {
				h.Attr(p+"/sched_priority", "low [normal] high\n")
			} else {
				h.Set(p+"/sched_priority", "[low] normal\n")
				h.Hook(admin+name+"/stop", nil, func(string) error { return nil })
				if h.atLeast(7, 1) {
					h.Hook(p+"/vram_quota", vR, vW)
				}
			}
		}
		// From 6.19 the files are under sriov/, and gtN/vfN are links to them.
		tile := dbg + "/sriov/" + name + "/tile0"
		for gt, v := range [][2]*int64{{&sr.EQ[k], &sr.PT[k]}, {&sr.MediaEQ[k], &sr.MediaPT[k]}} {
			d := fmt.Sprintf("%s/gt%d/%s", dbg, gt, name)
			if h.atLeast(6, 19) {
				h.Link(d, fmt.Sprintf("%s/gt%d", tile, gt))
				d = fmt.Sprintf("%s/gt%d", tile, gt)
			}
			eqR, eqW := c.number(v[0])
			ptR, ptW := c.number(v[1])
			h.Hook(d+"/exec_quantum_ms", guard(eqR), custom(eqW))
			h.Hook(d+"/preempt_timeout_us", guard(ptR), custom(ptW))
			if k == 0 || gt > 0 {
				continue
			}
			ggtt := guard(func() string {
				c.mu.Lock()
				defer c.mu.Unlock()
				if !sr.GGTT[k] {
					return "0\n"
				}
				return "134217728\n"
			})
			quota := map[string]func(string) error{"lmem_quota": custom(vW), "ggtt_quota": custom(func(string) error { return nil })}
			read := map[string]func() string{"lmem_quota": guard(vR), "ggtt_quota": ggtt}
			for f, w := range quota {
				if h.atLeast(6, 19) {
					to := strings.Replace(f, "lmem", "vram", 1)
					h.Link(d+"/"+f, "../"+to)
					h.Hook(tile+"/"+to, read[f], w)
				} else {
					h.Hook(d+"/"+f, read[f], w)
				}
			}
		}
	}
	if h.atLeast(6, 19) {
		h.Hook(dbg+"/sriov/restore_auto_provisioning", nil, func(v string) error {
			if h.Opt.Lockdown {
				return syscall.EPERM
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if strings.TrimSpace(v) != "1" || !sr.Custom {
				return nil
			}
			if sr.NumVFs > 0 {
				return syscall.EBUSY
			}
			for k := 1; k < len(sr.VRAM); k++ {
				sr.release(k)
			}
			sr.Custom = false
			return nil
		})
	}
}
