package sim

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/pci"
)

// The B50's factory fan table, the same in all its firmware images, and what
// 100 % means in it.
var stockFan = []fanPoint{{35, 18}, {45, 18}, {50, 21}, {60, 39}, {70, 57}, {80, 75}, {84, 82}, {88, 89}, {91, 95}, {94, 100}}

const fanMaxRPM = 5600

type fanPoint struct{ temp, percent int }

func (c *Card) index() int {
	for i, k := range c.h.Cards {
		if k == c {
			return i
		}
	}
	return 0
}

func (c *Card) tdp() int {
	if c.Opt.TDP > 0 {
		return c.Opt.TDP
	}
	return pci.Specs[c.Opt.Device].TDP
}

func (c *Card) maxClock() int {
	if c.Opt.MaxClock > 0 {
		return c.Opt.MaxClock
	}
	if c.Opt.Device == "e222" {
		return 2400
	}
	return 2600
}

func (c *Card) hwmon() string { return fmt.Sprintf("%s/hwmon/hwmon%d", c.real(c.BDF), 4+c.index()) }

func text(f func() float64) func() string {
	return func() string { return strconv.FormatInt(int64(f()), 10) + "\n" }
}

// addTelemetry creates the driver's sensors and controls: hwmon, clocks, idle
// state, PMT blocks and the performance counters.
func (c *Card) addTelemetry() {
	h, real := c.h, c.real(c.BDF)
	m := &meter{c: c, last: time.Now(), born: time.Now()}
	c.addHwmon(m)
	for gt := range 2 {
		c.addGT(m, gt)
	}
	c.addPMT(m)
	if h.atLeast(7, 5) {
		h.Attr(real+"/tjmax_fan_control_enable", "1\n")
	}
	pmu := "/sys/bus/event_source/devices/xe_" + strings.ReplaceAll(c.BDF, ":", "_")
	h.Set(pmu+"/type", fmt.Sprintln(60+c.index()))
}

func (c *Card) addHwmon(m *meter) {
	h, hw := c.h, c.hwmon()
	h.Set(hw+"/name", "xe\n")
	sensor := func(file, label string, v func() float64) {
		h.Set(hw+"/"+file+"_label", label+"\n")
		h.Hook(hw+"/"+file+"_input", text(v), nil)
	}
	temp := func(offset, slope float64) func() float64 {
		return func() float64 { return 1000 * math.Round(33+offset+(c.vitals(time.Now()).temp-33)*slope) }
	}
	sensor("temp2", "pkg", temp(0, 1))
	sensor("temp3", "vram", temp(2, 1.03))
	if h.atLeast(7, 0) {
		sensor("temp4", "mctrl", temp(1, 0.98))
		sensor("temp5", "pcie", temp(5, 0.7))
		for i := range 4 {
			sensor(fmt.Sprintf("temp%d", 6+i), fmt.Sprintf("vram_ch_%d", i), temp(1+0.5*float64(i), 1))
		}
		h.Set(hw+"/temp2_max", "60000\n") // meaningless: even the golden FWDATA says it
		h.Set(hw+"/temp2_crit", "100000\n")
		h.Set(hw+"/temp2_emergency", "125000\n")
		h.Set(hw+"/temp3_crit", "95000\n")
	}
	sensor("energy1", "card", func() float64 { m.advance(); return 1e6 * m.card })
	sensor("energy2", "pkg", func() float64 {
		m.advance()
		if c.Running.Data.VFs == 24 {
			return 1e6 * m.pkg * 2.7 // the golden FWDATA changes the scale of this counter
		}
		return 1e6 * m.pkg
	})
	h.Hook(hw+"/fan1_input", text(func() float64 { return c.vitals(time.Now()).rpm }), nil)

	h.Set(hw+"/power1_label", "card\n")
	boot := int64(c.tdp()) * 1e6
	limit := &register{v: boot}
	h.Hook(hw+"/power1_cap", limit.show, func(v string) error {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return syscall.EINVAL
		}
		limit.set(min(n/125000*125000, boot)) // clamped without a word, as the driver does
		return nil
	})
	if h.atLeast(7, 5) {
		h.Set(hw+"/power1_cap_max", fmt.Sprintln(boot))
		c.addFan()
	}
}

// register is a number that a kernel attribute keeps.
type register struct {
	mu sync.Mutex
	v  int64
}

func (r *register) set(v int64) { r.mu.Lock(); r.v = v; r.mu.Unlock() }
func (r *register) show() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strconv.FormatInt(r.v, 10) + "\n"
}

// addFan is the fan control of kernel 7.5: a curve is staged point by point and
// only reaches the card when the (0, 0) that ends it is written.
func (c *Card) addFan() {
	h, hw := c.h, c.hwmon()
	h.Set(hw+"/fan1_max", fmt.Sprintln(fanMaxRPM))
	var mu sync.Mutex
	mode, user := 2, []fanPoint(nil)
	var staged [10]fanPoint
	var haveTemp, havePercent [10]bool
	table := func() []fanPoint {
		if mode == 2 || user == nil {
			return stockFan
		}
		return user
	}
	h.Hook(hw+"/pwm1_enable", func() string { mu.Lock(); defer mu.Unlock(); return fmt.Sprintln(mode) }, func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 2 {
			return syscall.EINVAL
		}
		mu.Lock()
		defer mu.Unlock()
		if mode = n; n < 2 {
			haveTemp, havePercent = [10]bool{}, [10]bool{}
			if user == nil {
				user = stockFan
			}
		}
		return nil
	})
	h.Hook(hw+"/pwm1", func() string { return "0\n" }, func(v string) error {
		n, err := strconv.Atoi(v)
		mu.Lock()
		defer mu.Unlock()
		if err != nil || n < 0 || n > 255 || mode != 1 {
			return syscall.EINVAL
		}
		p := int(math.Round(float64(n) / 2.55))
		user = []fanPoint{{1, p}, {100, p}}
		return nil
	})
	commit := func() error {
		n := 0
		for ; n < 10; n++ {
			if !haveTemp[n] || !havePercent[n] {
				return nil
			}
			if staged[n] == (fanPoint{}) {
				break
			}
		}
		haveTemp, havePercent = [10]bool{}, [10]bool{}
		if n < 2 {
			return syscall.EINVAL
		}
		for i := 1; i < n; i++ {
			if staged[i].temp <= staged[i-1].temp || staged[i].percent < staged[i-1].percent {
				return syscall.EINVAL
			}
		}
		user = append([]fanPoint{}, staged[:n]...)
		return nil
	}
	for i := range 10 {
		point := func(value func(fanPoint) float64, store func(n int) error) (func() string, func(string) error) {
			return text(func() float64 {
					mu.Lock()
					defer mu.Unlock()
					if t := table(); i < len(t) {
						return value(t[i])
					}
					return 0
				}), func(v string) error {
					n, err := strconv.Atoi(v)
					mu.Lock()
					defer mu.Unlock()
					if err != nil || n < 0 || mode != 1 {
						return syscall.EINVAL
					}
					if err := store(n); err != nil {
						return err
					}
					return commit()
				}
		}
		p := fmt.Sprintf("%s/pwm1_auto_point%d", hw, i+1)
		r, w := point(func(f fanPoint) float64 { return float64(f.temp) * 1000 }, func(n int) error {
			staged[i].temp, haveTemp[i] = n/1000, true
			return nil
		})
		h.Hook(p+"_temp", r, w)
		r, w = point(func(f fanPoint) float64 { return math.Round(float64(f.percent) * 2.55) }, func(n int) error {
			if n > 255 {
				return syscall.EINVAL
			}
			staged[i].percent, havePercent[i] = int(math.Round(float64(n)/2.55)), true
			return nil
		})
		h.Hook(p+"_pwm", r, w)
	}
}

// addGT creates the clocks, throttle reasons and idle counters of a GT.
func (c *Card) addGT(m *meter, gt int) {
	h := c.h
	p := fmt.Sprintf("%s/tile0/gt%d", c.real(c.BDF), gt)
	lo, hi := 400, []int{c.maxClock(), 1500}[gt]
	act := func() float64 {
		v := c.vitals(time.Now())
		if gt == 1 && v.act > 0 {
			return 1300
		}
		return v.act
	}
	h.Hook(p+"/freq0/act_freq", text(act), nil)
	h.Hook(p+"/freq0/cur_freq", text(func() float64 {
		if gt == 0 {
			return c.vitals(time.Now()).req
		}
		return act()
	}), nil)
	h.Set(p+"/freq0/rp0_freq", fmt.Sprintln(hi))
	h.Set(p+"/freq0/rpn_freq", fmt.Sprintln(lo))
	h.Set(p+"/freq0/rpe_freq", "800\n")
	h.Set(p+"/freq0/rpa_freq", fmt.Sprintln(hi))
	for f, v := range map[string]int{"min_freq": 1200, "max_freq": hi} {
		r := &register{v: int64(v)}
		h.Hook(p+"/freq0/"+f, r.show, func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < lo || n > hi {
				return syscall.EINVAL
			}
			// The firmware counts in sixtieths of a gigahertz.
			r.set(int64(math.Round(math.Round(float64(n)*3/50) * 50 / 3)))
			return nil
		})
	}
	if h.atLeast(6, 18) {
		saving := &register{}
		h.Hook(p+"/freq0/power_profile", func() string {
			if saving.show() == "1\n" {
				return "base    [power_saving]\n"
			}
			return "[base]    power_saving\n"
		}, func(v string) error {
			switch v {
			case "base":
				saving.set(0)
			case "power_saving":
				saving.set(1)
			default:
				return syscall.EINVAL
			}
			return nil
		})
	}
	reason := func() string {
		if gt == 1 {
			return ""
		}
		return c.vitals(time.Now()).reason
	}
	flag := func(on func() bool) func() string {
		return func() string {
			if on() {
				return "1\n"
			}
			return "0\n"
		}
	}
	if h.atLeast(6, 19) {
		h.Hook(p+"/freq0/throttle/reasons", func() string {
			if r := reason(); r != "" {
				return r + "\n"
			}
			return "none\n"
		}, nil)
	}
	h.Hook(p+"/freq0/throttle/status", flag(func() bool { return reason() != "" }), nil)
	for _, r := range []string{"pl1", "pl2", "pl4", "thermal", "prochot", "ratl", "vr_thermalert", "vr_tdc"} {
		h.Hook(p+"/freq0/throttle/reason_"+r, flag(func() bool { return reason() == r }), nil)
	}
	h.Hook(p+"/gtidle/idle_status", func() string {
		if c.busy(time.Now()) == 0 {
			return "gt-c6\n"
		}
		return "gt-c0\n"
	}, nil)
	h.Hook(p+"/gtidle/idle_residency_ms", text(func() float64 { m.advance(); return m.idle * 1000 }), nil)
}

// PatchKernel adds the temperature limit of exzile's unofficial xe patch. Like the
// original, it reports success, and answers 100, when the firmware refuses.
func (c *Card) PatchKernel() {
	limit := &register{v: 100}
	c.h.Hook(c.real(c.BDF)+"/tile0/gt0/oc/temp_limit", limit.show, func(v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 60 || n > 100 {
			return syscall.EINVAL
		}
		if c.Running.Data.TempMax > 0 {
			limit.set(int64(n))
		}
		return nil
	})
}

// vitals is the state of the card at a moment, as heat, power and limits make it.
type vitals struct {
	temp, watts, act, req, rpm float64
	reason                     string
}

// busy is the load of the guests plus that of the host's own processes.
func (c *Card) busy(t time.Time) float64 {
	l := c.Load(t)
	if c.h.Exists(c.processPath()) {
		l = min(1, l+hostLoad(t))
	}
	return l
}

func (c *Card) vitals(t time.Time) vitals {
	h, hw, gt := c.h, c.hwmon(), c.real(c.BDF)+"/tile0/gt0"
	tdp := float64(c.tdp())
	limit := float64(host.ReadIntOr(h, hw+"/power1_cap", 0)) / 1e6
	if limit == 0 {
		limit = tdp
	}
	rp0 := float64(c.maxClock())
	lo, hi := float64(host.ReadIntOr(h, gt+"/freq0/min_freq", 1200)), float64(host.ReadIntOr(h, gt+"/freq0/max_freq", int64(c.maxClock())))
	idle := 6 + 0.045*tdp
	// demand is what a load would draw, and the clock it would run at.
	demand := func(load float64) (watts, clock float64) {
		clock = max(lo, min(hi, 1500+(rp0-1500)*load))
		return idle + (1.15*tdp-idle)*load*math.Pow(clock/rp0, 1.5), clock
	}

	load, heat := c.busy(t), c.smooth(t)
	warm, _ := demand(heat)
	v := vitals{}
	v.temp, v.rpm = c.cool(min(warm, c.eased(limit, t)) / tdp)
	if load == 0 {
		v.watts, v.req = idle, 0
		return v
	}
	watts, clock := demand(load)
	v.req = clock
	if watts > limit {
		clock, watts, v.reason = max(lo, clock*math.Sqrt(limit/watts)), limit, "pl2"
	}
	if c.Running.Data.TempMax == 0 {
		if c.Opt.Device == "e212" && v.temp > 60 {
			// The hidden brake of the public FWDATA of the B50.
			v.temp, clock, watts, v.reason = 60+math.Round(load), 400, tdp*0.53, ""
		}
	} else if l := float64(host.ReadIntOr(h, gt+"/oc/temp_limit", 100)) - 5; v.temp > l {
		clock, watts, v.reason = max(400, clock*l/v.temp*0.8), watts*l/v.temp, "thermal"
		v.temp = l
	}
	v.watts, v.act = watts, math.Round(clock/50)*50
	return v
}

// cool finds where temperature and fan settle for a fraction of the card's power.
func (c *Card) cool(power float64) (temp, rpm float64) {
	h, hw := c.h, c.hwmon()
	mode := host.ReadIntOr(h, hw+"/pwm1_enable", 2)
	table := stockFan
	if mode == 1 {
		table = nil
		for i := 1; i <= 10; i++ {
			p := fmt.Sprintf("%s/pwm1_auto_point%d", hw, i)
			t, w := host.ReadIntOr(h, p+"_temp", 0), host.ReadIntOr(h, p+"_pwm", 0)
			if t == 0 && w == 0 {
				break
			}
			table = append(table, fanPoint{int(t / 1000), int(math.Round(float64(w) / 2.55))})
		}
	}
	duty := 1.0
	temp = 55
	for range 12 {
		if mode != 0 {
			duty = interpolate(table, temp) / 100
		}
		temp = (temp + 33 + 40*power*(1-0.76*(duty-0.6))) / 2
	}
	return temp, duty * fanMaxRPM
}

func interpolate(table []fanPoint, t float64) float64 {
	for i, p := range table {
		if t <= float64(p.temp) {
			if i == 0 {
				return float64(p.percent)
			}
			q := table[i-1]
			return float64(q.percent) + (t-float64(q.temp))/float64(p.temp-q.temp)*float64(p.percent-q.percent)
		}
	}
	return float64(table[len(table)-1].percent)
}

// eased is the power limit as the heatsink feels it: a new one takes its time to show.
func (c *Card) eased(limit float64, t time.Time) float64 {
	h := &c.heat
	h.Lock()
	defer h.Unlock()
	if passed := t.Sub(h.at).Seconds(); h.at.IsZero() || passed > 0 {
		if h.at.IsZero() {
			h.limit = limit
		}
		h.limit += (limit - h.limit) * (1 - math.Exp(-passed/20))
		h.at = t
	} else if passed < -1 {
		return limit // the past, made up for the charts
	}
	return h.limit
}

// smooth is the load averaged over the last half minute, as heat is.
func (c *Card) smooth(t time.Time) float64 {
	var s float64
	for i := range 8 {
		s += c.busy(t.Add(-time.Duration(i*4) * time.Second))
	}
	return s / 8
}

// meter integrates what the counters of the card accumulate.
type meter struct {
	c          *Card
	mu         sync.Mutex
	born, last time.Time
	card, pkg  float64 // J
	idle       float64 // s
	rx, tx     float64 // bytes
	vram       float64 // bytes
}

func (m *meter) advance() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	d := now.Sub(m.last).Seconds()
	if d <= 0 {
		return
	}
	mid := m.last.Add(now.Sub(m.last) / 2)
	v, load := m.c.vitals(mid), m.c.busy(mid)
	m.last = now
	if m.card == 0 {
		m.card, m.pkg = 5000, 3600
	}
	m.card += v.watts * d
	m.pkg += v.watts * 0.72 * d
	if load == 0 {
		m.idle += d
	} else {
		m.idle += d * 0.3 * (1 - load)
	}
	m.rx += 900e6 * load * d
	m.tx += 260e6 * load * d
	m.vram += 150e9 * load * d
}

// Kinds of PMT block that the sim's cards carry: the B50 and G31 cards the newer
// layout, and the other G21 cards the older one whose 64-bit counters have the
// high word first.
const (
	punitGUID     = 0x1e2f8202
	oobmsmGUID    = 0x5e2f8211
	oobmsmOldGUID = 0x5e2f8210
	punitG31GUID  = 0x1e2f8302
	oobmsmG31GUID = 0x5e2f8311
)

func (c *Card) addPMT(m *meter) {
	h, idx := c.h, c.index()
	punit, oob, lowFirst := punitGUID, oobmsmOldGUID, false
	if pci.Specs[c.Opt.Device].Chip == "G31" {
		punit, oob, lowFirst = punitG31GUID, oobmsmG31GUID, true
	} else if c.Opt.Device == "e212" {
		oob, lowFirst = oobmsmGUID, true
	}
	for i, b := range []struct {
		guid, size int
		read       func([]byte)
	}{{punit, 2048, m.punit}, {oob, 4096, func(b []byte) { m.oobmsm(b, lowFirst) }}} {
		name := fmt.Sprintf("telem%d", 2*idx+i)
		p := fmt.Sprintf("%s/intel_vsec.telemetry.%d/intel_pmt/%s", c.real(c.BDF), 2*idx+i, name)
		h.Set(p+"/guid", fmt.Sprintf("0x%x\n", b.guid))
		h.Set(p+"/size", fmt.Sprintln(b.size))
		h.Set(p+"/offset", "0\n")
		h.Hook(p+"/telem", func() string {
			m.advance()
			data := make([]byte, b.size)
			b.read(data)
			return string(data)
		}, nil)
		h.Link("/sys/class/intel_pmt/"+name, strings.Replace(p, "/sys", "../..", 1))
	}
}

func (m *meter) punit(b []byte) {
	v, t := m.c.vitals(time.Now()), time.Since(m.born)
	le := binary.LittleEndian
	le.PutUint32(b[4:], 1) // 19.2 MHz crystal
	le.PutUint32(b[48:], uint32(int64(m.pkg*(1<<14))))
	le.PutUint32(b[52:], uint32(int64(m.card*(1<<14))))
	mhz := uint32(400)
	if v.act > 0 {
		mhz = 1750
	}
	le.PutUint32(b[56:], mhz|2240<<16)
	le.PutUint64(b[128:], uint64(v.watts*0.72*8)|uint64(v.watts*0.17*8)<<16|uint64(v.watts*8)<<32)
	le.PutUint64(b[1024:], uint64(t.Seconds()*19.2e6))
}

func (m *meter) oobmsm(b []byte, lowFirst bool) {
	v := m.c.vitals(time.Now())
	le := binary.LittleEndian
	le.PutUint32(b[164:], uint32(v.temp))
	le.PutUint32(b[168:], uint32(v.temp)+2)
	put := func(low, high int, n float64) {
		le.PutUint32(b[low:], uint32(uint64(n)))
		le.PutUint32(b[high:], uint32(uint64(n)>>32))
	}
	if lowFirst {
		for i, o := range []float64{9, 4, 7, 3} {
			le.PutUint32(b[244+4*i:], uint32(v.temp+o))
		}
		put(280, 284, m.rx)
		put(288, 292, m.tx)
	} else {
		put(280, 276, m.rx)
		put(288, 284, m.tx)
	}
	le.PutUint32(b[3688:], 0xf) // four memory chips
	for d := range 4 {
		for ch := range 2 {
			o := 376 + 160*d + 80*ch + 8 // 64-byte reads
			if low, high := o, o+4; lowFirst {
				put(low, high, m.vram/8/64)
			} else {
				put(high, low, m.vram/8/64)
			}
		}
	}
}

const hostPID = 4321

func (c *Card) processPath() string { return fmt.Sprintf("/proc/%d/fdinfo/%d", hostPID+c.index(), 9) }

func hostLoad(t time.Time) float64 {
	return 0.12 + 0.08*math.Sin(float64(t.UnixMilli())/1000/9)
}

// RunOnHost starts a process of the host that uses the card itself.
func (c *Card) RunOnHost(name string, vram int64) {
	h, proc := c.h, path.Dir(path.Dir(c.processPath()))
	node := fmt.Sprintf("/dev/dri/renderD%d", 128+c.index())
	h.Set(proc+"/comm", name+"\n")
	h.Set(proc+"/cmdline", "/usr/bin/"+name+"\x00")
	h.Set(proc+"/status", fmt.Sprintf("Name:\t%s\nPid:\t%d\nPPid:\t1\nUid:\t1000\t1000\t1000\t1000\n", name, hostPID+c.index()))
	// The same client seen through a duplicated descriptor.
	for _, fd := range []string{"9", "10"} {
		h.Link(proc+"/fd/"+fd, node)
	}
	h.Link(proc+"/fd/0", "/dev/null")
	var mu sync.Mutex
	start, last, cycles := time.Now(), time.Now(), 0.0
	info := func() string {
		mu.Lock()
		defer mu.Unlock()
		now := time.Now()
		cycles += hostLoad(now) * now.Sub(last).Seconds() * 19.2e6
		last = now
		total := int64(now.Sub(start).Seconds()*19.2e6) + 1e9
		return fmt.Sprintf("pos:\t0\nflags:\t02100002\ndrm-driver:\txe\ndrm-client-id:\t12\ndrm-pdev:\t%s\n"+
			"drm-total-vram0:\t%d KiB\ndrm-resident-vram0:\t%d KiB\n"+
			"drm-cycles-rcs:\t0\ndrm-total-cycles-rcs:\t%d\ndrm-cycles-ccs:\t%d\ndrm-total-cycles-ccs:\t%d\n",
			c.BDF, vram>>10, vram>>10, total, int64(cycles), total)
	}
	h.Hook(proc+"/fdinfo/9", info, nil)
	h.Hook(proc+"/fdinfo/10", info, nil)
}

// Engines of a Battlemage GPU by PMU class: how many, and on which GT.
var engines = map[uint64]struct{ count, gt uint64 }{0: {1, 0}, 1: {1, 0}, 2: {2, 1}, 3: {2, 1}, 4: {1, 0}}

// PerfDelta implements host.Sensors for the engine counters.
func (h *Host) PerfDelta(ctx context.Context, pmu string, configs []uint64, window time.Duration) ([]uint64, error) {
	var c *Card
	for _, k := range h.Cards {
		if pmu == "xe_"+strings.ReplaceAll(k.BDF, ":", "_") && k.driver() == "xe" {
			c = k
		}
	}
	if c == nil {
		return nil, errNoDev
	}
	for _, cfg := range configs {
		event, instance, class, fn, gt := cfg&0xfff, cfg>>12&0xff, cfg>>20&0xff, int(cfg>>44&0xffff), cfg>>60
		e, ok := engines[class]
		if event != 2 && event != 3 || !ok || instance >= e.count || gt != e.gt || fn > c.Running.Data.VFs {
			return nil, syscall.ENOENT
		}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(window):
	}
	t := time.Now()
	out := make([]uint64, len(configs))
	for i, cfg := range configs {
		event, class, fn := cfg&0xfff, cfg>>20&0xff, int(cfg>>44&0xffff)
		ticks := window.Seconds() * 19.2e6
		if event == 2 {
			out[i] = uint64(ticks * c.engine(class, fn, t))
		} else {
			out[i] = uint64(ticks * c.share(fn))
		}
	}
	return out, nil
}

// share is the part of the time that a function was allotted: its total ticks
// advance only that fast.
func (c *Card) share(fn int) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sum int64
	for _, q := range c.SR.EQ[:c.SR.NumVFs+1] {
		sum += q
	}
	if sum == 0 || fn > c.SR.NumVFs {
		return 1
	}
	return float64(c.SR.EQ[fn]) / float64(sum)
}

// engine is the use of an engine class by a function.
func (c *Card) engine(class uint64, fn int, t time.Time) float64 {
	if fn == 0 {
		if class == 4 && c.h.Exists(c.processPath()) {
			return hostLoad(t)
		}
		return 0
	}
	load := c.Load(t)
	if load == 0 || !c.h.held(c.VFAddr(fn)) {
		return 0
	}
	// Each guest does something different: a desktop, a video server, a model.
	mix := [][]float64{{0.62, 0.08, 0.05, 0.02, 0.04}, {0.02, 0.1, 0.75, 0.4, 0}, {0, 0.12, 0, 0, 0.6}}[(fn-1)%3]
	s := float64(t.UnixMilli()) / 1000
	phase := 0.6 + 0.4*math.Sin(s/11+float64(fn)*2)
	return min(1, load*phase*mix[min(class, 4)]*1.3)
}

// VRAMUse implements host.Sensors.
func (h *Host) VRAMUse(render string) (int64, int64, error) {
	for i, c := range h.Cards {
		if path.Base(render) == "renderD"+strconv.Itoa(128+i) && c.driver() == "xe" {
			var own int64 // what the host's process holds
			if b, err := h.ReadFile(c.processPath()); err == nil {
				_, after, _ := strings.Cut(string(b), "drm-resident-vram0:")
				fmt.Sscan(after, &own)
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.Usable(), c.Usable() - c.free() + own<<10, nil
		}
	}
	return 0, 0, errNoDev
}
