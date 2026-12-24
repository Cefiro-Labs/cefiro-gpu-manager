package telemetry

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

// always reads at the live pace whatever happens.
func always(t *testing.T, kernel string) *bench {
	b := newBench(t, kernel, sim.GoldenB50)
	b.setting.Polling = "always"
	return b
}

func (b *bench) next(d time.Duration) *model.Sample {
	b.step(d)
	b.sweep()
	return b.last()
}

func temp(s *model.Sample, key string) model.Temp {
	for _, t := range s.Temps {
		if t.Key == key {
			return t
		}
	}
	return model.Temp{}
}

func TestSensorsByLabel(t *testing.T) {
	b := always(t, "7.2")
	s := b.next(0)
	var keys []string
	for _, t := range s.Temps {
		keys = append(keys, t.Key)
	}
	want := []string{"pkg", "vram", "mctrl", "pcie", "vram_ch_0", "vram_ch_1", "vram_ch_2", "vram_ch_3"}
	if !slices.Equal(keys, want) {
		t.Errorf("%v", keys)
	}
	// temp2_max says 60 °C on every B50 and means nothing: the limit is _crit.
	if p := temp(s, "pkg"); p.C != 40 || p.CritC != 100 {
		t.Errorf("%+v", p)
	}
	if value(s.Power.Cap) != 70 {
		t.Errorf("%+v", s.Power)
	}

	old := always(t, "6.17")
	if s := old.next(0); len(s.Temps) != 2 || temp(s, "pkg").CritC != 0 {
		t.Errorf("kernel 6.17: %+v", s.Temps)
	}
	b.Drop(b.hwmonReal())
	if s := b.next(2 * time.Second); len(s.Temps) != 0 || s.Power.Card != nil || s.Temps == nil {
		t.Errorf("without hwmon: %+v", s)
	}
}

func (b *bench) hwmonReal() string {
	return "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/" + b50 + "/hwmon"
}

func TestPowerFromEnergy(t *testing.T) {
	b := always(t, "7.2")
	b.watts = 35
	if s := b.next(0); s.Power.Card != nil {
		t.Errorf("power out of a single reading: %v", *s.Power.Card)
	}
	if s := b.next(2 * time.Second); value(s.Power.Card) != 35 || value(s.Power.Pkg) != 24.5 || s.Power.PkgSuspect {
		t.Errorf("%+v", s.Power)
	}
	for name, joules := range map[string]float64{"wrapped": 10, "failed": 0, "jumped": 9e6} {
		b.joules = joules
		if s := b.next(2 * time.Second); s.Power.Card != nil {
			t.Errorf("%s: %v W", name, *s.Power.Card)
		}
		b.next(2 * time.Second)
		if s := b.next(2 * time.Second); value(s.Power.Card) != 35 {
			t.Errorf("after %s: %v", name, value(s.Power.Card))
		}
	}
}

func TestGoldenPkgCounter(t *testing.T) {
	b := always(t, "7.2")
	b.watts, b.pkgPerWatt = 60, 1.9
	b.next(0)
	for range 3 {
		if s := b.next(2 * time.Second); !s.Power.PkgSuspect || value(s.Power.Card) != 60 {
			t.Fatalf("%+v", s.Power)
		}
	}
	b.pkgPerWatt = 0.9 // within the card's, but the scale is known to be wrong
	if s := b.next(2 * time.Second); !s.Power.PkgSuspect {
		t.Errorf("%+v", s.Power)
	}
	if h := b.c.History(b50, time.Minute); h.Series["power.pkg"] != nil || h.Series["power.card"] == nil || h.Series["power.cap"] == nil {
		t.Error("the history kept a power that is not credible")
	}
}

// It takes a while to know that the counter is wrong: what it said until then goes too.
// Without that, the page would show it as soon as there was no sample to say so.
func TestGoldenPkgCounterLeavesNoTrace(t *testing.T) {
	b := always(t, "7.2")
	b.watts, b.pkgPerWatt = 12, 0.9
	kept := func() bool { return b.c.History(b50, time.Minute).Series["power.pkg"] != nil }
	for range 3 {
		b.next(2 * time.Second)
	}
	if !kept() {
		t.Fatal("a power that is credible was not kept")
	}
	b.watts, b.pkgPerWatt = 60, 1.9
	if b.next(2 * time.Second); !kept() {
		t.Error("one odd reading threw away what was kept")
	}
	b.next(2 * time.Second)
	if b.next(2 * time.Second); kept() {
		t.Error("the history kept a power that is not credible")
	}
}

func TestDisabledPowerLimit(t *testing.T) {
	b := always(t, "7.2")
	b.set(b.hwmon()+"/power1_cap", "0")
	count := 0
	for range 20 {
		b.step(2 * time.Second)
		for _, p := range b.sweep() {
			if strings.HasSuffix(p, "power1_cap") {
				count++
			}
		}
	}
	if count != 1 || b.last().Power.Cap != nil {
		t.Errorf("read %d times: the driver logs a line each", count)
	}
}

func TestFans(t *testing.T) {
	b := always(t, "7.2")
	fan := func(n int, rpm string) { b.set(fmt.Sprintf("%s/fan%d_input", b.hwmon(), n), rpm) }
	fan(1, "900")
	fan(3, "0")
	if s := b.next(0); len(s.Fans) != 0 {
		t.Errorf("trusted the first average, of unknown length: %v", s.Fans)
	}
	fan(1, "1200")
	if s := b.next(2 * time.Second); !slices.Equal(s.Fans, []model.Fan{{N: 1, RPM: 1200}}) {
		t.Errorf("%v (fan 3 is a phantom)", s.Fans)
	}
	fan(1, "900000")
	if s := b.next(2 * time.Second); s.Fans[0].RPM != 1200 {
		t.Errorf("counter reset: %v", s.Fans)
	}
	b.fail = map[string]error{"/fan1_input": syscall.EAGAIN}
	if s := b.next(2 * time.Second); len(s.Fans) != 1 || s.Fans[0].RPM != 1200 {
		t.Errorf("somebody else had just read it: %v", s.Fans)
	}
	b.fail = nil
	fan(1, "0")
	if s := b.next(2 * time.Second); len(s.Fans) != 1 || s.Fans[0].RPM != 0 {
		t.Errorf("a fan that stops is not a phantom: %v", s.Fans)
	}
}

func TestIdlePercent(t *testing.T) {
	b := always(t, "7.2")
	b.busy = true
	b.next(0)
	b.step(2 * time.Second)
	b.slept += 500 // slept a quarter of the time
	if s := b.next(0); value(s.GTs[0].IdlePct) != 25 || s.GTs[0].Idle {
		t.Errorf("%+v", s.GTs[0])
	}
	b.slept = 3
	if s := b.next(2 * time.Second); s.GTs[0].IdlePct != nil {
		t.Errorf("the counter went back: %v", *s.GTs[0].IdlePct)
	}

	// Our own counters keep the GTs awake for a while: that is not work.
	b.perf = func(c []uint64) ([]uint64, error) { return make([]uint64, len(c)), nil }
	b.c.cards[b50].reader.held = window
	b.busy = false
	b.next(0)
	b.c.cards[b50].reader.held = window
	b.step(1500 * time.Millisecond)
	b.slept -= 150
	if s := b.next(0); value(s.GTs[0].IdlePct) != 100 {
		t.Errorf("%v", value(s.GTs[0].IdlePct))
	}
}

func TestIdleStatusUnknown(t *testing.T) {
	b := always(t, "6.17")
	b.next(0)
	b.gt("gtidle/idle_status", "unknown")
	b.sweep()
	b.step(2 * time.Second)
	b.gt("gtidle/idle_status", "unknown")
	b.sweep()
	if s := b.last(); !s.GTs[0].Idle {
		t.Errorf("%+v", s.GTs[0])
	}
}

func TestThrottleReasons(t *testing.T) {
	for kernel, set := range map[string]func(b *bench){
		"7.2": func(b *bench) { b.gt("freq0/throttle/reasons", "pl2 thermal") },
		"6.17": func(b *bench) {
			b.gt("freq0/throttle/status", "1")
			b.gt("freq0/throttle/reason_pl2", "1")
			b.gt("freq0/throttle/reason_thermal", "1")
		},
	} {
		b := always(t, kernel)
		b.busy = true
		if s := b.next(0); s.GTs[0].Throttle == nil || len(s.GTs[0].Throttle) != 0 {
			t.Errorf("%s: %v", kernel, s.GTs[0].Throttle)
		}
		set(b)
		if s := b.next(2 * time.Second); !slices.Equal(s.GTs[0].Throttle, []string{"pl2", "thermal"}) {
			t.Errorf("%s: %v", kernel, s.GTs[0].Throttle)
		}
	}
}

func TestThrottleAt60(t *testing.T) {
	run := func(temp float64, act, cur, reasons string) []string {
		b := newBench(t, "7.2", sim.Public41B50)
		b.setting.Polling, b.busy = "always", true
		var out []string
		for i := range 3 {
			b.step(2 * time.Second)
			b.temp("pkg", temp)
			b.gt("freq0/act_freq", act)
			b.gt("freq0/cur_freq", cur)
			b.gt("freq0/throttle/reasons", reasons)
			b.sweep()
			out = b.last().GTs[0].Throttle
			if i == 0 && slices.Contains(out, FW60C) {
				t.Error("one reading was enough")
			}
		}
		return out
	}
	for _, c := range []struct {
		name              string
		temp              float64
		act, cur, reasons string
		want              []string
	}{
		{"the brake", 61, "400", "2600", "none", []string{FW60C}},
		{"power limit", 61, "550", "2600", "pl2", []string{"pl2"}},
		{"cool", 45, "400", "2600", "none", []string{}},
		{"hot but fast", 72, "2300", "2600", "none", []string{}},
		{"low clock asked for", 60, "400", "400", "none", []string{}},
	} {
		if got := run(c.temp, c.act, c.cur, c.reasons); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestStaleTemperature(t *testing.T) {
	for _, c := range []struct {
		name              string
		pkg, before, then float64
		busy, want        bool
	}{
		{"frozen hot", 72, 60, 60, false, true},
		{"cool and steady", 40, 41, 41, false, false},
		{"cool, but the memory controller moved", 46, 55, 41, false, true},
		{"steady under load", 72, 60, 60, true, false},
	} {
		b := always(t, "7.2")
		b.busy = c.busy
		b.temp("pkg", c.pkg)
		b.temp("mctrl", c.before)
		b.next(0)
		if s := b.next(30 * time.Second); temp(s, "pkg").Stale {
			t.Errorf("%s: too soon", c.name)
		}
		b.temp("mctrl", c.then)
		if s := b.next(40 * time.Second); temp(s, "pkg").Stale != c.want {
			t.Errorf("%s: %+v", c.name, temp(s, "pkg"))
		}
		b.temp("pkg", c.pkg-1)
		if s := b.next(2 * time.Second); temp(s, "pkg").Stale {
			t.Errorf("%s: it moved and is still stale", c.name)
		}
	}
}

// block writes a PMT block that belongs to the bench's card.
func (b *bench) block(n int, guid uint32, size int, fill func(put func(o int, v uint32))) {
	data := make([]byte, size)
	fill(func(o int, v uint32) { binary.LittleEndian.PutUint32(data[o:], v) })
	p := fmt.Sprintf("/sys/class/intel_pmt/telem%d", n)
	b.Drop(p)
	real := strings.TrimSuffix(b.hwmonReal(), "/hwmon") + fmt.Sprintf("/intel_vsec.telemetry.%d/intel_pmt/telem%d", n, n)
	b.Host.Set(real+"/guid", fmt.Sprintf("0x%x\n", guid))
	b.Host.Set(real+"/telem", string(data))
	b.Link(p, strings.Replace(real, "/sys", "../..", 1))
}

func TestPunitBlock(t *testing.T) {
	fill := func(put func(int, uint32)) {
		put(56, 1750|2240<<16)
		put(128, 50*8|12*8<<16)
		put(132, 69*8+4)
	}
	b := always(t, "7.2")
	b.block(0, 0x1e2f8202, 2048, fill)
	s := b.next(0)
	if value(s.Power.Card) != 69.5 || value(s.Power.Pkg) != 50 || value(s.Power.VRAM) != 12 || value(s.VRAM.MHz) != 1750 {
		t.Errorf("%+v %+v", s.Power, s.VRAM)
	}
	b.watts = 40
	if s := b.next(2 * time.Second); value(s.Power.Card) != 40 {
		t.Errorf("the average is better than the instant value: %+v", s.Power)
	}

	// The first revision keeps something else where hwmon reads the energy.
	b = always(t, "7.2")
	b.block(0, 0x1e2f8200, 2048, fill)
	b.next(0)
	if s := b.next(2 * time.Second); value(s.Power.Card) != 69.5 {
		t.Errorf("%+v", s.Power)
	}

	for name, set := range map[string]func(){
		"unknown GUID": func() { b.block(0, 0x1e2f8299, 2048, fill) },
		"short block":  func() { b.block(0, 0x1e2f8202, 100, func(put func(int, uint32)) { put(56, 1750) }) },
		"not ours": func() {
			b.Link("/sys/class/intel_pmt/telem0", "../../devices/pci0000:00/0000:00:0a.0/intel_vsec.telemetry.0/intel_pmt/telem0")
		},
	} {
		set()
		if s := b.next(2 * time.Second); s.VRAM.MHz != nil || s.Power.VRAM != nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestTrafficBlock(t *testing.T) {
	for _, c := range []struct {
		guid           uint32
		rxLow, rxHigh  int
		txLow, txHigh  int
		lowAt, highAt  int
		hasVoltageTemp bool
	}{
		{0x5e2f8211, 280, 284, 288, 292, 0, 4, true},
		{0x5e2f8210, 280, 276, 288, 284, 4, 0, false},
	} {
		// The counters cross 2^32 between the two readings: with the words swapped
		// the result would be absurd.
		fill := func(rx, tx, requests uint64) func(put func(int, uint32)) {
			return func(put func(int, uint32)) {
				put(164, 63)
				put(168, 66)
				put(244, 71)
				put(c.rxLow, uint32(rx))
				put(c.rxHigh, uint32(rx>>32))
				put(c.txLow, uint32(tx))
				put(c.txHigh, uint32(tx>>32))
				put(3688, 0b101)
				for _, chip := range []int{0, 1, 2} { // chip 1 is not in the mask
					o := 376 + 160*chip
					put(o+c.lowAt, uint32(requests)) // 32 bytes each
					put(o+c.highAt, uint32(requests>>32))
					put(o+80+8*3+c.lowAt, uint32(requests)) // channel 1, 64 bytes each
					put(o+80+8*3+c.highAt, uint32(requests>>32))
				}
			}
		}
		b := always(t, "7.2")
		b.Drop(b.hwmonReal())
		const start = 1<<32 - 1000
		b.block(1, c.guid, 4096, fill(start, start, start))
		if s := b.next(0); s.PCIe.RxMBps != nil || s.VRAM.GBps != nil {
			t.Errorf("%x: a rate out of one reading", c.guid)
		}
		b.block(1, c.guid, 4096, fill(start+4e9, start+1e9, start+1e9))
		s := b.next(2 * time.Second)
		if value(s.PCIe.RxMBps) != 2000 || value(s.PCIe.TxMBps) != 500 || value(s.VRAM.GBps) != 96 {
			t.Errorf("%x: rx %v tx %v vram %v", c.guid, value(s.PCIe.RxMBps), value(s.PCIe.TxMBps), value(s.VRAM.GBps))
		}
		if temp(s, "pkg").C != 63 || temp(s, "vram").C != 66 || (temp(s, "vr_gt").C == 71) != c.hasVoltageTemp {
			t.Errorf("%x: %v", c.guid, s.Temps)
		}
		b.block(1, c.guid, 4096, fill(5, 5, 5))
		if s := b.next(2 * time.Second); s.PCIe.RxMBps != nil || s.VRAM.GBps != nil {
			t.Errorf("%x: the counters went back and gave %v", c.guid, value(s.PCIe.RxMBps))
		}
	}
}

// guests fakes the counters of a card with one render engine and two decoders.
// share is what each function was allotted; ticks, what it used.
func guests(share, used map[uint64]float64, calls *[][]uint64) func([]uint64) ([]uint64, error) {
	whole := 19.2e6 * window.Seconds()
	return func(configs []uint64) ([]uint64, error) {
		if calls != nil {
			*calls = append(*calls, configs)
		}
		out := make([]uint64, len(configs))
		for i, c := range configs {
			kind, instance, class, fn, gt := c&0xfff, c>>12&0xff, c>>20&0xff, c>>44&0xffff, c>>60
			if !(class == 0 && instance == 0 && gt == 0 || class == 2 && instance < 2 && gt == 1) {
				return nil, syscall.ENOENT
			}
			if kind == eventTotal {
				out[i] = uint64(whole * share[fn])
			} else if class == 0 {
				out[i] = uint64(whole * used[fn])
			} else if instance == 0 {
				out[i] = uint64(whole * used[fn] / 2)
			}
		}
		return out, nil
	}
}

func pct(l []model.Engine, class string) float64 {
	for _, e := range l {
		if e.Class == class {
			return e.Pct
		}
	}
	return -1
}

func (b *bench) vfs(n int) {
	if err := b.WriteAttr(pci.Dev(b50, "sriov_numvfs"), fmt.Sprint(n)); err != nil {
		b.t.Fatal(err)
	}
}

func TestEnginesOfTheHost(t *testing.T) {
	b := always(t, "7.2")
	b.busy, b.perf = true, guests(map[uint64]float64{0: 1}, map[uint64]float64{0: 0.4}, nil)
	s := b.next(0)
	if len(s.Engines) != 2 || pct(s.Engines, "render") != 40 || pct(s.Engines, "decode") != 10 || len(s.Funcs) != 1 {
		t.Errorf("%+v %+v", s.Engines, s.Funcs)
	}
	if h := b.c.History(b50, time.Minute); h.Series["engine.render"] == nil || h.Series["vf.0"] != nil {
		t.Error("the host is the whole card: its series would be a copy")
	}
	b.busy = false
	b.next(2 * time.Second)
	if s := b.next(2 * time.Second); len(s.Engines) != 2 || pct(s.Engines, "render") != 0 {
		t.Errorf("at rest: %+v", s.Engines)
	}
}

// A card at rest does nothing, and that is known without asking which engines it has.
func TestEnginesBeforeTheFirstLoad(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50)
	b.vfs(2)
	s := b.next(0)
	if s.Mode != "idle" || len(s.Engines) != len(classes) || pct(s.Engines, "render") != 0 || pct(s.Engines, "enhance") != 0 || len(s.Funcs) != 3 || pct(s.Funcs[2].Engines, "render") != 0 {
		t.Errorf("%s: %+v %+v", s.Mode, s.Engines, s.Funcs)
	}
	if v := b.c.History(b50, time.Minute).Now["engine.render"]; v == nil || *v != 0 {
		t.Error("the history does not know it")
	}

	// A kernel without the counters will not know it at work either.
	b = newBench(t, "7.2", sim.GoldenB50)
	b.Drop("/sys/bus/event_source")
	b.vfs(2)
	s = b.next(0)
	if s.Mode != "idle" || len(s.Engines) != 0 || len(s.Funcs) != 0 {
		t.Errorf("without counters: %s: %+v %+v", s.Mode, s.Engines, s.Funcs)
	}
	if h := b.c.History(b50, time.Minute); h.Series["engine.render"] != nil || h.Series["vf.1"] != nil || h.Series["temp.pkg"] == nil {
		t.Error("the history has a load that nobody measures")
	}
}

func TestEnginesPerVF(t *testing.T) {
	b := always(t, "7.2")
	b.vfs(3)
	// Four functions with a quarter each: the driver's totals advance at a quarter
	// of the clock. VF 2 uses all of its share, that is, 25 % of the card.
	quarter := map[uint64]float64{0: 0.25, 1: 0.25, 2: 0.25, 3: 0.25}
	b.busy, b.perf = true, guests(quarter, map[uint64]float64{1: 0.1, 2: 0.25, 3: 0.5}, nil)
	s := b.next(0)
	if len(s.Funcs) != 4 || pct(s.Engines, "render") != 85 {
		t.Fatalf("%+v %+v", s.Engines, s.Funcs)
	}
	for fn, want := range []float64{0, 10, 25, 50} {
		if got := pct(s.Funcs[fn].Engines, "render"); s.Funcs[fn].N != fn || got != want {
			t.Errorf("function %d: %v, want %v", fn, got, want)
		}
	}
	if h := b.c.History(b50, time.Minute); h.Series["vf.3"] == nil || h.Series["vf.0"] == nil {
		t.Error("history of the VFs")
	}

	// With infinite quanta each total advances at full speed.
	b.perf = guests(map[uint64]float64{0: 1, 1: 1, 2: 1, 3: 1}, map[uint64]float64{3: 0.5}, nil)
	if s := b.next(2 * time.Second); pct(s.Funcs[3].Engines, "render") != 50 {
		t.Errorf("%+v", s.Funcs)
	}
}

func TestManyVFsInSmallGroups(t *testing.T) {
	b := always(t, "7.2")
	b.vfs(24)
	share, used := map[uint64]float64{}, map[uint64]float64{}
	for fn := range uint64(25) {
		share[fn], used[fn] = 0.04, 0.03
	}
	var calls [][]uint64
	b.busy, b.perf = true, guests(share, used, &calls)
	inner := b.perf
	b.perf = func(c []uint64) ([]uint64, error) { b.mu.Lock(); defer b.mu.Unlock(); return inner(c) }
	s := b.next(0)
	if len(s.Funcs) != 25 || pct(s.Funcs[24].Engines, "render") != 3 || pct(s.Engines, "render") != 75 {
		t.Errorf("%d functions, %+v", len(s.Funcs), s.Engines)
	}
	groups := 0
	for _, c := range calls {
		if len(c) > groupSize {
			t.Errorf("%d counters in a group", len(c))
		}
		if len(c) > 1 {
			groups++
		}
	}
	if groups != 3 {
		t.Errorf("%d groups", groups)
	}
}

func TestCountersThatFail(t *testing.T) {
	b := always(t, "7.2")
	b.vfs(2)
	b.busy = true
	full := guests(map[uint64]float64{0: 0.3, 1: 0.3}, map[uint64]float64{0: 0.2, 1: 0.2}, nil)
	asked := 0
	b.perf = func(c []uint64) ([]uint64, error) {
		if c[0]>>44&0xffff > 0 {
			asked++
			return nil, syscall.ENOENT
		}
		return full(c)
	}
	for range 3 {
		if s := b.next(2 * time.Second); len(s.Funcs) != 1 || pct(s.Engines, "render") != 20 {
			t.Fatalf("no counters per VF: %+v", s.Funcs)
		}
	}
	if asked != 1 {
		t.Errorf("insisted %d times", asked)
	}

	b.perf = func(c []uint64) ([]uint64, error) {
		v, err := full(c)
		for i := range v {
			if c[i]>>20&0xff == 2 && c[i]&0xfff == eventActive {
				v[i] = math.MaxUint64 - 5 // went back
			}
		}
		return v, err
	}
	if s := b.next(2 * time.Second); pct(s.Engines, "decode") != -1 || pct(s.Engines, "render") != 20 {
		t.Errorf("a counter that went back: %+v", s.Engines)
	}

	b = always(t, "7.2")
	b.busy = true
	b.perf = func([]uint64) ([]uint64, error) { asked++; return nil, errors.New("permission denied") }
	asked = 0
	b.next(0)
	first := asked
	if s := b.next(2 * time.Second); s.Engines == nil || len(s.Engines) != 0 || asked != first {
		t.Errorf("without permission: %+v, %d attempts", s.Engines, asked)
	}
	if b.next(probeWait); asked == first {
		t.Error("never tried again")
	}
}

func TestClients(t *testing.T) {
	b := newBench(t, "7.2", sim.GoldenB50, sim.B60(0x43))
	b.setting.Polling, b.busy = "always", true
	b.Cards[0].RunOnHost("llama-server", 5<<30)
	b.Cards[1].RunOnHost("ffmpeg", 1<<30)
	info := func(fd, engines string) {
		b.Host.Set("/proc/4321/fdinfo/"+fd, "drm-driver:\txe\ndrm-client-id:\t12\ndrm-pdev:\t"+b50+"\ndrm-total-vram0:\t9 GiB\ndrm-resident-vram0:\t5120 MiB\n"+engines)
	}
	at := func(ccs, vcs, total int) {
		for _, fd := range []string{"9", "10"} { // the same client twice
			info(fd, fmt.Sprintf("drm-cycles-ccs:\t%d\ndrm-total-cycles-ccs:\t%d\ndrm-cycles-vcs:\t%d\ndrm-total-cycles-vcs:\t%d\ndrm-engine-capacity-vcs:\t2\n", ccs, total, vcs, total))
		}
	}
	at(1000, 0, 10000)
	b.set("/sys/bus/pci/devices/0000:43:00.0/power/runtime_status", "suspended")
	b.Host.Set("/sys/devices/pci0000:00/0000:00:43.1/0000:41:00.0/0000:42:01.0/0000:43:00.0/power/runtime_status", "suspended\n")
	s := b.next(0)
	if len(s.Clients) != 1 || s.Clients[0].PID != 4321 || s.Clients[0].Name != "llama-server" || s.Clients[0].VRAM != 5<<30 || len(s.Clients[0].Engines) != 0 {
		t.Fatalf("%+v", s.Clients)
	}
	at(4000, 6000, 20000)
	s = b.next(2 * time.Second)
	if pct(s.Clients[0].Engines, "compute") != 30 || pct(s.Clients[0].Engines, "decode") != 30 {
		t.Errorf("%+v", s.Clients)
	}
	for _, p := range b.read {
		if strings.HasPrefix(p, "/proc/4322/") {
			t.Errorf("read %s: it wakes the other card", p)
		}
	}

	b.busy = false
	b.next(2 * time.Second)
	if s := b.next(2 * time.Second); len(s.Clients) != 1 || s.Clients[0].VRAM != 5<<30 || pct(s.Clients[0].Engines, "compute") != 0 {
		t.Errorf("at rest: %+v", s.Clients)
	}
	b.Drop("/proc/4321")
	if s := b.next(2 * time.Second); s.Clients == nil || len(s.Clients) != 0 {
		t.Errorf("it ended: %+v", s.Clients)
	}
}

func TestSizes(t *testing.T) {
	for s, want := range map[string]int64{"0": 0, "4096": 4096, "192 KiB": 192 << 10, "16 MiB": 16 << 20, "": 0} {
		if size(s) != want {
			t.Errorf("%q: %d", s, size(s))
		}
	}
}

func TestVRAMFromDebugfs(t *testing.T) {
	b := always(t, "7.2")
	if s := b.next(0); s.VRAM.Total < 15<<30 || s.VRAM.Used <= 0 || s.VRAM.Used > 1<<30 {
		t.Errorf("%+v", s.VRAM)
	}
	b.Drop("/dev/dri")
	b.Drop(strings.TrimSuffix(b.hwmonReal(), "/hwmon") + "/drm")
	for _, f := range []string{"tile0/vram_mm", "vram0_mm"} {
		b.Drop("/sys/kernel/debug/dri/" + b50)
		b.Host.Set("/sys/kernel/debug/dri/"+b50+"/"+f, "default_page_size: 4KiB\n  use_type: 1\n  size: 17000000000\n  usage: 2000000000\n")
		if s := b.next(2 * time.Second); s.VRAM.Total != 17000000000 || s.VRAM.Used != 2000000000 {
			t.Errorf("%s: %+v", f, s.VRAM)
		}
	}
	b.Drop("/sys/kernel/debug")
	if s := b.next(2 * time.Second); s.VRAM.Total != 16<<30 || s.VRAM.Used != -1 {
		t.Errorf("%+v", s.VRAM)
	}
}
