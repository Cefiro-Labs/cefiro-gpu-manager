package doctor

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// intelB50 is the only board for which a 24 VF image exists.
func intelB50(g *model.GPU) bool {
	return g.Device == "e212" && g.SubVendor == "8086" && g.SubDevice == "1114"
}

func partName(c model.Component) i18n.Text {
	switch c {
	case model.FWCode:
		return T("código de la tarjeta (FW)", "card code (FW)")
	case model.FWData:
		return T("datos de la placa (FWDATA)", "board data (FWDATA)")
	case model.OpromCode:
		return T("arranque de pantalla (OPROM, código)", "boot display (OPROM code)")
	case model.OpromData:
		return T("arranque de pantalla (OPROM, datos)", "boot display (OPROM data)")
	}
	return i18n.Same(string(c))
}

// version of a component, "" when unknown.
func version(f *model.FirmwareState, c model.Component) string {
	if f != nil {
		for _, p := range f.Parts {
			if p.Component == c {
				return p.Version
			}
		}
	}
	return ""
}

// older compares versions like "2.0.8" number by number. They are not decimals:
// 203.7 is older than 203.46.
func older(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		m, err1 := strconv.Atoi(x[i])
		n, err2 := strconv.Atoi(y[i])
		if err1 != nil || err2 != nil {
			return false
		}
		if m != n {
			return m < n
		}
	}
	return len(x) < len(y)
}

// atStake is the number of VFs that a rare card would lose. In rescue mode the
// card may not declare any, although its firmware is still the rare one.
func atStake(g *model.GPU) int {
	if g.HWTotalVFs == 0 {
		return 24
	}
	return g.HWTotalVFs
}

func firmwareFwupd(e *env, g *model.GPU) []model.Check {
	f := e.in.Firmware[g.BDF]
	if f == nil || !f.Fwupd.Installed || !firmware.Rare(g, f) {
		return nil
	}
	c := model.Check{ID: "firmware.fwupd", Area: "firmware", Page: "firmware", Evidence: "fwupd " + f.Fwupd.Version}
	switch {
	case f.Fwupd.Blocked:
		c.Status, c.Title = ok, T("fwupd no puede tocar los datos de la placa", "fwupd cannot touch the board data")
		return one(c)
	case f.Fwupd.Version != "" && older(f.Fwupd.Version, "2.0.13"):
		c.Status = info
		c.Title = T("fwupd aún no conoce esta tarjeta, pero lo hará", "fwupd does not know this card yet, but it will")
	default:
		c.Status = warn
		c.Title = F("Un «fwupdmgr update» te quitaría las %d particiones", "A \"fwupdmgr update\" would take your %d partitions away", atStake(g))
	}
	c.Detail = F("fwupd es el programa que actualiza firmware en Linux. La versión pública que ofrece para tu tarjeta es más nueva, pero deja muchas menos particiones (en la B50, 2 en lugar de %d). Solo ocurre si alguien lanza la actualización: no se instala por su cuenta.", "fwupd is the program that updates firmware on Linux. The public version it offers for your card is newer, but leaves far fewer partitions (on the B50, 2 instead of %d). It only happens if someone starts the update: it does not install by itself.", atStake(g))
	if g.Device == "e212" {
		c.Detail = join([]i18n.Text{c.Detail, T("Con ella, además, varios dueños de una B50 ven cómo la tarjeta se frena a 60 °C.", "With it, several B50 owners also see the card slow down at 60 °C.")}, " ")
	}
	c.Fix = T("Bloquea esa parte en la página Firmware. fwupd podrá seguir actualizando el resto de la tarjeta y del equipo.", "Block that part on the Firmware page. fwupd will still be able to update the rest of the card and of the machine.")
	return one(c)
}

// firmwareChanged compares the card with what it was the last time.
func firmwareChanged(e *env, g *model.GPU) []model.Check {
	s := e.saved(g)
	if s == nil || s.Seen == nil {
		return nil
	}
	f := e.in.Firmware[g.BDF]
	var ev []string
	data, lost := false, false
	for _, p := range s.Seen.Parts {
		mine := slices.ContainsFunc(s.Written, func(w config.Written) bool { return w.Component == p.Component })
		if now := version(f, p.Component); now != "" && p.Version != "" && now != p.Version && !mine {
			ev = append(ev, fmt.Sprintf("%s: %s -> %s", p.Component, p.Version, now))
			data = data || p.Component == model.FWData
		}
	}
	waiting := slices.ContainsFunc(s.Written, func(w config.Written) bool { return w.Component == model.FWData })
	if n := s.Seen.TotalVFs; n > 0 && g.HWTotalVFs > 0 && n != g.HWTotalVFs && n != g.TotalVFs && !waiting {
		ev, lost = append(ev, fmt.Sprintf("VFs: %d -> %d", n, g.HWTotalVFs)), g.HWTotalVFs < n
	}
	if len(ev) == 0 {
		return passed("firmware.changed", "firmware", T("El firmware es el mismo que la última vez", "The firmware is the same as last time"))
	}
	c := model.Check{ID: "firmware.changed", Area: "firmware", Status: warn, Page: "firmware", Evidence: strings.Join(ev, "\n"),
		Title:  T("Alguien ha cambiado el firmware de la tarjeta sin pasar por Cefiro", "Someone changed the card's firmware outside Cefiro"),
		Detail: T("Suele ser fwupd, o el instalador del driver de Intel dentro de una VM con Windows que tenía la tarjeta entera: reescribe el firmware sin preguntar.", "It is usually fwupd, or the Intel driver installer inside a Windows VM that had the whole card: it rewrites the firmware without asking."),
		// Only the FWDATA can go back.
		Fix: T("No tienes que hacer nada. El firmware principal (FW code) y el arranque de vídeo (OPROM) no se pueden volver atrás, y no hace falta: no quitan particiones.", "There is nothing you have to do. The main firmware (FW code) and the boot display (OPROM) cannot go back, and there is no need: they take no partitions away.")}
	if lost {
		c.Title = T("La tarjeta ha perdido particiones por un cambio de firmware", "The card lost partitions through a firmware change")
	}
	if lost || data {
		c.Fix = goBack(f, lost)
	}
	return one(c)
}

// goBack says how to have again the FWDATA that the card had, if it can be done.
func goBack(f *model.FirmwareState, lost bool) i18n.Text {
	when, what := T("Para recuperarlas", "To get them back"), T("la configuración anterior", "the previous configuration")
	var say []i18n.Text
	if !lost {
		when, what = T("Si no lo esperabas", "If you did not expect it"), T("la anterior", "the previous one")
		say = append(say, T("Ha cambiado la configuración de la tarjeta, la parte que decide cuántas particiones hay.", "The card's configuration has changed, the part that decides how many partitions there are."))
	}
	switch {
	case f != nil && f.NoReturn:
		say = append(say, firmware.NoReturn)
		if !lost {
			say = append(say, T("Si la tarjeta sigue ofreciendo las mismas particiones, no tienes que hacer nada.", "If the card still offers the same partitions, there is nothing you have to do."))
		}
		return join(say, " ")
	case firmware.RestartFirst(f):
		say = append(say, T(when.ES+", ten en la biblioteca de la página Firmware la imagen de "+what.ES+", reinicia el equipo y vuelve a escribirla.", when.EN+", have the image of "+what.EN+" in the library, on the Firmware page, restart the machine and write it again."))
	default:
		say = append(say, T(when.ES+", escribe otra vez "+what.ES+" desde la página Firmware. Necesitas tener su imagen en la biblioteca.", when.EN+", write "+what.EN+" again from the Firmware page. You need to have its image in the library."))
	}
	if f != nil && f.Fwupd.Installed && !f.Fwupd.Blocked {
		say = append(say, T("Bloquea ahí también a fwupd, para que no la cambie otra vez.", "Block fwupd there too, so that it does not change it again."))
	}
	return join(say, " ")
}

func firmwareRestart(e *env, g *model.GPU) []model.Check {
	f := e.in.Firmware[g.BDF]
	if f == nil || len(f.ColdBootPending)+len(f.RestartPending) == 0 {
		return nil
	}
	var parts []i18n.Text
	for _, p := range slices.Concat(f.ColdBootPending, f.RestartPending) {
		parts = append(parts, partName(p))
	}
	l := join(parts, ", ")
	c := model.Check{ID: "firmware.restart", Area: "firmware", Status: warn, Page: "firmware", Title: T("Hay firmware escrito que todavía no está en marcha", "Some firmware has been written but is not running yet")}
	if len(f.ColdBootPending) == 0 {
		c.Detail = T("Pendiente: "+l.ES+". La tarjeta sigue con la versión anterior hasta que se reinicie el equipo.", "Pending: "+l.EN+". The card keeps running the previous version until the machine restarts.")
		c.Fix = T("Reinicia el equipo cuando te venga bien. Basta con un reinicio normal: no hace falta cortar la corriente.", "Restart the machine whenever it suits you. A normal restart is enough: there is no need to cut the power.")
	} else { // cutting the power also starts the parts for which a restart would do
		c.Detail = T("Pendiente: "+l.ES+". La tarjeta sigue con la versión anterior hasta que se queda sin corriente. Un reinicio normal no basta, porque la ranura sigue alimentada.", "Pending: "+l.EN+". The card keeps running the previous version until it loses power. A normal restart is not enough, because the slot stays powered.")
		c.Fix = T("Apaga el equipo, desenchúfalo o corta la fuente durante 30 segundos y enciéndelo.", "Shut the machine down, unplug it or switch the power supply off for 30 seconds, and turn it on.")
	}
	if to, yes := firmware.Shrinks(g, f); yes {
		c.Title = T("Al reiniciar, la tarjeta puede perder particiones", "After a restart the card may lose partitions")
		first := firmware.Spare
		switch {
		case f.NoReturn:
			first = firmware.NoReturn
		case f.ImageFirst:
			c.Title = T("No reinicies todavía: la tarjeta puede perder particiones", "Do not restart yet: the card may lose partitions")
			first = T("Antes de reiniciar o apagar, ten en la biblioteca de la página Firmware la imagen de la que llevaba la tarjeta: con ella podrás volver a ponerla después de reiniciar. Con eso hecho, sigue adelante.", "Before restarting or shutting down, have in the library, on the Firmware page, the image of the one the card had: with it you can put it back after the restart. With that done, go ahead.")
		case !firmware.RestartFirst(f):
			first = T("Si quieres conservarlas, no reinicies ni apagues todavía: antes, escribe otra vez la configuración anterior desde la página Firmware. Si el cambio lo has elegido tú, sigue adelante.", "If you want to keep them, do not restart or shut down yet: first write the previous configuration again from the Firmware page. If you chose the change yourself, go ahead.")
		}
		if to >= 0 {
			now := i18n.Partitions(g.HWTotalVFs)
			c.Title = F("Al reiniciar, la tarjeta pasará de "+now.ES+" a %d", "After a restart the card will go from "+now.EN+" to %d", to)
		} else {
			first = join([]i18n.Text{T("No se sabe cuántas particiones dará la configuración que está escrita.", "Nobody knows how many partitions the configuration that is written will give."), first}, " ")
		}
		c.Fix = join([]i18n.Text{first, c.Fix}, " ")
	}
	return one(c)
}

func firmwareVFs(e *env, g *model.GPU) []model.Check {
	c := model.Check{ID: "firmware.vfs", Area: "firmware", Page: "firmware"}
	switch {
	case !e.hasSRIOV(g):
		c.Status = worse(e.splits(g), fail, info)
		c.Title = T("El firmware de la tarjeta no ofrece particiones", "The card's firmware offers no partitions")
		c.Detail = T("Así no se puede repartir entre varias VM, aunque sí usarla entera. Hay tarjetas que salieron de fábrica así, y otras a las que solo les falta un apagado completo después de actualizar.", "Like this it cannot be split among several VMs, although it can be used whole. Some cards left the factory this way, and others only need a full power-off after an update.")
		c.Fix = T("Si acabas de actualizar el firmware, apaga el equipo y corta la corriente 30 segundos. Si no, comprueba que la BIOS tiene «SR-IOV» activado y busca en la página Firmware una versión con particiones.", "If you just updated the firmware, shut the machine down and cut the power for 30 seconds. Otherwise, check that \"SR-IOV\" is on in the BIOS and look on the Firmware page for a version with partitions.")
	case g.HWTotalVFs == 0:
		return nil
	case intelB50(g) && g.HWTotalVFs == 2:
		c.Status = info
		c.Title = T("Tu firmware permite 2 particiones", "Your firmware allows 2 partitions")
		c.Detail = T("Es el límite que Intel da oficialmente a la B50. Existe otra imagen, también de Intel, que permite 24 y, según cuentan varios dueños, quita la bajada de rendimiento a los 60 °C. Intel no da soporte a esa configuración, y necesita más espacio de direcciones en la placa.", "This is the limit Intel officially gives the B50. There is another image, also from Intel, that allows 24 and, as several owners tell, removes the slowdown at 60 °C. Intel does not support that configuration, and it needs more address space on the motherboard.")
		c.Fix = T("Si te bastan 2, no hagas nada. Si quieres más, compara las dos en la página Firmware antes de decidir.", "If 2 are enough, do nothing. If you want more, compare both on the Firmware page before deciding.")
	default:
		n := i18n.Partitions(g.HWTotalVFs)
		return passed("firmware.vfs", "firmware", T("El firmware permite "+n.ES, "The firmware allows "+n.EN))
	}
	return one(c)
}

func firmwareUpdate(e *env, g *model.GPU) []model.Check {
	f := e.in.Firmware[g.BDF]
	if f == nil || !f.Available {
		return nil
	}
	code := version(f, model.FWCode)
	c := model.Check{ID: "firmware.update", Area: "firmware", Page: "firmware", Evidence: "FW " + code}
	if g.Device == "e212" && code != "" && !older("21.1162", code) {
		c.Status = warn
		c.Title = T("Tu firmware tiene el fallo del ventilador ruidoso", "Your firmware has the noisy fan bug")
		c.Detail = T("Con la versión 21.1162 y anteriores, el ventilador puede ponerse al máximo con la tarjeta en reposo, sobre todo con particiones creadas. Intel lo corrigió después.", "With version 21.1162 and earlier, the fan may go to full speed while the card is idle, especially with partitions created. Intel fixed it later.")
		c.Fix = T("Actualiza solo el código (FW) desde la página Firmware. Eso no cambia el número de particiones. Después hay que cortar la corriente 30 segundos.", "Update only the code (FW) from the Firmware page. That does not change the number of partitions. Afterwards the power has to be cut for 30 seconds.")
		return one(c)
	}
	var newer []i18n.Text
	for _, k := range f.Candidates {
		if k.Recommended && k.Verdict == "upgrade" && k.Image != nil {
			n := partName(k.Image.Component)
			newer = append(newer, T(n.ES+" "+k.Image.Version, n.EN+" "+k.Image.Version))
		}
	}
	switch {
	case len(newer) > 0:
		l := join(newer, ", ")
		c.Status = info
		c.Title = T("Hay firmware más nuevo en tu biblioteca", "There is newer firmware in your library")
		c.Detail = T("Se puede actualizar sin perder nada: "+l.ES+".", "It can be updated without losing anything: "+l.EN+".")
		c.Fix = T("Revísalo en la página Firmware. Si todo te funciona bien, no hay prisa.", "Review it on the Firmware page. If everything works for you, there is no rush.")
	case len(f.Candidates) > 0:
		return one(model.Check{ID: "firmware.update", Area: "firmware", Status: ok, Title: T("Ningún firmware de tu biblioteca es más nuevo", "No firmware in your library is newer"), Evidence: c.Evidence})
	default:
		return nil
	}
	return one(c)
}

// firmwareSkew compares cards of the same model with each other.
func firmwareSkew(e *env) []model.Check {
	groups := map[string][]*model.GPU{}
	for _, g := range e.gpus {
		k := g.Device + "/" + g.SubVendor + ":" + g.SubDevice
		groups[k] = append(groups[k], g)
	}
	var ev []string
	twins := false
	for _, k := range sortedKeys(groups) {
		seen := map[string]bool{}
		var lines []string
		for _, g := range groups[k] {
			f := e.in.Firmware[g.BDF]
			s := fmt.Sprintf("%d VFs, FW %s, FWDATA %s", g.HWTotalVFs, version(f, model.FWCode), version(f, model.FWData))
			seen[s] = true
			lines = append(lines, short(g.BDF)+": "+s)
		}
		twins = twins || len(lines) > 1
		if len(seen) > 1 {
			ev = append(ev, lines...)
		}
	}
	switch {
	case !twins:
		return nil
	case len(ev) == 0:
		return passed("firmware.skew", "firmware", T("Las tarjetas iguales llevan el mismo firmware", "Identical cards run the same firmware"))
	}
	return one(model.Check{ID: "firmware.skew", Area: "firmware", Status: info, Page: "firmware",
		Title:    T("Tienes tarjetas iguales con firmware distinto", "You have identical cards with different firmware"),
		Detail:   T("Pueden ofrecer distinto número de particiones y comportarse de forma diferente, lo que complica encontrar un fallo.", "They may offer a different number of partitions and behave differently, which makes a fault harder to find."),
		Fix:      T("Iguálalas desde la página Firmware, de una en una, fijándote en no perder particiones en la que tenga más.", "Bring them level from the Firmware page, one at a time, taking care not to lose partitions on the one that has more."),
		Evidence: strings.Join(ev, "\n")})
}
