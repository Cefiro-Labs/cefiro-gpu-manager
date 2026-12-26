package tuning

import (
	"log"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/telemetry"
)

// Limits of the temperature that a card can be kept under. Below, hardly any power
// would be left; above, the card slows down by itself.
const (
	holdMin = 50
	holdMax = 90
	// holdAdvised is what the page proposes to whoever has not chosen yet.
	holdAdvised = 70
	// belowBrake is the one for a card that slows down at 60 °C. The start of a heavy
	// load may still get there: this only makes it shorter.
	belowBrake = 56
	brake      = 58
)

// The power limit moves with the distance to the target (holdGain, a fraction of
// the limit per degree) and with how long it has lasted (holdTime). A fan, a big
// heatsink and a sensor in whole degrees all delay the answer: against some 500
// combinations of them this settles in a few minutes and never swings, and with twice
// the gain some do. Going over at the start is built in: adding how fast it heats up
// took off 1 or 2 °C, and cost power whenever the load comes in bursts.
const (
	holdGain = 0.0125
	holdTime = 20 * time.Second
	// holdStep is the longest time between readings that counts.
	holdStep = 15 * time.Second
	// holdLeast is the smallest change worth writing, a fraction of the limit. Intel
	// does not say how the card takes a new limit at every reading.
	holdLeast = 0.02
)

// Holder keeps cards under the temperature that was asked for by lowering their
// power limit, which needs neither a kernel patch nor a special FWDATA. The limit
// never goes above the one that the person set, and that one comes back when it
// stops. It only acts on a card that is working: one at rest is left alone.
//
// A nil Holder holds nothing: Cefiro is read-only.
type Holder struct {
	h host.Host
	// card returns a card and what was saved for it, or nils.
	card    func(bdf string) (*model.GPU, *config.Card)
	profile func(*model.GPU) *model.Profile

	mu    sync.Mutex
	cards map[string]*hold
	ended bool
}

// hold is a card being held. The mutex covers the writes too, so that a card that
// hangs does not stop the others.
type hold struct {
	mu     sync.Mutex
	on     bool
	paused bool    // a job is changing the settings of the card
	stock  float64 // W, the limit without anybody's settings
	floor  float64 // W, the lowest allowed
	sum    float64 // W, what the limit tends to
	last   time.Time
	// asked and got are the last limit written and what the driver made of it.
	asked, got int64
	unchanged  int
	failed     string
}

// NewHolder builds one. card tells what is saved for a card, and profile what its
// firmware declares.
func NewHolder(h host.Host, card func(string) (*model.GPU, *config.Card), profile func(*model.GPU) *model.Profile) *Holder {
	return &Holder{h: h, card: card, profile: profile, cards: map[string]*hold{}}
}

func (x *Holder) of(bdf string) *hold {
	x.mu.Lock()
	defer x.mu.Unlock()
	k := x.cards[bdf]
	if k == nil {
		k = &hold{}
		x.cards[bdf] = k
	}
	return k
}

func (x *Holder) over() bool { x.mu.Lock(); defer x.mu.Unlock(); return x.ended }

// target is the temperature asked for, 0 for none.
func target(c *model.TuningConfig) int {
	if c == nil || c.HoldTemp == nil {
		return 0
	}
	return *c.HoldTemp
}

// saved returns a card, the settings saved for it and the power limit it booted with,
// 0 when that is not known.
func (x *Holder) saved(bdf string) (*model.GPU, *model.TuningConfig, float64) {
	g, c := x.card(bdf)
	if c == nil {
		return g, nil, 0
	}
	return g, c.Tuning, c.BootPower
}

// Wants reports whether a card has to be read often while it works.
func (x *Holder) Wants(bdf string) bool {
	if x == nil {
		return false
	}
	_, c, _ := x.saved(bdf)
	return target(c) > 0
}

// failing reports whether the last attempt to move the power limit went wrong.
func (x *Holder) failing(bdf string) bool {
	if x == nil {
		return false
	}
	k := x.of(bdf)
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.failed != ""
}

// take starts to hold a card. The limit in force may be what a Cefiro that was
// killed left behind, so it is not taken for the one that the card has by itself.
func (x *Holder) take(g *model.GPU, k *hold, c *model.TuningConfig, boot float64) bool {
	now := read(x.h, g)
	r := powerCap(x.h, g, now, x.profile(g), boot)
	if !r.Supported {
		return false
	}
	k.on, k.stock, k.floor, k.last, k.asked = true, r.Default, r.Min, time.Time{}, 0
	k.learn(c, boot, now.power)
	k.sum = k.stock
	return true
}

// learn takes the limit that a card was seen to boot with, which may be lower than the
// usual one of its model. With a limit of the person's, what was seen is not certain.
func (k *hold) learn(c *model.TuningConfig, boot, now float64) {
	if c.PowerCap == nil && boot > 0 && boot >= now {
		k.stock = boot
	}
}

// limit is the power limit without the holder: the one that the person set, or the
// factory one.
func (k *hold) limit(c *model.TuningConfig) float64 {
	if c != nil && c.PowerCap != nil {
		return float64(*c.PowerCap)
	}
	return k.stock
}

// hide puts in v the power limit that the person knows, instead of the one that is
// in force for the moment.
func (x *Holder) hide(bdf string, v *values) {
	if x == nil {
		return
	}
	k := x.of(bdf)
	k.mu.Lock()
	defer k.mu.Unlock()
	if !v.limit {
		return
	}
	g, c, boot := x.saved(bdf)
	switch {
	case !k.on && (g == nil || target(c) == 0 || x.over() || !x.take(g, k, c, boot)):
		return
	case target(c) == 0 && k.failed != "":
		return // it could not be given back: that is how the card is
	}
	// Above the person's limit it is not the holder's doing, and a 0 is a reading that
	// failed.
	if top := k.limit(c); v.power > 0 && v.power < top {
		v.power = top
	}
}

// pause leaves a card alone until resume, while a job changes its settings.
func (x *Holder) pause(bdf string) { x.setPaused(bdf, true) }

func (x *Holder) resume(bdf string) { x.setPaused(bdf, false) }

func (x *Holder) setPaused(bdf string, on bool) {
	if x == nil {
		return
	}
	k := x.of(bdf)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.paused = on
}

// See takes a reading and moves the power limit if it has to.
func (x *Holder) See(s *model.Sample) {
	if x == nil {
		return
	}
	k := x.of(s.BDF)
	k.mu.Lock()
	defer k.mu.Unlock()
	// Under the lock: what Release and Settle do is not to be undone.
	g, c, boot := x.saved(s.BDF)
	switch {
	case x.over():
		return
	case s.Mode == telemetry.ModeOff:
		k.on = false // the driver comes back with the factory limit
		return
	case k.paused || g == nil || s.Mode != telemetry.ModeLive:
		return
	case target(c) == 0:
		x.giveBack(s.BDF, k, c)
		return
	}
	i := slices.IndexFunc(s.Temps, func(t model.Temp) bool { return t.Key == "pkg" && !t.Stale && t.C > 0 })
	if i < 0 {
		return // nothing to go by
	}
	at := time.UnixMilli(s.T)
	if !k.on && !x.take(g, k, c, boot) {
		return
	}
	if k.last.IsZero() {
		k.last = at
	}
	passed := min(max(at.Sub(k.last), 0), holdStep)
	k.last = at
	top := k.limit(c)
	over := (s.Temps[i].C - float64(target(c))) * top * holdGain // W
	k.sum = min(max(k.sum-over*passed.Seconds()/holdTime.Seconds(), k.floor), top)
	x.set(s.BDF, k, min(max(k.sum-over, k.floor), top), top)
}

// set writes a limit in whole watts, unless it is already there or, between the
// floor and the top, next to it. It reports whether the card is as asked.
func (x *Holder) set(bdf string, k *hold, watts, top float64) bool {
	file := powerFile(x.h, telemetry.Hwmon(x.h, bdf))
	now := host.ReadIntOr(x.h, file, 0)
	if file == "" || now <= 0 {
		// Until 7.4 a limit that could not be read is a 0 without an error, and writing
		// after that may spoil the other limit of the card.
		k.failed = "the power limit cannot be read"
		return false
	}
	want := max(int64(1), int64(math.Round(watts))) * 1e6
	inside := watts > k.floor && watts < top
	if now == want || want == k.asked && now == k.got || inside && math.Abs(float64(now-want)) < holdLeast*top*1e6 {
		k.failed = ""
		return true
	}
	err := x.h.WriteAttr(file, strconv.FormatInt(want, 10))
	k.asked, k.got = want, host.ReadIntOr(x.h, file, 0)
	why := ""
	if err != nil {
		why, k.asked = err.Error(), 0
	} else if k.got <= 0 || k.got == now && math.Abs(float64(want-now)) > 1e6 {
		// One acknowledged but ignored write is not evidence of a lower ceiling.
		k.unchanged++
		if k.unchanged >= 3 && k.got > 0 && k.got < want {
			k.stock = float64(k.got) / 1e6
			k.failed = ""
			return true
		}
		k.asked = 0
		k.failed = "the driver did not apply the power limit"
		return false
	} else if k.got > now && k.got < want-1e6 {
		k.stock = float64(k.got) / 1e6 // the driver only trims above the value of the boot
	}
	k.unchanged = 0
	if why != k.failed && why != "" {
		log.Printf("%s: the power limit could not be set to hold the temperature / no se ha podido poner el límite de consumo para mantener la temperatura: %s", bdf, why)
	}
	k.failed = why
	return err == nil
}

// giveBack leaves the power limit as the person has it, and reports whether it could.
func (x *Holder) giveBack(bdf string, k *hold, c *model.TuningConfig) bool {
	if k.on {
		k.on = !x.set(bdf, k, k.limit(c), k.limit(c)) // to try again
	}
	return !k.on
}

// Settle takes up what has just been saved for a card. The power limit is given back
// at once when it is no longer to be held.
func (x *Holder) Settle(bdf string) error {
	if x == nil {
		return nil
	}
	k := x.of(bdf)
	k.mu.Lock()
	defer k.mu.Unlock()
	g, c, boot := x.saved(bdf)
	if target(c) == 0 && !x.giveBack(bdf, k, c) {
		return i18n.Err("Los ajustes están guardados, pero la tarjeta no ha aceptado recuperar su límite de consumo. Cefiro lo intentará otra vez cuando la tarjeta trabaje, y reiniciar el equipo también lo arregla.",
			"The settings are saved, but the card did not take its power limit back. Cefiro will try again when the card works, and restarting the machine solves it too.")
	}
	if k.on && target(c) > 0 {
		k.learn(c, boot, read(x.h, g).power)
	}
	return nil
}

// Release gives every power limit back: from now on nobody watches.
func (x *Holder) Release() {
	if x == nil {
		return
	}
	x.mu.Lock()
	x.ended = true
	all := maps.Clone(x.cards)
	x.mu.Unlock()
	for bdf, k := range all {
		k.mu.Lock()
		g, c, boot := x.saved(bdf)
		if !k.on && g != nil && target(c) > 0 {
			x.take(g, k, c, boot) // it may have been left low by one that was killed
		}
		x.giveBack(bdf, k, c)
		k.mu.Unlock()
	}
}
