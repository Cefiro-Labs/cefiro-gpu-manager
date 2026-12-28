package boot

import (
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// profiles are the ways in which a card can start on this machine: the modes, each
// with the options that it needs here and what stands in its way.
func (m *machine) profiles(g *model.GPU, split *model.SRIOVConfig) []model.BootProfile {
	out := []model.BootProfile{
		{Mode: model.ModeSRIOV}, {Mode: model.ModeVFIO}, {Mode: model.ModeXe}, {Mode: model.ModeNone},
	}
	for i := range out {
		p := &out[i]
		p.Options = []model.ProfileOption{}
		if m.info.Problem != "" || !m.why().Empty() {
			p.Blocked = true // the same reason for all of them, told apart
			continue
		}
		m.options(p, g)
		switch p.Mode {
		case model.ModeSRIOV:
			m.canSplit(p, g, split)
		case model.ModeVFIO:
			m.canReserve(p, g)
		case model.ModeNone:
			m.canSetAside(p, g)
		}
	}
	return out
}

// options of a mode. What is already set stays; what each one is for is in catalog.
func (m *machine) options(p *model.BootProfile, g *model.GPU) {
	add := func(name string, on bool, why i18n.Text) {
		i := slices.IndexFunc(catalog, func(k known) bool { return k.String() == name && !k.leftover })
		set := has(m.line, catalog[i].param)
		p.Options = append(p.Options, model.ProfileOption{Param: name, Title: catalog[i].title, On: on || set, Set: set, Why: why})
	}
	vms := p.Mode == model.ModeSRIOV || p.Mode == model.ModeVFIO
	if !vms {
		return
	}
	noats := has(m.line, param{key: "pci", val: "noats", list: true})
	if m.info.IOMMU && (g.ATS == "on" || noats) {
		other := m.wholeForVM(g)
		add("pci=noats", m.seen.Hang || p.Mode == model.ModeVFIO || other, m.whyNoATS(p.Mode, noats, other))
	}
	if m.intel() && !m.info.IOMMU {
		add("intel_iommu=on", true, i18n.T("Enciende el aislamiento que necesitan las VM. También tiene que estar activado «VT-d» en la BIOS.", "Turns on the isolation VMs need. \"VT-d\" also has to be on in the BIOS."))
	}
	if p.Mode != model.ModeSRIOV {
		return
	}
	if !g.ReBAR && g.PFBar > 0 || has(m.line, param{key: "xe.vram_bar_size", val: "-1"}) {
		add("xe.vram_bar_size=-1", false, i18n.T("Solo si la placa no tiene Resizable BAR y el kernel se niega a crear particiones. Si tu BIOS lo tiene, actívalo allí.",
			"Only if the board has no Resizable BAR and the kernel refuses to create partitions. If your BIOS has it, turn it on there."))
	}
	if m.seen.NoRoom || has(m.line, param{key: "pci", val: "realloc", list: true}) {
		add("pci=realloc", false, i18n.T("El kernel se ha quedado sin direcciones para las particiones. Activa antes Above 4G Decoding, Resizable BAR y SR-IOV en la BIOS; si no basta, prueba con esto.",
			"The kernel ran out of addresses for the partitions. First turn on Above 4G Decoding, Resizable BAR and SR-IOV in the BIOS; if that is not enough, try this."))
	}
}

// noIOMMU tells what to do about a machine that cannot isolate devices.
func (m *machine) noIOMMU(p *model.BootProfile) {
	p.Why = i18n.T("La IOMMU está apagada y sin ella ninguna VM puede recibir la tarjeta.", "The IOMMU is off, and without it no VM can receive the card.")
	if p.Mode == model.ModeSRIOV {
		p.Why = i18n.T("La IOMMU está apagada y sin ella ninguna VM puede recibir una partición.", "The IOMMU is off, and without it no VM can receive a partition.")
	}
	if m.intel() && !has(m.info.Cmdline, iommuOn) {
		p.Fix = i18n.T("Comprueba que «VT-d» está activado en la BIOS. El resto lo hace la opción intel_iommu=on del kernel, que va con este modo.", "Check that \"VT-d\" is on in the BIOS. The kernel option intel_iommu=on does the rest, and it comes with this mode.")
		return
	}
	p.Fix = m.iommuFix()
	p.Blocked = p.Mode == model.ModeVFIO // containers can still use the partitions
}

func (m *machine) canSplit(p *model.BootProfile, g *model.GPU, split *model.SRIOVConfig) {
	saved := 0
	if split != nil {
		saved = len(split.VFs)
	}
	switch {
	case g.HWTotalVFs == 0 && g.NextVFs > 0 && saved == 0:
		p.Blocked = true
		p.Why = i18n.F("La configuración que has escrito trae %d particiones, y empieza a usarse al reiniciar.", "The configuration you have written brings %d partitions, and it starts being used with the restart.", g.NextVFs)
		p.Fix = i18n.T("Reinicia primero y elige el reparto después.", "Restart first and choose the split afterwards.")
	case g.HWTotalVFs == 0 && g.NextVFs == 0:
		p.Blocked, p.Page = true, "firmware"
		p.Why = i18n.T("El firmware de esta tarjeta no permite repartirla.", "This card's firmware does not allow splitting it.")
		p.Fix = i18n.T("En la página Firmware puedes ver qué versiones sí.", "The Firmware page shows which versions do.")
	case g.Driver == "xe" && g.TotalVFs == 0 && g.HWTotalVFs > 0 && !has(m.line, param{key: "xe.max_vfs", val: "0"}) && !m.maxVFsOff():
		p.Blocked = true
		p.Why = i18n.F("El kernel %s todavía no sabe repartir esta tarjeta.", "Kernel %s cannot split this card yet.", m.info.Kernel)
		p.Fix = i18n.T("Hace falta Linux 6.17 o posterior.", "It takes Linux 6.17 or later.")
	case g.Driver == "xe" && saved > g.Room():
		p.NeedsSplit = true
		p.Why = i18n.F("Tu reparto tiene %d particiones y la tarjeta ahora admite %d.", "Your split has %d partitions and the card now takes %d.", saved, g.TotalVFs)
		p.Fix = i18n.T("Elige otro.", "Choose another one.")
	default:
		p.NeedsSplit = saved == 0 && len(g.VFs) == 0
		if !m.info.IOMMU {
			m.noIOMMU(p)
		}
	}
}

func (m *machine) canReserve(p *model.BootProfile, g *model.GPU) {
	switch peers := m.strangers(g); {
	case !m.info.IOMMU:
		m.noIOMMU(p)
	case len(peers) > 0:
		p.Why = i18n.F("La placa une la tarjeta con otros dispositivos: %s. Al dársela a una VM, el host los perdería.", "The board ties the card to other devices: %s. Giving it to a VM would take them from the host.", strings.Join(peers, ", "))
		p.Fix = i18n.T("Prueba otra ranura PCIe.", "Try another PCIe slot.")
	case g.BootVGA:
		screen(p)
	}
}

func (m *machine) canSetAside(p *model.BootProfile, g *model.GPU) {
	switch twins := m.twins(g); {
	case m.appliance() && len(twins) > 0:
		p.Blocked = true
		if models, mixed := m.twinModels(g); mixed {
			p.Why = i18n.F("En este sistema se hace por identificador PCI (8086:%s), y también dejaría sin driver a la %s.", "On this system it goes by PCI identifier (8086:%s), and it would also leave the %s without a driver.", g.Device, strings.Join(models, ", "))
		} else {
			p.Why = i18n.F("En este sistema se hace por modelo, y también dejaría sin driver a la otra %s.", "On this system it goes by model, and it would also leave the other %s without a driver.", g.Model)
		}
	case g.BootVGA:
		screen(p)
	}
}

func screen(p *model.BootProfile) {
	p.Why = i18n.T("El host saca su pantalla por esta tarjeta. Puedes elegirlo, pero después tendrás que entrar desde otro equipo.",
		"The host's screen goes through this card. You can choose this, but then you will have to log in from another machine.")
}

// wholeForVM reports whether another card is going to be whole for a VM.
func (m *machine) wholeForVM(but *model.GPU) bool {
	return slices.ContainsFunc(m.gpus, func(g *model.GPU) bool { return g != but && g.ATS == "on" && m.next(g) == model.ModeVFIO })
}

// whyNoATS tells when to tick that option, which nobody can find out for the person.
func (m *machine) whyNoATS(mode model.Mode, set, other bool) i18n.Text {
	switch {
	case set:
		return i18n.T("Ya está puesta. Si la quitas y el equipo se cuelga al encender o apagar una VM, vuelve a ponerla.",
			"It is already set. If you remove it and the machine hangs when starting or stopping a VM, set it again.")
	case m.seen.Hang:
		return i18n.T("Viene marcada porque en los registros hay señales de un cuelgue de ese tipo. Afecta a todos los dispositivos PCIe.",
			"It comes ticked because the logs show signs of a hang of that kind. It affects every PCIe device.")
	case mode == model.ModeVFIO:
		return i18n.T("Viene marcada porque algunos equipos se cuelgan al encender o apagar la VM que tiene la tarjeta entera. Afecta a todos los dispositivos PCIe.",
			"It comes ticked because some machines hang when starting or stopping the VM that has the whole card. It affects every PCIe device.")
	case other:
		return i18n.T("Viene marcada porque otra de tus tarjetas es entera para una VM, y algunos equipos se cuelgan al encender o apagar esa VM. Afecta a todos los dispositivos PCIe.",
			"It comes ticked because another of your cards is whole for a VM, and some machines hang when starting or stopping that VM. It affects every PCIe device.")
	}
	return i18n.T("Márcala solo si el equipo se ha colgado alguna vez al encender o apagar una VM con la tarjeta. Si no te ha pasado, déjala como está. Afecta a todos los dispositivos PCIe.",
		"Tick it only if the machine has ever hung when starting or stopping a VM with the card. If that has not happened to you, leave it as it is. It affects every PCIe device.")
}
