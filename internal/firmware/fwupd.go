package firmware

import (
	"context"
	"crypto/sha1"
	"fmt"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
)

const (
	fwupdUnit = "fwupd.service"
	fwupdConf = "/etc/fwupd/fwupd.conf"
	// fwupd reads this one later: a value in it wins.
	fwupdLocal = "/var/etc/fwupd/fwupd.conf"
	blockKey   = "DisabledDevices"
)

// guid is what fwupd makes of an instance ID: a version 5 UUID in the DNS space.
func guid(instance string) string {
	space := []byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	b := sha1.Sum(append(space, instance...))
	b[6], b[8] = b[6]&0x0f|0x50, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// guids names the FWDATA of a card for fwupd: by model, and by model and board.
// Any of them is enough to make fwupd ignore that part, and only that part. The
// one for rescue mode is left alone, because it is a way out.
func guids(g *model.GPU) (byModel, byBoard string) {
	up := strings.ToUpper
	return guid(`PCI\VEN_` + up(g.Vendor) + `&DEV_` + up(g.Device) + `&PART_FWDATA`),
		guid(`PCI\VEN_` + up(g.Vendor) + `&DEV_` + up(g.Device) + `&SUBSYS_` + up(g.SubVendor+g.SubDevice) + `&PART_FWDATA`)
}

// rescueGUID names a part of a card that is in rescue mode. LVFS tells the boards
// apart only for the data of the option ROM.
func rescueGUID(g *model.GPU, k model.Component) string {
	up := strings.ToUpper
	card, part := `PCI\VEN_`+up(g.Vendor)+`&DEV_`+up(g.Device), strings.ToUpper(string(k))
	if k == model.OpromData {
		card += `&SUBSYS_` + up(g.SubVendor+g.SubDevice)
	}
	return guid(card + `&PART_` + part + `_RECOVERY`)
}

// setting finds a key of the [fwupd] section: the value and the number of its
// line, or -1 and the line after which it could be added.
func setting(conf, key string) (value string, line, after int) {
	line, after = -1, -1
	inside := false
	for i, l := range strings.Split(conf, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			if inside = l == "[fwupd]"; inside {
				after = i
			}
			continue
		}
		if k, v, ok := strings.Cut(l, "="); inside && ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v), i, after
		}
	}
	return "", line, after
}

// merged adds or removes GUIDs in a configuration and touches nothing else.
// fwupd compares the list as text: ";" with no spaces, in lower case.
func merged(conf string, add, remove []string) string {
	value, line, after := setting(conf, blockKey)
	var list []string
	for v := range strings.SplitSeq(value, ";") {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(remove, strings.ToLower(v)) {
			list = append(list, v)
		}
	}
	for _, a := range add {
		if !slices.Contains(list, a) {
			list = append(list, a)
		}
	}
	lines := strings.Split(conf, "\n")
	row := blockKey + "=" + strings.Join(list, ";")
	switch {
	case line >= 0 && len(list) == 0:
		lines = slices.Delete(lines, line, line+1)
	case line >= 0:
		lines[line] = row
	case len(list) == 0:
		return conf
	case after >= 0:
		lines = slices.Insert(lines, after+1, row)
	default:
		if conf = strings.TrimRight(conf, "\n"); conf != "" {
			conf += "\n\n"
		}
		return conf + "[fwupd]\n" + row + "\n"
	}
	return strings.Join(lines, "\n")
}

// guardFile is the file that has the last word on the list, with its contents.
func guardFile(h host.Host) (p, conf string) {
	if b, err := h.ReadFile(fwupdLocal); err == nil {
		if _, line, _ := setting(string(b), blockKey); line >= 0 {
			return fwupdLocal, string(b)
		}
	}
	b, _ := h.ReadFile(fwupdConf)
	return fwupdConf, string(b)
}

// fwupdState tells whether fwupd could replace the FWDATA of a card.
func (m *Manager) fwupdState(ctx context.Context, g *model.GPU, refresh bool) model.FwupdState {
	st := model.FwupdState{Installed: host.HasCommand(m.h, "fwupdmgr") || m.h.Exists("/usr/libexec/fwupd/fwupd")}
	_, conf := guardFile(m.h)
	list, _, _ := setting(conf, blockKey)
	off, _, _ := setting(conf, "DisabledPlugins")
	a, b := guids(g)
	for v := range strings.SplitSeq(list, ";") {
		st.Blocked = st.Blocked || v == a || v == b
	}
	st.Blocked = st.Blocked || slices.Contains(strings.Split(off, ";"), "igsc")
	if !st.Installed {
		return st
	}
	m.mu.Lock()
	st.Version = m.fwupd
	m.mu.Unlock()
	if st.Version == "" || refresh {
		st.Version = m.fwupdVersion(ctx)
		m.mu.Lock()
		m.fwupd = st.Version
		m.mu.Unlock()
	}
	return st
}

// fwupdVersion asks the package manager: asking fwupd would start its daemon,
// which talks to the card.
func (m *Manager) fwupdVersion(ctx context.Context) string {
	for _, c := range []host.Cmd{
		{Name: "dpkg-query", Args: []string{"-W", "-f", "${Version}", "fwupd"}},
		{Name: "rpm", Args: []string{"-q", "--qf", "%{VERSION}", "fwupd"}},
		{Name: "pacman", Args: []string{"-Q", "fwupd"}},
	} {
		if !host.HasCommand(m.h, c.Name) {
			continue
		}
		c.OnHost, c.Safe, c.Timeout = true, true, 20*time.Second
		if s, err := host.Output(ctx, m.h, c); err == nil {
			return strings.TrimPrefix(s, "fwupd ")
		}
	}
	return ""
}

func (m *Manager) active(ctx context.Context, unit string) bool {
	s, _ := host.Output(ctx, m.h, host.Cmd{Name: "systemctl", Args: []string{"is-active", unit}, OnHost: true, Safe: true, Timeout: 20 * time.Second})
	return s == "active"
}

// fwupdInhibiting tells whether fwupd holds a systemd inhibitor lock, such as while
// updating BIOS, NVMe, Thunderbolt or another part of the machine. Reading the files
// directly avoids D-Bus activation.
func fwupdInhibiting(h host.Host) bool {
	names, err := h.ReadDir("/run/systemd/inhibit")
	if err != nil {
		return false
	}
	for _, name := range names {
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".ref") {
			continue
		}
		b, err := h.ReadFile("/run/systemd/inhibit/" + name)
		if err != nil {
			continue
		}
		var who, what, mode string
		for l := range strings.Lines(string(b)) {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "WHO":
				who = strings.ToLower(strings.TrimSpace(v))
			case "WHAT":
				what = strings.ToLower(strings.TrimSpace(v))
			case "MODE":
				mode = strings.ToLower(strings.TrimSpace(v))
			}
		}
		if strings.Contains(who, "fwupd") && (strings.Contains(what, "shutdown") || mode == "block") {
			return true
		}
	}
	return false
}

func isFwupd(u model.User) bool { return u.Kind == "process" && u.Name == "fwupd" }

// fwupdHas tells which of these cards fwupd has open now, "" when none.
func fwupdHas(h host.Host, cards []*model.GPU) string {
	var bdfs []string
	for _, g := range cards {
		bdfs = append(bdfs, g.BDF)
	}
	open := guests.Open(h, bdfs...)
	for _, b := range bdfs {
		if slices.ContainsFunc(open[b], isFwupd) {
			return b
		}
	}
	return ""
}

// stopIt is the way out when fwupd keeps a card open for nothing.
var stopIt = i18n.T("Si sabes que no está actualizando nada, detenlo en el host con «systemctl stop fwupd».", "If you know that it is not updating anything, stop it on the host with \"systemctl stop fwupd\".")

// letGo waits until fwupd has no card of the machine open, this one or another, and holds
// no shutdown inhibitor, and tells which card it still has when it gives up ("" when it
// was only inhibiting). seen: it was already seen busy or running.
//
// It must come right before stopping or restarting it, with nothing in between: systemd
// kills it if it takes too long to end, and cutting a write of its own halfway is as bad
// as doing it to igsc.
func (m *Manager) letGo(e *plan.Exec, seen bool) (held string, err error) {
	cards := pci.Discover(e.Host)
	var since time.Time // it has had none open or inhibited from then on
	loggedInhibit := false
	err = e.Wait(m.patience, "fwupd to let go of the card", func() bool {
		now := fwupdHas(e.Host, cards)
		inh := fwupdInhibiting(e.Host)
		if now == "" && !inh {
			if since.IsZero() {
				since = time.Now()
			}
			return !seen || time.Since(since) >= m.quiet
		}
		if now != "" {
			if held == "" {
				e.Log("fwupd has the card at %s open and may be updating it: waiting for it to finish", now)
			}
			held = now
		} else if !loggedInhibit {
			e.Log("fwupd holds a shutdown inhibitor and may be updating firmware: waiting for it to finish")
			loggedInhibit = true
		}
		seen, since = true, time.Time{}
		return false
	})
	return held, err
}

// PlanGuard makes fwupd ignore, or stop ignoring, the FWDATA of these cards.
func (m *Manager) PlanGuard(ctx context.Context, gpus []*model.GPU, block bool) (*plan.Plan, error) {
	if len(gpus) == 0 {
		return nil, i18n.Err("No hay ninguna tarjeta que proteger.", "There is no card to protect.")
	}
	file, conf := guardFile(m.h)
	value, _, _ := setting(conf, blockKey)
	var add, remove, models []string
	for _, g := range gpus {
		a, b := guids(g)
		switch {
		case !block:
			remove = append(remove, a, b)
		case !slices.Contains(strings.Split(value, ";"), b):
			add = append(add, a)
		}
		if !slices.Contains(models, g.Model) {
			models = append(models, g.Model)
		}
	}
	next := merged(conf, add, remove)
	installed := m.fwupdState(ctx, gpus[0], false).Installed

	note := i18n.T("Va por modelo: afecta a todas las tarjetas iguales de este equipo.", "It goes by model: it affects every card of that model in this machine.")
	if slices.ContainsFunc(gpus, func(g *model.GPU) bool { return g.Device == "e222" }) {
		note = i18n.T("Va por identificador PCI: afecta a todas las tarjetas iguales (la B65 y la B65 Super comparten 8086:e222).", "It goes by PCI identifier: it affects every card with the same identifier (B65 and B65 Super share 8086:e222).")
	}
	free, held := i18n.T("puede cambiarla", "may change it"), i18n.T("la ignora", "ignores it")
	p := &plan.Plan{Kind: "fwupd.guard", Risk: plan.RiskSafe,
		Title: i18n.T("Impedir que fwupd cambie la FWDATA", "Keep fwupd from changing FWDATA"),
		Summary: i18n.T("fwupd es el actualizador de firmware de Linux. Para él, la FWDATA pública de Intel es una actualización más, y en una B50 deja 2 particiones. Con esto deja de verla; el FW code, las OPROM y el resto del equipo se siguen actualizando.",
			"fwupd is Linux's firmware updater. To it, Intel's public FWDATA is just another update, and it leaves a B50 with 2 partitions. With this it no longer sees it; the FW code, the OPROMs and the rest of the machine keep being updated."),
		Changes:  []plan.Change{{Label: i18n.Same("fwupd → FWDATA " + strings.Join(models, ", ")), Before: free, After: held, Effect: plan.Gain, Note: note}},
		Rollback: i18n.T("Se deshace desde la misma página: Cefiro quita solo lo que añadió.", "It can be undone from the same page: Cefiro removes only what it added."),
	}
	if !block {
		p.Title = i18n.T("Dejar que fwupd vuelva a cambiar la FWDATA", "Let fwupd change FWDATA again")
		p.Summary = i18n.T("La próxima vez que alguien ejecute «fwupdmgr update», fwupd ofrecerá la FWDATA pública de Intel. En una B50 eso deja 2 particiones.", "The next time someone runs \"fwupdmgr update\", fwupd will offer Intel's public FWDATA. On a B50 that leaves 2 partitions.")
		p.Changes[0].Before, p.Changes[0].After, p.Changes[0].Effect = held, free, plan.Loss
		p.Rollback = i18n.T("Vuelve a activar el bloqueo desde la misma página.", "Turn the block on again from the same page.")
	}
	if next == conf {
		p.Changes[0].Before, p.Changes[0].Effect = p.Changes[0].After, plan.Keep
		p.Block("nothing-to-do", i18n.T("Ya está así", "It is already like that"), i18n.F("%[1]s no necesita cambios.", "%[1]s needs no changes.", file), i18n.Text{})
	}
	if !installed {
		p.Notice(plan.Notice{Code: "not-installed", Level: plan.Info,
			Title: i18n.T("fwupd no está instalado", "fwupd is not installed"),
			Body:  i18n.T("Hoy no hay nada que pueda cambiar la FWDATA por esa vía. Queda preparado por si lo instalas; si entonces el sistema pregunta por este archivo, conserva el tuyo.", "Today nothing can change FWDATA that way. It is left ready in case you install it; if the system asks about this file then, keep yours.")})
	}
	b := fwupdHas(m.h, pci.Discover(m.h))
	inh := fwupdInhibiting(m.h)
	if installed && b != "" {
		p.Notice(plan.Notice{Code: "fwupd-busy", Level: plan.Warn,
			Title: i18n.T("fwupd está usando una tarjeta", "fwupd is using a card"),
			Body:  i18n.F("Puede estar actualizando la tarjeta %[1]s ahora mismo. Cefiro escribe la lista ya, pero no reinicia fwupd hasta que la suelte. Si tarda demasiado, no lo reinicia, y hasta que alguien lo haga sigue con la lista de antes.", "It may be updating the card at %[1]s right now. Cefiro writes the list at once, but does not restart fwupd until it lets go of the card. If it takes too long it is not restarted, and until someone does it goes on with the previous list.", b)})
		p.AfterDo = []plan.Notice{{Code: "fwupd-restart", Level: plan.Warn,
			Title: i18n.T("Mira si fwupd ha leído la lista", "Check whether fwupd has read the list"),
			Body:  i18n.T("Si seguía usando la tarjeta, Cefiro no lo ha reiniciado; lo dice el registro de este cambio.", "If it was still using the card, Cefiro did not restart it; the log of this change says so."),
			Fix:   i18n.T("En ese caso, cuando termine, ejecuta en el host «systemctl restart fwupd».", "In that case, when it finishes, run \"systemctl restart fwupd\" on the host.")}}
	} else if installed && inh {
		p.Notice(plan.Notice{Code: "fwupd-busy", Level: plan.Warn,
			Title: i18n.T("fwupd tiene una actualización en marcha", "fwupd has an update in progress"),
			Body:  i18n.T("Tiene un bloqueo de apagado activo y puede estar actualizando el firmware de algún dispositivo del equipo. Cefiro escribe la lista ya, pero no reinicia fwupd hasta que termine. Si tarda demasiado, no lo reinicia, y hasta que alguien lo haga sigue con la lista de antes.", "It holds a shutdown inhibitor and may be updating firmware on a device in the machine. Cefiro writes the list at once, but does not restart fwupd until it finishes. If it takes too long it is not restarted, and until someone does it goes on with the previous list.")})
		p.AfterDo = []plan.Notice{{Code: "fwupd-restart", Level: plan.Warn,
			Title: i18n.T("Mira si fwupd ha leído la lista", "Check whether fwupd has read the list"),
			Body:  i18n.T("Si seguía con la actualización, Cefiro no lo ha reiniciado; lo dice el registro de este cambio.", "If the update was still in progress, Cefiro did not restart it; the log of this change says so."),
			Fix:   i18n.T("En ese caso, cuando termine, ejecuta en el host «systemctl restart fwupd».", "In that case, when it finishes, run \"systemctl restart fwupd\" on the host.")}}
	}
	p.Add(plan.FileStep(i18n.T("Actualizar la lista de dispositivos que fwupd ignora", "Update the list of devices fwupd ignores"), file, next, 0o640))
	if installed {
		p.Add(m.reload(b != "" || inh))
	}
	p.Expect(file + "\n" + conf)
	p.Fingerprint = func() string { f, c := guardFile(m.h); return f + "\n" + c }
	return p, nil
}

// reload is the step that makes fwupd read its list again. If it is busy with a card or
// another update it is left alone: the list is written, and it reads it whenever it
// starts. busy: it was busy when the plan was made.
func (m *Manager) reload(busy bool) plan.Step {
	restart := host.Cmd{Name: "systemctl", Args: []string{"try-restart", fwupdUnit}, OnHost: true}
	s := plan.CmdStep(i18n.T("Reiniciar fwupd para que la lea, si está en marcha y no está usando una tarjeta", "Restart fwupd so that it reads it, if it is running and not using a card"), restart)
	run := s.Run
	s.Run = func(e *plan.Exec) error {
		held, err := m.letGo(e, busy)
		if err == nil {
			return run(e)
		}
		if e.Ctx.Err() != nil {
			return err
		}
		if held != "" {
			e.Warn("La lista ya está escrita, pero fwupd no se ha reiniciado: está usando la tarjeta %s y puede estar actualizándola. La leerá la próxima vez que arranque; hasta entonces sigue con la de antes. Cuando termine, reinícialo en el host con «systemctl restart fwupd».", held)
			e.Warn("The list is written, but fwupd was not restarted: it is using the card at %s and may be updating it. It will read it the next time it starts; until then it goes on with the previous one. When it finishes, restart it on the host with \"systemctl restart fwupd\".", held)
		} else {
			e.Warn("La lista ya está escrita, pero fwupd no se ha reiniciado: tiene una actualización en marcha y Cefiro no lo corta a medias. La leerá la próxima vez que arranque; hasta entonces sigue con la de antes. Cuando termine, reinícialo en el host con «systemctl restart fwupd».")
			e.Warn("The list is written, but fwupd was not restarted: it has an update in progress and Cefiro does not cut it off halfway. It will read it the next time it starts; until then it goes on with the previous one. When it finishes, restart it on the host with \"systemctl restart fwupd\".")
		}
		return nil
	}
	return s
}
