package telemetry

import (
	"context"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// The engine classes in the order the UI shows them, with their number in the
// PMU, the GT they live in and the most instances any card may have.
var classes = [...]struct {
	name     string
	id, gt   uint64
	possible uint64
}{
	{"render", 0, 0, 1}, {"compute", 4, 0, 4}, {"copy", 1, 0, 9}, {"decode", 2, 1, 8}, {"enhance", 3, 1, 4},
}

const (
	eventActive = 2
	eventTotal  = 3

	// window is short because open counters keep the GTs awake.
	window = 150 * time.Millisecond
	// nominalTick is the timer of the engine counters, 19.2 MHz in Battlemage. It
	// is only used until the card itself has shown it.
	nominalTick = 19.2e6
	// groupSize limits the counters opened together. Groups run at the same time,
	// so 24 VFs take as long as one.
	groupSize = 64
	probeWait = 5 * time.Minute
)

// event builds the config of an engine counter. fn is 0 for the host and n for
// VF n.
func event(kind, class, instance, fn, gt uint64) uint64 {
	return kind | instance<<12 | class<<20 | fn<<44 | gt<<60
}

type engine struct {
	class        int // index in classes
	instance, gt uint64
}

type pmu struct {
	engines []engine
	count   [len(classes)]int // engines per class
	probed  time.Time
	tick    float64
	vfs     int // seen in the last reading
	// blind: this kernel or firmware does not count per VF.
	blind bool
}

// probe finds out which engines exist: the driver rejects the others.
func (r *reader) probe(ctx context.Context, now time.Time) {
	p := &r.pmu
	if len(p.engines) > 0 || !p.probed.IsZero() && now.Sub(p.probed) < probeWait {
		return
	}
	p.probed = now
	for i, c := range classes {
		for n := range c.possible {
			if _, err := r.h.PerfDelta(ctx, r.pmuName(), []uint64{event(eventActive, c.id, n, 0, c.gt)}, 0); err != nil {
				break
			}
			p.engines = append(p.engines, engine{i, n, c.gt})
			p.count[i]++
		}
	}
}

func (r *reader) pmuName() string { return "xe_" + strings.ReplaceAll(r.bdf, ":", "_") }

// use is what one function did in the window: ticks of each class, and the
// total it was allotted.
type use struct {
	active [len(classes)]float64
	lost   [len(classes)]bool // a counter went back
	total  float64
	ok     bool
}

// engines measures how busy each class of engine is, for the host and each VF.
func (r *reader) engines(ctx context.Context, s *model.Sample) {
	p := &r.pmu
	r.probe(ctx, r.now())
	if len(p.engines) == 0 {
		return
	}
	vfs := r.countVFs()
	uses := make([]use, 1+vfs)
	groups := [][]int{{0}} // apart from the VFs: it works even if they do not
	if !p.blind {
		each := max(1, groupSize/(1+len(p.engines)))
		for fn := 1; fn <= vfs; fn += each {
			var g []int
			for k := fn; k < min(fn+each, vfs+1); k++ {
				g = append(g, k)
			}
			groups = append(groups, g)
		}
	}
	var wg sync.WaitGroup
	for _, g := range groups {
		wg.Go(func() { r.measure(ctx, g, uses) })
	}
	wg.Wait()
	r.held += window
	if !uses[0].ok || uses[0].total == 0 {
		return // firmware without these counters
	}
	p.blind = vfs > 0 && !uses[1].ok

	// The total of a function advances only at the rate of its share of the time,
	// so dividing by it would show as full a VF that uses a third of the GPU
	// because a third is what it was given. Everything is measured against the
	// clock instead, which is what the host's total is when nothing is shared.
	if vfs == 0 {
		p.tick = uses[0].total / window.Seconds()
	}
	whole := p.tick * window.Seconds()
	if whole == 0 {
		whole = nominalTick * window.Seconds()
	}
	for _, u := range uses {
		whole = max(whole, u.total)
	}
	var all use
	for fn, u := range uses {
		if !u.ok {
			continue
		}
		for i := range classes {
			all.active[i] += u.active[i]
			all.lost[i] = all.lost[i] || u.lost[i]
		}
		s.Funcs = append(s.Funcs, model.Function{N: fn, Engines: p.percent(u, whole)})
	}
	s.Engines = p.percent(all, whole)
}

// countVFs counts the VFs of the card. When they are others, they may be measured again.
func (r *reader) countVFs() int {
	n := 0
	for pci.VF(r.h, r.bdf, n+1) != "" {
		n++
	}
	if p := &r.pmu; n != p.vfs {
		p.vfs, p.blind = n, false
	}
	return n
}

// measure reads a group of functions into uses.
func (r *reader) measure(ctx context.Context, fns []int, uses []use) {
	var configs []uint64
	first := r.pmu.engines[0]
	for _, fn := range fns {
		configs = append(configs, event(eventTotal, classes[first.class].id, first.instance, uint64(fn), first.gt))
		for _, e := range r.pmu.engines {
			configs = append(configs, event(eventActive, classes[e.class].id, e.instance, uint64(fn), e.gt))
		}
	}
	d, err := r.h.PerfDelta(ctx, r.pmuName(), configs, window)
	if err != nil || len(d) != len(configs) {
		return
	}
	for i, fn := range fns {
		v := d[i*(1+len(r.pmu.engines)):]
		u := use{ok: true, total: float64(v[0])}
		for k, e := range r.pmu.engines {
			if ticks := v[1+k]; ticks < 1<<62 {
				u.active[e.class] += float64(ticks)
			} else {
				u.lost[e.class] = true
			}
		}
		uses[fn] = u
	}
}

func (p *pmu) percent(u use, whole float64) []model.Engine {
	out := []model.Engine{}
	for i, c := range classes {
		if n := p.count[i]; n > 0 && !u.lost[i] {
			out = append(out, model.Engine{Class: c.name, Pct: round1(min(100, 100*u.active[i]/whole/float64(n)))})
		}
	}
	return out
}

// restEngines fills in the engines of a card that is doing nothing, without waking it
// to ask. Until it works for the first time it is not known which it has, but every
// card has some of each class. A kernel without the counters lacks their directory too:
// a zero there would turn into nothing as soon as the card works.
func (r *reader) restEngines(s *model.Sample) {
	p := &r.pmu
	if len(p.engines) == 0 && (!p.probed.IsZero() || !r.h.Exists("/sys/bus/event_source/devices/"+r.pmuName())) {
		return // they cannot be measured here
	}
	still := func() []model.Engine {
		out := []model.Engine{}
		for i, c := range classes {
			if p.count[i] > 0 || p.probed.IsZero() {
				out = append(out, model.Engine{Class: c.name})
			}
		}
		return out
	}
	s.Engines = still()
	for fn := range r.countVFs() + 1 {
		if fn == 0 || !p.blind {
			s.Funcs = append(s.Funcs, model.Function{N: fn, Engines: still()})
		}
	}
}
