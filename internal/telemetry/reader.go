package telemetry

import (
	"context"
	"errors"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// quietPct is the share of time that a GT must have slept to count as idle.
const quietPct = 90

// counter turns a value that only grows into a rate.
type counter struct {
	v    float64
	at   time.Time
	seen bool
}

// rate returns the increase per second, or nil when it cannot be told: first
// reading, or a counter that went back because it wrapped or was reset.
func (c *counter) rate(v float64, now time.Time) *float64 {
	old := *c
	*c = counter{v, now, true}
	dt := now.Sub(old.at).Seconds()
	if !old.seen || dt <= 0 || v < old.v {
		return nil
	}
	r := (v - old.v) / dt
	return &r
}

// reader takes the samples of one card. It remembers what the previous reading
// left: counters, and which files the driver offers.
type reader struct {
	h   host.Host
	bdf string
	now func() time.Time

	hw       *hwmon
	counters map[string]*counter
	// held is how long our own counters kept the GTs awake since the last reading.
	held time.Duration
	// suspect counts the readings in which the chip claimed more than the card.
	suspect int
	froze   map[string]frozen
	brake   int // consecutive readings with the signs of the 60 °C throttle

	pmu     pmu
	clients clients
}

func newReader(h host.Host, bdf string, now func() time.Time) *reader {
	return &reader{h: h, bdf: bdf, now: now, counters: map[string]*counter{}, froze: map[string]frozen{}}
}

func (r *reader) rate(key string, v float64, now time.Time) *float64 {
	c := r.counters[key]
	if c == nil {
		c = &counter{}
		r.counters[key] = c
	}
	return c.rate(v, now)
}

// misscaled tells that the chip's counter is not to be believed. The scale does not
// come and go: three times settle it.
func (r *reader) misscaled() bool { return r.suspect >= 3 }

// read takes a sample. quiet means that the card has nothing to do.
func (r *reader) read(ctx context.Context, g *model.GPU) (s *model.Sample, quiet bool) {
	now := r.now()
	s = newSample(g, ModeLive, now)
	// The idle state goes first: most of what follows wakes the GTs.
	quiet = r.idle(s, now)
	pmt := r.readPMT(now)
	r.sensors(s, g, pmt, now)
	r.vram(s, g, pmt)
	if quiet {
		r.restEngines(s)
		r.clients.rest(r.h, s)
		r.brake = 0
	} else {
		r.clocks(s)
		r.engines(ctx, s)
		r.readClients(s, now)
		r.throttle60(s)
	}
	r.stale(s, quiet, now)
	return s, quiet
}

func (r *reader) gt(n int, elem ...string) string {
	return pci.Dev(r.bdf, append([]string{"tile0", "gt" + strconv.Itoa(n)}, elem...)...)
}

// idle reads whether each GT sleeps, and for how much of the time.
func (r *reader) idle(s *model.Sample, now time.Time) (quiet bool) {
	quiet = true
	for n := range 2 {
		status, err := host.ReadString(r.h, r.gt(n, "gtidle/idle_status"))
		if err != nil {
			continue
		}
		gt := model.GT{N: n, Throttle: []string{}, ActMHz: int(host.ReadIntOr(r.h, r.gt(n, "freq0/act_freq"), 0))}
		// Kernel 6.17 says "unknown" for some states that later ones call gt-c6.
		gt.Idle = status == "gt-c6" || status == "unknown" && gt.ActMHz == 0
		if ms, err := host.ReadInt(r.h, r.gt(n, "gtidle/idle_residency_ms")); err == nil {
			key := "idle." + strconv.Itoa(n)
			var since time.Time
			if c := r.counters[key]; c != nil {
				since = c.at
			}
			if perSecond := r.rate(key, float64(ms), now); perSecond != nil {
				dt := now.Sub(since)
				if free := dt - r.held; free > 0 {
					pct := round1(min(100, *perSecond*dt.Seconds()/10/free.Seconds()))
					gt.IdlePct = &pct
				}
			}
		}
		quiet = quiet && gt.Idle && (gt.IdlePct == nil || *gt.IdlePct >= quietPct)
		s.GTs = append(s.GTs, gt)
	}
	r.held = 0
	return quiet && len(s.GTs) > 0
}

// clocks reads what is only worth knowing while the card works. cur_freq wakes
// the GT, so it is never read at rest.
func (r *reader) clocks(s *model.Sample) {
	for i := range s.GTs {
		gt := &s.GTs[i]
		gt.ReqMHz = int(host.ReadIntOr(r.h, r.gt(gt.N, "freq0/cur_freq"), 0))
		gt.Throttle = r.throttle(gt.N)
	}
}

// throttle lists why the GT is held back. "pl2" at full load is just the card's
// power limit.
func (r *reader) throttle(n int) []string {
	out := []string{}
	dir := r.gt(n, "freq0/throttle")
	if s, err := host.ReadString(r.h, dir+"/reasons"); err == nil {
		for _, f := range strings.Fields(s) {
			if f != "none" {
				out = append(out, f)
			}
		}
		return out
	}
	if host.ReadIntOr(r.h, dir+"/status", 0) == 0 {
		return out
	}
	for _, p := range host.Glob(r.h, dir, "reason_*") {
		if host.ReadIntOr(r.h, p, 0) == 1 {
			out = append(out, strings.TrimPrefix(path.Base(p), "reason_"))
		}
	}
	return out
}

// FW60C is the reason added to GT.Throttle when the card shows the hidden 60 °C
// brake of the B50's public FWDATA. The driver itself says "none".
const FW60C = "fw_60c"

// throttle60 recognises it: about 60 °C, a load, and a clock far below the one
// requested, with no reason given. Two readings in a row, not to mistake a
// clock that is going up.
func (r *reader) throttle60(s *model.Sample) {
	temp, load := -1.0, 0.0
	for _, t := range s.Temps {
		if t.Key == "pkg" {
			temp = t.C
		}
	}
	for _, e := range s.Engines {
		load = max(load, e.Pct)
	}
	hit := false
	for _, gt := range s.GTs {
		hit = hit || gt.N == 0 && gt.ActMHz > 0 && gt.ActMHz <= 600 && gt.ReqMHz >= 1100 && len(gt.Throttle) == 0
	}
	if !hit || temp < 58 || temp > 66 || len(s.Engines) > 0 && load < 20 {
		r.brake = 0
		return
	}
	if r.brake++; r.brake >= 2 {
		s.GTs[0].Throttle = append(s.GTs[0].Throttle, FW60C)
	}
}

// hwmon is what the driver offers there.
type hwmon struct {
	dir   string
	temps []sensor
	// energy and limit are "" when missing.
	card, pkg, limit string
	fans             []fan
	// limitOff is when the power limit last read as disabled.
	limitOff time.Time
}

type sensor struct {
	key, input string
	crit       float64
}

type fan struct {
	n     int
	input string
	rpm   int
	// spun: it has moved at least once. A fan that never did is a phantom, which
	// xe before 7.5 can show.
	spun  bool
	reads int
}

// Hwmon is the directory where xe publishes the sensors and limits of a card, ""
// when there is none. Its number changes from one boot to the next.
func Hwmon(h host.Host, bdf string) string {
	for _, d := range host.Glob(h, pci.Dev(bdf, "hwmon"), "hwmon*") {
		if n, _ := host.ReadString(h, d+"/name"); n == "xe" {
			return d
		}
	}
	return ""
}

// find learns the labels of the sensors, which does not touch the card.
func (r *reader) find() *hwmon {
	dir := Hwmon(r.h, r.bdf)
	if dir == "" {
		return nil
	}
	if r.hw != nil && r.hw.dir == dir {
		return r.hw
	}
	w := &hwmon{dir: dir}
	names, _ := r.h.ReadDir(dir)
	slices.SortFunc(names, func(a, b string) int { return number(a) - number(b) })
	for _, n := range names {
		base, isLabel := strings.CutSuffix(n, "_label")
		label := ""
		if isLabel {
			label, _ = host.ReadString(r.h, path.Join(dir, n))
		}
		p := path.Join(dir, base)
		switch {
		case isLabel && strings.HasPrefix(n, "temp"):
			w.temps = append(w.temps, sensor{label, p + "_input", float64(host.ReadIntOr(r.h, p+"_crit", 0)) / 1000})
		case isLabel && strings.HasPrefix(n, "energy") && label == "card":
			w.card = p + "_input"
		case isLabel && strings.HasPrefix(n, "energy") && label == "pkg":
			w.pkg = p + "_input"
		case isLabel && strings.HasPrefix(n, "power") && label == "card":
			for _, f := range []string{"_cap", "_max"} {
				if w.limit == "" && r.h.Exists(p+f) {
					w.limit = p + f
				}
			}
		case strings.HasPrefix(n, "fan") && strings.HasSuffix(n, "_input"):
			w.fans = append(w.fans, fan{n: number(n), input: path.Join(dir, n)})
		}
	}
	return w
}

// number is the first number of a name: 12 in "temp12_label".
func number(s string) int {
	s = strings.TrimLeft(s, "abcdefghijklmnopqrstuvwxyz_")
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, _ := strconv.Atoi(s[:i])
	return n
}

// sensors reads temperatures, power and fans, and completes them with the PMT
// blocks.
func (r *reader) sensors(s *model.Sample, g *model.GPU, pmt telem, now time.Time) {
	r.hw = r.find()
	w := r.hw
	if w == nil {
		w = &hwmon{}
	}
	for _, t := range w.temps {
		if mc, err := host.ReadInt(r.h, t.input); err == nil && mc > 0 {
			s.Temps = append(s.Temps, model.Temp{Key: t.key, C: round1(float64(mc) / 1000), CritC: t.crit})
		}
	}
	for _, t := range pmt.temps {
		if !slices.ContainsFunc(s.Temps, func(o model.Temp) bool { return o.Key == t.Key }) {
			s.Temps = append(s.Temps, t)
		}
	}

	// The average since the last reading, from the energy counters, is truer than
	// the instant value of PMT, which fills in when there is no average.
	watts := func(file, key string, instant *float64) *float64 {
		if file != "" && !pmt.badEnergy {
			if uj, err := host.ReadInt(r.h, file); err == nil && uj > 0 {
				if p := r.rate(key, float64(uj)/1e6, r.now()); p != nil && plausible(*p, g) {
					return ptr(round1(*p))
				}
			} else {
				delete(r.counters, key) // before 7.4 a failed read returns 0
			}
		}
		return instant
	}
	s.PCIe = model.PCIeRate{RxMBps: pmt.rx, TxMBps: pmt.tx}
	s.Power.Card = watts(w.card, "card", pmt.card)
	s.Power.VRAM = pmt.vram
	if s.Power.Pkg = watts(w.pkg, "pkg", nil); s.Power.Pkg == nil && r.suspect == 0 {
		s.Power.Pkg = pmt.pkg
	}
	// The chip cannot draw more than the card it is on, but with the golden FWDATA
	// its counter says so.
	if pkg, card := s.Power.Pkg, s.Power.Card; pkg != nil && card != nil && *pkg > *card*1.1+2 {
		r.suspect++
		s.Power.PkgSuspect = true
	}
	s.Power.PkgSuspect = s.Power.PkgSuspect || s.Power.Pkg != nil && r.misscaled()

	// The driver writes a line to the kernel log each time a disabled limit is
	// read, so those are left alone for a while.
	if w.limit != "" && now.Sub(w.limitOff) > 10*time.Minute {
		if uw, err := host.ReadInt(r.h, w.limit); err == nil && uw > 0 {
			s.Power.Cap = ptr(float64(uw) / 1e6)
		} else if err == nil {
			w.limitOff = now
		}
	}

	for i := range w.fans {
		f := &w.fans[i]
		// The driver returns the average since anybody's last reading. The first one
		// covers an unknown time, and two in the same instant fail (EAGAIN).
		rpm, err := host.ReadInt(r.h, f.input)
		if err != nil && !errors.Is(err, syscall.EAGAIN) {
			continue
		}
		if err == nil {
			if f.reads++; f.reads > 1 && rpm >= 0 && rpm <= 12000 { // more is a counter reset
				f.rpm, f.spun = int(rpm), f.spun || rpm > 0
			}
		}
		if f.spun {
			s.Fans = append(s.Fans, model.Fan{N: f.n, RPM: f.rpm})
		}
	}
}

// plausible rejects what no card can draw: a counter that jumped.
func plausible(w float64, g *model.GPU) bool {
	return w >= 0 && w < 4*float64(max(g.TDPWatts, 70))
}

// vram asks the driver how much memory is taken. What the VFs were given counts
// as used, whether their guests fill it or not.
func (r *reader) vram(s *model.Sample, g *model.GPU, pmt telem) {
	s.VRAM = model.VRAM{Total: g.VRAMBytes, Used: -1, MHz: pmt.mhz, GBps: pmt.gbps}
	if node := pci.Render(r.h, r.bdf); node != "" {
		// A kernel from 7.2 on may answer zeros on a card given over to its VFs.
		if total, used, err := r.h.VRAMUse(node); err == nil && total > 0 {
			s.VRAM.Total, s.VRAM.Used = total, used
			return
		}
	}
	for _, f := range []string{"tile0/vram_mm", "vram0_mm"} {
		b, err := r.h.ReadFile("/sys/kernel/debug/dri/" + r.bdf + "/" + f)
		if err != nil {
			continue
		}
		var size, usage int64 = 0, -1
		for l := range strings.Lines(string(b)) {
			k, v, _ := strings.Cut(strings.TrimSpace(l), ":")
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err == nil && k == "size" {
				size = n
			} else if err == nil && k == "usage" {
				usage = n
			}
		}
		if size > 0 && usage >= 0 {
			s.VRAM.Total, s.VRAM.Used = size, usage
			return
		}
	}
}

// frozen remembers since when a temperature has not moved, and what the memory
// controller read then.
type frozen struct {
	c, ref float64
	since  time.Time
}

const (
	staleAfter = time.Minute
	staleHot   = 50 // no idle card stays exactly this hot
	staleDrift = 3
)

// stale marks the temperatures that stopped updating, as they do while the GPU
// sleeps. A cool card at rest also repeats the same number, so there must be
// another sign: too hot to be true, or the memory controller, whose sensor goes
// on working, has moved.
func (r *reader) stale(s *model.Sample, quiet bool, now time.Time) {
	var ref float64
	for _, t := range s.Temps {
		if t.Key == "mctrl" {
			ref = t.C
		}
	}
	for i := range s.Temps {
		t := &s.Temps[i]
		f, ok := r.froze[t.Key]
		if !ok || f.c != t.C || !quiet {
			r.froze[t.Key] = frozen{t.C, ref, now}
			continue
		}
		if t.Key != "mctrl" && now.Sub(f.since) >= staleAfter {
			t.Stale = t.C >= staleHot || ref > 0 && math.Abs(ref-f.ref) >= staleDrift
		}
	}
}

func ptr[T any](v T) *T { return &v }

func round1(v float64) float64 { return math.Round(v*10) / 10 }
