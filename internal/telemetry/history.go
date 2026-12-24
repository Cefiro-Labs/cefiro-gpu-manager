package telemetry

import (
	"math"
	"strconv"
	"time"

	"cefiro-gpu-manager/internal/model"
)

const (
	maxPoints = 600
	// maxSeries bounds the memory of a card: some 28 KB per series.
	maxSeries = 160
)

// history keeps the series of a card at three resolutions: every reading for 15
// minutes, 15 s averages for 6 hours and 2 min averages for a week.
type history struct{ rings [3]*ring }

func newHistory() *history {
	return &history{[3]*ring{newRing(liveEvery, 15*time.Minute), newRing(15*time.Second, 6*time.Hour), newRing(2*time.Minute, 7*24*time.Hour)}}
}

// ring is a circular buffer of slots of fixed length. NaN is a gap.
type ring struct {
	step   int64 // ms
	n      int64
	head   int64 // number of the newest slot, counted from the epoch
	series map[string]*series
	// until is when the last values stop being good, in ms.
	until int64
}

type series struct {
	v []float32
	// sum and count average the values of the head slot; last is the latest one.
	sum   float64
	count int
	last  float32
}

func newRing(step, span time.Duration) *ring {
	return &ring{step: step.Milliseconds(), n: int64(span / step), series: map[string]*series{}}
}

// add records a sample. Its values stand for hold, or until the next one: a card
// at rest is read once a minute on purpose, and that is not a gap.
func (h *history) add(now time.Time, hold time.Duration, s *model.Sample) {
	v := values(s)
	for _, r := range h.rings {
		r.add(now.UnixMilli(), hold.Milliseconds(), v)
	}
}

// wait makes the last values stand for longer: nobody looks any more, and the next
// reading will take its time.
func (h *history) wait(until time.Time) {
	for _, r := range h.rings {
		r.until = max(r.until, until.UnixMilli())
	}
}

// stop marks that nothing is known from now on.
func (h *history) stop(now time.Time) {
	for _, r := range h.rings {
		r.until = min(r.until, now.UnixMilli())
	}
}

// over tells whether the last values no longer stand.
func (h *history) over(now time.Time) bool { return now.UnixMilli() >= h.rings[0].until }

// forget drops a series that has turned out to be wrong.
func (h *history) forget(key string) {
	for _, r := range h.rings {
		delete(r.series, key)
	}
}

func (r *ring) add(t, hold int64, values map[string]float32) {
	slot := t / r.step
	if slot < r.head {
		r.rewind(slot)
	}
	if slot > r.head {
		for _, s := range r.series {
			for k := max(r.head+1, slot-r.n+1); k <= slot; k++ {
				s.v[k%r.n] = r.held(s, k)
			}
			s.sum, s.count = 0, 0
		}
		r.head = slot
	}
	for key, s := range r.series {
		if _, ok := values[key]; !ok {
			if s.last = nan; s.count == 0 {
				s.v[slot%r.n] = nan
			}
		}
	}
	for key, v := range values {
		s := r.series[key]
		if s == nil {
			if len(r.series) >= maxSeries {
				continue
			}
			s = &series{v: make([]float32, r.n)}
			for i := range s.v {
				s.v[i] = nan
			}
			r.series[key] = s
		}
		s.sum += float64(v)
		s.count++
		s.v[slot%r.n], s.last = float32(s.sum/float64(s.count)), v
	}
	r.until = t + hold
}

// rewind makes room again after the clock was set back: what is ahead of it goes away,
// and what came before stays.
func (r *ring) rewind(slot int64) {
	for _, s := range r.series {
		for k := max(slot, r.head-r.n+1); k <= r.head; k++ {
			s.v[k%r.n] = nan
		}
		s.sum, s.count = 0, 0
	}
	r.head = slot
}

var nan = float32(math.NaN())

// current is the latest value of a series, or nil if it no longer stands.
func (r *ring) current(s *series, now int64) *float32 {
	if v := s.last; v == v && now < r.until {
		return &v
	}
	return nil
}

// held is the value of a slot without readings after the last one.
func (r *ring) held(s *series, slot int64) float32 {
	if slot*r.step <= r.until {
		return s.last
	}
	return nan
}

// query returns the last d in at most maxPoints, from the finest ring that
// reaches that far. Several slots are averaged into a point when they do not fit.
func (h *history) query(now time.Time, d time.Duration) *model.History {
	r := h.rings[len(h.rings)-1]
	for _, k := range h.rings {
		if d.Milliseconds() <= k.step*k.n {
			r = k
			break
		}
	}
	slots := min(max(1, (d.Milliseconds()+r.step-1)/r.step), r.n)
	join := (slots + maxPoints - 1) / maxPoints
	end := now.UnixMilli()/r.step/join + 1 // in points; whole ones, so that they do not shimmer
	points := min((slots+join-1)/join, maxPoints)
	start := end - points
	out := &model.History{From: start * join * r.step, Step: join * r.step, Series: map[string][]*float32{}, Now: map[string]*float32{}}
	for key, s := range r.series {
		vals, line, any := make([]float32, points), make([]*float32, points), false
		for i := range points {
			var sum float64
			n := 0
			for slot := (start + i) * join; slot < (start+i+1)*join; slot++ {
				if v := r.at(s, slot, now.UnixMilli()); v == v {
					sum += float64(v)
					n++
				}
			}
			if n > 0 {
				vals[i] = float32(sum / float64(n))
				line[i], any = &vals[i], true
			}
		}
		if any {
			out.Series[key], out.Now[key] = line, r.current(s, now.UnixMilli())
		}
	}
	return out
}

func (r *ring) at(s *series, slot, now int64) float32 {
	switch {
	case slot <= r.head-r.n || slot*r.step > now:
		return nan
	case slot > r.head:
		return r.held(s, slot)
	}
	return s.v[slot%r.n]
}

// values lists the series that a sample feeds.
func values(s *model.Sample) map[string]float32 {
	v := map[string]float32{}
	put := func(key string, p *float64) {
		if p != nil {
			v[key] = float32(*p)
		}
	}
	for _, t := range s.Temps {
		v["temp."+t.Key] = float32(t.C)
	}
	for _, f := range s.Fans {
		v["fan."+strconv.Itoa(f.N)] = float32(f.RPM)
	}
	put("power.card", s.Power.Card)
	if !s.Power.PkgSuspect {
		put("power.pkg", s.Power.Pkg)
	}
	put("power.vram", s.Power.VRAM)
	put("power.cap", s.Power.Cap)
	for _, g := range s.GTs {
		v["clock."+strconv.Itoa(g.N)] = float32(g.ActMHz)
	}
	if s.VRAM.Used >= 0 {
		v["vram.used"] = float32(s.VRAM.Used)
	}
	put("vram.gbps", s.VRAM.GBps)
	put("pcie.rx", s.PCIe.RxMBps)
	put("pcie.tx", s.PCIe.TxMBps)
	for _, e := range s.Engines {
		v["engine."+e.Class] = float32(e.Pct)
	}
	for _, f := range s.Funcs {
		if f.N > 0 || len(s.Funcs) > 1 { // on a card that is not divided it would repeat the engines
			top := 0.0
			for _, e := range f.Engines {
				top = max(top, e.Pct)
			}
			v["vf."+strconv.Itoa(f.N)] = float32(top)
		}
	}
	return v
}
