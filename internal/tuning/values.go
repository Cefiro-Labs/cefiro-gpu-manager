package tuning

import (
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/telemetry"
)

// clockStep is how far a clock may read from what was written: the firmware
// counts in steps of 16.67 MHz.
const clockStep = 17

// Fan modes, in the order of pwmN_enable.
const (
	full   = "full"
	manual = "manual"
	auto   = "auto"
)

var fanModes = []string{full, manual, auto}

// maxPoints is how many a curve may have.
const maxPoints = 10

type clock struct{ min, max int }

type fan struct {
	n     int
	mode  string
	curve []model.FanPoint
}

// values is everything that can be adjusted, as the card has it or as it should
// be. A zero means that the card does not offer it.
type values struct {
	hwmon  string
	clocks [2]clock // by GT: 0 renders, 1 is the media engine
	power  float64
	limit  bool // the card has a power limit, on or off
	// stockPower: power is meant to be the one of the boot, which is not known for
	// certain before kernel 7.5.
	stockPower bool
	temp       int
	profile    string
	profiles   []string
	fans       []fan
	guard      string // "1", "0"
	sensor     bool   // the temperature of the GPU can be read
}

func freq(bdf string, gt int, file string) string {
	return pci.Dev(bdf, "tile0", "gt"+strconv.Itoa(gt), "freq0", file)
}

func tempFile(bdf string) string { return pci.Dev(bdf, "tile0/gt0/oc/temp_limit") }

func guardFile(bdf string) string { return pci.Dev(bdf, "tjmax_fan_control_enable") }

// powerFile is the limit of the whole card. Which ones exist depends on what its
// firmware had enabled at boot; a B50 only has the "cap".
func powerFile(h host.Host, hwmon string) string {
	for _, l := range host.Glob(h, hwmon, "power*_label") {
		if s, _ := host.ReadString(h, l); s != "card" {
			continue
		}
		for _, f := range []string{"_cap", "_max"} {
			if p := strings.TrimSuffix(l, "_label") + f; h.Exists(p) {
				return p
			}
		}
	}
	return ""
}

func read(h host.Host, g *model.GPU) values {
	v := values{hwmon: telemetry.Hwmon(h, g.BDF)}
	for gt := range v.clocks {
		v.clocks[gt] = clock{int(host.ReadIntOr(h, freq(g.BDF, gt, "min_freq"), 0)), int(host.ReadIntOr(h, freq(g.BDF, gt, "max_freq"), 0))}
	}
	if f := powerFile(h, v.hwmon); f != "" {
		v.limit, v.power = true, float64(host.ReadIntOr(h, f, 0))/1e6
	}
	for _, l := range host.Glob(h, v.hwmon, "temp*_label") {
		s, _ := host.ReadString(h, l)
		v.sensor = v.sensor || s == "pkg"
	}
	v.temp = int(host.ReadIntOr(h, tempFile(g.BDF), 0))
	if s, err := host.ReadString(h, freq(g.BDF, 0, "power_profile")); err == nil {
		v.profile, v.profiles = parseProfile(s)
	}
	for _, p := range host.Glob(h, v.hwmon, "pwm[1-9]_enable") {
		n := int(path.Base(p)[3] - '0')
		f := fan{n: n, curve: []model.FanPoint{}}
		if m := host.ReadIntOr(h, p, -1); m >= 0 && int(m) < len(fanModes) {
			f.mode = fanModes[m]
		}
		for i := 1; i <= maxPoints; i++ {
			t, w := host.ReadIntOr(h, point(v.hwmon, n, i, "temp"), 0), host.ReadIntOr(h, point(v.hwmon, n, i, "pwm"), 0)
			if t == 0 && w == 0 {
				break
			}
			f.curve = append(f.curve, model.FanPoint{TempC: int(t / 1000), Percent: percent(w)})
		}
		v.fans = append(v.fans, f)
	}
	if s, err := host.ReadString(h, guardFile(g.BDF)); err == nil && (s == "0" || s == "1") {
		v.guard = s
	}
	return v
}

func point(hwmon string, fan, i int, what string) string {
	return fmt.Sprintf("%s/pwm%d_auto_point%d_%s", hwmon, fan, i, what)
}

// The kernel takes the speed in 0..255 and keeps it in percent.
func percent(pwm int64) int { return int(math.Round(float64(pwm) * 100 / 255)) }
func pwm(percent int) int   { return int(math.Round(float64(percent) * 255 / 100)) }

// parseProfile reads "[base]    power_saving".
func parseProfile(s string) (active string, all []string) {
	for _, f := range strings.Fields(s) {
		name := strings.Trim(f, "[]")
		if name != f {
			active = name
		}
		all = append(all, name)
	}
	return active, all
}

func fanMode(c model.TuningConfig) string {
	if c.FanMode == "" && len(c.FanCurve) > 0 {
		return manual
	}
	return c.FanMode
}

// write sets one attribute. took tells from what it reads afterwards whether the
// card accepted it: the driver trims, rounds, and at times ignores, in silence.
type write struct {
	path, value string
	took        func(got string) bool
	refused     i18n.Text // why it may not have
}

// change is a group of writes that only make sense together.
type change struct {
	title  i18n.Text
	writes []write
}

func (c change) step() plan.Step {
	var pairs []string
	for _, w := range c.writes {
		pairs = append(pairs, w.path, w.value)
	}
	s := plan.AttrStep(c.title, pairs...)
	s.Run = c.apply
	return s
}

func (c change) apply(e *plan.Exec) error {
	for _, w := range c.writes {
		if err := put(e, w.path, w.value); err != nil {
			return err
		}
	}
	for _, w := range c.writes {
		if w.took == nil {
			continue
		}
		got, err := host.ReadString(e.Host, w.path)
		if err != nil {
			return fmt.Errorf("reading %s back: %w", w.path, err)
		}
		if !w.took(got) {
			return &i18n.Error{Text: join(i18n.F("La tarjeta no ha aceptado el cambio: se pidió %s en %s y al leerlo dice %s.",
				"The card did not take the change: %s was written to %s and it reads %s.", w.value, path.Base(w.path), got), w.refused)}
		}
		if got != w.value {
			e.Warn("%s: asked for %s, the card settled on %s", w.path, w.value, got)
		} else {
			e.Log("%s = %s", w.path, got)
		}
	}
	return nil
}

// put writes an attribute, insisting while the GPU is restarting.
func put(e *plan.Exec, p, v string) error {
	for try := 0; ; try++ {
		err := e.Attr(p, v)
		if err == nil || !errors.Is(err, syscall.EAGAIN) || try == 10 {
			return err
		}
		select {
		case <-e.Ctx.Done():
			return e.Ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func near(want, tolerance float64) func(string) bool { return between(want-tolerance, want+tolerance) }

func between(lo, hi float64) func(string) bool {
	return func(got string) bool {
		n, err := strconv.ParseFloat(got, 64)
		return err == nil && n >= lo && n <= hi
	}
}

func exactly(want string) func(string) bool { return func(got string) bool { return got == want } }

// diff lists the changes that take the card from one set of values to another.
// Cooling goes first.
func diff(h host.Host, g *model.GPU, from, to values) []change {
	var out []change
	if to.guard == "1" && from.guard == "0" {
		out = append(out, change{i18n.T("Activar la protección térmica del ventilador", "Turn on the fan's thermal protection"),
			[]write{{path: guardFile(g.BDF), value: "1", took: exactly("1")}}})
	}
	for i, f := range to.fans {
		if o := from.fans[i]; f.mode != o.mode || f.mode == manual && !slices.Equal(f.curve, o.curve) {
			out = append(out, fanChange(to.hwmon, f))
		}
	}
	if to.temp > 0 && to.temp != from.temp {
		v := strconv.Itoa(to.temp)
		out = append(out, change{i18n.F("Límite de temperatura: %s °C", "Temperature limit: %s °C", v),
			[]write{{path: tempFile(g.BDF), value: v, took: exactly(v), refused: i18n.T(" El parche dice que todo ha ido bien, pero la FWDATA de la tarjeta no lo permite.", " The patch reports success, but the card's FWDATA does not allow it.")}}})
	}
	if to.limit && to.power > 0 && math.Abs(to.power-from.power) >= 0.5 { // 0 would remove the limit
		file := powerFile(h, to.hwmon)
		took := near(to.power*1e6, 1e6)
		if to.stockPower {
			// Whatever the driver trims it to is the value of the boot.
			took = between(from.power*1e6-1e6, to.power*1e6+1e6)
		}
		out = append(out, change{i18n.F("Límite de potencia: %.0f W", "Power limit: %.0f W", to.power),
			[]write{{path: file, value: strconv.FormatInt(int64(math.Round(to.power*1e6)), 10), took: took, refused: i18n.T(" El driver no deja pasar del valor de arranque.", " The driver does not go above the value at boot.")}}})
	}
	for gt, c := range to.clocks {
		o := from.clocks[gt]
		lo := write{path: freq(g.BDF, gt, "min_freq"), value: strconv.Itoa(c.min), took: near(float64(c.min), clockStep)}
		hi := write{path: freq(g.BDF, gt, "max_freq"), value: strconv.Itoa(c.max), took: near(float64(c.max), clockStep)}
		var w []write
		if abs(c.max-o.max) >= clockStep {
			w = append(w, hi)
		}
		if abs(c.min-o.min) >= clockStep {
			// The driver accepts a minimum above the maximum, and then the minimum
			// rules: the order avoids passing through that.
			if w = append(w, lo); len(w) == 2 && c.max < o.min {
				w[0], w[1] = w[1], w[0]
			}
		}
		if len(w) > 0 {
			title := i18n.F("Relojes: de %d a %d MHz", "Clocks: %d to %d MHz", c.min, c.max)
			if gt == 1 {
				title = i18n.F("Relojes del motor de vídeo: de %d a %d MHz", "Media engine clocks: %d to %d MHz", c.min, c.max)
			}
			out = append(out, change{title, w})
		}
	}
	if to.profile != "" && to.profile != from.profile {
		c := change{title: i18n.F("Perfil de energía: %s", "Power profile: %s", to.profile)}
		for gt := range 2 {
			if f := freq(g.BDF, gt, "power_profile"); h.Exists(f) {
				c.writes = append(c.writes, write{path: f, value: to.profile, took: func(got string) bool { a, _ := parseProfile(got); return a == to.profile }})
			}
		}
		out = append(out, c)
	}
	return out
}

func abs(n int) int { return max(n, -n) }

// fanChange sets the mode of a fan and, if manual, its curve. The driver keeps
// the points aside as they arrive and hands the curve to the card when the end
// mark (0, 0) is complete, or with the tenth point.
func fanChange(hwmon string, f fan) change {
	mode := strconv.Itoa(slices.Index(fanModes, f.mode))
	enable := write{path: fmt.Sprintf("%s/pwm%d_enable", hwmon, f.n), value: mode, took: exactly(mode),
		refused: i18n.T(" El firmware ha rechazado la curva y ha vuelto a la de fábrica.", " The firmware rejected the curve and went back to the factory one.")}
	switch f.mode {
	case auto:
		return change{i18n.T("Ventilador: control de fábrica", "Fan: factory control"), []write{enable}}
	case full:
		return change{i18n.T("Ventilador: a tope", "Fan: full speed"), []write{enable}}
	}
	c := change{i18n.T("Ventilador: escribir tu curva", "Fan: write your curve"), []write{enable}}
	set := func(i int, p model.FanPoint) {
		t, w := strconv.Itoa(p.TempC*1000), strconv.Itoa(pwm(p.Percent))
		c.writes = append(c.writes, write{path: point(hwmon, f.n, i, "temp"), value: t, took: exactly(t)},
			write{path: point(hwmon, f.n, i, "pwm"), value: w, took: near(float64(pwm(p.Percent)), 1)})
	}
	for i, p := range f.curve {
		set(i+1, p)
	}
	if len(f.curve) < maxPoints {
		set(len(f.curve)+1, model.FanPoint{})
	}
	return c
}
