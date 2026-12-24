package sriov

import (
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// running keeps the users that have the device open now.
func running(us []model.User) []model.User {
	return slices.DeleteFunc(slices.Clone(us), func(u model.User) bool { return !u.Running })
}

// ofKind keeps the users that are, or are not, virtual machines.
func ofKind(us []model.User, vm bool) []model.User {
	return slices.DeleteFunc(slices.Clone(us), func(u model.User) bool { return (u.Kind == "vm") != vm })
}

// inUse finds which of some VFs are held, and by whom.
func (l *live) inUse(ns []int) (busy []int, by []model.User) {
	for _, n := range ns {
		if n > len(l.g.VFs) {
			continue
		}
		if us := running(l.g.VFs[n-1].Users); len(us) > 0 {
			busy, by = append(busy, n), append(by, us...)
		}
	}
	return busy, by
}

// all lists the enabled VFs.
func (l *live) all() (ns []int) {
	for _, v := range l.g.VFs {
		ns = append(ns, v.N)
	}
	return ns
}

// touched lists the VFs that must be idle for this change.
func (j *job) touched() []int {
	if j.d.create {
		return j.all()
	}
	ns := append(slices.Clone(j.d.vram), j.d.driver...)
	slices.Sort(ns)
	return slices.Compact(ns)
}

// check adds what the person has to know, and blocks what must not happen.
func (j *job) check() {
	p, c := j.p, j.want
	if busy, by := j.inUse(j.touched()); len(busy) > 0 {
		body := msg("%s: en uso por %s. La VRAM y el destino de una partición no se pueden cambiar mientras alguien la usa: el kernel se queda bloqueado esperando, y a veces solo se arregla reiniciando el host.",
			"%s: in use by %s. The VRAM and the purpose of a partition cannot be changed while something is using it: the kernel gets stuck waiting, and sometimes only restarting the host fixes it.", vfs(busy), model.Names(by))
		if j.d.create {
			body = msg("%s: en uso por %s. Las particiones solo se pueden crear y quitar todas a la vez. Si alguien las está usando, el kernel se queda bloqueado esperando, y a veces solo se arregla reiniciando el host.",
				"%s: in use by %s. Partitions can only be created and removed all at once. If something is using them, the kernel gets stuck waiting, and sometimes only restarting the host fixes it.", vfs(busy), model.Names(by))
		}
		p.Block("in-use", i18n.T("Hay particiones en uso", "Some partitions are in use"), body,
			msg("Apaga %s y vuelve a intentarlo. Los nombres y los turnos sí se pueden cambiar en marcha.",
				"Shut down %s and try again. Names and turns can be changed while everything runs.", model.Names(by)))
	}

	if j.d.create || len(j.d.vram) > 0 {
		j.checkVRAM()
	}
	if j.d.create || len(j.d.driver) > 0 {
		j.checkIsolation()
	}
	if j.d.create {
		j.checkCreation()
	}
	if j.d.create || len(j.d.sched) > 0 {
		j.checkTurns()
	}
	if us := ofKind(j.g.Users, true); j.d.create && len(us) > 0 {
		p.Notice(plan.Notice{Code: "card-in-vm", Level: plan.Warn, Ack: true,
			Title: i18n.T("Una VM tiene asignada la tarjeta entera", "A VM is set to take the whole card"),
			Body: msg("Es %s. Si arranca, le quitará la tarjeta al host y desaparecerán todas las particiones, también las que estén usando otras máquinas.",
				"It is %s. If it starts, it will take the card from the host and every partition will disappear, including those other machines are using.", model.Names(us)),
			Fix: i18n.F("Quítale ese dispositivo antes de arrancarla, o cámbialo por una partición. La tarjeta entera es %s; las particiones son las que terminan en otro número.",
				"Remove that device before starting it, or replace it with a partition. The whole card is %s; the partitions are the ones that end in another number.", j.bdf)})
	}
	if n := len(c.VFs); !j.d.create && n > 0 && slices.ContainsFunc(j.d.sched, func(fn int) bool { return j.eq[fn] == 0 || j.pt[fn] == 0 }) {
		p.Notice(plan.Notice{Code: "from-endless", Level: plan.Info,
			Title: i18n.T("Puede tardar en notarse", "It may take a while to show"),
			Body: i18n.T("Hasta ahora algún turno no tenía límite. Si una máquina está haciendo un cálculo que no termina, el límite nuevo no le afecta hasta que lo suelte o se reinicie.",
				"Until now some turn had no limit. If a machine is running a computation that never ends, the new limit does not reach it until it lets go or restarts.")})
	}
	if slices.ContainsFunc(j.d.sched, func(fn int) bool { return !j.d.create && fn < len(j.eq) && (j.eq[fn] < 0 || j.pt[fn] < 0) }) {
		p.Notice(plan.Notice{Code: "turns-differ", Level: plan.Info,
			Title: i18n.T("Los turnos pasan a ser iguales en las dos unidades de la tarjeta", "The turns become the same in both units of the card"),
			Body: i18n.T("La de gráficos y la de vídeo tenían turnos distintos, o no se podían leer; suele ser cosa de un script que solo cambia una. Lo que ves como «antes» es lo de la de gráficos o, si tampoco se pudo leer, 16 ms. Las dos se quedan con lo que has puesto aquí.",
				"The graphics unit and the video unit had different turns, or they could not be read; it is usually a script that changes only one. What you see as \"before\" belongs to the graphics unit or, if that could not be read either, is 16 ms. Both get what you set here.")})
	}
}

// checkVRAM verifies that the quotas fit, in the card and in each VF's window.
func (j *job) checkVRAM() {
	p, c := j.p, j.want
	if !j.quotas {
		n := len(c.VFs)
		p.Notice(plan.Notice{Code: "vram-automatic", Level: plan.Warn, Ack: j.d.create,
			Title: i18n.T("La VRAM la repartirá el kernel, no tú", "The kernel will share out the VRAM, not you"),
			Body: msg("%s Cada partición recibirá unos %s, y al host le quedarán unos 128 MiB. Lo que has elegido se guarda, y se aplicará cuando el kernel lo permita.",
				"%s Each partition will get about %s, and about 128 MiB will be left for the host. What you chose is saved, and will be applied once the kernel allows it.", j.limits(), Size(j.automatic(n)))})
		return
	}
	var small []int
	var sum int64
	window := j.window[len(c.VFs)-1]
	if !j.d.create {
		window = j.g.VFs[0].Bar
	}
	for i, v := range c.VFs {
		q := v.VRAMMiB * mib
		sum += q
		if window > 0 && q > window {
			small = append(small, i+1)
		}
		if q == 0 {
			p.Block("vram-zero", i18n.T("Una partición no tiene VRAM", "A partition has no VRAM"),
				i18n.F("La partición %d se quedaría sin memoria, y así ninguna máquina la puede usar.", "Partition %d would have no memory, and no machine can use it like that.", i+1),
				i18n.T("Dale VRAM o quítala.", "Give it some VRAM or remove it."))
		}
	}
	left := j.usable - sum
	if left < spare {
		p.Block("vram-total", i18n.T("No hay tanta VRAM", "There is not that much VRAM"),
			msg("Las particiones suman %s. La tarjeta tiene %s para repartir y el host necesita al menos 128 MiB para manejarla.",
				"The partitions add up to %s. The card has %s to share out and the host needs at least 128 MiB to run it.", Size(sum), Size(j.usable)),
			msg("Quita %s entre todas.", "Take %s off in total.", Size(roundUp(spare-left))))
	} else if us := ofKind(j.g.Users, false); left < 1024*mib && (len(us) > 0 || j.g.BootVGA) {
		by := i18n.T("la pantalla del propio host", "the host's own screen")
		if len(us) > 0 {
			by = model.Names(us)
		}
		p.Notice(plan.Notice{Code: "host-vram", Level: plan.Warn,
			Title: msg("Al host le quedan %s de VRAM", "The host is left with %s of VRAM", Size(left)),
			Body: msg("La tarjeta también la usa %s. Con tan poca VRAM puede fallar o ir muy lento.",
				"The card is also used by %s. With so little VRAM it may fail or crawl.", by),
			Fix: i18n.T("Deja 1 o 2 GiB sin repartir, o pasa ese uso a una partición.", "Leave 1 or 2 GiB unshared, or move that use to a partition.")})
	}
	if j.guess {
		p.Notice(plan.Notice{Code: "vram-estimate", Level: plan.Info,
			Title: i18n.T("La VRAM disponible es una estimación", "The available VRAM is an estimate"),
			Body: i18n.T("El driver no me deja leer el dato exacto. Si no cupiera, el cambio se deshace solo.",
				"The driver does not let me read the exact figure. If it did not fit, the change is undone by itself.")})
	}
	if len(small) > 0 {
		p.Notice(plan.Notice{Code: "window", Level: plan.Warn, Ack: true,
			Title: msg("%s: más VRAM que ventana", "%s: more VRAM than window", vfs(small)),
			Body: msg("La ventana es la parte de la VRAM que el procesador de la VM ve de golpe. Con %d particiones es de %s cada una, y si la VRAM es mayor hay programas de Linux que fallan (vídeo por hardware, OpenVINO, Mesa). Con Windows no hay datos.",
				"The window is the part of the VRAM that the VM's processor can see at once. With %d partitions it is %s each, and when the VRAM is larger some Linux programs fail (hardware video, OpenVINO, Mesa). There is no data for Windows.", len(c.VFs), Size(window)),
			Fix: msg("Baja a %s o menos, o crea menos particiones: cuantas menos hay, mayor es la ventana de cada una.",
				"Go down to %s or less, or create fewer partitions: the fewer there are, the larger the window of each one.", Size(window))})
	}
}

// checkIsolation keeps VFs away from VMs when starting the VM would drag other
// devices along: hypervisors take the whole IOMMU group.
func (j *job) checkIsolation() {
	var shared []int
	seen := false
	for i, v := range j.want.VFs {
		if v.Driver != "vfio-pci" || !j.d.create && !slices.Contains(j.d.driver, i+1) {
			continue
		}
		if j.g.IOMMUGroup == "" {
			j.p.Block("iommu-off", i18n.T("Falta activar la IOMMU", "The IOMMU is off"),
				i18n.T("Sin ella no se puede dar ninguna partición a una VM: es lo que impide que una VM lea la memoria del host.",
					"Without it no partition can be given to a VM: it is what keeps a VM from reading the host's memory."),
				i18n.T("Actívala en la BIOS (AMD-Vi, IOMMU o VT-d). Si el procesador es Intel y en Arranque sale intel_iommu=on, ponlo también. Mientras tanto puedes usar las particiones en el host y sus contenedores.",
					"Turn it on in the BIOS (AMD-Vi, IOMMU or VT-d). If the processor is Intel and Boot lists intel_iommu=on, set it too. Meanwhile you can use the partitions on the host and its containers."))
			return
		}
		if i < len(j.g.VFs) {
			seen = true
			if len(pci.GroupPeers(j.h, j.g.VFs[i].BDF)) > 0 {
				shared = append(shared, i+1)
			}
		} else if !seen && j.bridged() {
			shared = append(shared, i+1)
		}
	}
	if len(shared) == 0 {
		return
	}
	title, body, fix := notIsolated(j.h, shared)
	if !seen {
		body = msg("%s Lo deduzco de que la tarjeta comparte grupo con su propio puente PCIe; para confirmarlo, crea las particiones para el host y vuelve a mirar.",
			"%s I infer it from the card sharing a group with its own PCIe bridge; to confirm it, create the partitions for the host and check again.", body)
	}
	j.p.Block("iommu-group", title, body, fix)
}

func notIsolated(h host.Host, ns []int) (title, body, fix i18n.Text) {
	p, _ := platform.Detect(h)
	last := platform.SplitGroups(p)
	if !last.Empty() {
		last = i18n.T(" "+last.ES, " "+last.EN)
	}
	return msg("%s: sin aislar, no sirve para una VM", "%s: not isolated, unfit for a VM", vfs(ns)),
		i18n.T("Un grupo IOMMU es el paquete mínimo que se puede entregar a una VM, y aquí mete en el mismo las particiones y otros dispositivos, como la tarjeta entera. Al arrancar la VM, el hipervisor se los llevaría todos: el host perdería la tarjeta, desaparecerían las demás particiones y el equipo podría colgarse.",
			"An IOMMU group is the smallest package that can be handed to a VM, and here it puts the partitions together with other devices, such as the whole card. On starting the VM, the hypervisor would take them all: the host would lose the card, the other partitions would disappear and the machine could hang."),
		msg("En la BIOS, activa ACS y ARI, o cambia la tarjeta a una ranura conectada a la CPU.%s Mientras tanto puedes usar las particiones en el host y sus contenedores.",
			"In the BIOS, turn on ACS and ARI, or move the card to a slot wired to the CPU.%s Meanwhile you can use the partitions on the host and its containers.", last)
}

// bridged reports that the card shares its group with the bridge right above it.
// The kernel only does that when the bridge does not isolate what hangs from it,
// so the VFs will land in the same group.
func (j *job) bridged() bool {
	up := pci.Ancestors(j.h, j.bdf)
	return len(up) > 0 && pci.Group(j.h, up[len(up)-1]) == j.g.IOMMUGroup
}

// checkCreation covers what only matters when the VFs are created again.
func (j *job) checkCreation() {
	p, g := j.p, j.g
	var gone []model.User
	for _, v := range g.VFs[min(len(g.VFs), len(j.want.VFs)):] {
		gone = append(gone, v.Users...)
	}
	j.orphans(gone)
	if !g.ReBAR && g.VFWindow > 16<<30 {
		p.Notice(plan.Notice{Code: "no-rebar", Level: plan.Danger, Ack: true,
			Title: i18n.T("Esta placa podría colgarse al crear las particiones", "This board might hang when the partitions are created"),
			Body: msg("Resizable BAR está apagado y el firmware de la tarjeta reserva %s de direcciones para las particiones. En un servidor Dell R730xd así, crearlas tumbó el host entero. Es un caso aislado: en otros equipos parecidos funciona.",
				"Resizable BAR is off and the card's firmware reserves %s of addresses for the partitions. On a Dell R730xd server like that, creating them crashed the whole host. It is a single case: it works on other similar machines.", Size(g.VFWindow)),
			Fix: i18n.T("Activa Resizable BAR y Above 4G Decoding en la BIOS. Si no los tiene, guarda tu trabajo y apaga lo importante antes de aplicar.",
				"Turn on Resizable BAR and Above 4G Decoding in the BIOS. If it lacks them, save your work and shut down what matters before applying.")})
	}
	if g.ATS == "on" && slices.ContainsFunc(j.want.VFs, func(v model.VFConfig) bool { return v.Driver == "vfio-pci" }) && intel(j.h) {
		p.Notice(plan.Notice{Code: "ats-intel", Level: plan.Warn,
			Title: i18n.T("En algunos servidores Intel, la primera VM puede bloquear el host", "On some Intel servers, the first VM may lock up the host"),
			Body: i18n.T("Dos personas con servidores Intel vieron congelarse el host al arrancar una VM con una partición. Otras lo resolvieron, con otra configuración, apagando ATS, una caché de direcciones de la tarjeta.",
				"Two people with Intel servers saw the host freeze on starting a VM with a partition. Others solved it, on different setups, by turning off ATS, an address cache in the card."),
			Fix: i18n.T("Prueba la primera VM en un momento en que puedas reiniciar. Si se cuelga, añade el parámetro pci=noats al arranque del kernel.",
				"Try the first VM at a time when you can restart. If it hangs, add the pci=noats parameter to the kernel's boot line.")})
	}
	if !j.sched {
		p.Notice(plan.Notice{Code: "turns-automatic", Level: plan.Warn, Ack: true,
			Title: i18n.T("No se pueden fijar los turnos", "The turns cannot be set"),
			Body: i18n.T("En este kernel solo se ajustan desde /sys/kernel/debug, y no tengo acceso. Por defecto no tienen límite: mientras una máquina trabaje, las demás pueden quedarse esperando.",
				"On this kernel they can only be set through /sys/kernel/debug, which is out of reach. By default they have no limit: while one machine works, the others may be left waiting."),
			Fix: i18n.T("Usa una sola máquina a la vez, o pasa a Linux 6.19 o posterior.", "Use one machine at a time, or move to Linux 6.19 or later.")})
	}
}

// orphans warns about guests whose VF will no longer exist.
func (j *job) orphans(us []model.User) {
	us = slices.DeleteFunc(slices.Clone(us), func(u model.User) bool { return u.Running })
	if len(us) == 0 {
		return
	}
	j.p.Notice(plan.Notice{Code: "orphans", Level: plan.Warn, Ack: true,
		Title: i18n.T("Hay máquinas apagadas que se quedan sin su partición", "Some stopped machines will lose their partition"),
		Body: msg("Tienen puesta una partición que va a desaparecer: %s. No arrancarán hasta que les des otra o se la quites.",
			"These are set to use a partition that is about to go away: %s. They will not start until you give them another one or remove it.", model.Names(us))})
}

func intel(h host.Host) bool {
	s, _ := host.ReadString(h, "/proc/cpuinfo")
	return strings.Contains(s, "GenuineIntel")
}

// checkTurns explains what the turns mean for whoever waits.
func (j *job) checkTurns() {
	if !j.sched {
		return
	}
	p, c := j.p, j.want
	var endless []i18n.Text
	for fn := 0; fn <= len(c.VFs); fn++ {
		if eq, pt := turns(c, fn); eq == 0 || pt == 0 {
			endless = append(endless, function(fn))
		}
	}
	if len(endless) > 0 {
		p.Notice(plan.Notice{Code: "endless", Level: plan.Danger, Ack: true,
			Title: i18n.T("Hay turnos sin límite", "Some turns have no limit"),
			Body: msg("%s puede quedarse con la GPU todo el tiempo que quiera. Si se cuelga, las demás máquinas y el host se quedan sin ella hasta que se reinicie. Varias personas perdieron así una segunda VM.",
				"%s can keep the GPU for as long as it wants. If it hangs, the other machines and the host go without it until it restarts. Several people lost a second VM that way.", endless[0]),
			Fix: i18n.T("Pon un turno y un tope distintos de 0.", "Set a turn and a cutoff other than 0.")})
		return
	}
	var normal, worst time.Duration
	for fn := 1; fn <= len(c.VFs); fn++ {
		n, w := Waits(c, fn)
		normal, worst = max(normal, n), max(worst, w)
	}
	ms := func(d time.Duration) i18n.Text { return span(float64(d) / float64(time.Millisecond)) }
	if worst > WindowsPatience {
		p.Notice(plan.Notice{Code: "wait", Level: plan.Warn,
			Title: msg("Si una máquina se atasca, otra puede esperar hasta %s", "If one machine gets stuck, another may wait up to %s", ms(worst)),
			Body: msg("Lo normal es esperar %s como mucho. Pero el tope es el tiempo que se le da a un trabajo para soltar la GPU antes de cortarlo, y aquí es largo. Windows da la gráfica por colgada a los 2 s y reinicia su driver: pantalla en negro un momento y, a veces, el juego cerrado. Un tope largo tiene su motivo: uno corto corta los cálculos que no se dejan interrumpir (IA, render). En los foros hay quien usa 10 s en escritorios y le va bien; el propio driver usa 16 ms desde Linux 7.2.",
				"The usual wait is %s at most. But the cutoff is the time a job is given to let go of the GPU before it is cut off, and here it is long. Windows takes the GPU for hung after 2 s and restarts its driver: a black screen for a moment and, sometimes, a closed game. A long cutoff has its reason: a short one cuts off computations that cannot be interrupted (AI, rendering). In the forums some people use 10 s on desktops and it works for them; the driver itself uses 16 ms since Linux 7.2.", ms(normal)),
			Fix: i18n.T("Si las demás son Windows, deja topes largos solo en la máquina que hace cálculos.", "If the others are Windows, keep long cutoffs only on the machine that computes.")})
	}
	if normal > 100*time.Millisecond {
		p.Notice(plan.Notice{Code: "choppy", Level: plan.Info,
			Title: msg("Con todas trabajando, cada una espera %s entre turnos", "With all of them busy, each one waits %s between turns", ms(normal)),
			Body: i18n.T("En un escritorio o un juego se nota como tirones. Si no trabajan a la vez, no pasa nada: quien no usa su turno lo cede.",
				"On a desktop or in a game it feels like stutter. If they are not busy at the same time it does not matter: whoever has nothing to do gives its turn away."),
			Fix: i18n.T("Usa turnos más cortos (4 ms va bien) o menos particiones.", "Use shorter turns (4 ms works well) or fewer partitions.")})
	}
}
