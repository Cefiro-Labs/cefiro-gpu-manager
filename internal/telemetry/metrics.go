package telemetry

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/model"
)

// label escapes a value for the Prometheus text format.
var label = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// WriteMetrics writes the last samples in Prometheus text format. It never reads
// a card, so scraping does not wake it: cefiro_gpu_manager_sample_timestamp_seconds tells how
// old the values are.
func (c *Collector) WriteMetrics(w io.Writer) {
	b := bufio.NewWriter(w)
	defer b.Flush()
	samples := c.Latest()
	models := map[string]string{}
	c.mu.Lock()
	for bdf, k := range c.cards {
		models[bdf] = k.gpu.Model
	}
	c.mu.Unlock()
	metric := func(name, help string, each func(s *model.Sample, put func(v float64, labels ...string))) {
		fmt.Fprintf(b, "# HELP cefiro_gpu_manager_%s %s\n# TYPE cefiro_gpu_manager_%s gauge\n", name, help, name)
		for _, s := range samples {
			each(s, func(v float64, labels ...string) {
				fmt.Fprintf(b, `cefiro_gpu_manager_%s{gpu="%s"`, name, label.Replace(s.BDF))
				for i := 0; i+1 < len(labels); i += 2 {
					fmt.Fprintf(b, `,%s="%s"`, labels[i], label.Replace(labels[i+1]))
				}
				fmt.Fprintf(b, "} %s\n", strconv.FormatFloat(v, 'f', -1, 64))
			})
		}
	}
	flag := func(on bool) float64 {
		if on {
			return 1
		}
		return 0
	}
	type put = func(v float64, labels ...string)
	optional := func(p put, v *float64, factor float64, labels ...string) {
		if v != nil {
			p(*v*factor, labels...)
		}
	}

	metric("card_info", "The cards of this machine, with their model.", func(s *model.Sample, p put) { p(1, "model", models[s.BDF]) })
	metric("sample_timestamp_seconds", "When the card was last read, or found asleep, off or silent.", func(s *model.Sample, p put) { p(float64(s.T) / 1000) })
	metric("mode", "How the card is being read: 1 for the current mode.", func(s *model.Sample, p put) {
		for _, m := range []string{ModeLive, ModeIdle, ModeAsleep, ModeOff, ModeSilent} {
			p(flag(s.Mode == m), "mode", m)
		}
	})
	metric("temperature_celsius", "Temperature.", func(s *model.Sample, p put) {
		for _, t := range s.Temps {
			p(t.C, "sensor", t.Key)
		}
	})
	metric("temperature_critical_celsius", "Temperature at which the card protects itself.", func(s *model.Sample, p put) {
		for _, t := range s.Temps {
			if t.CritC > 0 {
				p(t.CritC, "sensor", t.Key)
			}
		}
	})
	metric("temperature_stale", "1 when the sensor has stopped updating.", func(s *model.Sample, p put) {
		for _, t := range s.Temps {
			p(flag(t.Stale), "sensor", t.Key)
		}
	})
	metric("temperature_hot", "1 when the GPU temperature is above the configured alert threshold.", func(s *model.Sample, p put) {
		p(flag(s.Hot))
	})
	metric("latched", "1 when the card looks stuck drawing high power at rest.", func(s *model.Sample, p put) {
		p(flag(Latched(s)))
	})
	metric("fan_rpm", "Fan speed.", func(s *model.Sample, p put) {
		for _, f := range s.Fans {
			p(float64(f.RPM), "fan", strconv.Itoa(f.N))
		}
	})
	metric("power_watts", "Power drawn. The chip (pkg) is left out when its counter is not credible.", func(s *model.Sample, p put) {
		optional(p, s.Power.Card, 1, "sensor", "card")
		if !s.Power.PkgSuspect {
			optional(p, s.Power.Pkg, 1, "sensor", "pkg")
		}
		optional(p, s.Power.VRAM, 1, "sensor", "vram")
	})
	metric("power_limit_watts", "Power limit of the card.", func(s *model.Sample, p put) { optional(p, s.Power.Cap, 1) })
	metric("clock_mhz", "Actual clock; 0 while the GT sleeps.", func(s *model.Sample, p put) {
		for _, g := range s.GTs {
			p(float64(g.ActMHz), "gt", strconv.Itoa(g.N))
		}
	})
	metric("gt_idle_percent", "Share of the time that the GT slept.", func(s *model.Sample, p put) {
		for _, g := range s.GTs {
			optional(p, g.IdlePct, 1, "gt", strconv.Itoa(g.N))
		}
	})
	metric("throttled", "1 for each reason that holds the clock back now.", func(s *model.Sample, p put) {
		for _, g := range s.GTs {
			for _, r := range g.Throttle {
				p(1, "gt", strconv.Itoa(g.N), "reason", r)
			}
		}
	})
	metric("vram_size_bytes", "Video memory of the card.", func(s *model.Sample, p put) { p(float64(s.VRAM.Total)) })
	metric("vram_used_bytes", "Video memory taken, what the VFs reserve included.", func(s *model.Sample, p put) {
		if s.VRAM.Used >= 0 {
			p(float64(s.VRAM.Used))
		}
	})
	metric("vram_clock_mhz", "Video memory clock.", func(s *model.Sample, p put) { optional(p, s.VRAM.MHz, 1) })
	metric("vram_traffic_bytes_per_second", "Video memory traffic.", func(s *model.Sample, p put) { optional(p, s.VRAM.GBps, 1e9) })
	metric("pcie_bytes_per_second", "PCIe traffic; rx is what the card receives.", func(s *model.Sample, p put) {
		optional(p, s.PCIe.RxMBps, 1e6, "direction", "rx")
		optional(p, s.PCIe.TxMBps, 1e6, "direction", "tx")
	})
	metric("engine_usage_percent", "Use of each kind of engine.", func(s *model.Sample, p put) {
		for _, e := range s.Engines {
			p(e.Pct, "engine", e.Class)
		}
	})
	metric("vf_engine_usage_percent", "Use of each kind of engine by the host (vf 0) and each VF, as a share of the whole card.", func(s *model.Sample, p put) {
		for _, f := range s.Funcs {
			for _, e := range f.Engines {
				p(e.Pct, "vf", strconv.Itoa(f.N), "engine", e.Class)
			}
		}
	})
}
