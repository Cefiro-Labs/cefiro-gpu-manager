package tuning

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
)

// PlanApply builds the plan that sets the given values and returns the ones left
// out to their defaults. Its OnSuccess saves want (or forgets it when empty). saved
// is what there was for the card, and x who holds its temperature.
func PlanApply(h host.Host, g *model.GPU, profile *model.Profile, want model.TuningConfig, saved *config.Card, save config.Saver, x *Holder) (*plan.Plan, error) {
	st := State(h, g, profile, saved, x)
	if !st.Available {
		return nil, &i18n.Error{Text: st.Reason}
	}
	want.FanMode = fanMode(want)
	if err := check(st, want); err != nil {
		return nil, err
	}
	p := &plan.Plan{Kind: "tuning.apply", GPU: g.BDF, Risk: plan.RiskSafe, Title: i18n.F("Ajustar la %s", "Adjust the %s", g.Model),
		Rollback: i18n.T("Vuelve a los valores de fábrica desde esta misma página. Nada de esto se graba en la tarjeta: si algo va mal, reiniciar también lo deshace, salvo que tengas instalado el servicio de arranque, que lo volvería a aplicar.",
			"Go back to the factory values from this same page. None of this is stored in the card: if something goes wrong a reboot undoes it too, unless the boot service is installed, which would apply it again.")}
	if want.HoldTemp != nil {
		p.Rollback = join(p.Rollback, i18n.T(" La vigilancia de la temperatura no se quita al reiniciar: sigue en cuanto Cefiro arranca. Para quitarla, desmárcala en esta página o para el contenedor.",
			" A reboot does not end the temperature watch: it goes on as soon as Cefiro starts. To end it, untick it on this page or stop the container."))
	}
	for _, m := range unsupported(st, want) {
		p.Block("unsupported-"+m.code, m.title, m.reason, i18n.T("Deja este ajuste en su valor de fábrica.", "Leave this setting at its factory value."))
	}

	raw := read(h, g)
	rawPower := raw.power
	now := func() values { v := read(h, g); x.hide(g.BDF, &v); return v }
	before := raw
	x.hide(g.BDF, &before)
	after := resolve(h, g, st, before, want, true)
	changes := diff(h, g, before, after)
	pf := powerFile(h, before.hwmon)
	writesPower := pf != "" && slices.ContainsFunc(changes, func(c change) bool {
		return slices.ContainsFunc(c.writes, func(w write) bool { return w.path == pf })
	})
	var applied *plan.Exec
	for i, c := range changes {
		s := c.step()
		if i == 0 {
			// From here on what is read is what these steps write.
			run := s.Run
			s.Run = func(e *plan.Exec) error {
				applied = e
				x.pause(g.BDF)
				rawPower = read(h, g).power
				return run(e)
			}
		}
		p.Add(s)
	}
	left := 0.0 // the power limit that the driver accepted
	p.Finally = func(*plan.Exec) { left = read(h, g).power; x.resume(g.BDF) }
	p.Changes = append(rows(st, before, after), holdRow(st, target(&want))...)
	notices(p, st, g, profile, before, after, &want)
	holdNotices(p, st, want, after, Brakes(g, profile))

	empty := want.Empty()
	switch held, hold := st.Hold.Value, target(&want); {
	case len(changes) == 0 && held > 0 && hold == 0:
		p.Summary = i18n.T("Cefiro deja de vigilar la temperatura en cuanto lo apliques y devuelve el límite de consumo a su valor. No se reinicia nada ni se paran máquinas virtuales.", "Cefiro stops watching the temperature as soon as you apply it and puts the power limit back. Nothing is restarted and no virtual machine is stopped.")
	case len(changes) == 0 && held > 0 && hold != held:
		p.Summary = i18n.T("Cefiro pasa a vigilar la nueva temperatura en cuanto lo apliques. No se reinicia nada ni se paran máquinas virtuales.", "Cefiro watches the new temperature as soon as you apply it. Nothing is restarted and no virtual machine is stopped.")
	case len(changes) == 0 && hold != held:
		p.Summary = i18n.T("Cefiro empieza a vigilar la temperatura en cuanto lo apliques. No se reinicia nada ni se paran máquinas virtuales.", "Cefiro starts watching the temperature as soon as you apply it. Nothing is restarted and no virtual machine is stopped.")
	case len(changes) == 0:
		p.Summary = i18n.T("La tarjeta ya está así: solo se guarda la configuración.", "The card is already like this: only the configuration is saved.")
	case empty:
		p.Summary = i18n.T("Devuelve la tarjeta a sus valores de fábrica, sin reiniciar y sin parar máquinas virtuales.", "Returns the card to its factory values, without rebooting and without stopping virtual machines.")
	default:
		p.Summary = i18n.T("Se aplica al momento, sin reiniciar y sin parar máquinas virtuales.", "It applies at once, without rebooting and without stopping virtual machines.")
	}
	p.Expect(fmt.Sprintf("%s %+v", pci.Driver(h, g.BDF), before))
	p.Fingerprint = func() string { return fmt.Sprintf("%s %+v", pci.Driver(h, g.BDF), now()) }
	p.OnFailure = func(e *plan.Exec) {
		e.Log("going back to the previous values")
		back := before
		if !writesPower {
			back.power = rawPower
		}
		for _, c := range diff(h, g, read(h, g), back) {
			if err := c.apply(e); err != nil {
				e.Warn("%s: %v", c.title.EN, err)
			}
		}
	}
	p.OnSuccess = func() error {
		err := save(func(c *config.Card) {
			lowered := c.Tuning != nil && (c.Tuning.PowerCap != nil || c.Tuning.HoldTemp != nil)
			switch {
			case !st.PowerCap.Supported:
			case want.PowerCap == nil && want.HoldTemp == nil:
				c.BootPower = 0 // it is the one in force
			case want.PowerCap == nil && (!lowered || after.power != before.power):
				c.BootPower = left // the factory value was written, or was there
			case !lowered:
				c.BootPower = before.power
			}
			c.Tuning = nil
			if !empty {
				c.Tuning = &want
			}
		})
		if err != nil {
			// Keep any rollback warnings in the job log.
			if applied != nil {
				x.pause(g.BDF)
				defer x.resume(g.BDF)
				p.OnFailure(applied)
			}
			return err
		}
		return x.Settle(g.BDF)
	}
	return p, nil
}

type missing struct {
	code          string
	title, reason i18n.Text
}

// unsupported lists what was asked for and this card or kernel cannot do.
func unsupported(st *model.TuningState, want model.TuningConfig) []missing {
	var out []missing
	add := func(asked, ok bool, code, es, en string, why i18n.Text) {
		if asked && !ok {
			out = append(out, missing{code, i18n.T(es, en), why})
		}
	}
	add(want.ClockMin != nil || want.ClockMax != nil, st.ClockMax.Supported, "clock", "La frecuencia no se puede ajustar", "The clock cannot be adjusted", st.ClockMax.Reason)
	add(want.PowerCap != nil, st.PowerCap.Supported, "power", "El consumo máximo no se puede ajustar", "The maximum power cannot be adjusted", st.PowerCap.Reason)
	add(want.TempLimit != nil, st.TempLimit.Supported, "temp", "El límite de la propia tarjeta no se puede ajustar", "The card's own limit cannot be adjusted", st.TempLimit.Reason)
	add(want.PowerProfile != "", st.PowerProfile.Supported, "profile", "El perfil de energía no se puede ajustar", "The power profile cannot be adjusted", st.PowerProfile.Reason)
	add(want.HoldTemp != nil, st.Hold.Supported, "hold", "Cefiro no puede mantener la temperatura", "Cefiro cannot hold the temperature", st.Hold.Reason)
	add(want.FanMode != "", st.Fan.Supported, "fan", "El ventilador no se puede ajustar", "The fan cannot be adjusted", st.Fan.Reason)
	return out
}

// check rejects values out of range of what is supported.
func check(st *model.TuningState, want model.TuningConfig) error {
	number := func(v *int, r model.Range, name i18n.Text) error {
		if v != nil && r.Supported && (float64(*v) < r.Min || float64(*v) > r.Max) {
			return i18n.Err("%[1]s: %[3]d está fuera de lo permitido, de %.0[4]f a %.0[5]f.", "%[2]s: %[3]d is out of range, %.0[4]f to %.0[5]f.", name.ES, name.EN, *v, r.Min, r.Max)
		}
		return nil
	}
	if err := errors.Join(
		number(want.ClockMin, st.ClockMin, unit(nameClockMin, "MHz")),
		number(want.ClockMax, st.ClockMax, unit(nameClockMax, "MHz")),
		number(want.PowerCap, st.PowerCap, unit(namePower, "W")),
		number(want.TempLimit, st.TempLimit, unit(nameTemp, "°C")),
		number(want.HoldTemp, model.Range{Supported: st.Hold.Supported, Min: holdMin, Max: holdMax}, unit(nameHold, "°C"))); err != nil {
		return err
	}
	if want.ClockMin != nil && want.ClockMax != nil && *want.ClockMin > *want.ClockMax {
		return i18n.Err("La frecuencia mínima no puede ser mayor que la máxima.", "The minimum clock cannot be higher than the maximum.")
	}
	if want.PowerProfile != "" && st.PowerProfile.Supported && !slices.Contains(st.PowerProfile.Options, want.PowerProfile) {
		return i18n.Err("La tarjeta no conoce el perfil de energía «%s».", "The card does not know the power profile \"%s\".", want.PowerProfile)
	}
	switch want.FanMode {
	case "", auto, full:
		return nil
	case manual:
		return checkCurve(want.FanCurve)
	}
	return i18n.Err("Modo de ventilador desconocido: «%s».", "Unknown fan mode: \"%s\".", want.FanMode)
}

func checkCurve(c []model.FanPoint) error {
	if len(c) < 2 || len(c) > maxPoints {
		return i18n.Err("La curva del ventilador necesita entre 2 y %d puntos.", "The fan curve needs between 2 and %d points.", maxPoints)
	}
	for i, p := range c {
		if p.TempC < 0 || p.TempC > 100 || p.Percent < 0 || p.Percent > 100 || p == (model.FanPoint{}) {
			return i18n.Err("El punto %d de la curva no vale: la temperatura va de 0 a 100 °C y la velocidad de 0 a 100 %%.", "Point %d of the curve is not valid: temperature goes from 0 to 100 °C and speed from 0 to 100 %%.", i+1)
		}
		if i > 0 && (p.TempC <= c[i-1].TempC || p.Percent < c[i-1].Percent) {
			return i18n.Err("La curva tiene que ir hacia arriba: en el punto %d la temperatura debe subir y la velocidad no puede bajar.", "The curve must go up: at point %d the temperature must rise and the speed cannot drop.", i+1)
		}
	}
	return nil
}

// resolve completes what was asked for: with the defaults, or with what the card
// already has. What it does not support stays as it is.
func resolve(h host.Host, g *model.GPU, st *model.TuningState, now values, want model.TuningConfig, defaults bool) values {
	to := now
	to.fans = slices.Clone(now.fans)
	if st.ClockMax.Supported {
		c := &to.clocks[0]
		if defaults {
			*c = clock{int(st.ClockMin.Default), int(st.ClockMax.Default)}
		}
		if want.ClockMax != nil {
			c.max = *want.ClockMax
		}
		if want.ClockMin != nil {
			c.min = *want.ClockMin
		}
		c.min = min(c.min, c.max)
		to.clocks[1] = mediaClock(h, g, now.clocks[1], c.min)
	}
	if st.PowerCap.Supported {
		if want.PowerCap != nil {
			to.power = float64(*want.PowerCap)
		} else if defaults {
			to.power, to.stockPower = st.PowerCap.Default, true
		}
	}
	if st.TempLimit.Supported {
		if want.TempLimit != nil {
			to.temp = *want.TempLimit
		} else if defaults {
			to.temp = int(st.TempLimit.Default)
		}
	}
	if st.PowerProfile.Supported {
		if want.PowerProfile != "" {
			to.profile = want.PowerProfile
		} else if defaults {
			to.profile = "base"
		}
	}
	if st.Fan.Supported {
		mode := want.FanMode
		if mode == "" && defaults {
			mode = auto
		}
		for i := range to.fans {
			if mode == "" {
				break
			}
			if to.fans[i].mode = mode; mode == manual {
				to.fans[i].curve = want.FanCurve
			}
			if mode != auto && to.guard != "" {
				to.guard = "1"
			}
		}
	}
	return to
}

// mediaClock gives the media engine the same minimum as the render GT, never above
// the driver's. Only in the G21, where the driver raises both; and its maximum is
// another one, left alone.
func mediaClock(h host.Host, g *model.GPU, now clock, lowest int) clock {
	bottom := int(host.ReadIntOr(h, freq(g.BDF, 1, "rpn_freq"), 0))
	if g.Chip != "G21" || now.max == 0 || bottom == 0 {
		return now
	}
	return clock{min(max(min(lowest, driverMinClock), bottom), now.max), now.max}
}

// speedAt is what a curve gives at a temperature. The firmware holds the first
// and last points outwards.
func speedAt(c []model.FanPoint, temp int) int {
	for i, p := range c {
		if temp <= p.TempC {
			if i == 0 {
				return p.Percent
			}
			q := c[i-1]
			return q.Percent + (p.Percent-q.Percent)*(temp-q.TempC)/(p.TempC-q.TempC)
		}
	}
	return c[len(c)-1].Percent
}

const (
	hot       = 90 // °C
	hotEnough = 80 // % of fan speed
)

// notices says what there is to know. What was already in force is not asked
// about again.
func notices(p *plan.Plan, st *model.TuningState, g *model.GPU, profile *model.Profile, from, to values, keep *model.TuningConfig) {
	if to.clocks[0].min < int(st.ClockMin.Default) && to.clocks[0].min < from.clocks[0].min {
		p.Raise(plan.RiskCaution)
		p.Notice(plan.Notice{Code: "clock-min-low", Level: plan.Warn, Ack: true,
			Title: i18n.F("Una frecuencia mínima por debajo de %.0f MHz se salta una precaución de Intel", "A minimum clock below %.0f MHz skips a precaution by Intel", st.ClockMin.Default),
			Body: i18n.T("El driver sube el mínimo al arrancar para esquivar un fallo de estas tarjetas que Intel no ha descrito en público, así que no se sabe qué puede pasar. Un usuario con una B60 lo tiene en 400 y mide menos consumo.",
				"The driver raises the minimum at boot to avoid a problem of these cards that Intel has not described in public, so what may happen is not known. One B60 owner keeps it at 400 and measures less power."),
			Fix: i18n.T("Si la imagen se congela o una máquina virtual pierde la tarjeta, vuelve al valor de fábrica.", "If the picture freezes or a virtual machine loses the card, go back to the factory value.")})
	}
	if to.temp > 0 && to.temp != from.temp {
		p.Raise(plan.RiskCaution)
		p.Notice(plan.Notice{Code: "temp-unofficial", Level: plan.Warn, Ack: true,
			Title: i18n.T("El límite de la propia tarjeta depende de un parche no oficial", "The card's own limit relies on an unofficial patch"),
			Body: i18n.F("Ni Intel ni el kernel lo respaldan. Con el límite en %d °C, la tarjeta empezará a frenarse hacia los %d °C. Cefiro comprueba que lo ha aceptado y, si no, la deja como estaba.",
				"Neither Intel nor the kernel supports it. With the limit at %d °C, the card will start to slow down at about %d °C. Cefiro checks that it took the value and, if not, leaves the card as it was.", to.temp, to.temp-5)})
	}
	for i, f := range to.fans {
		if o := from.fans[i]; f.mode == o.mode && slices.Equal(f.curve, o.curve) {
			continue
		}
		switch f.mode {
		case full:
			p.Notice(plan.Notice{Code: "fan-full", Level: plan.Info, Title: i18n.T("El ventilador irá siempre al máximo", "The fan will always run at full speed"),
				Body: i18n.T("Es lo que mejor enfría y lo que más ruido hace, también con la tarjeta parada.", "It is what cools best and what makes most noise, also with the card idle.")})
		case manual:
			curveNotices(p, st, f.curve)
		}
		break // the rest follow the first
	}
	if n := target(keep); Brakes(g, profile) && (n == 0 || n > brake) {
		p.Notice(plan.Notice{Code: "brake-60", Level: plan.Info, Title: i18n.T("Esto no quita el freno de los 60 °C", "This does not remove the slowdown at 60 °C"),
			Body: i18n.F("Con la FWDATA que lleva tu tarjeta, la B50 puede caer a 400 MHz al llegar a unos 60 °C, según varios usuarios. Si le pides a Cefiro que la mantenga en unos %d °C, pasará menos tiempo ahí. Según cuentan varios dueños, solo deja de aparecer con la FWDATA «golden» 203.37.",
				"With the FWDATA your card has, the B50 may drop to 400 MHz at about 60 °C, according to several owners. Asking Cefiro to keep it at about %d °C makes it spend less time there. According to several owners, it only goes away with the \"golden\" FWDATA 203.37.", belowBrake)})
	}
	if !keep.AtBoot() {
		return // there is nothing to lose
	}
	p.Notice(plan.Notice{Code: "not-persistent", Level: plan.Info, Title: i18n.T("Los ajustes se pierden al reiniciar", "The settings are lost on reboot"),
		Body: i18n.T("La tarjeta no los guarda. Cefiro los recuerda, y el servicio de arranque los vuelve a poner cada vez si lo tienes instalado.", "The card does not store them. Cefiro remembers them, and the boot service sets them again each time if you have it installed.")})
}

// holdRow shows the temperature that Cefiro holds, when there was or will be one.
func holdRow(st *model.TuningState, to int) []plan.Change {
	from := st.Hold.Value
	if from == 0 && to == 0 {
		return nil
	}
	say := func(n int) i18n.Text {
		if n == 0 {
			return i18n.T("sin vigilar", "not watched")
		}
		return i18n.Same(fmt.Sprintf("%d °C", n))
	}
	c := plan.Change{Label: nameHold, Before: say(from), After: say(to), Effect: plan.Keep}
	if from != to {
		c.Effect, c.Note = plan.Neutral, i18n.T("Cefiro baja el consumo cuando hace falta para no pasar de ahí.", "Cefiro lowers the power when needed to stay under it.")
		if to == 0 {
			c.Note = i18n.T("La tarjeta vuelve a calentarse lo que pida el trabajo, hasta su propio límite.", "The card gets as hot as the work asks for again, up to its own limit.")
		}
	}
	return []plan.Change{c}
}

func holdNotices(p *plan.Plan, st *model.TuningState, want model.TuningConfig, to values, braked bool) {
	n := target(&want)
	if n == 0 || n == st.Hold.Value {
		return
	}
	p.Notice(plan.Notice{Code: "hold-running", Level: plan.Info, Title: i18n.T("Lo hace Cefiro mientras esté en marcha", "Cefiro does it while it is running"),
		Body: i18n.F("Con carga fuerte la tarjeta irá más lenta para no pasar de %d °C, y puede tardar unos minutos en asentarse. Si paras el contenedor, Cefiro devuelve antes el límite de consumo a %.0f W. La protección de la propia tarjeta sigue igual.",
			"Under heavy load the card will be slower to stay under %d °C, and it may take a few minutes to settle. If you stop the container, Cefiro first returns the power limit to %.0f W. The card's own protection stays as it is.", n, to.power)})
	if braked && n <= brake {
		p.Notice(plan.Notice{Code: "hold-brake", Level: plan.Info, Title: i18n.T("Por debajo del freno de los 60 °C", "Below the slowdown at 60 °C"),
			Body: i18n.T("Con tu FWDATA, la B50 puede caer a 400 MHz hacia los 60 °C, según varios usuarios. Así pasará menos tiempo ahí, pero al empezar un trabajo fuerte puede llegar, y nadie lo ha medido todavía. Si en Monitor ves que la frecuencia cae, baja también el consumo máximo.",
				"With your FWDATA the B50 may drop to 400 MHz at about 60 °C, according to several owners. This way it spends less time there, but it may get there when heavy work starts, and nobody has measured it yet. If Monitor shows the clock dropping, lower the maximum power too.")})
	}
	if braked && n > brake {
		p.Notice(plan.Notice{Code: "hold-useless", Level: plan.Warn, Title: i18n.T("La tarjeta se frenará antes", "The card will slow down first"),
			Body: i18n.F("Con tu FWDATA, la B50 puede caer a 400 MHz hacia los 60 °C, según varios usuarios: antes de llegar a %d °C.", "With your FWDATA the B50 may drop to 400 MHz at about 60 °C, according to several owners: before reaching %d °C.", n),
			Fix:  i18n.F("Elige %d °C o menos.", "Choose %d °C or less.", belowBrake)})
	}
	if st.TempLimit.Supported && to.temp > 0 && to.temp-5 <= n {
		p.Notice(plan.Notice{Code: "hold-useless", Level: plan.Warn, Title: i18n.T("La tarjeta se frenará antes", "The card will slow down first"),
			Body: i18n.F("Con su límite en %d °C, la propia tarjeta empieza a frenarse hacia los %d °C, así que Cefiro no llegará a actuar.", "With its limit at %d °C, the card itself starts to slow down at about %d °C, so Cefiro will never act.", to.temp, to.temp-5)})
	}
}

func curveNotices(p *plan.Plan, st *model.TuningState, c []model.FanPoint) {
	p.Raise(plan.RiskCaution)
	last := c[len(c)-1].Percent
	fixed := c[0].Percent == last
	if fixed {
		p.Notice(plan.Notice{Code: "fan-fixed", Level: plan.Warn, Ack: true,
			Title: i18n.F("El ventilador se quedará fijo al %d %%", "The fan will stay fixed at %d %%", last),
			Body:  i18n.F("Una velocidad fija no hace caso de la temperatura: si la tarjeta se calienta, el ventilador no acelera. A %d °C seguiría al %d %%.", "A fixed speed ignores temperature: if the card heats up, the fan does not speed up. At %d °C it would still be at %d %%.", hot, last),
			Fix:   i18n.T("Pon una curva que suba con la temperatura.", "Use a curve that rises with temperature.")})
	}
	if s := speedAt(c, hot); s < hotEnough {
		body := i18n.F("A %d °C tu curva pide el %d %%. La de fábrica de una B50 va por encima del 90 %% a esa temperatura.", "At %d °C your curve asks for %d %%. The factory one of a B50 is above 90 %% at that temperature.", hot, s)
		fix := i18n.F("Sube el último tramo hasta al menos el %d %% a %d °C.", "Raise the last stretch to at least %d %% at %d °C.", hotEnough, hot)
		title := i18n.T("La curva se queda corta en caliente", "The curve falls short when hot")
		if !st.Fan.GuardSupported {
			p.Block("fan-weak", title, join(body, i18n.T(" Tu tarjeta no ofrece la protección que pone el ventilador al máximo cerca del límite, así que nada lo compensaría.", " Your card does not offer the protection that sets the fan to full speed near the limit, so nothing would make up for it.")), fix)
			return
		}
		if !fixed {
			p.Notice(plan.Notice{Code: "fan-weak", Level: plan.Warn, Ack: true, Title: title, Body: body, Fix: fix})
		}
	}
	if st.Fan.GuardSupported {
		p.Notice(plan.Notice{Code: "fan-guard", Level: plan.Info, Title: i18n.T("La protección térmica sigue activa", "Thermal protection stays on"),
			Body: i18n.T("Cerca de la temperatura límite, la tarjeta pone el ventilador al máximo diga lo que diga tu curva.", "Near its temperature limit the card runs the fan at full speed whatever your curve says.")})
	}
}

// rows compares before and after, what stays the same included.
func rows(st *model.TuningState, from, to values) []plan.Change {
	out := []plan.Change{}
	row := func(label i18n.Text, before, after string, same bool, effect plan.Effect, note i18n.Text) {
		c := plan.Change{Label: label, Before: i18n.Same(before), After: i18n.Same(after), Effect: effect, Note: note}
		if same {
			c.After, c.Effect, c.Note = c.Before, plan.Keep, i18n.Text{}
		}
		out = append(out, c)
	}
	// more is a gain when it goes up; both ways have something to tell.
	more := func(label i18n.Text, before, after, tolerance float64, unit string, up, down i18n.Text) {
		effect, note := plan.Gain, up
		if after < before {
			effect, note = plan.Loss, down
		}
		row(label, fmt.Sprintf("%.0f %s", before, unit), fmt.Sprintf("%.0f %s", after, unit), after-before < tolerance && before-after < tolerance, effect, note)
	}
	if st.ClockMax.Supported {
		more(nameClockMax, float64(from.clocks[0].max), float64(to.clocks[0].max), clockStep, "MHz",
			i18n.T("Más velocidad punta, con más calor y consumo.", "More peak speed, with more heat and power."),
			i18n.T("Menos velocidad punta, a cambio de menos calor y consumo.", "Less peak speed, in exchange for less heat and power."))
		a, b := from.clocks[0].min, to.clocks[0].min
		var note i18n.Text
		if b < a {
			note = i18n.T("Puede gastar menos con cargas ligeras.", "It may use less power with light loads.")
			if b == to.clocks[0].max {
				note = i18n.T("No puede quedar por encima del máximo.", "It cannot stay above the maximum.")
			}
		} else {
			note = i18n.T("Responde antes con cargas ligeras y gasta algo más mientras trabaja.", "It responds sooner to light loads and uses somewhat more while it works.")
		}
		row(nameClockMin, fmt.Sprintf("%d MHz", a), fmt.Sprintf("%d MHz", b), abs(a-b) < clockStep, plan.Neutral, note)
	}
	if st.PowerCap.Supported {
		up := i18n.T("Más margen con carga fuerte.", "More headroom under heavy load.")
		if to.stockPower {
			up = i18n.T("El valor de fábrica. Si la tarjeta arrancó con uno menor, se queda en ese.", "The factory value. If the card booted with a lower one, it stays at that.")
		}
		more(namePower, from.power, to.power, 0.5, "W", up,
			i18n.T("Menos calor y ruido; con carga fuerte irá algo más lenta.", "Less heat and noise; somewhat slower under heavy load."))
	}
	if st.TempLimit.Supported {
		more(nameTemp, float64(from.temp), float64(to.temp), 1, "°C",
			i18n.T("Aguanta más antes de frenarse.", "It holds out longer before slowing down."),
			i18n.T("Se frena antes, para no calentarse tanto.", "It slows down sooner, to stay cooler."))
	}
	if st.PowerProfile.Supported {
		row(i18n.T("Perfil de energía", "Power profile"), "", "", from.profile == to.profile, plan.Neutral, i18n.Text{})
		c := &out[len(out)-1]
		c.Before, c.After = profileName(from.profile), profileName(to.profile)
	}
	if st.Fan.Supported {
		a, b := from.fans[0], to.fans[0]
		same := a.mode == b.mode && (a.mode != manual || slices.Equal(a.curve, b.curve))
		row(i18n.T("Ventilador", "Fan"), "", "", same, plan.Neutral, i18n.Text{})
		c := &out[len(out)-1]
		if c.Before, c.After = describe(a), describe(b); same {
			c.After = c.Before
		}
	}
	return out
}

func describe(f fan) i18n.Text {
	switch f.mode {
	case auto:
		return i18n.T("Automático", "Automatic")
	case full:
		return i18n.T("Siempre al máximo", "Always at maximum")
	case manual:
		var l []string
		for _, p := range f.curve {
			l = append(l, fmt.Sprintf("%d °C: %d %%", p.TempC, p.Percent))
		}
		return i18n.Same(strings.Join(l, ", "))
	}
	return i18n.T("desconocido", "unknown")
}

// Provision applies saved values at boot. What is already set is not written
// again, and what this kernel or firmware no longer offers does not prevent the
// rest: it is reported at the end.
func Provision(e *plan.Exec, g *model.GPU, want model.TuningConfig) error {
	h := e.Host
	if pci.Driver(h, g.BDF) != "xe" {
		return i18n.Err("No se han aplicado los ajustes de %s: la tarjeta no está en manos del driver xe.", "The settings of %s were not applied: the card is not bound to the xe driver.", g.BDF)
	}
	// Right after loading, the driver may still be publishing its files.
	_ = e.Wait(provisionWait, "the driver's files", func() bool { return h.Exists(freq(g.BDF, 0, "max_freq")) })
	if g.Device == "e222" {
		if fresh := pci.Read(h, g.BDF); fresh.TDPWatts > g.TDPWatts {
			g = fresh
		}
	}
	st := State(h, g, nil, nil, nil)
	want.HoldTemp = nil // that is for whoever stays running
	want.FanMode = fanMode(want)
	var errs []error
	for _, m := range unsupported(st, want) {
		errs = append(errs, &i18n.Error{Text: i18n.T(m.title.ES+". "+m.reason.ES, m.title.EN+". "+m.reason.EN)})
	}
	// The lowest power of this FWDATA is not known here; it was when it was saved.
	st.PowerCap.Min = 1
	for _, f := range []struct {
		only model.TuningConfig
		drop func()
	}{
		{model.TuningConfig{ClockMin: want.ClockMin}, func() { want.ClockMin = nil }},
		{model.TuningConfig{ClockMax: want.ClockMax}, func() { want.ClockMax = nil }},
		{model.TuningConfig{PowerCap: want.PowerCap}, func() { want.PowerCap = nil }},
		{model.TuningConfig{TempLimit: want.TempLimit}, func() { want.TempLimit = nil }},
		{model.TuningConfig{PowerProfile: want.PowerProfile}, func() { want.PowerProfile = "" }},
		{model.TuningConfig{FanMode: want.FanMode, FanCurve: want.FanCurve}, func() { want.FanMode = "" }},
	} {
		if err := check(st, f.only); err != nil {
			errs = append(errs, err)
			f.drop()
		}
	}
	now := read(h, g)
	for _, c := range diff(h, g, now, resolve(h, g, st, now, want, false)) {
		// A weak manual curve is safe only while the driver guard is active.
		if want.FanMode == "manual" && len(want.FanCurve) > 0 && speedAt(want.FanCurve, hot) < hotEnough &&
			len(c.writes) > 0 && strings.Contains(c.writes[0].path, "/pwm") && host.ReadIntOr(h, guardFile(g.BDF), 0) != 1 {
			errs = append(errs, i18n.Err("No se ha aplicado la curva del ventilador porque la protección térmica no está activa.", "The fan curve was skipped because thermal protection is not active."))
			continue
		}
		e.Log("%s: %s", g.BDF, c.title.EN)
		if err := c.apply(e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

var provisionWait = 10 * time.Second
