package sim

import (
	"math"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// Past makes up the readings of the last day, oldest first, so that the charts
// of the demo do not start empty.
func (h *Host) Past(now time.Time) []*model.Sample {
	var out []*model.Sample
	for _, c := range h.Cards {
		if c.driver() != "xe" {
			continue
		}
		for t := now.Add(-24 * time.Hour); t.Before(now); {
			out = append(out, c.past(t))
			switch age := now.Sub(t); {
			case age > 3*time.Hour:
				t = t.Add(2 * time.Minute)
			case age > 15*time.Minute:
				t = t.Add(15 * time.Second)
			default:
				t = t.Add(1500 * time.Millisecond)
			}
		}
	}
	return out
}

func (c *Card) past(t time.Time) *model.Sample {
	v, load := c.vitals(t), c.busy(t)
	round := func(x float64) *float64 { x = math.Round(x*10) / 10; return &x }
	tdp := v.watts / max(load, 0.01)
	c.mu.Lock()
	used, vfs := c.Usable()-c.free(), c.SR.NumVFs
	c.mu.Unlock()
	s := &model.Sample{T: t.UnixMilli(), BDF: c.BDF, Mode: "live",
		Fans:  []model.Fan{{N: 1, RPM: int(v.rpm)}},
		GTs:   []model.GT{{N: 0, ActMHz: int(v.act)}, {N: 1, ActMHz: 1300}},
		VRAM:  model.VRAM{Used: used, GBps: round(load * 170)},
		Power: model.Power{Card: round(v.watts), VRAM: round(1.5 + 0.17*min(v.watts, tdp)*load), Cap: round(float64(host.ReadIntOr(c.h, c.hwmon()+"/power1_cap", 0)) / 1e6)},
		PCIe:  model.PCIeRate{RxMBps: round(load * 1000), TxMBps: round(load * 290)},
	}
	for _, x := range []struct {
		key       string
		off, rise float64
	}{{"pkg", 0, 1}, {"vram", 2, 1.05}, {"mctrl", 1, 0.98}, {"pcie", 5, 0.7}, {"vram_ch_0", 1, 1}, {"vram_ch_1", 1.5, 1}, {"vram_ch_2", 2, 1}, {"vram_ch_3", 2.5, 1}} {
		s.Temps = append(s.Temps, model.Temp{Key: x.key, C: math.Round(33 + x.off + (v.temp-33)*x.rise)})
	}
	names := []string{"render", "copy", "decode", "enhance", "compute"}
	total := make([]float64, len(names))
	for fn := 0; fn <= vfs; fn++ {
		f := model.Function{N: fn}
		for k, name := range names {
			pct := 100 * c.engine(uint64(k), fn, t)
			total[k] += pct
			f.Engines = append(f.Engines, model.Engine{Class: name, Pct: pct})
		}
		s.Funcs = append(s.Funcs, f)
	}
	for k, name := range names {
		s.Engines = append(s.Engines, model.Engine{Class: name, Pct: min(100, total[k])})
	}
	return s
}
