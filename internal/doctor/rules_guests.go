package doctor

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

func (e *env) proxmox() bool { return e.st.Host.Platform == model.Proxmox }

// holders lists the guests that have the card itself assigned, from their
// configuration and from what is running.
func (e *env) holders(g *model.GPU) (who []model.User, lines []string) {
	for _, v := range e.vms() {
		for _, p := range v.pci {
			if card, _ := p.uses(g); card {
				who, lines = append(who, model.User{Kind: "vm", ID: v.id, Name: v.name}), append(lines, v.String()+": "+p.line)
			}
		}
	}
	for _, u := range g.Users {
		if u.Kind == "vm" && !slices.ContainsFunc(who, func(o model.User) bool { return o.ID == u.ID }) {
			who, lines = append(who, u), append(lines, "VM "+cmp.Or(u.Name, u.ID)+" ("+u.Via+")")
		}
	}
	return
}

// guestsCard looks for guests that take the whole card.
func guestsCard(e *env, g *model.GPU) []model.Check {
	us, lines := e.holders(g)
	who := model.Names(us)
	c := model.Check{ID: "guests.card", Area: "guests", Evidence: strings.Join(lines, "\n")}
	switch {
	case len(us) == 0:
		return nil
	case e.splits(g):
		c.Status = fail
		c.Title = T("La tarjeta entera, y no una partición, está asignada a "+who.ES, "The whole card, and not a partition, is assigned to "+who.EN)
		c.Detail = T("Al arrancar "+who.ES+", el host pierde la tarjeta y desaparecen todas las particiones. Las VM que las estén usando se quedan sin gráfica.", "When "+who.EN+" starts, the host loses the card and every partition disappears. The VMs using them are left without a GPU.")
		c.Fix = T("Cambia en esa VM el dispositivo "+short(g.BDF)+" por una partición ("+short(bus(g))+"00.1 en adelante).", "In that VM, replace device "+short(g.BDF)+" with a partition ("+short(bus(g))+"00.1 onwards).")
		if e.proxmox() {
			c.Fix = join([]i18n.Text{c.Fix, T("No marques «Todas las funciones».", "Do not tick \"All Functions\".")}, " ")
		}
	case g.ATS == "on" && g.Driver == "xe" && e.mode(g) != model.ModeVFIO:
		c.Status, c.Page = warn, "boot"
		c.Title = T("Arrancar "+who.ES+" cambiará la tarjeta de driver en caliente", "Starting "+who.EN+" will switch the card's driver while running")
		c.Detail = T("Al arrancar "+who.ES+", el hipervisor le quita la tarjeta al host sobre la marcha. Con ATS activo, a varias personas se les colgó el equipo entero en ese momento.", "When "+who.EN+" starts, the hypervisor takes the card from the host on the fly. With ATS on, several people had the whole machine hang at that moment.")
		c.Fix = T("Elige «Entera para una VM» en la página Arranque: la tarjeta queda lista desde el encendido y no hay cambio en caliente. Otra opción es añadir «pci=noats».", "Choose \"Whole for one VM\" on the Boot page: the card is ready from power-on and nothing is switched while running. Another option is adding \"pci=noats\".")
	default:
		return passed("guests.card", "guests", T("La tarjeta entera está asignada a "+who.ES, "The whole card is assigned to "+who.EN))
	}
	return one(c)
}

// guestsMissing looks for guests that point to VFs that are not there.
func guestsMissing(e *env, g *model.GPU) []model.Check {
	there := map[string]bool{}
	for _, v := range g.VFs {
		there[v.BDF] = true
	}
	var lines []string
	used, beyond, unsaved := false, false, false
	// The VFs follow the card one by one, and these addresses sort like the numbers.
	number := func(n int) string { return fmt.Sprintf("%s%02x.%d", bus(g), n/8, n%8) }
	last, saved := number(g.TotalVFs), number(desired(g))
	for _, v := range e.vms() {
		for _, p := range v.pci {
			_, vfs := p.uses(g)
			if len(vfs) == 0 {
				continue
			}
			used = true
			found := func(a string) bool { return there[a] }
			// A mapping needs one free VF; a list of addresses, all of them.
			if p.mapped && slices.ContainsFunc(vfs, found) {
				continue
			}
			comes := p.mapped && slices.ContainsFunc(vfs, func(a string) bool { return a <= saved })
			for _, a := range vfs {
				if !there[a] {
					lines = append(lines, v.String()+": "+short(a))
					beyond = beyond || g.TotalVFs > 0 && a > last
					unsaved = unsaved || a > saved && !comes
				}
			}
		}
	}
	switch {
	case !used:
		return nil
	case len(lines) == 0:
		return passed("guests.missing", "guests", T("Las particiones asignadas a las VM existen", "The partitions assigned to the VMs exist"))
	}
	c := model.Check{ID: "guests.missing", Area: "guests", Status: warn, Page: "sriov",
		Title:    T("Hay VM que apuntan a particiones que no existen", "Some VMs point to partitions that do not exist"),
		Detail:   T("No arrancarán: el hipervisor dirá que no encuentra el dispositivo.", "They will not start: the hypervisor will say that it cannot find the device."),
		Fix:      T("Crea suficientes particiones en la página Particiones o corrige la dirección en la VM. Ojo: después de la "+short(bus(g))+"00.7 viene la "+short(bus(g))+"01.0.", "Create enough partitions on the Partitions page, or correct the address in the VM. Mind that "+short(bus(g))+"00.7 is followed by "+short(bus(g))+"01.0."),
		Evidence: strings.Join(lines, "\n")}
	if e.proxmox() {
		c.Detail = T("No arrancarán. Proxmox dirá que no encuentra el dispositivo o que «probablemente ha cambiado el hardware».", "They will not start. Proxmox will say that it cannot find the device, or that the \"hardware probably changed\".")
	}
	if beyond {
		c.Fix = T("Ahora la última partición que ofrece la tarjeta es la "+short(last)+". Las que van detrás no se pueden crear: corrige la dirección en la VM. Si falta alguna de las otras, haz un reparto en la página Particiones.", "The last partition the card offers now is "+short(last)+". Those after it cannot be created: correct the address in the VM. If any of the others is missing, make a split on the Partitions page.")
	}
	away := g.Driver != "xe" // the Partitions page can do nothing then
	waits := away || g.SRIOV.Staged || g.Cured(true)
	switch {
	case e.comes(g) && waits && !unsaved:
		c.Page = "boot"
		c.Fix = T("Se crearán en el próximo reinicio: no tienes que cambiar esas VM.", "They will be created at the next restart: you do not have to change those VMs.")
	case e.comes(g) && waits:
		c.Fix = T("El reparto que se creará en el próximo reinicio llega hasta la "+short(saved)+". Para las que van detrás, corrige la dirección en la VM o, después de reiniciar, haz otro reparto en la página Particiones.", "The split that will be created at the next restart goes up to "+short(saved)+". For those after it, correct the address in the VM or, after the restart, make another split on the Partitions page.")
	case away && e.returns(g):
		c.Page = "boot"
		c.Fix = T("La tarjeta vuelve al host en el próximo reinicio. Después, elige el reparto en la página Particiones.", "The card goes back to the host at the next restart. Then choose the split on the Partitions page.")
	case away:
		c.Page = "boot"
		c.Fix = T("La tarjeta no está ahora en el host, así que no puede tener particiones. Quita ese dispositivo de esas VM o, si quieres volver a repartirla, elige «Repartida para varias VM» en la página Arranque.", "The card is not on the host now, so it cannot have partitions. Remove that device from those VMs or, if you want to split it again, choose \"Split for several VMs\" on the Boot page.")
	}
	if e.comes(g) && waits && e.dark(g) {
		c.Fix = join([]i18n.Text{c.Fix, light}, " ")
	}
	return one(c)
}

// comes reports whether the next boot creates the saved split, for all that is known. The
// FWDATA that waits for the restart may not have room for it.
func (e *env) comes(g *model.GPU) bool {
	to, fewer := firmware.Shrinks(g, e.in.Firmware[g.BDF])
	return e.returns(g) && desired(g) > 0 && fits(g) && !(fewer && to < desired(g))
}

// guestsOrder checks that the VFs exist before the guests start.
func guestsOrder(e *env) []model.Check {
	if e.st.Host.Problem != "" {
		return nil // nothing is known about the next boot: app.access tells
	}
	used, unsure := false, false
	var early []guest
	for _, v := range e.vms() {
		if !v.auto || !slices.ContainsFunc(e.gpus, v.vfOf) {
			continue
		}
		used = true
		if slices.ContainsFunc(e.gpus, func(g *model.GPU) bool { return v.vfOf(g) && fits(g) && !e.returns(g) }) {
			early = append(early, v)
		}
		unsure = unsure || slices.ContainsFunc(e.gpus, func(g *model.GPU) bool { return v.vfOf(g) && !e.inTime(g) })
	}
	switch {
	case !used:
		return nil
	case len(early) == 0 && unsure:
		// A script creates them, or something fails that another check tells: boot.pending
		// without a split, sriov.drift when it does not fit, boot.service if that failed.
		return nil
	case len(early) == 0:
		return passed("guests.order", "guests", T("Las particiones se crean antes de que arranquen las VM", "The partitions are created before the VMs start"))
	}
	return one(model.Check{ID: "guests.order", Area: "guests", Status: warn, Page: "boot",
		Title:    T("Hay VM que arrancarán antes de que existan sus particiones", "Some VMs will start before their partitions exist"),
		Detail:   T("Están configuradas para arrancar con el host, pero nada crea las particiones a tiempo. Tras el próximo reinicio no arrancarán.", "They are set to start with the host, but nothing creates the partitions in time. After the next restart they will not start."),
		Fix:      e.splitAtBoot(),
		Evidence: names(early)})
}

// vfOf reports whether the guest uses a VF of the card.
func (v guest) vfOf(g *model.GPU) bool {
	return slices.ContainsFunc(v.pci, func(p passthrough) bool { _, vfs := p.uses(g); return len(vfs) > 0 })
}

// takes reports whether the guest has the card itself assigned.
func (v guest) takes(g *model.GPU) bool {
	return slices.ContainsFunc(v.pci, func(p passthrough) bool { card, _ := p.uses(g); return card })
}

func (v guest) touches(g *model.GPU) bool {
	return slices.ContainsFunc(v.pci, func(p passthrough) bool { card, vfs := p.uses(g); return card || len(vfs) > 0 })
}

// guestsReflash warns about Windows guests that could rewrite the card.
func guestsReflash(e *env, g *model.GPU) []model.Check {
	if !firmware.Rare(g, e.in.Firmware[g.BDF]) {
		return nil
	}
	var win []guest
	for _, v := range e.vms() {
		if v.windows && v.takes(g) {
			win = append(win, v)
		}
	}
	if len(win) == 0 {
		return nil
	}
	return one(model.Check{ID: "guests.reflash", Area: "guests", Status: warn, Page: "firmware",
		Title:    F("Una VM con Windows puede quitarte las %d particiones", "A Windows VM can take your %d partitions away", atStake(g)),
		Detail:   T("Tiene la tarjeta entera, y el instalador del driver de Intel reescribe el firmware sin preguntar. Las versiones actuales llevan el público, con menos particiones. Con una partición no debería pasar, aunque una persona cuenta que allí el instalador le colgó la VM o el host.", "It has the whole card, and the Intel driver installer rewrites the firmware without asking. Current versions carry the public one, with fewer partitions. With a partition this should not happen, although one person reports that the installer hung the VM or the host there."),
		Fix:      T("Dale a esa VM una partición en lugar de la tarjeta. Si necesita la tarjeta entera, no actualices en ella el driver de Intel sin tener antes en la biblioteca la imagen de la configuración que lleva la tarjeta: solo con ella se puede volver a poner. Búscala en la página Firmware, en «Conseguir firmware».", "Give that VM a partition instead of the card. If it needs the whole card, do not update the Intel driver in it without first having in the library the image of the configuration the card has: only with it can it be put back. Look for it on the Firmware page, under \"Get firmware\"."),
		Evidence: names(win)})
}

func guestsPCIe(e *env) []model.Check {
	var lines []string
	used := false
	for _, v := range e.vms() {
		for _, p := range v.pci {
			ours := slices.ContainsFunc(e.gpus, func(g *model.GPU) bool { card, vfs := p.uses(g); return card || len(vfs) > 0 })
			used = used || ours
			if ours && !p.pcie {
				lines = append(lines, v.String()+": machine "+cmp.Or(v.machine, "?")+", "+p.line)
			}
		}
	}
	switch {
	case !used:
		return nil
	case len(lines) == 0:
		return passed("guests.pcie", "guests", T("Las VM reciben la tarjeta como dispositivo PCIe", "The VMs get the card as a PCIe device"))
	}
	fix := T("Con la VM apagada, cambia su máquina de «i440fx» a «q35». Si tu herramienta no lo permite, crea otra VM con el mismo disco.", "With the VM shut down, change its machine from \"i440fx\" to \"q35\". If your tool does not allow it, create another VM with the same disk.")
	if e.proxmox() {
		fix = T("Con la VM apagada, pon «Machine: q35» en su hardware y marca «PCI-Express» en el dispositivo.", "With the VM shut down, set \"Machine: q35\" in its hardware and tick \"PCI-Express\" on the device.")
	}
	return one(model.Check{ID: "guests.pcie", Area: "guests", Status: info,
		Title:    T("Hay VM que reciben la tarjeta como un dispositivo PCI antiguo", "Some VMs get the card as an old PCI device"),
		Detail:   T("El driver de Intel espera una tarjeta PCIe. Sin eso puede no reconocerla o dar «Código 43» en Windows, aunque a veces funciona.", "The Intel driver expects a PCIe card. Without that it may not recognise it, or fail with \"Code 43\" in Windows, although it sometimes works."),
		Fix:      join([]i18n.Text{fix, T("En una VM de Windows ya instalada, cambiar la máquina puede pedir una reparación del arranque: haz antes una copia.", "In an already installed Windows VM, changing the machine may require a boot repair: make a backup first.")}, " "),
		Evidence: strings.Join(lines, "\n")})
}

// guestsWindows lists the settings blamed for Code 43. The reports disagree, so
// this is only a hint for whoever has the problem.
func guestsWindows(e *env) []model.Check {
	var lines []string
	for _, v := range e.vms() {
		if v.windows && len(v.suspects) > 0 && slices.ContainsFunc(e.gpus, v.touches) {
			lines = append(lines, v.String()+": "+strings.Join(v.suspects, ", "))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	c := model.Check{ID: "guests.windows", Area: "guests", Status: info,
		Title:    T("Si Windows da «Código 43», empieza por aquí", "If Windows shows \"Code 43\", start here"),
		Detail:   T("Estas VM tienen ajustes que varios usuarios relacionan con ese error: un procesador distinto del que tiene el host u ocultar que es una VM. No le pasa a todo el mundo; si la gráfica te funciona, no toques nada.", "These VMs have settings that several users link to that error: a processor other than the host's, or hiding that it is a VM. It does not happen to everyone; if the GPU works for you, change nothing."),
		Fix:      T("Prueba con el procesador «host-passthrough» y sin ocultar que es una VM.", "Try the \"host-passthrough\" processor, without hiding that it is a VM."),
		Evidence: strings.Join(lines, "\n")}
	nested := T("la función «svm» del procesador, o «vmx» en Intel", "the \"svm\" feature of the processor, or \"vmx\" on Intel")
	if e.proxmox() {
		nested = T("«cpu: host,flags=-nested-virt»", "\"cpu: host,flags=-nested-virt\"")
		c.Detail = T("Estas VM tienen ajustes que varios usuarios relacionan con ese error: un procesador que no es «host», ocultar que es una VM, o «Primary GPU». No le pasa a todo el mundo; si la gráfica te funciona, no toques nada.", "These VMs have settings that several users link to that error: a processor other than \"host\", hiding that it is a VM, or \"Primary GPU\". It does not happen to everyone; if the GPU works for you, change nothing.")
		c.Fix = T("Prueba con el procesador «host», sin «kvm=off» ni «hidden=1» y con «Primary GPU» sin marcar.", "Try the \"host\" processor, without \"kvm=off\" or \"hidden=1\", and with \"Primary GPU\" unticked.")
	}
	c.Fix = join([]i18n.Text{c.Fix, T("A otros les funcionó quitarle a la VM la virtualización anidada ("+nested.ES+") o instalar el driver 32.0.101.8314.",
		"For others it worked to take nested virtualization away from the VM ("+nested.EN+") or to install driver 32.0.101.8314.")}, " ")
	return one(c)
}
