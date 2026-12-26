// Package sriov splits a card into virtual functions: how much VRAM and which
// share of the GPU each one gets, and who they are for.
package sriov

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// normalize checks a configuration by itself, whatever the card, and writes it
// the way the kernel will read it back.
func normalize(c model.SRIOVConfig) (model.SRIOVConfig, error) {
	c.VFs, c.Noted = append([]model.VFConfig{}, c.VFs...), false // what is applied is a choice
	if len(c.VFs) == 0 {
		return c, i18n.Err("El reparto está vacío: añade al menos una partición. Para quitarlas todas, usa «Quitar el reparto».",
			"The split is empty: add at least one partition. To remove them all, use \"Remove the split\".")
	}
	if c.PaceMS < 0 || c.PaceMS > maxQuantumMS {
		c.PaceMS = 0 // it is only for the page, which finds another
	}
	for fn := 0; fn <= len(c.VFs); fn++ {
		eq, pt := turns(c, fn)
		if eq < 0 || eq > maxQuantumMS || pt < 0 || pt > maxTimeoutUS {
			return c, i18n.Err("Los turnos y los topes van de 0 a 100 segundos.", "Turns and cutoffs go from 0 to 100 seconds.")
		}
	}
	for i := range c.VFs {
		v := &c.VFs[i]
		if v.VRAMMiB < 0 || v.VRAMMiB > 1<<20 {
			return c, i18n.Err("La VRAM de la partición %d no es válida.", "The VRAM of partition %d is not valid.", i+1)
		}
		v.VRAMMiB = roundUp(v.VRAMMiB*mib) / mib
		switch v.Driver {
		case "":
			v.Driver = "vfio-pci"
		case "vfio-pci", "xe", "none":
		default:
			return c, i18n.Err("El destino de la partición %d no es válido.", "The purpose of partition %d is not valid.", i+1)
		}
		v.Label = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, v.Label))
		if r := []rune(v.Label); len(r) > 40 {
			v.Label = string(r[:40])
		}
	}
	return c, nil
}

// PlanApply builds the plan that takes the card from its current state to want.
// Its OnSuccess saves want.
func PlanApply(h host.Host, g *model.GPU, want model.SRIOVConfig, save config.Saver) (*plan.Plan, error) {
	p, err := build(h, g.BDF, want)
	if err != nil {
		return nil, err
	}
	p.OnSuccess = func() error {
		want, _ := normalize(want)
		return save(func(c *config.Card) { c.SRIOV, c.Staged = &want, "" })
	}
	return p, nil
}

func build(h host.Host, bdf string, want model.SRIOVConfig) (*plan.Plan, error) {
	want, err := normalize(want)
	if err != nil {
		return nil, err
	}
	if !pci.IsBDF(bdf) {
		return nil, i18n.Err("%q no es una dirección PCI.", "%q is not a PCI address.", bdf)
	}
	n := len(want.VFs)
	l := read(h, bdf)
	p := &plan.Plan{Kind: "sriov.apply", GPU: bdf, Risk: plan.RiskSafe,
		Title: msg("Repartir la tarjeta en %s", "Split the card into %s", i18n.Partitions(n))}
	if ok, why := support(h, l.g); !ok {
		p.Block("unsupported", i18n.T("Esta tarjeta no se puede repartir ahora", "This card cannot be split right now"), why, i18n.Text{})
		return p, nil
	}
	if n > l.g.TotalVFs {
		p.Block("too-many", i18n.F("La tarjeta admite %d particiones como mucho", "The card allows %d partitions at most", l.g.TotalVFs),
			i18n.F("Pides %d. El límite lo pone el firmware de la tarjeta (FWDATA), no el kernel.", "You asked for %d. The limit comes from the card's firmware (FWDATA), not from the kernel.", n),
			i18n.T("Quita particiones. En Firmware puedes ver si hay una versión con más.", "Remove some partitions. In Firmware you can see whether some version has more."))
		return p, nil
	}

	j := &job{live: l, want: want, d: l.diff(want), p: p}
	p.Expect(l.digest(j.touched()))
	p.Fingerprint = func() string { return read(h, bdf).digest(j.touched()) }
	p.Changes = j.changes()
	if j.d.none() {
		p.Title = i18n.T("Guardar el reparto", "Save the split")
		p.Summary = i18n.T("La tarjeta ya está así: no hay nada que cambiar en ella. Solo se guardan los nombres y la configuración.",
			"The card is already like this: there is nothing to change on it. Only the names and the configuration are saved.")
		p.Rollback = i18n.T("No hace falta: la tarjeta no se toca.", "Not needed: the card is not touched.")
		if n > 0 {
			p.Notice(untilOff())
		}
		return p, nil
	}
	j.check()
	p.OnFailure = j.undo
	if !j.d.create {
		p.Title = i18n.T("Ajustar las particiones", "Adjust the partitions")
		p.Summary = i18n.T("Las particiones se quedan como están y solo cambia lo que ves abajo. Las demás máquinas pueden seguir encendidas.",
			"The partitions stay as they are and only what you see below changes. The other machines can stay on.")
		p.Rollback = i18n.T("Si algo falla, los valores anteriores vuelven solos. Después, puedes deshacerlo aplicando el reparto de antes.",
			"If something fails, the previous values come back by themselves. Afterwards, you can undo it by applying the earlier split.")
		if len(j.d.vram)+len(j.d.driver) > 0 {
			p.Raise(plan.RiskCaution)
		}
		p.Steps = j.adjustment()
	} else {
		p.Raise(plan.RiskCaution)
		p.Summary = msg("Una partición (VF) es un trozo de la tarjeta que se comporta como una GPU independiente, con su propia VRAM. El plan deja la tarjeta con %s; el host la conserva, con la VRAM que sobre.",
			"A partition (VF) is a piece of the card that behaves like a GPU of its own, with its own VRAM. The plan leaves the card with %s; the host keeps it, with the VRAM left over.", i18n.Partitions(n))
		if k := len(l.g.VFs); k > 0 {
			p.Summary = msg("Las particiones solo se crean y se quitan todas a la vez, así que las de ahora (%d) desaparecen y la tarjeta queda con %s. Las máquinas que las usen tienen que estar apagadas. Lo que hubiera en su VRAM se pierde.",
				"Partitions can only be created and removed all at once, so the current ones (%d) go away and the card is left with %s. The machines that use them have to be off. Whatever was in their VRAM is lost.", k, i18n.Partitions(n))
		}
		p.Rollback = i18n.T("Si algo falla, la tarjeta se queda sin particiones y con el reparto automático del driver, como recién arrancada. Para volver atrás más tarde, aplica el reparto anterior o quita las particiones. Nada de esto toca el firmware.",
			"If something fails, the card is left without partitions and with the driver's automatic sharing, as after a restart. To go back later, apply the earlier split or remove the partitions. None of this touches the firmware.")
		p.Steps = j.creation()
	}
	if j.d.create || len(j.d.driver) > 0 {
		p.AfterDo = j.handover()
		for i := range p.AfterDo {
			p.AfterDo[i].Step = len(p.Steps)
		}
	}
	return p, nil
}

// Foresee tells what stands in the way of a split, or has to be known before, when it
// will be created at boot, with nobody there to read it. What only matters with the
// machines that run now is left out: by then they are off.
func Foresee(h host.Host, bdf string, want model.SRIOVConfig) []plan.Notice {
	want, err := normalize(want)
	if err != nil || !pci.IsBDF(bdf) {
		return nil
	}
	l := read(h, bdf)
	if l.g.Driver != "xe" || l.g.TotalVFs < len(want.VFs) {
		return nil // whoever calls tells about it
	}
	j := &job{live: l, want: want, d: diff{create: true}, p: &plan.Plan{}}
	if ok, why := support(h, l.g); !ok {
		j.p.Block("unsupported", i18n.T("La tarjeta no se podrá repartir", "It will not be possible to split the card"), why, i18n.Text{})
		return j.p.Notices
	}
	j.check()
	return slices.DeleteFunc(j.p.Notices, func(n plan.Notice) bool { return n.Level == plan.Info || n.Code == "in-use" || n.Code == "orphans" })
}

// describe sums a VF up in one line.
func describe(vram int64, c model.SRIOVConfig, fn int) i18n.Text {
	eq, pt := turns(c, fn)
	t := turnText(eq, pt)
	if s := Share(c, fn); s > 0 {
		t = msg("%s (%d %% de la GPU si todas trabajan)", "%s (%d%% of the GPU when all are busy)", t, int(100*s+0.5))
	}
	if fn == 0 {
		return t
	}
	return msg("%s de VRAM, %s, %s", "%s of VRAM, %s, %s", Size(vram), t, purpose(c.VFs[fn-1].Driver))
}

// changes is the before and after, a row per VF.
func (j *job) changes() []plan.Change {
	was, will, none := j.current(), j.want, i18n.T("no existe", "does not exist")
	have, want := len(was.VFs), len(will.VFs)
	if !j.sched {
		// Nobody can set them: they stay as the driver leaves them, without limits.
		will.HostQuantumMS, will.HostTimeoutUS, will.VFs = 0, 0, slices.Clone(will.VFs)
		for i := range will.VFs {
			will.VFs[i].QuantumMS, will.VFs[i].TimeoutUS = 0, 0
		}
	}
	effect := func(before, after int64, a, b i18n.Text) plan.Effect {
		switch {
		case before >= 0 && after > before:
			return plan.Gain
		case before >= 0 && after < before:
			return plan.Loss
		case a == b:
			return plan.Keep
		}
		return plan.Neutral
	}
	var out []plan.Change
	add := func(label, a, b i18n.Text, before, after int64) {
		out = append(out, plan.Change{Label: label, Before: a, After: b, Effect: effect(before, after, a, b)})
	}
	add(i18n.T("Número de particiones", "Number of partitions"), i18n.F("%d", "%d", have), i18n.F("%d", "%d", want), -1, -1)
	for n := 1; n <= max(have, want); n++ {
		a, b, before, after := none, none, int64(0), int64(0)
		label := i18n.F("Partición %d", "Partition %d", n)
		if n <= have {
			before = j.vram[n]
			a = describe(before, was, n)
		}
		if n <= want {
			v := will.VFs[n-1]
			after = v.VRAMMiB * mib
			if !j.quotas {
				if after = before; n > have || j.d.create {
					after = j.automatic(want)
				}
			}
			b = describe(after, will, n)
			if v.Label != "" {
				label = i18n.F("Partición %d, %s", "Partition %d, %s", n, v.Label)
			}
		}
		add(label, a, b, before, after)
	}
	if j.quotas {
		left := func(quota func(int) int64, n int) int64 {
			l := j.usable
			for k := 1; k <= n; k++ {
				l -= max(0, quota(k))
			}
			return max(0, l)
		}
		before := left(func(k int) int64 { return j.vram[k] }, have)
		after := left(func(k int) int64 { return will.VFs[k-1].VRAMMiB * mib }, want)
		add(i18n.T("VRAM para el host", "VRAM for the host"), Size(before), Size(after), before, after)
	}
	if j.sched {
		turn := func(c model.SRIOVConfig) i18n.Text {
			if len(c.VFs) == 0 {
				return i18n.T("la GPU entera", "the whole GPU")
			}
			return describe(0, c, 0)
		}
		add(i18n.T("Turno del host", "The host's turn"), turn(was), turn(will), -1, -1)
	}
	if j.d.create && want > 0 {
		var before int64
		a := none
		if have > 0 {
			before = j.g.VFs[0].Bar
			a = Size(before)
		}
		add(i18n.T("Ventana de VRAM de cada partición", "VRAM window of each partition"), a, Size(j.window[want-1]), before, j.window[want-1])
	}
	return out
}

// untilOff is what nobody expects of something that has just been saved.
func untilOff() plan.Notice {
	return plan.Notice{Code: "persist", Level: plan.Info,
		Title: i18n.T("Las particiones desaparecen al reiniciar", "Partitions go away on restart"),
		Body: i18n.T("Para que se creen solas antes de que arranquen las máquinas, elige «Repartida para varias VM» en la página Arranque.",
			"To have them created before the machines start, choose \"Split for several VMs\" on the Boot page.")}
}

// handover tells what to do with the VFs afterwards.
func (j *job) handover() (out []plan.Notice) {
	where := func(driver string) string {
		var s []string
		for i, v := range j.want.VFs {
			if v.Driver == driver {
				s = append(s, j.address(i+1))
			}
		}
		return strings.Join(s, ", ")
	}
	if vms := where("vfio-pci"); vms != "" {
		out = append(out, plan.Notice{Code: "assign-vm", Level: plan.Info,
			Title: i18n.T("Dales las particiones a tus VM", "Give the partitions to your VMs"),
			Body: msg("Añade a cada VM un dispositivo PCI con una de estas direcciones: %s. No elijas %s, que es la tarjeta entera. %s Las VM van mejor con máquina q35 y firmware UEFI. Una partición no tiene salida de vídeo: entra por escritorio remoto, Sunshine o Parsec.",
				"Add to each VM a PCI device with one of these addresses: %s. Do not choose %s, which is the whole card. %s VMs work best with a q35 machine and UEFI firmware. A partition has no video output: connect through remote desktop, Sunshine or Parsec.", vms, j.bdf, platform.Assign(j.h))})
	}
	if ct := where("xe"); ct != "" {
		out = append(out, plan.Notice{Code: "assign-host", Level: plan.Info,
			Title: i18n.T("Usa las particiones en contenedores", "Use the partitions in containers"),
			Body: i18n.F("Cada una aparece en /dev/dri/by-path con su dirección (%s), terminada en «-render». Usa esa ruta para encontrarla: el número de renderD cambia al crear o quitar particiones.",
				"Each one shows up in /dev/dri/by-path under its address (%s), ending in \"-render\". Use that path to find it: the renderD number changes when partitions are created or removed.", ct)})
	}
	if j.d.create {
		out = append(out, untilOff())
	}
	if idle := where("none"); idle != "" {
		out = append(out, plan.Notice{Code: "unassigned", Level: plan.Info,
			Title: i18n.T("Hay particiones sin asignar", "Some partitions are unassigned"),
			Body: i18n.F("Nadie puede usar %s hasta que les des un destino aquí. Una VM que las tenga puestas no arrancará.",
				"Nothing can use %s until you give them a purpose here. A VM that has them set will not start.", idle)})
	}
	return out
}

// PlanDisable removes every VF and returns the VRAM to the host. Its OnSuccess
// forgets the saved partitioning.
func PlanDisable(h host.Host, g *model.GPU, save config.Saver) (*plan.Plan, error) {
	if !pci.IsBDF(g.BDF) {
		return nil, i18n.Err("%q no es una dirección PCI.", "%q is not a PCI address.", g.BDF)
	}
	l := read(h, g.BDF)
	have := len(l.g.VFs)
	p := &plan.Plan{Kind: "sriov.disable", GPU: g.BDF, Risk: plan.RiskSafe,
		Title:       i18n.T("Quitar el reparto", "Remove the split"),
		Fingerprint: func() string { l := read(h, g.BDF); return l.digest(l.all()) },
		OnSuccess:   func() error { return save(func(c *config.Card) { c.SRIOV, c.Staged = nil, "" }) }}
	p.Expect(l.digest(l.all()))
	j := &job{live: l, d: diff{create: true}, p: p}
	probe := host.ReadIntOr(h, pci.Dev(g.BDF, "sriov_drivers_autoprobe"), 1)
	if l.g.Driver != "xe" || have == 0 && len(l.parked) == 0 && len(j.leftovers(l)) == 0 && probe == 1 {
		p.Summary = i18n.T("La tarjeta no tiene ninguna partición. Solo se olvida el reparto guardado, si lo hay.", "The card has no partitions. Only the saved split is forgotten, if there is one.")
		p.Rollback = i18n.T("No hace falta: la tarjeta no se toca.", "Not needed: the card is not touched.")
		return p, nil
	}
	p.Summary = i18n.T("Se quitan todas las particiones y su VRAM vuelve al host. La tarjeta sigue funcionando en él con normalidad.",
		"All the partitions are removed and their VRAM goes back to the host, where the card keeps working as usual.")
	p.Rollback = i18n.T("Vuelve a aplicar un reparto en la página Particiones cuando quieras.", "Apply a split again on the Partitions page whenever you want.")
	if have > 0 {
		p.Raise(plan.RiskCaution)
	}
	p.Changes = j.changes()
	if busy, by := l.inUse(l.all()); len(busy) > 0 {
		p.Block("in-use", i18n.T("Hay particiones en uso", "Some partitions are in use"),
			msg("%s: en uso por %s. Si se quitaran ahora, el kernel se quedaría bloqueado esperando, y a veces solo se arregla reiniciando el host.",
				"%s: in use by %s. If they were removed now, the kernel would get stuck waiting, and sometimes only restarting the host fixes it.", vfs(busy), model.Names(by)),
			msg("Apaga %s y vuelve a intentarlo.", "Shut down %s and try again.", model.Names(by)))
	}
	var us []model.User
	for _, v := range l.g.VFs {
		us = append(us, v.Users...)
	}
	j.orphans(us)
	title := i18n.F("Comprobar que nadie usa las particiones (%d) y quitarlas", "Check that nobody uses the partitions (%d) and remove them", have)
	if have == 0 {
		title = i18n.T("Limpiar los restos de un reparto anterior", "Clean up what an earlier split left behind")
	}
	p.Add(step(title, j.clearing(), j.autoprobe(1)))
	p.OnFailure = j.undo
	return p, nil
}

// readyWait is how long Provision waits at boot for xe to finish starting.
var readyWait = 30 * time.Second

// Provision applies a saved partitioning at boot, with the same steps as the
// plan. It does nothing when the card is already in that state, and refuses to
// touch VFs in use.
func Provision(e *plan.Exec, g *model.GPU, want model.SRIOVConfig) error {
	// xe publishes its files last. Without SR-IOV in the firmware they never come.
	ready := func() bool {
		p := detect(e.Host, g.BDF)
		return pci.Driver(e.Host, g.BDF) == "xe" && host.ReadIntOr(e.Host, pci.Dev(g.BDF, "sriov_totalvfs"), 0) > 0 && (p.sched || p.locked || (p.method == "debugfs" && !e.Host.Exists("/sys/kernel/debug/dri")))
	}
	if o := pci.Override(e.Host, g.BDF); (o == "" || o == "xe") && g.HWTotalVFs > 0 && !ready() {
		e.Log("waiting for xe to be ready on %s", g.BDF)
		// What is missing, if anything, is explained by the plan itself.
		if err := e.Wait(readyWait, "xe", ready); err != nil && e.Ctx.Err() != nil {
			return err
		}
	}
	p, err := build(e.Host, g.BDF, want)
	if err != nil {
		return err
	}
	for _, n := range p.Notices {
		switch n.Level {
		case plan.Block:
			return &i18n.Error{Text: msg("%s. %s", "%s. %s", n.Title, n.Body)}
		case plan.Warn, plan.Danger:
			e.Warn("%s", n.Title.EN)
		}
	}
	if len(p.Steps) == 0 {
		e.Log("%s is already split as saved", g.BDF)
		return nil
	}
	for i, s := range p.Steps {
		e.Log("%d/%d %s", i+1, len(p.Steps), s.Title.EN)
		if err = e.Ctx.Err(); err == nil {
			err = s.Run(e)
		}
		if err != nil {
			c := *e
			c.Ctx = context.WithoutCancel(e.Ctx) // a shutdown must not stop the cleanup
			p.OnFailure(&c)
			return err
		}
	}
	return nil
}
