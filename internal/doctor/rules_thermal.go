package doctor

import (
	"fmt"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/telemetry"
)

// limits used when the kernel does not publish the card's own.
var limits = map[string]float64{"pkg": 100, "vram": 95}

func thermalTemp(e *env, g *model.GPU) []model.Check {
	s := e.sample(g)
	if s == nil {
		return nil
	}
	var hot, over, all []string
	for _, t := range s.Temps {
		lim := t.CritC
		if lim == 0 {
			lim = limits[t.Key]
		}
		if t.Stale || lim == 0 || t.C <= 0 {
			continue
		}
		l := fmt.Sprintf("%s: %.0f / %.0f °C", t.Key, t.C, lim)
		all = append(all, l)
		if t.C >= lim {
			over = append(over, l)
		} else if t.C >= lim-5 {
			hot = append(hot, l)
		}
	}
	c := model.Check{ID: "thermal.temp", Area: "thermal", Evidence: strings.Join(append(over, hot...), "\n"),
		Fix: T("Mejora la entrada de aire de la caja, limpia el disipador y comprueba que el ventilador gira. En la página Rendimiento puedes además bajar el consumo máximo o pedir a Cefiro que no la deje pasar de una temperatura.",
			"Improve the airflow of the case, clean the heatsink and check that the fan spins. On the Performance page you can also lower the maximum power, or ask Cefiro to keep it under a temperature.")}
	switch {
	case len(all) == 0:
		return nil
	case len(over) > 0:
		c.Status, c.Page = fail, "tuning"
		c.Title = T("La tarjeta ha llegado a su temperatura límite", "The card has reached its temperature limit")
		c.Detail = T("Para protegerse baja mucho el rendimiento, y si sigue subiendo se apaga.", "To protect itself it cuts performance sharply, and if it keeps rising it shuts down.")
	case len(hot) > 0:
		c.Status, c.Page = warn, "tuning"
		c.Title = T("La tarjeta está muy cerca de su temperatura límite", "The card is very close to its temperature limit")
		c.Detail = T("Si pasa de ahí, bajará el rendimiento para protegerse.", "Beyond that point it will cut performance to protect itself.")
	case s.Hot:
		c.Status, c.Page = warn, "tuning"
		t, _ := temp(s, "pkg")
		c.Evidence = fmt.Sprintf("pkg: %.0f °C", t.C)
		c.Title = T("La GPU pasa de la temperatura que pusiste como aviso", "The GPU is above the temperature you set as a warning")
		c.Detail = T("Todavía le queda margen hasta el límite de la tarjeta, así que no corre peligro. El aviso se cambia en «Historial y ajustes».", "There is still room up to the card's own limit, so it is not in danger. The warning is changed in \"History and settings\".")
	default:
		return one(model.Check{ID: "thermal.temp", Area: "thermal", Status: ok, Title: T("Temperaturas dentro de lo normal", "Temperatures within the normal range"), Evidence: all[0]})
	}
	return one(c)
}

func temp(s *model.Sample, key string) (model.Temp, bool) {
	for _, t := range s.Temps {
		if t.Key == key {
			return t, true
		}
	}
	return model.Temp{}, false
}

// thermalThrottle finds the slowdown of the B50 with the public FWDATA. The card
// reports no reason for it, and temp2_max reads 60 with any firmware: neither
// proves anything.
func thermalThrottle(e *env, g *model.GPU) []model.Check {
	if g.Device != "e212" {
		return nil
	}
	c := model.Check{ID: "thermal.throttle", Area: "thermal", Page: "tuning"}
	if s := e.sample(g); s != nil {
		t, found := temp(s, "pkg")
		for _, gt := range s.GTs {
			silent := !slices.ContainsFunc(gt.Throttle, func(r string) bool { return r != "none" && r != "" && r != telemetry.FW60C })
			slowed := slices.Contains(gt.Throttle, telemetry.FW60C)
			if slowed || gt.N == 0 && found && !t.Stale && t.C >= 58 && t.C < 68 && gt.ActMHz > 0 && gt.ActMHz <= 450 && gt.ReqMHz >= 1000 && silent {
				c.Status = warn
				c.Evidence = fmt.Sprintf("%.0f °C, %d MHz (%d MHz requested), throttle: none", t.C, gt.ActMHz, gt.ReqMHz)
				c.Title = T("La tarjeta se está frenando a 60 °C", "The card is slowing down at 60 °C")
			}
		}
	}
	f := e.in.Firmware[g.BDF]
	golden := g.HWTotalVFs == 24 || f != nil && f.Profile != nil && f.Profile.TempMax >= 90
	public := intelB50(g) && (g.HWTotalVFs == 2 || g.HWTotalVFs == 12)
	switch {
	case c.Status == warn:
	case golden:
		return passed("thermal.throttle", "thermal", T("Tu firmware no frena la tarjeta a 60 °C", "Your firmware does not slow the card down at 60 °C"))
	case public:
		c.Status = info
		c.Title = T("Con carga sostenida, la tarjeta puede frenarse a 60 °C", "Under sustained load, the card may slow down at 60 °C")
	default:
		return nil
	}
	c.Detail = T("Varios usuarios de la B50 con el firmware público ven que, al llegar a unos 60 °C, baja de unos 2300 a 400 MHz y rinde menos de la mitad, sin que la tarjeta diga por qué. A otros no les ocurre. Intel no ha publicado un arreglo.", "Several B50 users with the public firmware see that, on reaching about 60 °C, it drops from about 2300 to 400 MHz and performs at less than half, without the card saying why. Others do not see it. Intel has not published a fix.")
	c.Fix = T("Lo que ha funcionado: mantenerla por debajo de 58 °C con más aire. En la página Rendimiento puedes pedirle a Cefiro que la mantenga en unos 56 °C, y se deshace al momento. Con el firmware de 24 particiones no se ha visto ese freno, pero no tiene soporte de Intel.",
		"What has worked: keeping it below 58 °C with more airflow. On the Performance page you can ask Cefiro to keep it at about 56 °C, and it can be undone at once. With the 24 partition firmware that slowdown has not been seen, but Intel does not support it.")
	return one(c)
}

// resting reports whether the GPU is doing nothing.
func resting(s *model.Sample) bool {
	return len(s.GTs) > 0 && !slices.ContainsFunc(s.GTs, func(t model.GT) bool { return t.ActMHz > 0 })
}

// highIdle is what a card should never draw while resting: with everything off a
// B50 stays around 20 W, and a B70 under 10.
const highIdle = 25

func thermalIdle(e *env, g *model.GPU) []model.Check {
	s := e.sample(g)
	if s == nil || s.Power.Card == nil || !resting(s) {
		return nil
	}
	w := *s.Power.Card
	c := model.Check{ID: "thermal.idle", Area: "thermal", Evidence: fmt.Sprintf("%.0f W, 0 MHz", w)}
	if w <= highIdle {
		c.Status, c.Title = ok, T("Consumo en reposo normal", "Normal idle power")
		return one(c)
	}
	if !telemetry.Latched(s) {
		return nil // it may still be the end of a load
	}
	c.Status = warn
	c.Title = F("La tarjeta gasta %.0f W sin hacer nada", "The card draws %.0f W doing nothing", w)
	c.Detail = T("Lo normal en reposo son unos 5 a 20 W. Es un fallo conocido del firmware, sobre todo en la B60 y la B70: a veces se queda a medio dormir, con el ventilador alto y la temperatura congelada, hasta que recibe trabajo. También gasta más si tiene un modelo de IA cargado en la VRAM.", "Around 5 to 20 W is normal when idle. It is a known firmware bug, mostly on the B60 and B70: sometimes it stays half asleep, with the fan up and the temperature frozen, until it is given work. It also draws more with an AI model loaded in VRAM.")
	fix := []i18n.Text{T("Pulsa «Refrescar sensores» en la página Monitor: la despierta un instante y suele bastar.", "Press \"Refresh sensors\" on the Monitor page: it wakes it for a moment and is usually enough.")}
	if g.ASPM == "off" || g.ASPM == "L0s" {
		fix = append(fix, T("En tu equipo influye además que ASPM, el ahorro de energía de la ranura, está desactivado en la BIOS.", "On your machine it also matters that ASPM, the slot's power saving, is off in the BIOS."))
	}
	c.Fix = join(append(fix, T("En Historial y ajustes, deja «Lectura de sensores» en «Inteligente»: leerlos sin parar puede provocarlo.", "In History and settings, leave \"Sensor readings\" on \"Smart\": reading them constantly can cause it.")), " ")
	return one(c)
}

func thermalSensor(e *env, g *model.GPU) []model.Check {
	s := e.sample(g)
	if s == nil {
		return nil
	}
	t, found := temp(s, "pkg")
	if !found || !t.Stale {
		return nil
	}
	return one(model.Check{ID: "thermal.sensor", Area: "thermal", Status: info, Evidence: fmt.Sprintf("pkg: %.0f °C", t.C),
		Title:  T("La temperatura de la GPU no es de ahora", "The GPU temperature is not current"),
		Detail: T("Cuando la tarjeta descansa, su sensor principal se queda con el último valor, a veces durante horas. El ventilador se guía por ese mismo valor, así que puede sonar más de lo necesario. No es una avería.", "While the card rests, its main sensor keeps the last value, sometimes for hours. The fan follows that same value, so it may be louder than needed. It is not a fault."),
		Fix:    T("Si quieres el valor real, pulsa «Refrescar sensores» en la página Monitor.", "If you want the real value, press \"Refresh sensors\" on the Monitor page.")})
}

func thermalASPM(e *env, g *model.GPU) []model.Check {
	switch {
	case g.Upstream == "" || g.ASPM == "":
		return nil
	case strings.Contains(g.ASPM, "L1"):
		return one(model.Check{ID: "thermal.aspm", Area: "thermal", Status: ok, Title: T("El ahorro de energía de la ranura está activo", "The slot's power saving is on"), Evidence: "ASPM " + g.ASPM})
	}
	return one(model.Check{ID: "thermal.aspm", Area: "thermal", Status: info, Evidence: "ASPM " + g.ASPM,
		Title:  T("El ahorro de energía de la ranura está apagado", "The slot's power saving is off"),
		Detail: T("Se llama ASPM. Sin él la tarjeta gasta en reposo unos 10 a 20 W más, según las mediciones de varios usuarios. Por otro lado, a algunos les dio estabilidad tenerlo apagado.", "It is called ASPM. Without it the card draws some 10 to 20 W more when idle, according to several users' measurements. On the other hand, a few found their system more stable with it off."),
		Fix:    T("Si quieres ahorrar, activa «ASPM L1» para esa ranura en la BIOS. Si después notas cuelgues o cortes, vuelve a apagarlo.", "If you want to save power, turn on \"ASPM L1\" for that slot in the BIOS. If you then notice hangs or dropouts, turn it off again.")})
}

func thermalAwake(e *env, g *model.GPU) []model.Check {
	if g.Driver != "xe" || g.PowerControl == "" || g.NumVFs > 0 {
		return nil // with VFs the driver keeps the card awake anyway
	}
	if g.PowerControl != "on" {
		return passed("thermal.awake", "thermal", T("La tarjeta puede dormirse cuando nadie la usa", "The card may go to sleep when nobody uses it"))
	}
	return one(model.Check{ID: "thermal.awake", Area: "thermal", Status: info, Evidence: "power/control: on",
		Title:  T("La tarjeta tiene prohibido dormirse", "The card is not allowed to sleep"),
		Detail: T("Algo ha fijado su gestión de energía en «on». Puede ser a propósito: evita errores al despertar en algunos equipos, y en la B70 hasta reduce el consumo. Si no lo pusiste tú, solo gasta de más.", "Something set its power management to \"on\". It may be on purpose: it avoids wake-up errors on some machines, and on the B70 it even lowers consumption. If you did not set it, it only wastes power."),
		Fix:    T("Para dejarla dormir hasta el próximo reinicio: «echo auto > /sys/bus/pci/devices/"+g.BDF+"/power/control».", "To let it sleep until the next restart: \"echo auto > /sys/bus/pci/devices/"+g.BDF+"/power/control\".")})
}

func thermalTuning(e *env, g *model.GPU) []model.Check {
	t := e.in.Tuning[g.BDF]
	switch {
	case t == nil || !t.Available || t.Desired == nil:
		return nil
	case len(t.Drift) == 0:
		return passed("thermal.tuning", "thermal", T("Los ajustes de la tarjeta son los que guardaste", "The card's settings are the ones you saved"))
	}
	// The temperature is Cefiro's own work: it is not lost on restart, and applying it
	// again changes nothing.
	unheld := t.Desired.HoldTemp != nil && (t.Hold.Value == 0 || t.Hold.Failing)
	c := model.Check{ID: "thermal.tuning", Area: "thermal", Status: warn, Page: "tuning", Detail: join(t.Drift, " ")}
	if unheld && len(t.Drift) == 1 {
		c.Title = T("Cefiro no mantiene la temperatura que pediste", "Cefiro is not keeping the temperature you asked for")
		c.Fix = T("Mira en la página Rendimiento, en «Temperatura», si falta algo. Si no falta nada, reinicia el host y repite el diagnóstico.", "See on the Performance page, under \"Temperature\", whether something is missing. If nothing is, restart the host and run the diagnosis again.")
	} else {
		c.Title = T("Los ajustes de la tarjeta no son los que guardaste", "The card's settings are not the ones you saved")
		c.Detail = join([]i18n.Text{c.Detail, T("Se pierden al reiniciar si nadie los vuelve a aplicar, y otro programa (LACT, por ejemplo) también puede cambiarlos.", "They are lost on restart unless someone applies them again, and another program (LACT, for instance) can change them too.")}, " ")
		c.Fix = T("Vuelve a aplicarlos en la página Rendimiento y comprueba que el servicio de arranque esté instalado.", "Apply them again on the Performance page and check that the boot service is installed.")
	}
	if e.st.Host.ReadOnly {
		c.Fix = T("Cefiro está en modo de solo mirar: quita CEFIRO_GPU_MANAGER_READONLY para poder aplicarlos.", "Cefiro is in look-only mode: remove CEFIRO_GPU_MANAGER_READONLY to be able to apply them.")
	}
	return one(c)
}

// thermalHold tells whether the temperature that the person asked for can be held.
func thermalHold(e *env, g *model.GPU) []model.Check {
	t, s := e.in.Tuning[g.BDF], e.sample(g)
	if t == nil || t.Hold.Value == 0 || s == nil || s.Mode != telemetry.ModeLive || s.Power.Cap == nil {
		return nil
	}
	now, found := temp(s, "pkg")
	if !found || now.Stale {
		return nil
	}
	c := model.Check{ID: "thermal.hold", Area: "thermal", Page: "tuning", Evidence: fmt.Sprintf("%.0f / %d °C, %.0f W", now.C, t.Hold.Value, *s.Power.Cap)}
	switch {
	case now.C <= float64(t.Hold.Value)+3:
		c.Status, c.Title = ok, F("Cefiro vigila que la GPU no pase de %d °C", "Cefiro is watching that the GPU stays under %d °C", t.Hold.Value)
		return one(c)
	case t.Hold.Failing:
		return nil // told by thermal.tuning
	case *s.Power.Cap <= t.PowerCap.Min+1:
	case *s.Power.Cap < t.PowerCap.Value-0.5:
		c.Status = info
		c.Title = F("La GPU pasa de los %d °C que pediste, y Cefiro le está bajando el consumo", "The GPU is above the %d °C you asked for, and Cefiro is lowering its power", t.Hold.Value)
		c.Detail = F("Está a %.0f °C. Al empezar un trabajo fuerte es normal, y puede tardar unos minutos en volver.", "It is at %.0f °C. That is normal when heavy work starts, and it may take a few minutes to get back.", now.C)
		c.Fix = T("Espera a que se asiente. Si no baja, mejora la entrada de aire de la caja.", "Wait for it to settle. If it does not come down, improve the airflow of the case.")
		return one(c)
	default:
		return nil // it has only just gone over
	}
	c.Status = warn
	c.Title = F("La tarjeta pasa de %d °C aunque Cefiro ya le ha bajado el consumo al mínimo", "The card is above %d °C although Cefiro has already lowered its power to the minimum", t.Hold.Value)
	c.Detail = F("Está a %.0f °C con el límite en %.0f W, y no se puede bajar más. Si el trabajo acaba de empezar, dale unos minutos.", "It is at %.0f °C with the limit at %.0f W, which cannot go any lower. If the work has just started, give it a few minutes.", now.C, *s.Power.Cap)
	c.Fix = T("Mejora la entrada de aire de la caja o elige una temperatura más alta en la página Rendimiento.", "Improve the airflow of the case, or choose a higher temperature on the Performance page.")
	return one(c)
}
