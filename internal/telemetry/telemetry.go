// Package telemetry reads the cards' sensors. There is a single reader for the
// whole app, because some counters are shared and because reading a card too
// often keeps it from resting.
package telemetry

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// Sample modes.
const (
	ModeLive   = "live"
	ModeIdle   = "idle"
	ModeAsleep = "asleep"
	ModeOff    = "off"
	ModeSilent = "silent"
)

const (
	tick = 250 * time.Millisecond
	// liveEvery is the pace while the card works and somebody looks. It is also how
	// often power/runtime_status is checked, which does not touch the card.
	liveEvery = 1500 * time.Millisecond
	// alertEvery is the pace while the card works and only the temperature alert
	// needs the readings; aloneEvery, when nothing does.
	alertEvery = 15 * time.Second
	aloneEvery = time.Minute
	// closeEvery is the pace while the card works and its temperature is being held.
	closeEvery = 5 * time.Second
	// restFor is the silence after a load. Reading while the card settles can
	// leave it stuck in a state that draws over 40 W for hours.
	restFor       = 45 * time.Second
	idleEvery     = time.Minute
	idleAlone     = 2 * time.Minute
	pulseEvery    = 5 * time.Second
	pulseHold     = 50 * time.Millisecond
	refreshWait   = 15 * time.Second
	cardListEvery = 3 * time.Second
	// answerIn is how long a card may take to answer a reading.
	answerIn = 5 * time.Second
)

// Collector reads, keeps and distributes samples.
type Collector struct {
	// Skip, when set, names the cards to leave alone for now: those whose firmware
	// is being written.
	Skip func(bdf string) bool
	// Close, when set, names the cards to follow closely while they work, whoever
	// looks, because something acts on their temperature.
	Close func(bdf string) bool
	// Seen, when set, gets every reading before anybody else.
	Seen func(*model.Sample)

	h        host.Host
	gpus     func() []*model.GPU
	settings func() config.Settings
	now      func() time.Time

	mu     sync.Mutex
	cards  map[string]*card
	listed time.Time
	subs   map[chan *model.Sample]bool
}

// card is what the collector knows about a GPU. Whoever holds reading may use
// the reader; the rest is guarded by Collector.mu.
type card struct {
	gpu     *model.GPU
	reading chan struct{}
	reader  *reader
	pulsed  time.Time

	pace    pace
	checked time.Time
	last    *model.Sample
	hist    *history
}

// New builds a collector. gpus returns the current cards; settings the current
// polling policy.
func New(h host.Host, gpus func() []*model.GPU, settings func() config.Settings) *Collector {
	return &Collector{h: h, gpus: gpus, settings: settings, now: time.Now,
		cards: map[string]*card{}, subs: map[chan *model.Sample]bool{}}
}

// Run reads until the context ends.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		c.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweep visits every card that is due. Each visit has its own goroutine, and a
// card whose previous visit has not returned is skipped: a hung card must not
// stop the others.
func (c *Collector) sweep(ctx context.Context) *sync.WaitGroup {
	var wg sync.WaitGroup
	now := c.now()
	c.mu.Lock()
	stale := now.Sub(c.listed) >= cardListEvery
	c.mu.Unlock()
	if stale {
		c.list(now)
	}
	need := c.need()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.cards {
		if now.Sub(k.checked) < liveEvery-tick/2 && (k.pace.away || !k.pace.due(now, need)) {
			continue
		}
		select {
		case k.reading <- struct{}{}:
		default:
			if now.Sub(k.checked) >= answerIn {
				c.silence(k, now)
			}
			continue
		}
		k.checked = now
		wg.Go(func() {
			defer func() { <-k.reading }()
			c.visit(ctx, k, false)
		})
	}
	return &wg
}

// list refreshes the cards from the bus.
func (c *Collector) list(now time.Time) {
	gpus := c.gpus()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listed = now
	for _, g := range gpus {
		if k := c.cards[g.BDF]; k != nil {
			k.gpu = g
		} else if pci.IsBDF(g.BDF) {
			c.cards[g.BDF] = &card{gpu: g, reading: make(chan struct{}, 1), hist: newHistory()}
		}
	}
}

// need is who wants the readings.
type need struct {
	policy  string
	viewers bool
	alert   bool
	close   bool
}

func (c *Collector) need() need {
	s := c.settings()
	c.mu.Lock()
	defer c.mu.Unlock()
	return need{policy: s.Polling, viewers: len(c.subs) > 0, alert: s.AlertTempC > 0}
}

// needOf is who wants the readings of one card.
func (c *Collector) needOf(bdf string) need {
	n := c.need()
	n.close = c.Close != nil && c.Close(bdf)
	return n
}

// pace decides when a card may be read again. Its zero value allows it now.
type pace struct {
	last time.Time // start of the last reading
	// idle: there was no work in the last reading; settling: it was the first one.
	idle, settling bool
	// away: the card is suspended or has no graphics driver.
	away bool
}

const never = time.Duration(1<<63 - 1)

func (p pace) interval(n need) time.Duration {
	switch {
	case n.policy == "viewers" && !n.viewers && !n.close:
		return never
	case n.policy == "always":
		return liveEvery
	case p.settling:
		return restFor
	case p.idle && (n.viewers || n.close):
		return idleEvery
	case p.idle:
		return idleAlone
	case n.viewers:
		return liveEvery
	case n.close:
		return closeEvery
	case n.alert:
		return alertEvery
	}
	return aloneEvery
}

func (p pace) due(now time.Time, n need) bool {
	i := p.interval(n)
	return i != never && (p.last.IsZero() || now.Sub(p.last) >= i-tick/2)
}

// hold is how long the last reading stands for: a card that is read less often on
// purpose has no gap in its history.
func (p pace) hold(n need) time.Duration {
	return 2*min(p.interval(n), idleAlone) + liveEvery
}

// done records a reading.
func (p *pace) done(at time.Time, quiet bool) {
	*p = pace{last: at, idle: quiet, settling: quiet && !p.idle}
}

// visit reads a card if it is awake and it is time to.
func (c *Collector) visit(ctx context.Context, k *card, force bool) {
	c.mu.Lock()
	g := k.gpu
	c.mu.Unlock()
	now, need := c.now(), c.needOf(g.BDF)
	if c.Skip != nil && c.Skip(g.BDF) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.silence(k, now)
		return
	}

	if mode := c.away(g.BDF); mode != "" {
		if mode == ModeOff {
			k.reader = nil // the counters start again with the driver
		}
		c.mu.Lock()
		// Whoever wakes it up has work for it: the next reading is immediate.
		k.pace = pace{away: true}
		k.hist.stop(now)
		news := k.last == nil || k.last.Mode != mode
		c.mu.Unlock()
		if news {
			c.publish(k, newSample(g, mode, now))
		}
		return
	}

	c.mu.Lock()
	k.pace.away = false
	due := force || k.pace.due(now, need)
	if !due && k.pace.interval(need) != never {
		k.hist.wait(k.pace.last.Add(k.pace.hold(need)))
	}
	c.mu.Unlock()
	if !due {
		return
	}
	if k.reader == nil {
		k.reader = newReader(c.h, g.BDF, c.now)
	}
	s, quiet := k.reader.read(ctx, g)
	if ctx.Err() != nil {
		return
	}
	s.Hot = tooHot(s, c.settings().AlertTempC)
	c.mu.Lock()
	k.pace.done(now, quiet)
	if quiet && need.policy != "always" {
		s.Mode = ModeIdle
		if k.pace.settling {
			// The power of this reading still has the end of the load in it: nothing
			// may be concluded about the card at rest. See Latched.
			for i := range s.GTs {
				s.GTs[i].IdlePct = nil
			}
		}
	}
	k.hist.add(now, k.pace.hold(need), s)
	if k.reader.misscaled() {
		k.hist.forget("power.pkg") // what was kept before it was known
	}
	c.mu.Unlock()
	c.publish(k, s)
}

// tooHot tells whether the GPU is above the limit that the person set, 0 for
// none. A frozen sensor says nothing about now.
func tooHot(s *model.Sample, limit int) bool {
	return limit > 0 && slices.ContainsFunc(s.Temps, func(t model.Temp) bool { return t.Key == "pkg" && !t.Stale && t.C > float64(limit) })
}

// Backfill adds readings from before the start, oldest first. The demo uses it.
func (c *Collector) Backfill(past []*model.Sample) {
	c.list(c.now())
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, s := range past {
		if k := c.cards[s.BDF]; k != nil {
			hold := 2 * liveEvery
			if i+1 < len(past) && past[i+1].BDF == s.BDF {
				hold = time.Duration(past[i+1].T-s.T) * time.Millisecond * 3 / 2
			}
			k.hist.add(time.UnixMilli(s.T), hold, s)
		}
	}
}

// away tells, without touching the card, whether it must be left alone.
func (c *Collector) away(bdf string) string {
	if pci.Driver(c.h, bdf) != "xe" {
		return ModeOff
	}
	switch s, _ := host.ReadString(c.h, pci.Dev(bdf, "power/runtime_status")); s {
	case "suspended", "suspending", "resuming":
		return ModeAsleep
	}
	return ""
}

// silence tells once that a card cannot be read, when its last reading no longer
// stands. The caller holds c.mu. Seen is left out: it could be what does not answer.
func (c *Collector) silence(k *card, now time.Time) {
	if k.last != nil && (k.last.Mode == ModeSilent || !k.hist.over(now)) {
		return
	}
	s := newSample(k.gpu, ModeSilent, now)
	s.Hot = k.last != nil && k.last.Hot // a warning does not go away because the card hangs
	c.send(k, s)
}

// newSample is a sample with nothing in it, and no null lists.
func newSample(g *model.GPU, mode string, now time.Time) *model.Sample {
	return &model.Sample{T: now.UnixMilli(), BDF: g.BDF, Mode: mode, Temps: []model.Temp{}, Fans: []model.Fan{}, GTs: []model.GT{},
		VRAM: model.VRAM{Total: g.VRAMBytes, Used: -1}, Engines: []model.Engine{}, Funcs: []model.Function{}, Clients: []model.Client{}}
}

func (c *Collector) publish(k *card, s *model.Sample) {
	if c.Seen != nil {
		c.Seen(s)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.send(k, s)
}

// send keeps a sample and hands it out. The caller holds c.mu.
func (c *Collector) send(k *card, s *model.Sample) {
	k.last = s
	for ch := range c.subs {
		select {
		case ch <- s:
		default:
		}
	}
}

// Latest returns the last sample of each card.
func (c *Collector) Latest() []*model.Sample {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []*model.Sample{}
	for _, k := range c.cards {
		if k.last != nil {
			out = append(out, k.last)
		}
	}
	slices.SortFunc(out, func(a, b *model.Sample) int { return cmp.Compare(a.BDF, b.BDF) })
	return out
}

// Subscribe delivers every new sample, starting with the last known of each
// card. A slow reader loses samples, never blocks the collector. While somebody
// is subscribed there is "a viewer".
func (c *Collector) Subscribe() (<-chan *model.Sample, func()) {
	ch := make(chan *model.Sample, 32)
	for _, s := range c.Latest() {
		select {
		case ch <- s:
		default:
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subs[ch] = true
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.subs, ch)
	}
}

// History returns the last d of a card, in at most 600 points.
func (c *Collector) History(bdf string, d time.Duration) *model.History {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if k := c.cards[bdf]; k != nil {
		return k.hist.query(now, d)
	}
	return newHistory().query(now, d)
}

// Refresh wakes the card for a moment so that its temperature sensor updates,
// and reads it. It is the only thing here that wakes a card, and only a person
// may ask for it: holding it awake all the time costs tens of watts.
func (c *Collector) Refresh(ctx context.Context, bdf string) error {
	c.list(c.now())
	c.mu.Lock()
	k := c.cards[bdf]
	c.mu.Unlock()
	if k == nil {
		return i18n.Err("Esa tarjeta ya no está en el equipo.", "That card is no longer in the machine.")
	}
	if c.Skip != nil && c.Skip(bdf) {
		return i18n.Err("Se está escribiendo el firmware de esta tarjeta. Espera a que termine.", "This card's firmware is being written. Wait for it to finish.")
	}
	if pci.Driver(c.h, bdf) != "xe" {
		return i18n.Err("La tarjeta no está en manos del driver xe, así que el equipo no puede leer sus sensores. Si la usa una máquina virtual, míralos desde dentro de ella.",
			"The card is not bound to the xe driver, so this machine cannot read its sensors. If a virtual machine uses it, look at them from inside.")
	}
	ctx, cancel := context.WithTimeout(ctx, refreshWait)
	defer cancel()
	select {
	case k.reading <- struct{}{}:
	case <-ctx.Done():
		return i18n.Err("La tarjeta no contesta a la lectura anterior. Si sigue así, puede que haga falta reiniciar el equipo.",
			"The card has not answered the previous reading. If this goes on, the machine may need a reboot.")
	}
	defer func() { <-k.reading }()
	if !k.pulsed.IsZero() && c.now().Sub(k.pulsed) < pulseEvery {
		return nil
	}
	if err := c.h.Pulse("/sys/kernel/debug/dri/"+bdf+"/forcewake_all", pulseHold); err != nil {
		return i18n.Err("No se ha podido despertar la tarjeta para refrescar los sensores: el kernel no deja usar su interfaz de depuración (debugfs). Suele pasar con Secure Boot activado o si debugfs no está montado. (%s)",
			"The card could not be woken to refresh its sensors: the kernel does not allow its debugging interface (debugfs). This is usual with Secure Boot on, or when debugfs is not mounted. (%s)", err.Error())
	}
	k.pulsed = c.now()
	if k.reader != nil {
		clear(k.reader.froze) // read anew: the same value is not an old one
	}
	c.visit(ctx, k, true)
	return nil
}

// latchWatts is above what any of these cards draws at rest (5 to 15 W, some 21
// with PCIe power saving off) and below the 30 to 45 W of a stuck one.
const latchWatts = 28

// Latched reports whether a card looks stuck in the package state G2, a known
// firmware problem: both GTs are asleep but the card keeps drawing tens of
// watts, often with the fan up and a frozen temperature. A model left in VRAM or
// PCIe power saving (ASPM) turned off can look the same.
//
// The first reading after a load does not count: it still carries the power of
// that load. In idle mode it is the one whose IdlePct is nil; when the card is
// read all the time, the frozen temperature is what tells it apart.
func Latched(s *model.Sample) bool {
	if s == nil || s.Power.Card == nil || *s.Power.Card < latchWatts || len(s.GTs) == 0 {
		return false
	}
	if s.Mode != ModeIdle && !slices.ContainsFunc(s.Temps, func(t model.Temp) bool { return t.Key == "pkg" && t.Stale }) {
		return false
	}
	for _, g := range s.GTs {
		if !g.Idle || g.IdlePct == nil || *g.IdlePct < quietPct {
			return false
		}
	}
	return true
}
