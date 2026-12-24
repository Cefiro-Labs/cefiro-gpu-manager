package sim

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/pci"
)

// entry is a line of the machine's logs.
type entry struct {
	at   time.Time
	prio int
	from string // "kernel", or the program that wrote it
	dev  string // the address, or what the journal calls the device, when the kernel says which
	text string
}

// journal keeps what the machine has written, by boot. The current one is the last.
type journal struct {
	sync.Mutex
	on    bool // a machine that was not asked for logs keeps none
	boots [][]entry
}

func (j *journal) add(e ...entry) {
	j.Lock()
	defer j.Unlock()
	if j.on {
		last := len(j.boots) - 1
		j.boots[last] = append(j.boots[last], e...)
	}
}

// say writes a line of the kernel about a device.
func (h *Host) say(prio int, dev, format string, a ...any) {
	h.log.add(entry{time.Now(), prio, "kernel", dev, fmt.Sprintf(format, a...)})
}

// startLines are what the kernel says as the machine starts.
func (h *Host) startLines(at time.Time) []entry {
	var out []entry
	line := func(prio int, dev, format string, a ...any) {
		out = append(out, entry{at, prio, "kernel", dev, fmt.Sprintf(format, a...)})
		at = at.Add(13 * time.Millisecond)
	}
	line(5, "", "Linux version %s", h.Release())
	line(6, "", "AMD-Vi: Interrupt remapping enabled")
	line(6, "", "iommu: Default domain type: Translated")
	for _, c := range h.Cards {
		b := c.BDF
		line(6, b, "pci %s: Adding to iommu group %d", b, c.group(0))
		if n := c.Running.Data.VFs; n > 0 {
			line(6, b, "pci %s: VF BAR 2 [mem 0x1fa00000000-0x1ffffffffff 64bit pref]: contains BAR 2 for %d VFs", b, n)
		}
	}
	at = at.Add(2 * time.Second)
	for _, c := range h.Cards {
		b := c.BDF
		if c.driver() != "xe" {
			continue
		}
		line(6, b, "xe %s: enabling device (0000 -> 0002)", b)
		line(6, b, "xe %s: [drm] Running in SR-IOV PF mode", b)
		line(6, b, "xe %s: [drm] Found BATTLEMAGE (device ID %s) discrete display version 14.01 stepping B0", b, c.Opt.Device)
		line(6, b, "xe %s: [drm] Using GuC firmware from xe/bmg_guc_70.bin version 70.65.0", b)
		line(6, b, "xe %s: [drm] Using HuC firmware from xe/bmg_huc.bin version 8.2.10", b)
		line(6, b, "xe %s: [drm] GT1: vcs1 fused off", b)
		line(6, b, "xe %s: [drm] Finished loading DMC firmware i915/bmg_dmc.bin (v2.6)", b)
		line(5, "", "Creating 4 MTD partitions on \"xe.nvm.%d\":", c.Opt.Bus<<8)
		line(6, "", "[drm] Initialized xe 1.1.0 for %s on minor %d", b, c.index()+1)
		line(6, b, "xe %s: [drm] Cannot find any crtc or sizes", b)
	}
	return out
}

// cleaned is what the kernel says of a partition, or card, that a guest takes or leaves.
func (h *Host) cleaned(bdf string, at time.Time) []entry {
	c, n := h.Card(bdf)
	if c == nil {
		return nil
	}
	out := []entry{{at, 4, "kernel", bdf, "vfio-pci " + bdf + ": resetting"}}
	if n > 0 {
		out = append(out, entry{at.Add(2 * time.Millisecond), 6, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] PF: Tile0: GT0: VF%d FLR", c.BDF, n)},
			entry{at.Add(3 * time.Millisecond), 6, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] PF: Tile0: GT1: VF%d FLR", c.BDF, n)})
	}
	return append(out, entry{at.Add(110 * time.Millisecond), 4, "kernel", bdf, "vfio-pci " + bdf + ": reset done"})
}

// controller is what the kernel says of the card's security controller. Until 6.17 it
// gives the name that xe had given it, and from 6.18 only which one it is in the machine.
func (c *Card) controller(at time.Time, prio int, text string) entry {
	if c.h.atLeast(6, 18) {
		n := c.index()
		return entry{at, prio, "kernel", fmt.Sprintf("c243:%d", n), fmt.Sprintf("mei mei%d: %s", n, text)}
	}
	n := c.Opt.Bus << 8
	return entry{at, prio, "kernel", fmt.Sprintf("+auxiliary:xe.mei-gscfi.%d", n), fmt.Sprintf("mei_gsc xe.mei-gscfi.%d: %s", n, text)}
}

// divided is what the driver says when it creates the partitions.
func (c *Card) divided(at time.Time) []entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.SR.NumVFs == 0 {
		return nil
	}
	var out []entry
	for k := 1; k <= c.SR.NumVFs; k++ {
		q := c.SR.VRAM[k]
		out = append(out, entry{at, 6, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] PF: Tile0: GT0: VF%d provisioned with %d (%.2f GiB) LMEM", c.BDF, k, q, float64(q)/(1<<30))})
	}
	return append(out, entry{at.Add(80 * time.Millisecond), 6, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] PF: Enabled %d of %d VFs", c.BDF, c.SR.NumVFs, c.Running.Data.VFs)})
}

// keepLogs gives the machine a past: it was started yesterday, and once before.
func (h *Host) keepLogs() {
	now := time.Now()
	start := now.Add(-26 * time.Hour)
	before := h.startLines(start.Add(-5 * 24 * time.Hour))
	l := h.startLines(start)
	for _, c := range h.Cards {
		l = append(l, c.divided(start.Add(9*time.Second))...)
	}
	h.mu.Lock()
	vms := slices.Clone(h.Opt.VMs)
	h.mu.Unlock()
	for i, v := range vms {
		if !v.Running {
			continue
		}
		for _, d := range v.Devices {
			l = append(l, h.cleaned(d, start.Add(time.Duration(20+4*i)*time.Second))...)
			before = append(before, h.cleaned(d, start.Add(-5*24*time.Hour+time.Duration(20+4*i)*time.Second))...)
			before = append(before, h.cleaned(d, start.Add(-3*time.Minute+time.Duration(4*i)*time.Second))...)
			if i == 0 {
				l = append(l, h.cleaned(d, now.Add(-19*time.Hour))...)
				l = append(l, h.cleaned(d, now.Add(-19*time.Hour+40*time.Second))...)
			}
		}
	}
	if c := h.Cards[0]; c.driver() == "xe" {
		port := c.rootPort()
		at := now.Add(-7*time.Hour - 12*time.Minute)
		l = append(l,
			entry{at, 4, "kernel", port, fmt.Sprintf("pcieport %s: AER: Correctable error message received from %s", port, c.BDF)},
			entry{at, 4, "kernel", c.BDF, fmt.Sprintf("xe %s: PCIe Bus Error: severity=Correctable, type=Physical Layer, (Receiver ID)", c.BDF)},
			entry{at, 4, "kernel", c.BDF, fmt.Sprintf("xe %s:   device [8086:e212] error status/mask=00000001/00002000", c.BDF)},
			entry{at, 4, "kernel", c.BDF, fmt.Sprintf("xe %s:    [ 0] RxErr                  (First)", c.BDF)})
		at = now.Add(-2*time.Hour - 10*time.Minute)
		for i := range 3 {
			l = append(l, entry{at.Add(time.Duration(i) * 700 * time.Millisecond), 3, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] *ERROR* Tile0: GT0: Memory CAT error reported by GuC! VF2", c.BDF)})
		}
		at = now.Add(-35 * time.Minute)
		for i := range 5 {
			l = append(l, entry{at.Add(time.Duration(i) * 20 * time.Second), 3, "kernel", c.BDF, fmt.Sprintf("xe %s: [drm] *ERROR* Tile0: PCODE: Mailbox failed: -6 Illegal Command", c.BDF)})
		}
	}
	l = append(l, entry{start.Add(31 * time.Second), 6, "fwupd", "", "Daemon ready for requests"})
	if c := h.Cards[0]; c.driver() == "xe" { // its firmware was updated then
		before = append(before, c.controller(start.Add(-3*24*time.Hour), 4, "FW not ready: resetting: dev_state = 2"))
	}
	byTime := func(a, b entry) int { return a.at.Compare(b.at) }
	slices.SortStableFunc(l, byTime)
	slices.SortStableFunc(before, byTime)
	h.log.Lock()
	h.log.on, h.log.boots = true, [][]entry{before, l}
	h.log.Unlock()
	h.setBootTime(start)

	h.Handle("dmesg", func(_ context.Context, c host.Cmd) (host.Result, error) {
		h.log.Lock()
		defer h.log.Unlock()
		var b strings.Builder
		all := h.log.boots[len(h.log.boots)-1]
		for _, e := range all {
			if e.from != "kernel" {
				continue
			}
			if slices.Contains(c.Args, "-r") {
				fmt.Fprintf(&b, "<%d>", e.prio)
			}
			fmt.Fprintf(&b, "[%12.6f] %s\n", e.at.Sub(all[0].at).Seconds(), e.text)
		}
		return OK(b.String())
	})
	h.Handle("journalctl", func(_ context.Context, c host.Cmd) (host.Result, error) { return h.log.answer(c.Args) })
}

// setBootTime publishes when the machine started.
func (h *Host) setBootTime(t time.Time) {
	h.Set("/proc/stat", fmt.Sprintf("cpu  0 0 0 0 0 0 0 0 0 0\nbtime %d\n", t.Unix()))
}

// restarted opens a new boot in the logs.
func (h *Host) restarted() {
	h.log.Lock()
	on := h.log.on
	h.log.Unlock()
	if !on {
		return
	}
	now := time.Now()
	l := h.startLines(now)
	h.log.Lock()
	h.log.boots = append(h.log.boots, l)
	h.log.Unlock()
	h.setBootTime(now)
}

// answer does the part of journalctl that Cefiro uses.
func (j *journal) answer(args []string) (host.Result, error) {
	j.Lock()
	defer j.Unlock()
	after := func(name string) (string, bool) {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1], true
		}
		return "", false
	}
	format, _ := after("-o")
	newest := len(j.boots) - 1
	if slices.Contains(args, "--list-boots") {
		type period struct {
			Index int   `json:"index"`
			First int64 `json:"first_entry"`
			Last  int64 `json:"last_entry"`
		}
		var l []period
		for i, b := range j.boots {
			l = append(l, period{i - newest, b[0].at.UnixMicro(), b[len(b)-1].at.UnixMicro()})
		}
		out, _ := json.Marshal(l)
		return OK(string(out))
	}
	n := 0
	if s, is := after("-b"); is {
		n, _ = strconv.Atoi(s)
	}
	if n > 0 || newest+n < 0 {
		return host.Result{Code: 1, Stderr: "Data from the specified boot is not available: No such boot ID in journal\n"}, nil
	}
	n += newest
	from := -1
	for _, a := range args {
		if c, is := strings.CutPrefix(a, "--after-cursor="); is {
			_, i, _ := strings.Cut(c, "-")
			from, _ = strconv.Atoi(i)
		}
	}
	var names []string
	for i, a := range args {
		if a == "-t" && i+1 < len(args) {
			names = append(names, args[i+1])
		}
	}
	if slices.Contains(args, "-k") {
		names = []string{"kernel"}
	}
	var b strings.Builder
	for i, e := range j.boots[n] {
		if i <= from || len(names) > 0 && !slices.Contains(names, e.from) {
			continue
		}
		if format != "json" {
			fmt.Fprintf(&b, "[%12.6f] %s: %s\n", e.at.Sub(j.boots[n][0].at).Seconds(), e.from, e.text)
			continue
		}
		f := map[string]string{"__CURSOR": fmt.Sprintf("%d-%d", n, i), "__REALTIME_TIMESTAMP": strconv.FormatInt(e.at.UnixMicro(), 10), "PRIORITY": strconv.Itoa(e.prio), "SYSLOG_IDENTIFIER": e.from, "MESSAGE": e.text}
		if e.dev != "" {
			f["_KERNEL_DEVICE"] = e.dev
			if pci.IsBDF(e.dev) {
				f["_KERNEL_DEVICE"] = "+pci:" + e.dev
			}
		}
		x, _ := json.Marshal(f)
		b.Write(append(x, '\n'))
	}
	return OK(b.String())
}
