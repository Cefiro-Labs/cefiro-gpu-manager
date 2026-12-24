package boot

import (
	"context"
	"maps"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// What the UI says about a parameter.
const (
	recommended = "recommended"
	optional    = "optional"
	avoid       = "avoid"
	useless     = "useless"
)

// known is a kernel parameter that the app explains.
type known struct {
	param
	title, body i18n.Text
	// advice for this host: "" when it has nothing to do here. set tells that it
	// is already in the configuration.
	advice func(m *machine, set bool) string
	// leftover parameters are only shown when they are there, to remove them.
	leftover bool
}

func always(a string) func(*machine, bool) string {
	return func(*machine, bool) string { return a }
}

// NoATS is when that option is worth having. The boot page, the doctor and the plans say
// it with these same words, so that they never give opposite advice.
var NoATS = i18n.T("Ponla si el equipo se ha colgado al encender o apagar una VM, o si una VM va a tener la tarjeta entera. Afecta a todos los dispositivos PCIe.",
	"Set it if the machine has hung when starting or stopping a VM, or if a VM will have the whole card. It affects every PCIe device.")

// wantsNoATS tells whether this machine is in one of those cases.
func (m *machine) wantsNoATS() bool {
	return m.info.IOMMU && (m.seen.Hang || slices.ContainsFunc(m.gpus, func(g *model.GPU) bool { return g.ATS == "on" && m.next(g) == model.ModeVFIO }))
}

func (m *machine) intel() bool { return m.info.CPUVendor == "intel" }

var catalog = []known{
	{
		param: param{key: "pci", val: "noats", list: true},
		title: i18n.T("Evita que el host se cuelgue al usar la tarjeta en VM", "Keeps the host from hanging when VMs use the card"),
		body: i18n.T("ATS es una función de PCIe que deja a la tarjeta guardarse traducciones de memoria. En algunos equipos, al encender o apagar una VM con una Arc, el host se queda esperando a que la tarjeta las suelte y se cuelga entero. Varios usuarios con B50 y B70 lo resolvieron así; Intel no lo ha confirmado. Afecta a todos los dispositivos PCIe; el coste en rendimiento suele ser pequeño.",
			"ATS is a PCIe feature that lets the card keep memory translations of its own. On some machines, when a VM with an Arc is started or stopped, the host waits for the card to let go of them and hangs completely. Several users with a B50 or a B70 solved it this way; Intel has not confirmed it. It affects every PCIe device; the performance cost is usually small."),
		advice: func(m *machine, _ bool) string {
			if m.wantsNoATS() {
				return recommended
			}
			return optional
		},
	},
	{
		param: param{key: "intel_iommu", val: "on", list: true, against: []string{"off"}},
		title: i18n.T("Enciende el aislamiento que necesitan las VM (Intel)", "Turns on the isolation VMs need (Intel)"),
		body: i18n.T("La IOMMU, que Intel llama VT-d, impide que un dispositivo entregado a una VM toque la memoria de los demás. Sin ella no se puede dar ni la tarjeta ni una partición a una VM. También tiene que estar activada en la BIOS.",
			"The IOMMU, which Intel calls VT-d, keeps a device handed to a VM away from everybody else's memory. Without it neither the card nor a partition can be given to a VM. It also has to be turned on in the BIOS."),
		advice: func(m *machine, set bool) string {
			switch {
			case !m.intel():
				return ""
			case m.info.IOMMU && !set:
				return useless // this kernel turns it on by itself
			}
			return recommended
		},
	},
	{
		param: param{key: "intel_iommu", val: "on", list: true},
		title: i18n.T("Es solo para procesadores Intel", "It is only for Intel processors"),
		body: i18n.T("Este equipo no lo es y el kernel lo ignora. No hace daño; quitarlo solo deja la línea más limpia.",
			"This machine does not have one and the kernel ignores it. It does no harm; removing it just tidies up the line."),
		advice: func(m *machine, _ bool) string {
			if m.intel() {
				return ""
			}
			return useless
		},
		leftover: true,
	},
	{
		param: param{key: "amd_iommu", val: "on", list: true},
		title: i18n.T("No hace nada, aunque salga en muchas guías", "It does nothing, although many guides list it"),
		body: i18n.T("«on» no es un valor que el kernel conozca para amd_iommu. En AMD el aislamiento se activa solo cuando está encendido en la BIOS.",
			"\"on\" is not a value the kernel knows for amd_iommu. On AMD the isolation turns itself on when it is enabled in the BIOS."),
		advice: always(useless), leftover: true,
	},
	{
		param: param{key: "iommu", val: "pt", list: true, against: []string{"off", "nopt"}},
		title: i18n.T("Menos trabajo para los dispositivos que se quedan en el host", "Less work for the devices that stay on the host"),
		body: i18n.T("Los dispositivos del host acceden a la memoria sin traducción y solo se aísla lo que entregas a las VM. Puede dar algo más de rendimiento en red y discos rápidos. A cambio, un dispositivo defectuoso del host queda menos vigilado.",
			"The host's devices reach memory without translation and only what you hand to VMs is isolated. It may give a bit more performance on fast networks and disks. In exchange, a faulty device on the host is less supervised."),
		advice: always(optional),
	},
	{
		param: param{key: "pcie_acs_override", val: "downstream,multifunction", list: true},
		title: i18n.T("Separa a la fuerza dispositivos que comparten grupo", "Forces apart devices that share a group"),
		body: i18n.T("Si la placa mete la tarjeta en el mismo grupo que otros dispositivos, no se puede entregar por separado. Este parámetro, que solo entienden los kernels con un parche añadido, como los de Proxmox, Unraid o linux-zen, hace como si estuvieran aislados sin estarlo: una VM podría llegar a la memoria de otro dispositivo del grupo. Prueba antes otra ranura o la opción ACS de la BIOS, y no lo uses con VM en las que no confíes.",
			"If the board puts the card in the same group as other devices, it cannot be handed over separately. This parameter, which only kernels with an added patch understand, such as those of Proxmox, Unraid or linux-zen, acts as if they were isolated when they are not: a VM could reach the memory of another device in the group. Try another slot or the BIOS's ACS option first, and do not use it with VMs you do not trust."),
		advice: func(m *machine, set bool) string {
			switch {
			case set:
				return optional // the card may be on its own only because of it
			case !platform.CanSplitGroups(m.info.Platform):
				return "" // the usual kernels of the others do not have it
			case slices.ContainsFunc(m.gpus, func(g *model.GPU) bool { return len(m.strangers(g)) > 0 }):
				return optional
			}
			return avoid
		},
	},
	{
		param: param{key: "pci", val: "realloc", list: true},
		title: i18n.T("Rehace el reparto de direcciones que hizo la BIOS", "Redoes the BIOS's layout of addresses"),
		body: i18n.T("Solo sirve cuando el kernel dice que no quedan direcciones para las particiones («not enough MMIO resources for SR-IOV») y ya has activado Above 4G Decoding, Resizable BAR y SR-IOV en la BIOS. A unos usuarios les funcionó y a otros no, y en algún equipo puede cambiar de sitio otros dispositivos.",
			"It only helps when the kernel says there are no addresses left for the partitions (\"not enough MMIO resources for SR-IOV\") and you have already turned on Above 4G Decoding, Resizable BAR and SR-IOV in the BIOS. It worked for some users and not for others, and on some machines it may move other devices around."),
		advice: always(optional),
	},
	{
		param: param{key: "xe.vram_bar_size", val: "-1"},
		title: i18n.T("Permite repartir la tarjeta en placas sin Resizable BAR", "Allows splitting the card on boards without Resizable BAR"),
		body: i18n.T("Sin Resizable BAR el host solo ve una parte pequeña de la VRAM, y algunos kernels 6.17 se niegan a crear particiones al intentar agrandarla. Con esto no lo intentan. A dos usuarios les bastó. Si tu BIOS tiene Resizable BAR, activarlo es mejor.",
			"Without Resizable BAR the host only sees a small part of the VRAM, and some 6.17 kernels refuse to create partitions when they try to enlarge it. With this they do not try. It was enough for two users. If your BIOS has Resizable BAR, turning it on is better."),
		advice: func(m *machine, set bool) string {
			if set || slices.ContainsFunc(m.gpus, func(g *model.GPU) bool { return !g.ReBAR && g.PFBar > 0 }) {
				return optional
			}
			return ""
		},
	},
	{
		param: param{key: "pcie_aspm.policy", val: "performance"},
		title: i18n.T("Quita el ahorro de energía de PCIe", "Turns off PCIe power saving"),
		body: i18n.T("Los enlaces PCIe dejan de dormirse. Ayudó a algunos usuarios con el ventilador ruidoso en reposo y un firmware antiguo; actualizarlo suele resolverlo mejor. Afecta a todo el equipo y la tarjeta puede gastar entre 10 y 20 W más en reposo.",
			"PCIe links no longer go to sleep. It helped some users with a loud idle fan and old firmware; updating it usually solves it better. It affects the whole machine and the card may draw 10 to 20 W more when idle."),
		advice: always(optional),
	},
	{
		param: param{key: "pcie_aspm", val: "off"},
		title: i18n.T("No hace lo que parece", "It does not do what it seems"),
		body: i18n.T("No apaga el ahorro de energía de PCIe: le dice al kernel que lo deje como lo puso la BIOS, y a menudo se queda encendido. Si quieres quitarlo de verdad, el parámetro es pcie_aspm.policy=performance.",
			"It does not turn PCIe power saving off: it tells the kernel to leave it as the BIOS set it, which is often on. If you really want it off, the parameter is pcie_aspm.policy=performance."),
		advice: always(useless), leftover: true,
	},
	{
		param: param{key: "pcie_aspm", val: "force"},
		title: i18n.T("Puede colgar el equipo", "It can hang the machine"),
		body: i18n.T("Activa el ahorro de energía de PCIe también en dispositivos que dicen no soportarlo. El propio kernel avisa de que puede bloquear el sistema.",
			"Turns on PCIe power saving even for devices that say they do not support it. The kernel's own documentation warns that it may lock up the system."),
		advice: always(avoid), leftover: true,
	},
	{
		param: param{key: "nomodeset"},
		title: i18n.T("Deja la tarjeta sin driver en el host", "Leaves the card without a driver on the host"),
		body: i18n.T("Impide que arranquen los drivers gráficos, xe incluido. Suele quedarse puesto tras instalar el sistema en modo de compatibilidad.",
			"Stops graphics drivers from starting, xe included. It is often left behind by an installation in compatibility mode."),
		advice: always(avoid), leftover: true,
	},
	{
		param: param{key: "xe.max_vfs", val: "0"},
		title: i18n.T("Prohíbe repartir la tarjeta", "Forbids splitting the card"),
		body: i18n.T("Con esto xe dice que ninguna tarjeta admite particiones, aunque su firmware sí las permita.",
			"With this, xe reports that no card takes partitions, even if its firmware allows them."),
		advice: always(avoid), leftover: true,
	},
	{
		param:  off,
		title:  i18n.T("El freno de emergencia de Cefiro está puesto", "Cefiro's emergency brake is on"),
		body:   offBody,
		advice: always(avoid), leftover: true,
	},
}

var offBody = i18n.T("Es el freno de emergencia de Cefiro. Mientras esté en la línea del kernel, nada de lo que elijas aquí se aplica al arrancar: ni reservar tarjetas, ni repartirlas, ni ajustarlas. Sirve para salir de un apuro desde el menú de arranque, no para dejarlo puesto.",
	"This is Cefiro's emergency brake. While it is on the kernel command line, nothing you choose here is applied at boot: no reserving, splitting or tuning of cards. It is meant to get you out of trouble from the boot menu, not to stay there.")

// offText explains the emergency brake. TrueNAS and Unraid reserve the cards by
// themselves, before Cefiro runs, so there it does not reach that far.
func (m *machine) offText() i18n.Text {
	es, en := "quítala de Sistema → Configuración avanzada → Dispositivos GPU aislados", "remove it from System → Advanced Settings → Isolated GPU Device(s)"
	switch m.info.Platform {
	case model.TrueNAS:
	case model.Unraid:
		es, en = "borra config/vfio-pci.cfg del USB de Unraid", "delete config/vfio-pci.cfg from the Unraid USB drive"
	default:
		return offBody
	}
	return i18n.Text{
		ES: "Es el freno de emergencia de Cefiro. En este sistema solo hace que las tarjetas no se repartan ni se ajusten al arrancar: una que esté reservada para una VM o sin driver sigue así. Para devolverla al host, elígelo en la página Arranque o " + es + ". Si está sin driver, quita xe.force_probe de la línea del kernel.",
		EN: "This is Cefiro's emergency brake. On this system it only keeps the cards from being split and tuned at boot: one that is reserved for a VM or has no driver stays that way. To give it back to the host, choose so on the Boot page or " + en + ". If it has no driver, remove xe.force_probe from the kernel line."}
}

// params is what the UI shows: what can be added and what should go.
func (m *machine) params() []model.KernelParam {
	var out []model.KernelParam
	for _, k := range catalog {
		p := model.KernelParam{Param: k.String(), Title: k.title, Body: k.body, Active: has(m.info.Cmdline, k.param), Configured: has(m.line, k.param)}
		if k.leftover && !p.Active && !p.Configured {
			continue
		}
		if p.Active && m.fixed(k.param) {
			continue // there is nothing to choose
		}
		if k.key == off.key {
			p.Body = m.offText()
		}
		if p.Advice = k.advice(m, p.Active || p.Configured); p.Advice != "" {
			out = append(out, p)
		}
	}
	return out
}

// fixed tells that the system sets a parameter by itself, whatever anybody else writes.
func (m *machine) fixed(p param) bool {
	return m.loader == "truenas" && slices.Contains(nasOwn, p.String())
}

// strangers are the devices that share the group of a card and are not part of it.
func (m *machine) strangers(g *model.GPU) []string {
	return slices.DeleteFunc(slices.Clone(g.GroupPeers), func(b string) bool {
		return b == g.Audio || slices.ContainsFunc(g.VFs, func(v *model.VF) bool { return v.BDF == b })
	})
}

// PlanParams adds (true) or removes (false) kernel parameters from the list of
// KernelParam of State. No others are accepted.
func PlanParams(ctx context.Context, h host.Host, info model.HostInfo, changes map[string]bool) (*plan.Plan, error) {
	m := read(ctx, h, info, pci.Discover(h))
	p := &plan.Plan{Kind: "boot.params", Risk: plan.RiskCaution, After: plan.Reboot,
		Title: i18n.T("Cambiar los parámetros del kernel", "Change the kernel parameters"),
		Summary: i18n.T("El kernel los lee una sola vez, al arrancar. El plan cambia solo los que has elegido y deja el resto de la línea como está.",
			"The kernel reads them just once, at boot. The plan only changes the ones you chose and leaves the rest of the line as it is."),
		Rollback: i18n.T("Deshaz el cambio desde la página Arranque y reinicia. Si el host no llega a arrancar: en el menú de arranque pulsa «e» (o Tab), quita o añade el parámetro a mano en la línea del kernel y arranca; ese cambio vale solo para esa vez.",
			"Undo the change from the Boot page and restart. If the host does not get to start: press \"e\" (or Tab) in the boot menu, remove or add the parameter by hand on the kernel line and start; that change lasts only for that time.")}
	c := newChange(m, p)
	p.Fingerprint = m.fingerprint(Self{}, nil, "")
	if why := m.why(); !why.Empty() {
		p.Block("unsupported", i18n.T("Aquí no se pueden cambiar", "They cannot be changed here"), why, i18n.Text{})
		return p, nil
	}
	if len(changes) == 0 {
		return nil, i18n.Err("No has elegido ningún parámetro.", "You have not chosen any parameter.")
	}
	list, err := c.choose(changes)
	if err != nil {
		return nil, err
	}
	p.Changes = append(p.Changes, list...)
	if len(c.edits) > 0 {
		after, err := apply(m.line, c.edits)
		if err != nil {
			return nil, i18n.Err("La línea de arranque actual tiene unas comillas sin cerrar y prefiero no tocarla.", "The current boot command line has an unclosed quote and I would rather not touch it.")
		}
		p.Changes = append(p.Changes, plan.Change{Label: i18n.T("Línea del kernel en el próximo arranque", "Kernel command line at the next boot"),
			Before: i18n.Same(m.line), After: i18n.Same(strings.TrimSpace(after)), Effect: plan.Neutral})
	} else {
		p.After = plan.NoReboot
	}
	if err := c.finish(); err != nil {
		return nil, err
	}
	c.nothingToDo()
	return p, nil
}

// choose collects changes in the kernel parameters, and tells what each one means.
func (c *change) choose(changes map[string]bool) (list []plan.Change, err error) {
	m := c.m
	yes, no := i18n.T("Puesto", "Set"), i18n.T("Sin poner", "Not set")
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		on := changes[name]
		i := slices.IndexFunc(catalog, func(k known) bool {
			return k.String() == name && k.advice(m, true) != ""
		})
		if i < 0 {
			return nil, i18n.Err("«%s» no es un parámetro que esta app maneje.", "\"%s\" is not a parameter this app handles.", name)
		}
		k := catalog[i]
		if on && (k.leftover || k.advice(m, has(m.info.Cmdline, k.param)) == "") {
			return nil, i18n.Err("«%s» no sirve de nada o hace daño en este equipo: solo se puede quitar.", "\"%s\" is useless or harmful on this machine: it can only be removed.", name)
		}
		set := has(m.line, k.param)
		if !on && set && m.fixed(k.param) && has(m.info.Cmdline, k.param) { // as the page does
			return nil, i18n.Err("«%s» lo pone TrueNAS por su cuenta y no deja quitarlo.", "TrueNAS sets \"%s\" on its own and does not let it be removed.", name)
		}
		ch := plan.Change{Label: i18n.Same(name), Before: no, After: no, Effect: plan.Keep, Note: k.title}
		if set {
			ch.Before = yes
		}
		if on {
			ch.After = yes
		}
		if on != set {
			ch.Effect = plan.Neutral
			c.edits = append(c.edits, edit{k.param, on})
		}
		list = append(list, ch)
		if !on && set && k.key == "pcie_acs_override" {
			back := i18n.T("Apunta el parámetro: después de reiniciar ya no saldrá en la página Arranque, y habría que ponerlo a mano en la configuración de tu gestor de arranque.",
				"Note the parameter down: after the restart it will no longer be on the Boot page, and it would have to be set by hand in your bootloader's configuration.")
			if platform.CanSplitGroups(m.info.Platform) {
				back = i18n.T("Se arregla volviendo a ponerlo en la página Arranque.", "Setting it again on the Boot page fixes it.")
			}
			c.p.Notice(plan.Notice{Code: "acs-gone", Level: plan.Warn,
				Title: i18n.T("La tarjeta puede volver a compartir grupo", "The card may share a group again"),
				Body: i18n.T("Si era lo que la separaba de otros dispositivos, las VM que la usan, entera o a trozos, no arrancarán.",
					"If this was what kept it apart from other devices, the VMs that use it, whole or in slices, will not start."), Fix: back})
		}
		if on && !set && k.key == "pcie_acs_override" {
			c.p.Raise(plan.RiskDanger)
			c.p.Notice(plan.Notice{Code: "acs", Level: plan.Danger, Ack: true,
				Title: i18n.T("El aislamiento entre dispositivos será solo aparente", "The isolation between devices will only be apparent"),
				Body: i18n.T("El kernel dará por separados dispositivos que en realidad pueden hablar entre sí. Una VM con uno de ellos podría leer o estropear la memoria que usa otro, también los del host.",
					"The kernel will treat as separate some devices that can actually talk to each other. A VM holding one of them could read or damage the memory another one uses, the host's included."),
				Fix: i18n.T("Úsalo solo con VM tuyas y de confianza.", "Only use it with VMs that are yours and that you trust.")})
		}
		if !on && set && k.String() == "intel_iommu=on" && m.intel() {
			c.p.Notice(plan.Notice{Code: "iommu-off", Level: plan.Warn, Ack: true,
				Title: i18n.T("Las VM con dispositivos PCI pueden dejar de arrancar", "VMs with PCI devices may stop starting"),
				Body: i18n.T("Si tu kernel no enciende la IOMMU por su cuenta, sin este parámetro no se puede entregar ningún dispositivo a una VM.",
					"If your kernel does not turn the IOMMU on by itself, no device can be handed to a VM without this parameter.")})
		}
	}
	return list, nil
}
