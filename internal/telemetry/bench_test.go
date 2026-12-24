package telemetry

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

const b50 = "0000:03:00.0"

// bench is a simulated machine whose clock and sensors the test drives.
type bench struct {
	*sim.Host
	t       *testing.T
	c       *Collector
	setting config.Settings

	mu    sync.Mutex
	clock time.Time
	read  []string // everything read since the last look
	hang  func(p string)
	fail  map[string]error // by the end of the path
	perf  func(configs []uint64) ([]uint64, error)
	pulse []string

	busy               bool
	watts, pkgPerWatt  float64
	joules, pkg, slept float64
}

func (b *bench) ReadFile(p string) ([]byte, error) {
	b.mu.Lock()
	b.read = append(b.read, p)
	hang := b.hang
	b.mu.Unlock()
	if hang != nil {
		hang(p)
	}
	for end, err := range b.fail {
		if strings.HasSuffix(p, end) {
			return nil, err
		}
	}
	return b.Host.ReadFile(p)
}

func (b *bench) PerfDelta(_ context.Context, _ string, configs []uint64, _ time.Duration) ([]uint64, error) {
	if b.perf == nil {
		return nil, errors.New("no counters")
	}
	return b.perf(configs)
}

func (b *bench) Pulse(p string, d time.Duration) error {
	b.pulse = append(b.pulse, p)
	return b.Host.Pulse(p, d)
}

func (b *bench) now() time.Time { b.mu.Lock(); defer b.mu.Unlock(); return b.clock }

// newBench builds a host with a B50, still and cool.
func newBench(t *testing.T, kernel string, fw fwimage.Info, more ...sim.CardOptions) *bench {
	card := sim.B50(3)
	card.FWData = fw
	b := &bench{Host: sim.New(sim.Options{Kernel: kernel, Cards: append([]sim.CardOptions{card}, more...)}), t: t,
		clock: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), watts: 10, pkgPerWatt: 0.7,
		setting: config.Settings{Polling: "adaptive"}, joules: 5000, pkg: 3000}
	b.c = New(b, func() []*model.GPU { return pci.Discover(b.Host) }, func() config.Settings { return b.setting })
	b.c.now = b.now
	b.Drop("/sys/class/intel_pmt")
	b.temp("pkg", 40)
	b.temp("vram", 42)
	b.step(0)
	return b
}

func (b *bench) hwmon() string {
	return pci.Dev(b50, "hwmon/hwmon4")
}

// set changes a file of the card through its real path.
func (b *bench) set(p, v string) {
	real := strings.Replace(p, "/sys/bus/pci/devices/", "/sys/devices/pci0000:00/0000:00:03.1/0000:01:00.0/0000:02:01.0/", 1)
	b.Host.Set(real, v+"\n")
}

func (b *bench) temp(label string, c float64) {
	b.set(b.hwmon()+map[string]string{"pkg": "/temp2_input", "vram": "/temp3_input", "mctrl": "/temp4_input"}[label], fmt.Sprint(int(c*1000)))
}

func (b *bench) gt(file, v string) {
	for _, g := range []string{"gt0", "gt1"} {
		b.set(pci.Dev(b50, "tile0", g, file), v)
	}
}

// step lets time pass, with the card as it is, and gives the collector a turn.
func (b *bench) step(d time.Duration) {
	b.mu.Lock()
	b.clock = b.clock.Add(d)
	b.mu.Unlock()
	b.joules += b.watts * d.Seconds()
	b.pkg += b.watts * b.pkgPerWatt * d.Seconds()
	act, idle := "0", "gt-c6"
	if b.busy {
		act, idle = "2300", "gt-c0"
	} else {
		b.slept += float64(d.Milliseconds())
	}
	b.set(b.hwmon()+"/energy1_input", fmt.Sprint(int64(b.joules*1e6)))
	b.set(b.hwmon()+"/energy2_input", fmt.Sprint(int64(b.pkg*1e6)))
	b.gt("freq0/act_freq", act)
	b.gt("freq0/cur_freq", act)
	b.gt("gtidle/idle_status", idle)
	b.gt("gtidle/idle_residency_ms", fmt.Sprint(int64(b.slept)))
}

// sweep gives the collector a turn, and returns what was read of the card.
func (b *bench) sweep() []string {
	b.mu.Lock()
	b.read = nil
	b.mu.Unlock()
	b.c.sweep(context.Background()).Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(b.read), func(p string) bool {
		return !strings.Contains(p, "/tile0/") && !strings.Contains(p, "/hwmon") && !strings.Contains(p, "/telem")
	})
}

// run lets time pass in turns of the ticker and returns when readings happened.
func (b *bench) run(d time.Duration) (at []time.Duration) {
	for t := time.Duration(0); t < d; t += tick {
		b.step(tick)
		if len(b.sweep()) > 0 {
			at = append(at, t+tick)
		}
	}
	return at
}

func (b *bench) last() *model.Sample {
	b.t.Helper()
	for _, s := range b.c.Latest() {
		if s.BDF == b50 {
			return s
		}
	}
	b.t.Fatal("no sample")
	return nil
}

func value(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}
