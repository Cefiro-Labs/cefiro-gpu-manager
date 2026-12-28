package boot

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
	"cefiro-gpu-manager/internal/sriov"
)

func modeText(m model.Mode) i18n.Text {
	switch m {
	case model.ModeSRIOV:
		return i18n.T("Repartida para varias VM", "Split for several VMs")
	case model.ModeVFIO:
		return i18n.T("Entera para una VM", "Whole for one VM")
	case model.ModeNone:
		return i18n.T("Apartada: nadie la usa", "Set aside: nobody uses it")
	}
	return i18n.T("Entera en el host", "Whole on the host")
}

// Choice is how a card should start, with what goes with it.
type Choice struct {
	Mode model.Mode
	// Params are kernel parameters to add (true) or remove in the same restart.
	Params map[string]bool
	// Split is what to create at boot, instead of what is saved.
	Split *model.SRIOVConfig
}

// PlanMode chooses what happens to a card from the next boot on; OnSuccess saves it.
//
// The card is never moved between drivers here. Doing it with the host running
// has hung whole machines (ATS), so everything is left ready for a reboot.
func PlanMode(ctx context.Context, h host.Host, info model.HostInfo, g *model.GPU, want Choice, self Self, store *config.Store) (*plan.Plan, error) {
	mode := want.Mode
	if g == nil || !pci.IsBDF(g.BDF) {
		return nil, i18n.Err("Esa tarjeta no existe.", "There is no such card.")
	}
	p := &plan.Plan{Kind: "boot.mode", GPU: g.BDF, Risk: plan.RiskCaution, After: plan.Reboot}
	switch mode {
	case model.ModeXe:
		p.Title = i18n.F("Usar la %s en el host, sin repartir", "Use the %s on the host, unsplit", g.Model)
		p.Summary = i18n.T("La tarjeta arranca con xe, su driver normal: la usan el host y sus contenedores, y aquí puedes monitorizarla, ajustarla y actualizar su firmware.",
			"The card starts with xe, its normal driver: the host and its containers use it, and here you can monitor it, tune it and update its firmware.")
	case model.ModeSRIOV:
		p.Title = i18n.F("Repartir la %s en cada arranque", "Split the %s at every boot", g.Model)
		p.Summary = i18n.T("La tarjeta se queda en el host y, antes de que arranquen las VM, un servicio crea las particiones que tengas guardadas.",
			"The card stays on the host and, before the VMs start, a service creates the partitions you have saved.")
	case model.ModeVFIO:
		p.Title = i18n.F("Reservar la %s entera para una VM", "Reserve the whole %s for a VM", g.Model)
		p.Summary = i18n.T("Desde el arranque la tarjeta queda apartada, sin que el host la toque, para entregarla completa a una sola VM.",
			"From boot on, the card is set apart and the host does not touch it, ready to be handed over whole to a single VM.")
	case model.ModeNone:
		p.Title = i18n.F("Dejar la %s sin driver", "Leave the %s without a driver", g.Model)
		p.Summary = i18n.T("Nadie toma la tarjeta al arrancar, ni el host ni una VM. Sirve para descartarla como causa de un problema sin sacarla del equipo.",
			"Nobody takes the card at boot, neither the host nor a VM. It is useful to rule it out as the cause of a problem without taking it out of the machine.")
	default:
		return nil, i18n.Err("«%s» no es un modo de arranque.", "\"%s\" is not a boot mode.", mode)
	}

	gpus := pci.Discover(h)
	if store != nil {
		for _, o := range gpus {
			pci.RememberVariant(o, nil, store.Card(o).BootPower)
		}
	}
	m := read(ctx, h, info, gpus)
	c := newChange(m, p)
	m.watch(p, self, store, g.BDF)
	if why := m.why(); !why.Empty() {
		p.Block("unsupported", i18n.T("Aquí no se puede elegir", "It cannot be chosen here"), why, i18n.Text{})
		return p, nil
	}
	if live := m.find(g.BDF); live == nil || ids(live) != ids(g) {
		return nil, i18n.Err("La tarjeta ya no está en %s. Recarga la página.", "The card is no longer at %s. Reload the page.", g.BDF)
	}

	if err := m.upToDate(store); err != nil {
		return nil, err
	}
	cfg := store.Get()
	saved := cfg.Card(g)
	was := *saved
	saved.Mode = mode
	decided := mode == model.ModeSRIOV && want.Split != nil
	adopted := mode == model.ModeSRIOV && !decided && (saved.SRIOV == nil || len(saved.SRIOV.VFs) == 0)
	if decided {
		c := *want.Split
		c.VFs = slices.Clone(c.VFs)
		for i := range c.VFs { // a partition that stays keeps its name
			if was.SRIOV != nil && i < len(was.SRIOV.VFs) && c.VFs[i].Label == "" {
				c.VFs[i].Label = was.SRIOV.VFs[i].Label
			}
		}
		saved.SRIOV = &c
	}
	if adopted {
		saved.SRIOV = sriov.Current(g)
		adopted = saved.SRIOV != nil
	}
	cfg.Cards[g.BDF] = saved
	is, will := now(g), m.next(g)
	coming := false // the next boot creates a split that is not there yet
	p.OnSuccess = func() error {
		return store.UpdateCard(g, func(k *config.Card) {
			if k.Mode = mode; adopted || decided {
				k.SRIOV = saved.SRIOV
			}
			switch {
			case mode != model.ModeSRIOV: // a split that was still waiting has not been in force either
			case !coming:
				k.Staged = ""
			case will != mode || decided && !equal(was.SRIOV, saved.SRIOV):
				k.Staged = host.BootID(h)
			}
		})
	}
	// What is saved while the plan runs follows the copy it has just written. Without
	// a service before, that copy goes away if the plan fails, and nothing else would
	// tell the store to go back.
	if !m.svc.installed {
		p.OnFailure = func(e *plan.Exec) {
			c.rollback(e)
			_ = store.Update(func(n *config.Config) error {
				if k := n.Card(g); n.Cards[g.BDF] == k {
					k.Mode, k.SRIOV = was.Mode, was.SRIOV
				}
				return nil
			})
		}
	}

	p.Changes = append(p.Changes, plan.Change{Label: i18n.T("En el próximo arranque", "At the next boot"), Before: modeText(will), After: modeText(mode), Effect: plan.Neutral})
	if will == mode {
		p.Changes[0].Effect = plan.Keep
	}
	if why, fix := platform.Older(h, g.Device); !why.Empty() && g.Driver != "xe" && (mode == model.ModeXe || mode == model.ModeSRIOV) {
		p.Notice(plan.Notice{Code: "old-kernel", Level: plan.Warn, Ack: true, Title: i18n.T("Tu kernel es anterior a esta tarjeta", "Your kernel is older than this card"),
			Body: i18n.T(why.ES+" Con él, lo normal es que el host no pueda manejarla después de reiniciar.", why.EN+" With it, the host will most likely be unable to drive it after the reboot."), Fix: fix})
	}
	options, err := c.choose(want.Params)
	if err != nil {
		return nil, err
	}
	staged := len(c.edits) > 0
	hit := c.clear(g, was.Mode, mode)
	switch mode {
	case model.ModeXe:
		c.toHost(g, is)
	case model.ModeSRIOV:
		if decided && !m.info.IOMMU {
			c.toIsolate(saved.SRIOV)
		}
		live := sriov.Current(g)
		if s := saved.SRIOV; s != nil && len(s.VFs) > 0 {
			// The driver of a partition changes when a VM takes it: only a choice counts.
			coming = len(g.VFs) != len(s.VFs) || live != nil && (!sriov.Same(*live, *s) || !equal(live, s) && (was.Staged == host.BootID(h) || decided && !equal(was.SRIOV, s)))
		}
		var old *model.SRIOVConfig // what it would have created otherwise
		if slices.ContainsFunc(m.conflicts(g, ""), func(k conflict) bool { return k.makes == model.ModeSRIOV }) {
			old = live
		} else if will == model.ModeSRIOV {
			old = was.SRIOV
		}
		c.toSplit(g, is, old, saved.SRIOV, decided)
		if decided {
			c.replaces(g, was.SRIOV, saved.SRIOV)
		}
		if coming && !p.Blocked() && (decided || len(g.VFs) != len(saved.SRIOV.VFs)) {
			c.foresee(g, saved.SRIOV)
		}
		if adopted && !p.Blocked() {
			size := i18n.Partitions(len(saved.SRIOV.VFs))
			n := plan.Notice{Code: "adopted", Level: plan.Info,
				Title: i18n.T("Se guarda el reparto que tienes ahora: "+size.ES, "The split you have now is saved: "+size.EN),
				Body:  i18n.T("Con la misma VRAM y los mismos turnos. Puedes cambiarlo cuando quieras en la página Particiones.", "With the same VRAM and the same GPU time. You can change it whenever you want on the Partitions page.")}
			if g.SRIOV.TurnsDiffer {
				// Usually a script that only sets one of them.
				turns := sriov.TurnsText(*saved.SRIOV)
				n.Level = plan.Warn
				n.Body = i18n.Text{
					ES: "Con la misma VRAM. Los turnos no eran iguales en las dos unidades de la tarjeta, la de gráficos y la de vídeo, o no se podían leer. Desde el próximo arranque las dos tendrán estos:\n\n" + turns.ES,
					EN: "With the same VRAM. The turns were not the same in both units of the card, graphics and video, or they could not be read. From the next boot on both will have these:\n\n" + turns.EN}
				n.Fix = i18n.T("Si no son los que quieres, cámbialos en la página Particiones.", "If they are not the ones you want, change them on the Partitions page.")
			}
			p.Notice(n)
		}
	default:
		c.toReserve(g, is, mode)
	}
	p.Changes = append(p.Changes, options...)
	c.reportConflicts(hit)
	for _, k := range hit {
		if k.unit != "" {
			c.legacyNotice(plan.Notice{Level: plan.Warn, Ack: true,
				Title: i18n.F("%s dejará de ejecutarse al arrancar", "%s will no longer run at boot", k.unit),
				Body:  i18n.T(k.Explain.ES+alsoStops.ES, k.Explain.EN+alsoStops.EN),
				Fix: i18n.T("Solo se desactiva: "+k.File+" y sus scripts se quedan donde están. Para volver a usarlo: "+m.rival(k.unit).on.ES,
					"It is only disabled: "+k.File+" and its scripts stay where they are. To use it again: "+m.rival(k.unit).on.EN)}, k.unit)
		}
	}
	c.reportLeft()
	if p.Blocked() {
		p.Steps = nil
		return p, nil
	}
	if mode == model.ModeSRIOV {
		if err := c.install(self, cfg); err != nil {
			return nil, err
		}
	} else if m.svc.installed && m.svc.dir != "" {
		c.put(file{i18n.T("Avisa al servicio de arranque", "Tells the boot service"), m.svc.dir + "/" + configName, string(cfg.JSON())})
		c.svc.cfg = cfg
	}
	if p.Blocked() {
		p.Steps = nil
		return p, nil
	}
	c.oldLists(g)
	moved := c.bystanders(g)
	c.keep()
	if mode == model.ModeVFIO || mode == model.ModeNone {
		c.onlyThis(g, moved)
	}
	if err := c.finish(); err != nil {
		return nil, err
	}

	stays := is == mode || is == model.ModeXe && mode == model.ModeSRIOV
	if stays && !staged {
		p.After = plan.NextBoot
	}
	c.nothingToDo()
	if p.After == plan.Reboot {
		n := plan.Notice{Code: "staged", Level: plan.Info, Title: i18n.T("Nada cambia hasta que reinicies el host", "Nothing changes until you restart the host"),
			Body: i18n.T("Este plan solo prepara el arranque; la tarjeta sigue como está. Pasarla de un driver a otro con el equipo en marcha ha llegado a colgarlo entero, con todas sus VM, así que Cefiro no lo hace nunca.",
				"This plan only prepares the boot; the card stays as it is. Moving it from one driver to another while the machine is running has hung it completely, with all its VMs, so Cefiro never does it.")}
		if stays {
			n.Body = i18n.T("Este plan solo prepara el arranque; la tarjeta sigue como está. El kernel lee sus opciones una sola vez, al encender.",
				"This plan only prepares the boot; the card stays as it is. The kernel reads its options just once, when the machine starts.")
		}
		p.Notices = append([]plan.Notice{n}, p.Notices...)
		p.AfterDo = append([]plan.Notice{{Code: "reboot", Level: plan.Info,
			Title: i18n.T("Reinicia el host cuando te venga bien", "Restart the host when it suits you"),
			Body:  i18n.T("Al volver, la página Arranque te dirá si la tarjeta ha quedado como querías.", "Once it is back, the Boot page tells you whether the card ended up the way you wanted.")}}, p.AfterDo...)
	} else if coming {
		n := plan.Notice{Code: "reboot", Level: plan.Info, Title: i18n.T("Reinicia el host cuando te venga bien", "Restart the host when it suits you"),
			Body: i18n.T("Las particiones se crean al arrancar. Hasta entonces no existen, y no se las puedes dar a ninguna VM.", "The partitions are created at boot. Until then they do not exist, and you cannot give them to any VM.")}
		if len(g.VFs) > 0 {
			n.Body = i18n.T("El reparto nuevo se crea al arrancar. Hasta entonces sigue el de ahora.", "The new split is created at boot. Until then the current one stays.")
		}
		p.AfterDo = append([]plan.Notice{n}, p.AfterDo...)
	}
	p.Rollback = m.wayBack(mode)
	return p, nil
}

// reportConflicts tells which settings of others are being set aside, and stops
// at the ones that only the person can remove.
func (c *change) reportConflicts(hit []conflict) {
	var done, left, how i18n.Text
	add := func(to *i18n.Text, es, en string) {
		if !to.Empty() {
			es, en = "\n\n"+es, "\n\n"+en
		}
		to.ES, to.EN = to.ES+es, to.EN+en
	}
	for _, k := range hit {
		to := &done
		switch {
		case k.unit != "":
			continue
		case !k.hand.Empty():
			to = &left
			if !strings.Contains(how.EN, k.hand.EN) {
				add(&how, k.hand.ES, k.hand.EN)
			}
		}
		add(to, k.File+": "+k.Line+". "+k.Explain.ES, k.File+": "+k.Line+". "+k.Explain.EN)
	}
	if !left.Empty() {
		c.p.Block("by-hand", i18n.T("Hay un ajuste que lo impediría y que tienes que quitar tú", "A setting would prevent this and you have to remove it yourself"), left, how)
	}
	if !done.Empty() {
		c.p.Notice(plan.Notice{Code: "conflicts", Level: plan.Warn, Ack: true,
			Title: i18n.T("Hay ajustes de antes que lo impedirían", "There are earlier settings that would prevent this"), Body: done,
			Fix: i18n.T("El plan los aparta: las líneas quedan comentadas en su archivo, no borradas, y los parámetros del kernel se quitan. De cada archivo que no es de Cefiro se guarda antes una copia.",
				"The plan sets them aside: lines are commented out in their file, not deleted, and kernel parameters are removed. A copy of every file that is not Cefiro's is kept first.")})
	}
}

// legacyNotice is about another service that splits the card. There may be more
// than one, and each is accepted on its own.
func (c *change) legacyNotice(n plan.Notice, unit string) {
	n.Code = "legacy"
	if slices.ContainsFunc(c.p.Notices, func(o plan.Notice) bool { return o.Code == n.Code }) {
		n.Code += "-" + unit
	}
	c.p.Notice(n)
}

// alsoStops is what somebody may lose with a script that is disabled.
var alsoStops = i18n.T(" Si hace algo más al arrancar, también dejará de hacerse.", " If it does anything else at boot, that will stop too.")

// reportLeft names the reservations that go away because their card has moved.
func (c *change) reportLeft() {
	var es, en []string
	for _, s := range c.m.leftBehind() {
		t := modeText(s.Mode)
		es = append(es, fmt.Sprintf("%s (%s): %s.", s.BDF, s.IDs, t.ES))
		en = append(en, fmt.Sprintf("%s (%s): %s.", s.BDF, s.IDs, t.EN))
	}
	if len(es) == 0 {
		return
	}
	c.p.Notice(plan.Notice{Code: "stale", Level: plan.Warn,
		Title: i18n.T("Se quitan las reservas de tarjetas que ya no están en su sitio", "The reservations of cards that are no longer in their place are removed"),
		Body: i18n.Text{
			ES: strings.Join(es, "\n") + "\n\nEn esas direcciones ya no hay nada, o hay otra cosa. Si se quedaran, una tarjeta igual que apareciera ahí quedaría apartada sin que nadie lo hubiera elegido.",
			EN: strings.Join(en, "\n") + "\n\nThere is nothing at those addresses any more, or something else. If they stayed, an identical card that turned up there would be set aside without anyone having chosen it."},
		Fix: i18n.T("Si solo has sacado la tarjeta por un tiempo, cuando vuelva arrancará en el host: tendrás que elegir otra vez su modo.",
			"If you only took the card out for a while, it will start on the host when it is back: you will have to choose its mode again.")})
}

func feature(es, en string, gain bool) plan.Change {
	yes, no := i18n.T("Disponible", "Available"), i18n.T("No disponible", "Not available")
	if gain {
		return plan.Change{Label: i18n.T(es, en), Before: no, After: yes, Effect: plan.Gain}
	}
	return plan.Change{Label: i18n.T(es, en), Before: yes, After: no, Effect: plan.Loss}
}

// hostFeatures are the things that only work while xe has the card.
func (c *change) hostFeatures(g *model.GPU, is model.Mode, gain bool) {
	had := is == model.ModeXe || is == model.ModeSRIOV
	if had == gain {
		return
	}
	use := feature("Uso por el host y sus contenedores", "Use by the host and its containers", gain)
	if who := guestNames(g.Users); !who.Empty() && !gain {
		use.Note = i18n.T("Quién la usa: "+who.ES+".", "Used by: "+who.EN+".")
	}
	c.p.Changes = append(c.p.Changes,
		feature("Temperaturas, consumo y ajustes desde aquí", "Temperatures, power and tuning from here", gain),
		feature("Actualizar el firmware desde aquí", "Firmware updates from here", gain), use)
}

// guestNames lists the VMs and containers among the users of a device.
func guestNames(us []model.User) i18n.Text {
	return model.Names(slices.DeleteFunc(slices.Clone(us), func(u model.User) bool { return u.Kind == "process" }))
}

// orphans tells which guests lose their virtual function when only the first ones are
// left. Those that lose none are told by nobody: it is not about them.
func (c *change) orphans(g *model.GPU, left int) {
	if len(g.VFs) <= left {
		return
	}
	var us []model.User
	for _, v := range g.VFs[left:] {
		us = append(us, v.Users...)
	}
	ch := plan.Change{Label: i18n.T("Particiones", "Partitions"), Before: i18n.F("%d ahora mismo", "%d right now", len(g.VFs)), After: i18n.T("Ninguna", "None"), Effect: plan.Loss}
	who := guestNames(us)
	if !who.Empty() {
		ch.Note = i18n.T("Quién las usa: "+who.ES+". No arrancarán hasta que les quites ese dispositivo.", "Used by: "+who.EN+". They will not start until you remove that device from them.")
	}
	if left > 0 {
		if who.Empty() {
			return // the row with the sizes already says how many there will be
		}
		ch.After = i18n.F("%d", "%d", left)
		ch.Note = i18n.T("Pierden la suya: "+who.ES+". No arrancarán hasta que les des otra o les quites ese dispositivo.", "They lose theirs: "+who.EN+". They will not start until you give them another one or remove that device from them.")
	}
	c.p.Changes = append(c.p.Changes, ch)
}

func (c *change) toHost(g *model.GPU, is model.Mode) {
	c.release(g)
	c.hostFeatures(g, is, true)
	c.orphans(g, 0)
}

// equal tells whether two splits are the same, down to who each partition is for.
func equal(a, b *model.SRIOVConfig) bool {
	return a != nil && b != nil && sriov.Same(*a, *b) &&
		slices.EqualFunc(a.VFs, b.VFs, func(x, y model.VFConfig) bool { return cmp.Or(x.Driver, "vfio-pci") == cmp.Or(y.Driver, "vfio-pci") })
}

// toIsolate deals with a split chosen while the IOMMU is off. No VM can take a
// partition then, so the ready-made ones are for the host. When this very plan turns
// it on they are for the VMs.
func (c *change) toIsolate(want *model.SRIOVConfig) {
	if c.isolates() {
		for i := range want.VFs {
			if want.VFs[i].Driver == "xe" {
				want.VFs[i].Driver = "vfio-pci"
			}
		}
		c.p.Notice(iommuBIOS())
		return
	}
	if !slices.ContainsFunc(want.VFs, func(v model.VFConfig) bool { return v.Driver == "xe" }) {
		return
	}
	fix := c.m.iommuFix()
	c.p.Notice(plan.Notice{Code: "iommu-host", Level: plan.Warn, Ack: true,
		Title: i18n.T("La IOMMU está apagada: ninguna VM podrá recibir estas particiones", "The IOMMU is off: no VM will be able to take these partitions"),
		Body: i18n.T("Es la parte del procesador que aísla un dispositivo para entregarlo a una VM. Sin ella, las particiones se crean para el host y sus contenedores.",
			"It is the part of the processor that isolates a device so it can be handed to a VM. Without it, the partitions are created for the host and its containers."),
		Fix: i18n.T(fix.ES+" Si ya has creado las particiones, elige después «Una máquina virtual» para cada una en la página Particiones.",
			fix.EN+" If you have already created the partitions, then choose \"A virtual machine\" for each of them on the Partitions page.")})
}

// foresee adds what the split itself has to say: it is going to be created with
// nobody watching.
func (c *change) foresee(g *model.GPU, want *model.SRIOVConfig) {
	for _, n := range sriov.Foresee(c.m.h, g.BDF, *want) {
		if n.Code != "iommu-off" || !c.isolates() {
			c.p.Notice(n)
		}
	}
}

// replaces tells which split goes away when another one is chosen.
func (c *change) replaces(g *model.GPU, saved, want *model.SRIOVConfig) {
	n := plan.Notice{Code: "replaces", Level: plan.Warn, Ack: true,
		Title: i18n.T("Sustituye el reparto que tienes guardado", "It replaces the split you have saved")}
	old := saved
	if old == nil || len(old.VFs) == 0 {
		old = sriov.Current(g)
		n.Title = i18n.T("Sustituye el reparto que tienes ahora", "It replaces the split you have now")
	}
	if c.p.Blocked() || old == nil || equal(old, want) {
		return
	}
	t := sriov.SplitText(*old)
	n.Body = i18n.T("Desde el próximo arranque deja de existir este, y Cefiro no guarda copia:\n\n"+t.ES, "From the next boot on this one is gone, and Cefiro keeps no copy:\n\n"+t.EN)
	n.Fix = i18n.T("Si crees que querrás volver a él, apúntalo.", "If you may want to go back to it, write it down.")
	c.p.Notice(n)
}

// toSplit creates a split at every boot. old is what the next one would have created.
func (c *change) toSplit(g *model.GPU, is model.Mode, old, want *model.SRIOVConfig, decided bool) {
	m := c.m
	c.release(g)
	switch {
	case g.HWTotalVFs == 0 && g.NextVFs == 0:
		c.p.Block("no-sriov", i18n.T("El firmware de esta tarjeta no permite repartirla", "This card's firmware does not allow splitting it"),
			i18n.T("La tarjeta no anuncia ninguna partición. Eso lo decide una parte de su firmware, FWDATA.", "The card announces no partitions. That is up to one part of its firmware, FWDATA."),
			i18n.T("Mira en la página Firmware qué versiones de FWDATA lo permiten para tu placa.", "Check on the Firmware page which FWDATA versions allow it for your board."))
		return
	case g.Driver == "xe" && g.TotalVFs == 0 && g.HWTotalVFs > 0 && !has(m.line, param{key: "xe.max_vfs", val: "0"}) && !m.maxVFsOff():
		c.p.Block("no-sriov", i18n.T("El kernel de este host no permite repartirla", "This host's kernel does not allow splitting it"),
			i18n.F("La tarjeta admite %d particiones, pero su driver no ofrece ninguna en el kernel %s.", "The card takes %d partitions, but its driver offers none on kernel %s.", g.HWTotalVFs, m.info.Kernel),
			i18n.T("Hace falta un kernel 6.17 o posterior.", "It takes kernel 6.17 or later."))
		return
	case want != nil && g.Driver == "xe" && g.Room() > 0 && len(want.VFs) > g.Room():
		c.p.Block("too-many", i18n.F("El reparto guardado tiene %d particiones y la tarjeta solo admite %d", "The saved split has %d partitions and the card only takes %d", len(want.VFs), g.Room()),
			i18n.T("Así no se puede crear al arrancar, y te quedarías sin ninguna.", "It cannot be created at boot like this, and you would be left with none."),
			i18n.T("Haz otro reparto en la página Particiones y vuelve aquí.", "Make another split on the Partitions page and come back."))
		return
	}
	c.hostFeatures(g, is, true)
	if want == nil || len(want.VFs) == 0 {
		c.p.Notice(plan.Notice{Code: "no-partition", Level: plan.Warn,
			Title: i18n.T("Todavía no has decidido el reparto", "You have not decided how to split it yet"),
			Body: i18n.T("El servicio queda instalado, pero sin un reparto guardado no crea ninguna partición: la tarjeta arranca entera en el host.",
				"The service is installed, but without saved settings it splits nothing: the card starts whole on the host."),
			Fix: i18n.T("Hazlo en la página Particiones cuando la tarjeta esté en el host. A partir de ahí se repetirá en cada arranque.", "Do it on the Partitions page once the card is on the host. From then on it is repeated at every boot.")})
		return
	}
	ch := plan.Change{Label: i18n.T("Particiones al arrancar", "Partitions at boot"), Before: i18n.T("Ninguna", "None"), After: sriov.Sizes(*want), Effect: plan.Gain,
		Note: i18n.T("Es el reparto que tienes guardado. Está listo antes de que arranquen las VM. Si algo falla, solo dejan de arrancar las VM que usan una partición.", "It is the split you have saved. It is ready before the VMs start. If something fails, only the VMs that use a partition do not start.")}
	if decided {
		ch.Note = i18n.T("Es el reparto que has elegido. Está listo antes de que arranquen las VM. Si algo falla, solo dejan de arrancar las VM que usan una partición.", "It is the split you have chosen. It is ready before the VMs start. If something fails, only the VMs that use a partition do not start.")
	}
	if old != nil && len(old.VFs) > 0 {
		ch.Before, ch.Effect = sriov.Sizes(*old), plan.Neutral
		if equal(old, want) {
			ch.Effect = plan.Keep
		} else if len(want.VFs) < len(old.VFs) {
			ch.Effect = plan.Loss
		}
	}
	c.p.Changes = append(c.p.Changes, ch)
	c.orphans(g, len(want.VFs))
}

// maxVFsOff reports whether a module option hides the partitions.
func (m *machine) maxVFsOff() bool {
	return slices.ContainsFunc(m.modprobeFiles(), func(p string) bool {
		return slices.ContainsFunc(strings.Split(text(m.h, p), "\n"), func(l string) bool {
			f := strings.Fields(l)
			return len(f) > 2 && f[0] == "options" && f[1] == "xe" && slices.Contains(f[2:], "max_vfs=0")
		})
	})
}

// release undoes our own reservation of a card, whichever way it was made.
func (c *change) release(g *model.GPU) {
	m := c.m
	switch m.info.Platform {
	case model.TrueNAS:
		if slices.Contains(m.nas.Isolated, g.BDF) {
			c.isolate(slices.DeleteFunc(slices.Clone(m.nas.Isolated), func(b string) bool { return b == g.BDF }))
		}
	case model.Unraid:
		if old := text(m.h, unraidVFIO); slices.ContainsFunc(devices(old, "BIND"), func(d string) bool { return slices.Contains(strings.Split(d, "|"), g.BDF) }) {
			c.put(file{unraidTitle, unraidVFIO, without(old, "BIND", g.BDF, m.audioOf(g))})
		}
	default:
		c.held = m.others(g)
		return
	}
	c.allow(g)
}

// allow lets xe take the model of a card again.
func (c *change) allow(g *model.GPU) {
	for _, v := range values(c.m.line, "xe.force_probe") {
		if blocks([]string{v}, g) {
			c.edits = append(c.edits, edit{param{key: "xe.force_probe", val: v, list: true}, false})
		}
	}
}

// others are the devices reserved for other cards that are still in their place.
func (m *machine) others(g *model.GPU) []entry {
	return slices.DeleteFunc(slices.Clone(m.held), func(e entry) bool {
		return e.bdf == g.BDF || e.owner == g.BDF || g.Audio != "" && e.bdf == g.Audio || m.stale(e)
	})
}

var unraidTitle = i18n.T("Cambia la lista de dispositivos que Unraid reserva al arrancar", "Changes the list of devices that Unraid reserves at boot")

// isolate gives TrueNAS the whole list of graphics cards reserved for VMs. It
// rebuilds its boot image by itself, which takes a while.
func (c *change) isolate(list []string) {
	m := c.m
	c.isolated = list
	set := func(l []string) host.Cmd {
		return onHost("midclt", "call", "system.advanced.update_gpu_pci_ids", jsonText(append([]string{}, l...)))
	}
	check := func(e *plan.Exec) error {
		n := *m
		n.h, n.ctx = e.Host, e.Ctx
		if n.readNAS(); n.nas.err != nil {
			return n.nas.err
		}
		if !slices.Equal(n.nas.Isolated, list) {
			return i18n.Err("TrueNAS no ha guardado la lista de tarjetas aisladas.", "TrueNAS did not save the list of isolated cards.")
		}
		return nil
	}
	c.service = append(c.service, func() {
		c.command(i18n.T("Cambia los «Dispositivos GPU aislados» de TrueNAS, que rehace su imagen de arranque", "Changes TrueNAS's \"Isolated GPU Device(s)\", which rebuilds its boot image"),
			check, []host.Cmd{set(m.nas.Isolated)}, set(list))
	})
}

var iommuOn = param{key: "intel_iommu", val: "on", list: true}

// isolates reports whether the next boot turns the IOMMU on, by this plan or by one
// before it. With the option already in force it is the BIOS that keeps it off.
func (c *change) isolates() bool {
	return c.m.intel() && has(c.after().line, iommuOn) && !has(c.m.info.Cmdline, iommuOn)
}

func iommuBIOS() plan.Notice {
	return plan.Notice{Code: "iommu-bios", Level: plan.Warn, Ack: true,
		Title: i18n.T("La IOMMU está apagada y se enciende al reiniciar", "The IOMMU is off and is turned on by the reboot"),
		Body: i18n.T("Es la parte del procesador que aísla un dispositivo para entregarlo a una VM. El parámetro intel_iommu=on solo funciona si «VT-d» está activado en la BIOS, y eso no se puede ver desde aquí.",
			"It is the part of the processor that isolates a device so it can be handed to a VM. The intel_iommu=on parameter only works if \"VT-d\" is on in the BIOS, and that cannot be seen from here."),
		Fix: i18n.T("Compruébalo en la BIOS durante el reinicio.", "Check it in the BIOS during the restart.")}
}

// iommuFix tells how to turn the IOMMU on, on this machine.
func (m *machine) iommuFix() i18n.Text {
	switch {
	case m.info.CPUVendor == "intel" && has(m.info.Cmdline, iommuOn):
		return i18n.T("Activa «VT-d» en la BIOS.", "Turn on \"VT-d\" in the BIOS.")
	case m.info.CPUVendor == "intel":
		return i18n.T("Activa «VT-d» en la BIOS y, si sigue igual, añade el parámetro intel_iommu=on en la página Arranque.", "Turn on \"VT-d\" in the BIOS and, if that is not enough, add the intel_iommu=on parameter on the Boot page.")
	}
	return i18n.T("Activa «SVM» e «IOMMU» (AMD-Vi) en la BIOS.", "Turn on \"SVM\" and \"IOMMU\" (AMD-Vi) in the BIOS.")
}

// toReserve keeps the card away from xe: for a VM, or for nobody.
func (c *change) toReserve(g *model.GPU, is, mode model.Mode) {
	m, p := c.m, c.p
	whole := mode == model.ModeVFIO
	c.hostFeatures(g, is, false)
	c.orphans(g, 0)
	if whole {
		before := i18n.T("Nada, o una partición", "Nothing, or a partition")
		if who, _ := g.Owners(); len(who) > 0 {
			before = i18n.T("La tarjeta, quitándosela al host en marcha", "The card, taken from the host while it runs")
		}
		p.Changes = append(p.Changes, plan.Change{Label: i18n.T("Lo que recibe la VM", "What the VM gets"), Before: before,
			After: i18n.T("La tarjeta entera: toda la VRAM, las salidas de vídeo y el sonido por HDMI/DisplayPort", "The whole card: all the VRAM, the video outputs and sound over HDMI/DisplayPort"), Effect: plan.Gain})
	}
	if g.BootVGA {
		c.display(g, whole)
	}
	if whole && !m.info.IOMMU && c.isolates() {
		p.Notice(iommuBIOS())
	} else if whole && !m.info.IOMMU {
		p.Block("iommu", i18n.T("La IOMMU está apagada", "The IOMMU is off"),
			i18n.T("Es la parte del procesador que aísla un dispositivo para entregarlo a una VM. Sin ella ninguna VM puede recibir la tarjeta.", "It is the part of the processor that isolates a device so it can be handed to a VM. Without it no VM can receive the card."), m.iommuFix())
		return
	}
	if peers := m.strangers(g); whole && len(peers) > 0 {
		p.Raise(plan.RiskDanger)
		p.Notice(plan.Notice{Code: "group", Level: plan.Danger, Ack: true,
			Title: i18n.T("La tarjeta comparte grupo con otros dispositivos", "The card shares its group with other devices"),
			Body: i18n.F("Un grupo IOMMU es lo mínimo que se puede entregar a una VM. En el de esta tarjeta están también: %s. Al arrancar la VM, el host los pierde a la vez; si entre ellos hay un disco o la tarjeta de red, el host se queda sin él.",
				"An IOMMU group is the smallest thing that can be handed to a VM. This card's group also has: %s. When the VM starts the host loses them too; if one of them is a disk or the network card, the host is left without it.", strings.Join(peers, ", ")),
			Fix: i18n.T("Prueba otra ranura PCIe o activa ACS en la BIOS.", "Try another PCIe slot or turn on ACS in the BIOS.")})
	}
	// The public FWDATA of 203.37 and later leaves Intel's B50 with two. There is none for
	// the boards of others.
	if whole && g.Device == "e212" && g.SubVendor == "8086" && g.HWTotalVFs > 2 {
		p.Notice(plan.Notice{Code: "firmware-from-vm", Level: plan.Warn, Ack: true,
			Title: i18n.T("El driver de Windows puede cambiar el firmware desde la VM", "The Windows driver can change the firmware from the VM"),
			Body: i18n.F("Con la tarjeta entera, el instalador del driver de Intel dentro de una VM con Windows puede escribir en ella el firmware que trae, sin preguntar. La tuya ofrece %d particiones y las versiones públicas recientes la dejan en 2.",
				"With the whole card, Intel's driver installer inside a Windows VM can write the firmware it carries onto it, without asking. Yours offers %d partitions and recent public versions leave it with 2.", g.HWTotalVFs),
			Fix: i18n.T("Ten antes en la biblioteca la imagen de la configuración que lleva ahora (página Firmware, «Conseguir firmware»): es lo que permite volver a ponerla. Después comprueba el número de particiones cuando la tarjeta vuelva al host.",
				"First have the image of the configuration it has now in the library (Firmware page, \"Get firmware\"): that is what lets you put it back. Then check the number of partitions when the card is back on the host.")})
	}
	if whole && g.ATS == "on" && !has(c.after().line, param{key: "pci", val: "noats", list: true}) {
		p.Notice(plan.Notice{Code: "ats", Level: plan.Warn,
			Title: i18n.T("Hay equipos que se cuelgan al encender o apagar la VM", "Some machines hang when the VM is started or stopped"),
			Body: i18n.T("Pasa en algunos hosts con una Arc entera en una VM y una función PCIe llamada ATS activa, como aquí. Varios usuarios lo resolvieron con el parámetro pci=noats; Intel no lo ha confirmado.",
				"It happens on some hosts with a whole Arc in a VM and a PCIe feature called ATS on, as it is here. Several users solved it with the pci=noats parameter; Intel has not confirmed it."),
			Fix: i18n.T("Está entre las opciones de este modo: márcalo y vuelve a revisar el plan, y vale con el mismo reinicio.", "It is among the options of this mode: tick it and review the plan again, and the same restart is enough.")})
	}
	twins := m.twins(g)

	switch m.info.Platform {
	case model.TrueNAS:
		if whole {
			c.allow(g)
			c.reserveNAS(g)
		} else {
			c.forbid(g, twins)
		}
	case model.Unraid:
		if whole {
			c.allow(g)
			old := devices(text(m.h, unraidVFIO), "BIND")
			list := []string{}
			for _, d := range old {
				if !slices.Contains(strings.Split(d, "|"), g.BDF) && (g.Audio == "" || !slices.Contains(strings.Split(d, "|"), g.Audio)) {
					list = append(list, d)
				}
			}
			list = append(list, g.BDF+"|"+g.Vendor+":"+g.Device)
			if a := m.audioOf(g); a != "" {
				list = append(list, a+"|"+audioID)
			}
			if slices.Sort(list); !slices.Equal(list, slices.Sorted(slices.Values(old))) {
				c.put(file{unraidTitle, unraidVFIO, "BIND=" + strings.Join(list, " ") + "\n"})
			}
		} else {
			c.release(g)
			c.forbid(g, twins)
		}
	default:
		c.held = append(m.others(g), m.reservation(g, mode)...)
		slices.SortFunc(c.held, byAddress)
	}
	if whole {
		p.AfterDo = append(p.AfterDo, m.giveToVM(g)...)
	}
}

func byAddress(a, b entry) int { return strings.Compare(a.bdf, b.bdf) }

// reservation keeps a card away from xe by its address: with its sound device for a
// VM, or alone for nobody.
func (m *machine) reservation(g *model.GPU, mode model.Mode) []entry {
	if mode != model.ModeVFIO {
		return []entry{{bdf: g.BDF, ids: ids(g), driver: "none"}}
	}
	es := []entry{{bdf: g.BDF, ids: ids(g), driver: "vfio-pci"}}
	if a := m.audioOf(g); a != "" {
		es = append(es, entry{bdf: a, ids: m.audioIDs(a), driver: "vfio-pci", owner: g.BDF})
	}
	return es
}

// onlyThis tells that the other cards of the same model stay out of it, if they do.
func (c *change) onlyThis(g *model.GPU, moved []string) {
	still := slices.DeleteFunc(c.m.twins(g), func(b string) bool { return slices.Contains(moved, b) })
	if len(still) > 0 {
		c.p.Notice(plan.Notice{Code: "twins", Level: plan.Info, Title: i18n.T("Solo esta tarjeta", "Only this card"),
			Body: i18n.F("Tienes otra del mismo modelo (%s) que no cambia: la reserva va por la dirección %s, no por el modelo. Si mueves la tarjeta de ranura habrá que volver a elegir.",
				"You have another one of the same model (%s) and it does not change: the reservation goes by the address %s, not by the model. If you move the card to another slot you will have to choose again.", strings.Join(still, ", "), g.BDF)})
	}
}

// oldLists sets aside the ids of what the host is using now. A list left from before
// does nothing while nobody loads vfio-pci early, but reserving a card does that, and
// the list would then take those devices from the host: the other card, or a network
// card that shares nothing with it.
func (c *change) oldLists(g *model.GPU) {
	m := c.m
	if m.vfioEarly() || !c.after().vfioEarly() {
		return
	}
	var found []string
	all, _ := m.h.ReadDir("/sys/bus/pci/devices")
	for _, bdf := range all {
		if d := pci.Driver(m.h, bdf); d == "" || d == "vfio-pci" || bdf == g.BDF || bdf == g.Audio || pci.IsVF(m.h, bdf) {
			continue
		}
		o := &model.GPU{BDF: bdf}
		o.Vendor, o.Device, o.SubVendor, o.SubDevice = pci.ID(m.h, bdf)
		after := c.after()
		for _, k := range append(after.modprobeConflicts(o), after.lineConflicts(o, "")...) {
			if k.makes == model.ModeVFIO {
				c.setAside(i18n.T("Saca de una lista antigua de vfio-pci lo que usa el host", "Takes what the host uses out of an old vfio-pci list"), k)
				found = append(found, bdf+": "+k.File+": "+k.Line)
			}
		}
	}
	if len(found) > 0 {
		list := strings.Join(found, "\n")
		c.p.Notice(plan.Notice{Code: "ids-aside", Level: plan.Info, Title: i18n.T("Se aparta una lista antigua que ahora empezaría a contar", "An old list that would now start to count is set aside"),
			Body: i18n.F("Reservar una tarjeta carga vfio-pci antes que los demás drivers. Una lista de identificadores que hasta ahora no hacía nada quitaría entonces esto al host:\n%[1]s\n\nEl plan lo saca de la lista, y así sigue como está.",
				"Reserving a card loads vfio-pci before the other drivers. A list of ids that did nothing until now would then take this from the host:\n%[1]s\n\nThe plan takes it out of the list, so it stays as it is.", list),
			Fix: i18n.T("De cada archivo que cambia se guarda antes una copia.", "A copy of every file that changes is kept first.")})
	}
}

// bystanders looks at how the other cards will start. What is set aside for this
// one may have been deciding about them too: a card that was reserved stays so, now
// by its address, and any other change is told. It returns the cards that change.
func (c *change) bystanders(g *model.GPU) (moved []string) {
	var kept, changed i18n.Text
	line := func(t *i18n.Text, o *model.GPU, es, en string) {
		t.ES, t.EN = t.ES+"\n"+o.BDF+" ("+o.Model+"): "+es+".", t.EN+"\n"+o.BDF+" ("+o.Model+"): "+en+"."
	}
	for _, o := range c.m.gpus {
		was := c.m.next(o)
		if o.BDF == g.BDF || c.after().next(o) == was {
			continue
		}
		if held := c.held; c.m.image != nil && (was == model.ModeVFIO || was == model.ModeNone) {
			c.held = append(slices.Clone(held), c.m.reservation(o, was)...)
			slices.SortFunc(c.held, byAddress)
			if c.after().next(o) == was {
				line(&kept, o, modeText(was).ES, modeText(was).EN)
				continue
			}
			c.held = held
		}
		a, b := modeText(was), modeText(c.after().next(o))
		line(&changed, o, "de «"+a.ES+"» a «"+b.ES+"»", "from \""+a.EN+"\" to \""+b.EN+"\"")
		moved = append(moved, o.BDF)
	}
	if !kept.Empty() {
		c.p.Notice(plan.Notice{Code: "others-kept", Level: plan.Info, Title: i18n.T("Otra tarjeta compartía estos ajustes y seguirá igual", "Another card shared these settings and will stay the same"),
			Body: i18n.Text{
				ES: "Algún ajuste que el plan aparta valía también para otra tarjeta. Para que no cambie, el plan la deja apartada por su dirección:\n" + kept.ES,
				EN: "Some setting that the plan sets aside also applied to another card. To keep it from changing, the plan sets that card apart by its address:\n" + kept.EN},
			Fix: i18n.T("Si quieres otra cosa para ella, elige su modo en la página Arranque.", "If you want something else for it, choose its mode on the Boot page.")})
	}
	if !changed.Empty() {
		c.p.Notice(plan.Notice{Code: "others", Level: plan.Warn, Ack: true, Title: i18n.T("También cambia otra tarjeta", "Another card changes too"),
			Body: i18n.Text{
				ES: "Con este plan, en el próximo arranque también cambia:\n" + changed.ES + "\n\nLas VM que usen esa tarjeta o sus particiones pueden no arrancar.",
				EN: "With this plan, at the next boot this changes too:\n" + changed.EN + "\n\nThe VMs that use that card or its partitions may not start."},
			Fix: i18n.T("Aplica este plan, elige después el modo de esa otra tarjeta en la página Arranque y reinicia solo al final.", "Apply this plan, then choose the mode of that other card on the Boot page, and restart only at the end.")})
	}
	return moved
}

// display warns about losing the screen of the host.
func (c *change) display(g *model.GPU, whole bool) {
	p := c.p
	p.Raise(plan.RiskDanger)
	p.Changes = append(p.Changes, plan.Change{Label: i18n.T("Pantalla del host", "Host screen"), Before: i18n.T("Sale por esta tarjeta", "Goes out through this card"),
		After: map[bool]i18n.Text{true: i18n.T("Se congela al arrancar Linux", "Freezes when Linux starts"), false: i18n.T("Como mucho, texto básico", "Basic text at best")}[whole], Effect: plan.Loss})
	body := i18n.T("El host usa esta tarjeta para su pantalla. Verás el menú de arranque y poco más: en cuanto Linux aparta la tarjeta, la imagen se congela y no vuelve. El equipo sigue funcionando, pero solo llegarás a él por la red.",
		"The host uses this card for its screen. You will see the boot menu and little else: as soon as Linux sets the card apart, the image freezes and does not come back. The machine keeps working, but you can only reach it over the network.")
	if !whole {
		body = i18n.T("El host usa esta tarjeta para su pantalla. Sin driver debería quedar la imagen básica que deja la BIOS, pero no lo hemos comprobado: cuenta con llegar al equipo solo por la red.",
			"The host uses this card for its screen. Without a driver the basic image left by the BIOS should remain, but we have not verified it: count on reaching the machine only over the network.")
	}
	p.Notice(plan.Notice{Code: "display", Level: plan.Danger, Ack: true,
		Title: i18n.T("El host se queda sin pantalla", "The host is left without a screen"), Body: body,
		Fix: i18n.T("Antes de reiniciar comprueba que entras por SSH o por la web del sistema desde otro equipo. Si la placa tiene gráfica integrada, conéctale la pantalla y elígela como principal en la BIOS.",
			"Before restarting, check that you can get in over SSH or the system's web page from another computer. If the board has integrated graphics, connect the screen to it and choose it as the primary one in the BIOS.")})
	if whole && c.m.asksPassword() {
		p.Notice(plan.Notice{Code: "disk-password", Level: plan.Danger, Ack: true,
			Title: i18n.T("No verás la petición de contraseña del disco", "You will not see the disk's password prompt"),
			Body: i18n.T("Este host tiene discos cifrados en /etc/crypttab. Si alguno pide la contraseña al arrancar, lo hará cuando la pantalla ya esté congelada y el arranque se quedará esperando.",
				"This host has encrypted disks in /etc/crypttab. If one of them asks for its password at boot, it will do so once the screen is already frozen, and the boot will wait there."),
			Fix: i18n.T("Asegúrate de poder desbloquearlo de otra manera (dropbear por SSH, TPM, un archivo de clave) o usa otra gráfica para la pantalla.", "Make sure you can unlock it some other way (dropbear over SSH, TPM, a key file) or use another graphics card for the screen.")})
	}
}

// asksPassword reports whether some encrypted disk has no key of its own.
func (m *machine) asksPassword() bool {
	for l := range strings.Lines(text(m.h, "/etc/crypttab")) {
		f := strings.Fields(l)
		if len(f) >= 2 && f[0][0] != '#' && (len(f) == 2 || f[2] == "none" || f[2] == "-") {
			return true
		}
	}
	return false
}

// reserveNAS isolates the card with TrueNAS's own setting, checking first what
// its middleware would refuse.
func (c *change) reserveNAS(g *model.GPU) {
	m, p := c.m, c.p
	list := append([]string{}, m.nas.Isolated...)
	if slices.Contains(list, g.BDF) {
		return
	}
	list = append(list, g.BDF)
	var choices map[string]json.RawMessage
	if err := m.midclt(&choices, "system.advanced.get_gpu_pci_choices"); err == nil {
		left, known := 0, false
		for _, raw := range choices {
			var o struct {
				Slot     string `json:"pci_slot"`
				Critical bool   `json:"uses_system_critical_devices"`
				Reason   string `json:"critical_reason"`
			}
			if json.Unmarshal(raw, &o) != nil {
				known = true // an older answer, with the address alone
				left++
				continue
			}
			if o.Slot == g.BDF {
				known = true
				if o.Critical {
					p.Block("critical", i18n.T("TrueNAS no deja aislar esta tarjeta", "TrueNAS does not allow isolating this card"),
						i18n.F("Comparte grupo con piezas que el host necesita: %s", "It shares a group with parts the host needs: %s", o.Reason),
						i18n.T("Prueba otra ranura PCIe o activa ACS en la BIOS.", "Try another PCIe slot or turn on ACS in the BIOS."))
					return
				}
			}
			if !slices.Contains(list, o.Slot) {
				left++
			}
		}
		if !known {
			p.Block("unknown-gpu", i18n.T("TrueNAS no ve esta tarjeta como gráfica", "TrueNAS does not see this card as a graphics card"),
				i18n.T("No aparece entre las que se pueden aislar.", "It is not among the ones that can be isolated."), i18n.Text{})
			return
		}
		if left == 0 {
			p.Block("last-gpu", i18n.T("TrueNAS exige que quede otra gráfica para el host", "TrueNAS requires another graphics card for the host"),
				i18n.T("Es la única que tiene libre y no acepta aislarla.", "This is the only one it has left and it does not accept isolating it."),
				i18n.T("Activa la gráfica integrada en la BIOS o añade otra tarjeta.", "Turn on the integrated graphics in the BIOS or add another card."))
			return
		}
	}
	if g.Audio != "" {
		p.Notice(plan.Notice{Code: "audio", Level: plan.Info, Title: i18n.T("El sonido de la tarjeta va aparte", "The card's sound goes separately"),
			Body: i18n.F("TrueNAS aísla la gráfica pero no su dispositivo de sonido (%s). Añádelo también a la VM como dispositivo PCI si quieres audio por HDMI/DisplayPort.",
				"TrueNAS isolates the graphics card but not its sound device (%s). Add that to the VM too, as a PCI device, if you want sound over HDMI/DisplayPort.", g.Audio)})
	}
	c.isolate(list)
}

// forbid leaves a model without a driver, on the systems where a single card
// cannot be told apart.
func (c *change) forbid(g *model.GPU, twins []string) {
	if len(twins) > 0 {
		if models, mixed := c.m.twinModels(g); mixed {
			c.p.Block("twins", i18n.T("Dejaría sin driver también a la otra tarjeta", "It would leave the other card without a driver too"),
				i18n.F("En este sistema solo se puede hacer por identificador PCI (8086:%s), que comparte con la %s en %s.", "On this system it can only be done by PCI identifier (8086:%s), which it shares with the %s at %s.", g.Device, strings.Join(models, ", "), strings.Join(twins, ", ")), i18n.Text{})
		} else {
			c.p.Block("twins", i18n.T("Dejaría sin driver también a la otra tarjeta igual", "It would leave the other identical card without a driver too"),
				i18n.F("En este sistema solo se puede hacer por modelo, y tienes otra %s en %s.", "On this system it can only be done by model, and you have another %s at %s.", g.Model, strings.Join(twins, ", ")), i18n.Text{})
		}
		return
	}
	if c.m.info.Platform == model.TrueNAS && slices.Contains(c.m.nas.Isolated, g.BDF) {
		c.isolate(slices.DeleteFunc(slices.Clone(c.m.nas.Isolated), func(b string) bool { return b == g.BDF }))
	}
	p := param{key: "xe.force_probe", val: "!" + g.Device, list: true}
	c.edits = slices.DeleteFunc(c.edits, func(e edit) bool { return e.key == p.key })
	c.edits = append(c.edits, edit{p, true})
	body := i18n.F("Aquí se hace diciéndole a xe que ignore las %s. Si más adelante añades otra igual, tampoco tendrá driver.", "Here it is done by telling xe to ignore every %s. If you add another one later, it will not have a driver either.", g.Model)
	if g.Device == "e222" {
		body = i18n.T("Aquí se hace diciéndole a xe que ignore las Arc Pro B65 y B65 Super (comparten el identificador 8086:e222). Si más adelante añades otra, tampoco tendrá driver.", "Here it is done by telling xe to ignore every Arc Pro B65 and B65 Super (they share the 8086:e222 identifier). If you add another one later, it will not have a driver either.")
	}
	c.p.Notice(plan.Notice{Code: "by-model", Level: plan.Info, Title: i18n.T("Va por modelo, no por ranura", "It goes by model, not by slot"), Body: body})
}

// giveToVM explains the step that is left to the person.
func (m *machine) giveToVM(g *model.GPU) []plan.Notice {
	body := i18n.F("Añádele los dos dispositivos de la tarjeta: la gráfica %s y su sonido %s.", "Give it both devices of the card: the graphics %s and its sound %s.", g.BDF, g.Audio)
	if g.Audio == "" {
		body = i18n.F("Añádele el dispositivo %s.", "Give it the device %s.", g.BDF)
	}
	how := platform.Assign(m.h)
	title := i18n.T("Después, asigna la tarjeta a la VM", "Then assign the card to the VM")
	if who, mute := g.Owners(); len(mute) > 0 {
		list := model.Names(mute)
		title = i18n.T("Le falta el sonido a "+list.ES, "The sound is missing from "+list.EN)
		body = i18n.F("Ya tiene asignada la gráfica. Añádele también el dispositivo %s si quieres sonido por los monitores.", "It already has the graphics assigned. Add the device %s too if you want sound through the monitors.", g.Audio)
	} else if len(who) > 0 {
		list := model.Names(who)
		return []plan.Notice{{Code: "vm", Level: plan.Info, Title: i18n.T("La tarjeta ya está asignada a "+list.ES, "The card is already assigned to "+list.EN),
			Body: i18n.T("No tienes que añadirle nada. La VM va mejor con máquina q35 y firmware UEFI.", "You do not have to add anything. The VM works best with a q35 machine and UEFI firmware.")}}
	}
	body.ES += " " + how.ES + " La VM va mejor con máquina q35 y firmware UEFI."
	body.EN += " " + how.EN + " The VM works best with a q35 machine and UEFI firmware."
	return []plan.Notice{{Code: "vm", Level: plan.Info, Title: title, Body: body}}
}

// wayBack tells how to undo it, also from a host that no longer has a screen.
func (m *machine) wayBack(mode model.Mode) i18n.Text {
	switch {
	case mode == model.ModeXe || mode == model.ModeSRIOV:
		return i18n.T("Elige otro modo en la página Arranque y reinicia. Si el host arranca mal, añade cefiro-gpu-manager.off=1 a la línea del kernel en el menú de arranque: por esa vez se salta todo lo de Cefiro.",
			"Choose another mode on the Boot page and restart. If the host starts badly, add cefiro-gpu-manager.off=1 to the kernel command line in the boot menu: that one time, everything of Cefiro's is skipped.")
	case m.info.Platform == model.TrueNAS && mode == model.ModeVFIO:
		return i18n.T("Elige «Entera en el host» en la página Arranque y reinicia. Sin esta app: en la web de TrueNAS, Sistema → Configuración avanzada → Dispositivos GPU aislados; o por SSH, «midclt call system.advanced.update_gpu_pci_ids '[]'» y reinicia. No hace falta pantalla para ninguna de las dos.",
			"Choose \"Whole on the host\" on the Boot page and restart. Without this app: in TrueNAS's web page, System → Advanced Settings → Isolated GPU Device(s); or over SSH, \"midclt call system.advanced.update_gpu_pci_ids '[]'\" and restart. Neither needs a screen.")
	case m.info.Platform == model.Unraid && mode == model.ModeVFIO:
		return i18n.T("Elige «Entera en el host» en la página Arranque y reinicia. Si no llegas al equipo por la red: apágalo, abre el USB de Unraid en otro ordenador y borra config/vfio-pci.cfg.",
			"Choose \"Whole on the host\" on the Boot page and restart. If you cannot reach the machine over the network: turn it off, open the Unraid USB drive on another computer and delete config/vfio-pci.cfg.")
	case m.image == nil:
		return i18n.T("Elige «Entera en el host» en la página Arranque y reinicia. Si no llegas al equipo por la red: en el menú de arranque pulsa «e» (o Tab), quita xe.force_probe de la línea del kernel y arranca.",
			"Choose \"Whole on the host\" on the Boot page and restart. If you cannot reach the machine over the network: press \"e\" (or Tab) in the boot menu, remove xe.force_probe from the kernel line and start.")
	}
	return i18n.T("Elige «Entera en el host» en la página Arranque y reinicia; si el host ya no tiene pantalla, entra a la app o por SSH desde otro equipo. Si tampoco hay red: en el menú de arranque, que se sigue viendo, pulsa «e», añade cefiro-gpu-manager.off=1 al final de la línea del kernel y arranca. Esa vez la tarjeta vuelve al host.",
		"Choose \"Whole on the host\" on the Boot page and restart; if the host no longer has a screen, open the app or use SSH from another computer. If there is no network either: in the boot menu, which is still visible, press \"e\", add cefiro-gpu-manager.off=1 at the end of the kernel line and start. That time the card goes back to the host.")
}
