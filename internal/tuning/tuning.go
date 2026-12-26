// Package tuning adjusts clocks, power, fan curve and temperature limit, within
// what the card's firmware and the running kernel accept.
package tuning

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
)

// driverMinClock is what xe sets as the minimum when it loads, to get around a
// problem that Intel has not described in public (workaround 14022085890).
const driverMinClock = 1200

// stockTempLimit is the default of every FWDATA that has a limit. It is also
// what the unofficial patch answers when it cannot read it.
const stockTempLimit = 100

const b50 = "e212"

// noRange reports whether the card's FWDATA is known to lack the temperature and
// power ranges. In the B50 those are the ones that brake at 60 °C.
func noRange(p *model.Profile) bool { return p != nil && p.LimitsKnown && p.TempMax == 0 }

// Brakes reports whether the card is one of those that slow down at 60 °C.
func Brakes(g *model.GPU, p *model.Profile) bool { return g.Device == b50 && noRange(p) }

// State reads the current values and the ranges allowed. profile is the card's
// FWDATA profile when known (it brings the declared temperature and power
// ranges), or nil. x is who holds its temperature, nil for nobody.
func State(h host.Host, g *model.GPU, profile *model.Profile, saved *config.Card, x *Holder) *model.TuningState {
	t := &model.TuningState{Drift: []i18n.Text{}}
	t.Fan.Points, t.PowerProfile.Options = []model.FanPoint{}, []string{}
	if saved != nil {
		t.Desired = saved.Tuning
	}
	if d := pci.Driver(h, g.BDF); d != "xe" {
		t.Reason = i18n.F("Los ajustes los hace el driver xe y ahora la tarjeta la lleva «%s». Si la usa una máquina virtual, ajústala desde dentro.",
			"The xe driver makes these adjustments, and the card is now bound to \"%s\". If a virtual machine uses it, adjust it from inside.", d)
		if d == "" {
			t.Reason = i18n.T("Los ajustes los hace el driver xe y ahora ningún driver lleva la tarjeta.",
				"The xe driver makes these adjustments, and no driver holds the card now.")
		}
		return t
	}
	now := read(h, g)
	x.hide(g.BDF, &now)
	t.ClockMin, t.ClockMax = clocks(h, g, now)
	boot := 0.0
	if saved != nil {
		boot = saved.BootPower
	}
	t.PowerCap = powerCap(h, g, now, profile, boot)
	t.TempLimit = tempLimit(g, now, profile)
	t.PowerProfile = powerProfile(now)
	t.Fan = fanState(h, now)
	t.Hold = holdState(now, t.PowerCap)
	// One that the catalogue does not know yet may slow down too, going by its VFs.
	unknown := g.Device == b50 && (profile == nil || !profile.LimitsKnown) && (g.HWTotalVFs == 2 || g.HWTotalVFs == 12)
	if Brakes(g, profile) || unknown {
		t.Hold.Advised = belowBrake
	}
	if t.Hold.Supported && x != nil {
		t.Hold.Value = target(t.Desired)
		t.Hold.Failing = t.Hold.Value > 0 && x.failing(g.BDF)
	}
	t.Available = t.ClockMax.Supported || t.PowerCap.Supported
	if !t.Available {
		t.Reason = i18n.T("El driver xe no publica ningún ajuste de esta tarjeta. Pasa cuando arranca en modo de recuperación por un firmware dañado: mira el diagnóstico.",
			"The xe driver offers no adjustments for this card. This happens when it starts in recovery mode because of damaged firmware: see the diagnosis.")
	}
	if t.Desired != nil && t.Available {
		t.Drift = drift(t, *t.Desired)
		switch n := target(t.Desired); {
		case n == 0:
		case x == nil:
			t.Drift = append(t.Drift, i18n.F("Temperatura: pediste no pasar de %d °C, pero Cefiro está en modo de solo mirar y no la vigila. Quita CEFIRO_GPU_MANAGER_READONLY para que lo haga.",
				"Temperature: you asked to stay under %d °C, but Cefiro is in look-only mode and does not watch it. Remove CEFIRO_GPU_MANAGER_READONLY to have it do so.", n))
		case !t.Hold.Supported:
			t.Drift = append(t.Drift, i18n.F("Temperatura: pediste no pasar de %d °C y ahora Cefiro no puede vigilarla.", "Temperature: you asked to stay under %d °C and Cefiro cannot watch it now.", n))
		case t.Hold.Failing:
			t.Drift = append(t.Drift, i18n.F("Temperatura: Cefiro no consigue bajar el consumo de la tarjeta, así que no puede mantener los %d °C.", "Temperature: Cefiro cannot lower the power of the card, so it cannot hold %d °C.", n))
		}
	}
	return t
}

func clocks(h host.Host, g *model.GPU, now values) (lo, hi model.Range) {
	bottom, top := host.ReadIntOr(h, freq(g.BDF, 0, "rpn_freq"), 0), host.ReadIntOr(h, freq(g.BDF, 0, "rp0_freq"), 0)
	if bottom <= 0 || top < bottom || now.clocks[0].max == 0 {
		r := i18n.T("El driver no publica los relojes de esta tarjeta.", "The driver does not show the clocks of this card.")
		return model.Range{Reason: r}, model.Range{Reason: r}
	}
	r := model.Range{Supported: true, Min: float64(bottom), Max: float64(top), Step: 50}
	lo, hi = r, r
	lo.Value, lo.Default = float64(now.clocks[0].min), min(driverMinClock, r.Max)
	lo.Reason = i18n.F("Es el reloj que mantiene mientras trabaja; en reposo se apaga igual. El driver lo deja en %d MHz para esquivar un fallo que Intel no ha explicado en público. Bajarlo es cosa tuya: un usuario con una B60 mide menos consumo, pero si notas cuelgues, vuelve a %[1]d.",
		"This is the clock it keeps while working; at rest it switches off anyway. The driver leaves it at %d MHz to avoid a problem that Intel has not explained in public. Lowering it is up to you: one B60 owner measures less power, but if you see hangs, go back to %[1]d.", int(lo.Default))
	hi.Value, hi.Default = float64(now.clocks[0].max), r.Max
	hi.Reason = i18n.T("Bajarlo quita calor, ruido y consumo a cambio de velocidad. Se puede ajustar con cualquier firmware: no hay ninguno que «desbloquee» los relojes.",
		"Lowering it cuts heat, noise and power in exchange for speed. It works with any firmware: none of them \"unlocks\" the clocks.")
	if g.Device == b50 {
		hi.Reason = i18n.T("Bajarlo quita calor, ruido y consumo a cambio de velocidad. Se puede ajustar con cualquier firmware: la FWDATA «golden» (la versión poco común de los datos de la placa) no desbloquea los relojes. Lo que trae son 24 particiones y, según cuentan varios dueños, que la tarjeta deje de frenarse a 60 °C.",
			"Lowering it cuts heat, noise and power in exchange for speed. It works with any firmware: the \"golden\" FWDATA (the rare version of the board data) does not unlock the clocks. What it brings is 24 partitions and, as several owners tell, a card that no longer slows down at 60 °C.")
	}
	return lo, hi
}

// powerCap is the power limit and where it may go. boot is the one that the card is
// known to have booted with, or 0.
func powerCap(h host.Host, g *model.GPU, now values, p *model.Profile, boot float64) model.Range {
	file := powerFile(h, now.hwmon)
	if _, enough := platform.Kernel(h, 6, 17); file == "" && !enough {
		return model.Range{Reason: i18n.T("Tu kernel no publica el límite de consumo de esta tarjeta: llegó con Linux 6.17.", "Your kernel does not show the power limit of this card: it came with Linux 6.17.")}
	}
	if file == "" {
		return model.Range{Reason: i18n.T("La tarjeta no publica su límite de potencia. Suele ser porque su programa interno (FW code) es antiguo: actualizarlo lo arregla, y no hace falta ninguna FWDATA especial.",
			"The card does not show its power limit. This is usually because its internal program (FW code) is old: updating it solves it, and no special FWDATA is needed.")}
	}
	tdp := float64(g.TDPWatts)
	if now.power <= 0 || tdp > 0 && now.power > 3*tdp {
		// Without the limits of the boot, xe reads eight times too much and writes eight
		// times too little.
		return model.Range{Value: now.power, Reason: i18n.F("El driver dice que el límite es de %.0f W, y eso no puede ser: al arrancar no pudo leer el de fábrica. Es un fallo de xe, y cambiarlo así podría dejar la tarjeta casi sin potencia, así que Cefiro no lo toca. Reinicia el equipo; si sigue igual, actualiza el kernel: está corregido en 6.18.69, 7.3.9 y 7.4.",
			"The driver says that the limit is %.0f W, which cannot be: at boot it could not read the factory one. It is a bug in xe, and changing it like this could leave the card with hardly any power, so Cefiro does not touch it. Reboot the machine; if it stays the same, update the kernel: it is fixed in 6.18.69, 7.3.9 and 7.4.", now.power)}
	}
	r := model.Range{Supported: true, Value: now.power, Step: 1, Min: math.Ceil(tdp / 2)}
	r.Default = tdp
	if p != nil && p.LimitsKnown && p.PowerMaxW > 0 {
		r.Min, r.Default = math.Ceil(p.PowerMinW), min(tdp, p.PowerMaxW)
	}
	r.Min = max(1, r.Min)
	// The driver keeps the value of the boot as a ceiling, but only 7.5 tells it, and
	// only next to a "cap": power1_max is the limit itself, whatever it is now.
	var top int64
	if strings.HasSuffix(file, "_cap") {
		top = host.ReadIntOr(h, file+"_max", 0)
	}
	if top > 0 {
		r.Default = float64(top) / 1e6
	} else {
		r.Default = max(r.Default, now.power, boot)
	}
	r.Max = r.Default
	r.Min = min(r.Min, r.Max)
	r.Reason = i18n.T("Solo se puede bajar: el driver recorta en silencio todo lo que pase del valor de arranque. Menos vatios es menos calor y ruido, y algo menos de velocidad con carga fuerte.",
		"It can only be lowered: the driver silently trims anything above the value at boot. Fewer watts mean less heat and noise, and somewhat less speed under heavy load.")
	if g.Device == b50 {
		r.Reason = i18n.F("Solo se puede bajar: el driver recorta en silencio todo lo que pase de %.0f W. La B50 no tiene conector de alimentación y lo toma todo de la ranura; aunque la FWDATA «golden» declare hasta 84 W, eso es más de lo que una ranura debe dar y Cefiro no lo ofrece.",
			"It can only be lowered: the driver silently trims anything above %.0f W. The B50 has no power connector and takes everything from the slot; the \"golden\" FWDATA declares up to 84 W, but that is more than a slot is meant to give and Cefiro does not offer it.", r.Max)
	}
	return r
}

func tempLimit(g *model.GPU, now values, p *model.Profile) model.Range {
	missing, version := i18n.Text{}, "" // what the firmware lacks, or that it lacks nothing
	if p != nil && p.Version != "" {
		version = " (" + p.Version + ")"
	}
	switch {
	case noRange(p) && g.Device == b50:
		missing = i18n.F(" La FWDATA de tu tarjeta%s, la parte del firmware con los límites de la placa, no declara ningún rango de temperatura: en la B50 solo lo hace la «golden» 203.37. Según cuentan varios dueños, con ella tampoco aparece el freno de los 60 °C.",
			" The FWDATA of your card%s, the part of the firmware with the limits of the board, declares no temperature range: on the B50 only the \"golden\" 203.37 does. According to several owners, the slowdown at 60 °C does not appear with it either.", version)
	case noRange(p):
		missing = i18n.F(" La FWDATA de tu tarjeta%s, la parte del firmware con los límites de la placa, no declara ningún rango de temperatura, y no se conoce otra para ella que lo haga.",
			" The FWDATA of your card%s, the part of the firmware with the limits of the board, declares no temperature range, and none is known for it that does.", version)
	case p != nil && !p.LimitsKnown:
		missing = i18n.F(" No se sabe qué rango de temperatura admite la FWDATA de tu tarjeta%s, la parte del firmware con los límites de la placa: no está en el catálogo de Cefiro, o hay varias con esa versión que no coinciden.",
			" The temperature range of your card's FWDATA%s, the part of the firmware with the limits of the board, is not known: it is not in Cefiro's catalogue, or there are several with that version that disagree.", version)
	case p != nil:
		missing = i18n.F(" Por el lado del firmware no falta nada: la FWDATA de tu tarjeta declara de %d a %d °C.",
			" Nothing is missing on the firmware side: the FWDATA of your card declares %d to %d °C.", p.TempMin, p.TempMax)
	}
	if now.temp == 0 {
		r := i18n.T("Ningún kernel oficial permite cambiarlo, tampoco el 7.5. Hace falta un driver xe con un parche no oficial, que Cefiro no instala.",
			"No official kernel allows changing it, not even 7.5. It takes an xe driver with an unofficial patch, which Cefiro does not install.")
		return model.Range{Reason: join(r, missing)}
	}
	if noRange(p) {
		r := i18n.T("Tu kernel lleva el parche no oficial que hace falta, pero no basta: la tarjeta ignora lo que se le pida.",
			"Your kernel has the unofficial patch that this needs, but that is not enough: the card ignores the request.")
		return model.Range{Reason: join(r, missing)}
	}
	r := model.Range{Supported: true, Value: float64(now.temp), Min: 60, Max: stockTempLimit, Default: stockTempLimit, Step: 1}
	if p != nil && p.LimitsKnown {
		r.Min, r.Max = float64(p.TempMin), float64(p.TempMax)
		r.Default = min(r.Default, r.Max)
		missing = i18n.Text{}
	}
	r.Reason = i18n.T("Usa un parche no oficial del kernel, que dice que todo va bien aunque la tarjeta se niegue. Por eso Cefiro lee el valor después de escribirlo. La tarjeta empieza a frenarse unos 5 °C antes del límite.",
		"It uses an unofficial kernel patch, which reports success even when the card refuses. That is why Cefiro reads the value back after writing it. The card starts to slow down some 5 °C before the limit.")
	r.Reason = join(r.Reason, missing)
	return r
}

// holdState tells whether Cefiro can keep the temperature down by itself: it takes
// a sensor to go by and a power limit to move.
func holdState(now values, power model.Range) model.Hold {
	s := model.Hold{Min: holdMin, Max: holdMax, Advised: holdAdvised}
	switch {
	case !power.Supported:
		s.Reason = i18n.T("Para bajar la temperatura, Cefiro baja el consumo, y ese límite ahora no se puede ajustar.",
			"To bring the temperature down Cefiro lowers the power, and that limit cannot be adjusted now.")
	case !now.sensor:
		s.Reason = i18n.T("Este kernel no enseña la temperatura de la tarjeta, así que no hay nada por lo que guiarse.",
			"This kernel does not show the temperature of the card, so there is nothing to go by.")
	default:
		s.Supported = true
		s.Reason = i18n.F("Cefiro mira la temperatura de la GPU, no la de la memoria, cada pocos segundos mientras la tarjeta trabaja y, si pasa del valor que elijas, baja el consumo hasta que se queda ahí, nunca por debajo de %.0f W. Cuando se enfría, lo devuelve. Al empezar un trabajo fuerte puede pasarse varios grados durante unos minutos.",
			"Cefiro looks at the temperature of the GPU, not of the memory, every few seconds while the card works and, if it goes above the value you choose, lowers the power until it stays there, never below %.0f W. When it cools down, it gives the power back. When heavy work starts it may go several degrees over for a few minutes.", power.Min)
	}
	return s
}

func powerProfile(now values) model.PowerProfile {
	if now.profile == "" {
		return model.PowerProfile{Options: []string{}, Reason: i18n.T("Este kernel no lo ofrece: llegó con Linux 6.18. Basta con actualizar el kernel; el firmware no influye.",
			"This kernel does not offer it: it came with Linux 6.18. Updating the kernel is enough; the firmware makes no difference.")}
	}
	return model.PowerProfile{Supported: true, Value: now.profile, Options: now.profiles, Reason: i18n.T("«base» es el de fábrica. «power_saving» sube el reloj con más calma: gasta menos con cargas ligeras y puede tardar un poco más en responder.",
		"\"base\" is the default. \"power_saving\" raises the clock more slowly: it uses less with light loads and may take slightly longer to respond.")}
}

// modifiedFan reports whether the fan control, if any, is the one that a patch brings
// to kernels before 7.5: it takes the curve in another way.
func modifiedFan(h host.Host) bool { _, ok := platform.Kernel(h, 7, 5); return !ok && foreign(h) }

func fanState(h host.Host, now values) model.FanState {
	n := 1
	if len(now.fans) > 0 {
		n = now.fans[0].n
	}
	f := model.FanState{Points: []model.FanPoint{}, MaxRPM: int(host.ReadIntOr(h, fmt.Sprintf("%s/fan%d_max", now.hwmon, n), 0)), GuardSupported: now.guard != "", Guard: now.guard == "1"}
	if len(now.fans) == 0 {
		f.Reason = i18n.T("Este kernel no deja controlar el ventilador: llega con Linux 7.5, y solo si el firmware de la tarjeta permite leer su tabla de fábrica. Ninguna FWDATA lo añade. Mientras tanto decide la propia tarjeta.",
			"This kernel does not allow controlling the fan: that comes with Linux 7.5, and only if the card's firmware lets its factory table be read. No FWDATA adds it. Meanwhile the card itself decides.")
		return f
	}
	if modifiedFan(h) {
		f.Reason = i18n.T("Llevas un driver xe modificado que controla el ventilador de otra manera que Linux 7.5, y Cefiro no lo usa para no darte por buena una curva que la tarjeta no sigue. Ajústalo con el programa que lo instaló.",
			"You have a modified xe driver that controls the fan in a different way from Linux 7.5, and Cefiro does not use it, so as not to tell you that a curve is in force when the card is not following it. Adjust it with the program that installed it.")
		return f
	}
	f.Supported, f.Mode, f.Points = true, now.fans[0].mode, append(f.Points, now.fans[0].curve...)
	f.Reason = i18n.T("El firmware sigue la curva con la temperatura que él ve. Si ese sensor se queda congelado, como pasa a veces en reposo, el ventilador se queda con él.",
		"The firmware follows the curve with the temperature it sees. If that sensor freezes, as sometimes happens at rest, the fan stays with it.")
	return f
}

// The names that the page gives to the settings.
var (
	nameClockMin = i18n.T("Frecuencia mínima", "Minimum clock")
	nameClockMax = i18n.T("Frecuencia máxima", "Maximum clock")
	namePower    = i18n.T("Consumo máximo", "Maximum power")
	nameTemp     = i18n.T("Límite de la propia tarjeta", "The card's own limit")
	nameHold     = i18n.T("Temperatura que no debe pasar", "Temperature to stay under")
)

func unit(name i18n.Text, u string) i18n.Text { return join(name, i18n.Same(" ("+u+")")) }

// profileName is what the page calls a power profile.
func profileName(p string) i18n.Text {
	switch p {
	case "base":
		return i18n.Same("Normal")
	case "power_saving":
		return i18n.T("Ahorro", "Saving")
	}
	return i18n.Same(p)
}

// drift lists what differs from what the person asked for.
func drift(t *model.TuningState, want model.TuningConfig) []i18n.Text {
	out := []i18n.Text{}
	number := func(r model.Range, want *int, tolerance float64, name i18n.Text) {
		if want == nil {
			return
		}
		if !r.Supported {
			out = append(out, join(name, i18n.F(": pediste %d y ahora no se puede ajustar.", ": you asked for %d and it cannot be adjusted now.", *want)))
		} else if math.Abs(r.Value-float64(*want)) > tolerance {
			out = append(out, join(name, i18n.F(": pediste %d y está en %.0f.", ": you asked for %d and it is at %.0f.", *want, r.Value)))
		}
	}
	number(t.ClockMin, want.ClockMin, clockStep, unit(nameClockMin, "MHz"))
	number(t.ClockMax, want.ClockMax, clockStep, unit(nameClockMax, "MHz"))
	number(t.PowerCap, want.PowerCap, 1, unit(namePower, "W"))
	number(t.TempLimit, want.TempLimit, 0, unit(nameTemp, "°C"))
	if want.PowerProfile != "" && want.PowerProfile != t.PowerProfile.Value {
		p := profileName(want.PowerProfile)
		out = append(out, i18n.T("Perfil de energía: pediste «"+p.ES+"» y no está puesto.", "Power profile: you asked for \""+p.EN+"\" and it is not set."))
	}
	if mode := fanMode(want); mode != "" && (mode != t.Fan.Mode || mode == manual && !slices.Equal(want.FanCurve, t.Fan.Points)) {
		out = append(out, i18n.T("Ventilador: la tarjeta no sigue lo que pediste.", "Fan: the card is not following what you asked for."))
	}
	return out
}

func join(a, b i18n.Text) i18n.Text { return i18n.T(a.ES+b.ES, a.EN+b.EN) }
