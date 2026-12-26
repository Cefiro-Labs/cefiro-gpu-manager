package doctor

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// sriovKernel tells why the driver offers no VFs although the card's firmware
// does. The verdict comes from the driver's own answer: the kernel version is
// only mentioned to explain it.
func sriovKernel(e *env, g *model.GPU) []model.Check {
	if g.Driver != "xe" || !e.hasSRIOV(g) {
		return nil
	}
	limit, found := e.param("xe.max_vfs")
	if !found {
		limit, _ = host.ReadString(e.h, "/sys/module/xe/parameters/max_vfs")
	}
	c := model.Check{ID: "sriov.kernel", Area: "sriov", Page: "boot"}
	switch {
	case g.TotalVFs == 0 && limit == "0" && !found:
		c.Status = worse(e.splits(g), fail, warn)
		c.Title = T("El driver no ofrece particiones", "The driver offers no partitions")
		c.Detail = T("El valor efectivo de xe.max_vfs es 0. Puede ser el valor de fábrica del kernel o una opción del módulo.", "The effective xe.max_vfs value is 0. This can be the kernel default or a module option.")
		c.Fix = T("Comprueba las opciones de xe en /etc/modprobe.d y la compatibilidad de tu kernel con SR-IOV.", "Check the xe options in /etc/modprobe.d and your kernel's SR-IOV support.")
		c.Evidence = "/sys/module/xe/parameters/max_vfs = 0"
	case g.TotalVFs == 0 && limit == "0":
		c.Status = worse(e.splits(g), fail, info)
		c.Title = T("El reparto en particiones está apagado a propósito", "Splitting into partitions is turned off on purpose")
		c.Detail = T("El parámetro «xe.max_vfs=0» prohíbe crear particiones: porciones de la tarjeta que se dan a cada VM.", "The \"xe.max_vfs=0\" parameter forbids creating partitions: the slices of the card given to each VM.")
		c.Fix = T("Si quieres repartir la tarjeta, quita «xe.max_vfs=0» del arranque o de /etc/modprobe.d y reinicia.", "If you want to split the card, remove \"xe.max_vfs=0\" from the boot parameters or from /etc/modprobe.d and restart.")
		c.Evidence = "xe.max_vfs=0"
	case g.TotalVFs == 0:
		c.Status, c.Page = worse(e.splits(g), fail, warn), ""
		c.Title = T("Tu kernel no sabe repartir esta tarjeta", "Your kernel cannot split this card")
		c.Detail = T("El firmware de la tarjeta admite particiones, las porciones que se dan a cada VM, pero el driver de tu kernel no las ofrece. Llegaron para estas tarjetas con el kernel 6.17. Usarla entera sí funciona.", "The card's firmware supports partitions, the slices given to each VM, but your kernel's driver does not offer them. They arrived for these cards with kernel 6.17. Using it whole does work.")
		c.Fix = T("Actualiza a un kernel 6.17 o posterior; mejor 7.1 o más, que permite elegir la VRAM de cada partición sin trucos.", "Update to kernel 6.17 or later; better 7.1 or newer, which lets you choose the VRAM of each partition without tricks.")
		switch e.st.Host.Platform {
		case model.Proxmox:
			c.Fix = join([]i18n.Text{c.Fix, T("Proxmox 9.1 y posteriores ya traen uno válido.", "Proxmox 9.1 and later already ship a suitable one.")}, " ")
		case model.TrueNAS:
			c.Fix = T("Actualiza a TrueNAS 26 o posterior, que ya trae un kernel válido.", "Update to TrueNAS 26 or later, which already ships a suitable kernel.")
		case model.Unraid:
			c.Fix = T("Actualiza a Unraid 7.3 o posterior, que ya trae un kernel válido.", "Update to Unraid 7.3 or later, which already ships a suitable kernel.")
		}
		c.Evidence = e.st.Host.Kernel
	case g.HWTotalVFs > g.TotalVFs:
		c.Status = info
		c.Title = F("El arranque limita la tarjeta a %d particiones", "The boot parameters limit the card to %d partitions", g.TotalVFs)
		c.Detail = F("El firmware permite %d. La diferencia viene del parámetro «xe.max_vfs».", "The firmware allows %d. The difference comes from the \"xe.max_vfs\" parameter.", g.HWTotalVFs)
		c.Fix = T("Si necesitas más, quita ese parámetro y reinicia.", "If you need more, remove that parameter and restart.")
		c.Evidence = "xe.max_vfs=" + limit
	default:
		return passed("sriov.kernel", "sriov", T("El kernel puede repartir la tarjeta en particiones", "The kernel can split the card into partitions"))
	}
	return one(c)
}

func sriovDrift(e *env, g *model.GPU) []model.Check {
	want := desired(g)
	if g.SRIOV.Broken {
		return one(model.Check{ID: "sriov.drift", Area: "sriov", Page: "sriov", Status: fail,
			Title:  T("Las particiones se crearon a medias y no funcionan", "The partitions were only half created and do not work"),
			Detail: T("Suele pasar cuando un script fija la memoria de cada una antes de crearlas. Las VM que las usen no podrán trabajar con la tarjeta.", "It usually happens when a script sets the memory of each one before creating them. The VMs that use them will not be able to work with the card."),
			Fix:    T("Con las VM apagadas, aplica el reparto que quieras en la página Particiones: Cefiro las quita y las vuelve a crear todas.", "With the VMs shut down, apply the split you want on the Partitions page: Cefiro removes them and creates them all again.")})
	}
	if want == 0 || g.Driver != "xe" {
		return nil // driver.bound tells about a card on another driver
	}
	if k := e.saved(g); g.NumVFs == 0 && k != nil && k.Mode != "" && k.Mode != model.ModeSRIOV {
		return nil // whole by choice
	}
	c := model.Check{ID: "sriov.drift", Area: "sriov", Page: "sriov"}
	many := i18n.Partitions(want)
	switch {
	case !fits(g):
		c.Status = warn
		c.Title = T(fmt.Sprintf("Tu reparto guardado usa %s y la tarjeta solo ofrece %d", many.ES, g.TotalVFs), fmt.Sprintf("Your saved split uses %s and the card only offers %d", many.EN, g.TotalVFs))
		c.Detail = T("Así no se puede aplicar, ni desde aquí ni al arrancar. Suele pasar al cambiar a una FWDATA con menos particiones. Las VM que usen una partición que ya no existe no arrancarán.", "It cannot be applied like this, neither from here nor at boot. It usually happens after changing to an FWDATA with fewer partitions. The VMs that use a partition that is gone will not start.")
		c.Fix = T("Haz otro en la página Particiones, o quítalo ahí mismo. Mientras no lo hagas sigue guardado, por si la tarjeta vuelve a ofrecer más, por ejemplo con otra FWDATA.", "Make another one on the Partitions page, or remove it there. Until you do, it stays saved, in case the card offers more again, for example with another FWDATA.")
	case g.NumVFs == 0 && g.Cured(true) && e.returns(g):
		c.Status, c.Page = info, "boot"
		c.Title = T("Las particiones guardadas se crearán al reiniciar", "The saved partitions will be created at the next restart")
		c.Detail = F("Tu reparto tiene %d y ahora la tarjeta admite %d. La configuración (FWDATA) que has escrito después admite %d, y empieza a usarse al reiniciar.", "Your split has %d and the card now takes %d. The configuration (FWDATA) you have written since takes %d, and it starts being used with the restart.", desired(g), g.HWTotalVFs, g.NextVFs)
		c.Fix = T("Reinicia el host cuando te venga bien. No cambies el reparto.", "Restart the host whenever it suits you. Do not change the split.")
		if e.dark(g) {
			c.Status = warn
			c.Fix = join([]i18n.Text{c.Fix, light}, " ")
		}
	case g.SRIOV.Staged:
		if b := e.bootCard(g); b == nil || b.Now != b.Next {
			return nil // boot.pending tells it
		}
		c.Status, c.Page = info, "boot"
		c.Title = T("El reparto nuevo se creará al reiniciar", "The new split will be created at the next restart")
		c.Detail = T(fmt.Sprintf("Has elegido un reparto en %s. Hasta que reinicies sigue el de ahora, que tiene %d.", many.ES, g.NumVFs), fmt.Sprintf("You chose a split into %s. Until you restart, the current one stays, with %d.", many.EN, g.NumVFs))
		c.Fix = T("Reinicia el host cuando te venga bien.", "Restart the host whenever it suits you.")
		if e.dark(g) {
			c.Status = warn
			c.Fix = join([]i18n.Text{c.Fix, light}, " ")
		}
	case g.SRIOV.Unused && g.NumVFs > 0:
		return nil // boot.pending tells what the next boot does
	case g.NumVFs == 0:
		c.Status = fail
		c.Title = T("Las particiones guardadas no existen", "The saved partitions do not exist")
		c.Detail = T("Guardaste un reparto en "+many.ES+" y ahora mismo no hay ninguna. O nadie lo ha creado desde el último arranque, o algo lo ha quitado. Las VM que tienen una asignada no pueden arrancar.",
			"You saved a split into "+many.EN+", and right now there are none. Either nobody has created it since the last boot, or something removed it. The VMs that have one assigned cannot start.")
		c.Fix = F("Aplica otra vez el reparto en la página Particiones. Si vuelve a pasar al reiniciar, mira el motivo en el host con «%s».", "Apply the split again on the Partitions page. If it happens again after a restart, see the reason on the host with \"%s\".", e.bootLog())
		if !e.returns(g) {
			c.Fix = join([]i18n.Text{T("Aplica otra vez el reparto en la página Particiones.", "Apply the split again on the Partitions page."), e.splitAtBoot()}, " ")
		}
	case len(g.SRIOV.Drift) > 0:
		c.Status = warn
		c.Title = T("El reparto actual no es el que guardaste", "The current split is not the one you saved")
		c.Detail = join(append(append([]i18n.Text{}, g.SRIOV.Drift...), T("Puede que alguien lo haya cambiado a mano o que el kernel haya rechazado algún valor.", "Someone may have changed it by hand, or the kernel may have refused some value.")), " ")
		c.Fix = T("Vuelve a aplicarlo en la página Particiones con las VM apagadas.", "Apply it again on the Partitions page with the VMs shut down.")
	default:
		return passed("sriov.drift", "sriov", T("El reparto en vigor es el que guardaste", "The split in force is the one you saved"))
	}
	return one(c)
}

// dark reports that the saved split is for VMs and the IOMMU is off: the restart creates it
// only if somebody turns it on in the BIOS meanwhile, which is what light says.
func (e *env) dark(g *model.GPU) bool {
	return !e.st.Host.IOMMU && g.SRIOV.Desired != nil && g.SRIOV.Desired.ForVMs()
}

var light = T("Hace falta la IOMMU, que ahora está apagada: enciéndela en la BIOS durante ese mismo reinicio o no se crearán.", "They need the IOMMU, which is off now: turn it on in the BIOS during that same restart, or they will not be created.")

// sriovMemory compares each VF's VRAM with the window through which its guest
// sees it. The driver accepts a quota above the window without a word.
func sriovMemory(e *env, g *model.GPU) []model.Check {
	var none, over []string
	known := false
	for _, v := range g.VFs {
		if v.VRAM < 0 {
			continue
		}
		known = true
		switch {
		case v.VRAM == 0:
			none = append(none, fmt.Sprintf("VF %d", v.N))
		case v.Bar > 0 && v.VRAM > v.Bar:
			over = append(over, fmt.Sprintf("VF %d: %s > %s", v.N, size(v.VRAM), size(v.Bar)))
		}
	}
	c := model.Check{ID: "sriov.memory", Area: "sriov", Page: "sriov"}
	switch {
	case !known:
		return nil
	case len(none) > 0:
		c.Status, c.Evidence = fail, strings.Join(none, ", ")
		c.Title = T("Hay particiones sin memoria", "Some partitions have no memory")
		c.Detail = T("Una partición con 0 de VRAM no arranca en su VM. Suele ser el resto de un cambio que el kernel rechazó por falta de espacio: antes de probar el tamaño nuevo quita el antiguo.", "A partition with 0 VRAM does not start in its VM. It is usually what is left of a change the kernel refused for lack of room: before trying the new size it removes the old one.")
		c.Fix = T("Apaga las VM y vuelve a aplicar el reparto en la página Particiones.", "Shut the VMs down and apply the split again on the Partitions page.")
	case len(over) > 0:
		c.Status, c.Evidence = warn, strings.Join(over, "\n")
		c.Title = T("Hay particiones con más VRAM de la que su VM puede ver", "Some partitions have more VRAM than their VM can see")
		c.Detail = T("Cada partición tiene una ventana de tamaño fijo por la que el procesador llega a la VRAM. Según los usuarios, lo que queda fuera se desaprovecha, y algunos programas de vídeo e IA fallan dentro de la VM.", "Each partition has a window of fixed size through which the processor reaches the VRAM. According to users, whatever lies outside is wasted, and some video and AI programs fail inside the VM.")
		c.Fix = T("Dale a cada partición una cantidad que quepa en su ventana, o crea menos particiones para que la ventana crezca.", "Give each partition an amount that fits in its window, or create fewer partitions so that the window grows.")
	default:
		return passed("sriov.memory", "sriov", T("Cada VM puede ver toda la VRAM de su partición", "Each VM can see all the VRAM of its partition"))
	}
	return one(c)
}

// sriovShares checks the turns. With no quantum or no timeout, a busy function
// never lets go of the GPU.
func sriovShares(e *env, g *model.GPU) []model.Check {
	if len(g.VFs) < 2 || !g.SRIOV.CanSched {
		return nil
	}
	var endless []string
	add := func(name string, q, t int) {
		if q == 0 || t == 0 {
			endless = append(endless, fmt.Sprintf("%s: %d ms / %d us", name, q, t))
		}
	}
	slowest := 0
	for _, v := range g.VFs {
		add(fmt.Sprintf("VF %d", v.N), v.QuantumMS, v.TimeoutUS)
		slowest = max(slowest, v.QuantumMS+v.TimeoutUS/1000)
	}
	add("host", g.SRIOV.PFQuantumMS, g.SRIOV.PFTimeoutUS)
	c := model.Check{ID: "sriov.shares", Area: "sriov", Page: "sriov"}
	switch {
	case len(endless) > 0:
		c.Status, c.Evidence = warn, strings.Join(endless, "\n")
		c.Title = T("Una VM puede quedarse con toda la GPU", "One VM can keep the whole GPU")
		c.Detail = T("Las particiones se turnan para usar la GPU, y ahora hay turnos sin límite. Si una VM lanza un trabajo largo, las demás se quedan congeladas hasta que termine, y su sistema puede dar la gráfica por colgada.", "Partitions take turns using the GPU, and some turns have no limit now. If one VM starts a long job, the others freeze until it ends, and their system may decide that the GPU has hung.")
		c.Fix = T("Elige un reparto de turnos en la página Particiones. Se puede cambiar con las VM encendidas. Una VM que ya se quedó congelada hay que reiniciarla.", "Choose how turns are shared on the Partitions page. It can be changed while the VMs run. A VM that already froze has to be restarted.")
	case slowest > 2000:
		c.Status = info
		c.Evidence = fmt.Sprintf("%d ms", slowest)
		c.Title = T("Si una VM se cuelga, las demás esperarán varios segundos", "If one VM hangs, the others will wait several seconds")
		c.Detail = F("El plazo para echar a una VM que no suelta la GPU llega a %d segundos. Mientras tanto las demás esperan, y Windows suele reiniciar su driver gráfico a los 2 segundos. A cambio, los cálculos largos no se interrumpen.", "The time allowed before removing a VM that does not let go of the GPU reaches %d seconds. Meanwhile the others wait, and Windows usually resets its graphics driver after 2 seconds. In exchange, long computations are not interrupted.", slowest/1000)
		c.Fix = T("Si tienes varias VM con escritorio a la vez, baja el plazo en la página Particiones. Si usas la tarjeta para IA o cálculo, déjalo así.", "If you run several desktop VMs at once, lower the time on the Partitions page. If you use the card for AI or computing, leave it as it is.")
	default:
		return passed("sriov.shares", "sriov", T("Las particiones se turnan la GPU con límites", "The partitions take turns on the GPU, with limits"))
	}
	return one(c)
}

var vfCycle = regexp.MustCompile(`PF: (Enabled|Disabled) .*VFs`)
var vfFailed = regexp.MustCompile(`failed to enable GuC opt-in features|probe with driver xe failed with error`)

// sriovVFs looks for VFs nobody can use: those xe failed to start, and those left
// without a driver in a way that Proxmox cannot bind. It asks for them by model;
// libvirt does it by address, which the kernel does accept.
func sriovVFs(e *env, g *model.GPU) []model.Check {
	if len(g.VFs) == 0 {
		return nil
	}
	var idle, away []string
	for _, v := range g.VFs {
		if v.Driver != "xe" { // a failure of the ones now on xe is history
			away = append(away, v.BDF)
		}
		if v.Driver == "" && v.Override == "" {
			idle = append(idle, short(v.BDF))
		}
	}
	c := model.Check{ID: "sriov.vfs", Area: "sriov"}
	lines := e.log().lines
	lines = lines[last(lines, vfCycle, g.BDF)+1:]
	if l := grep(lines, vfFailed, away...); len(away) > 0 && len(l) > 0 {
		c.Status, c.Evidence = fail, evidence(l)
		c.Title = T("Las particiones existen, pero no arrancan", "The partitions exist, but do not start")
		c.Detail = T("El driver intentó usarlas en el host y la tarjeta respondió con un error. Lo más probable es que tampoco funcionen dentro de una VM. Se ha visto en equipos sin Resizable BAR.", "The driver tried to use them on the host and the card answered with an error. They most likely will not work inside a VM either. It has been seen on machines without Resizable BAR.")
		c.Fix = T("Activa «Resizable BAR» y «Above 4G Decoding» en la BIOS. Si tu placa no los tiene, prueba el parámetro de arranque «xe.vram_bar_size=-1».", "Turn on \"Resizable BAR\" and \"Above 4G Decoding\" in the BIOS. If your board does not have them, try the \"xe.vram_bar_size=-1\" boot parameter.")
		return one(c)
	}
	auto := host.ReadIntOr(e.h, pci.Dev(g.BDF, "sriov_drivers_autoprobe"), 1)
	if len(idle) > 0 && auto == 0 && e.st.Host.Platform == model.Proxmox {
		c.Status, c.Page, c.Evidence = warn, "sriov", strings.Join(idle, ", ")
		c.Title = T("Proxmox no podrá dar estas particiones a una VM", "Proxmox will not be able to give these partitions to a VM")
		c.Detail = T("Están sin driver y con la asignación automática apagada. En ese estado el kernel rechaza que Proxmox las tome, y la VM no arranca.", "They have no driver, and automatic assignment is off. In that state the kernel refuses to let Proxmox take them, and the VM does not start.")
		c.Fix = T("Aplica el reparto en la página Particiones y en «Para usarla en» elige «Una máquina virtual».", "Apply the split on the Partitions page, and under \"To be used in\" choose \"A virtual machine\".")
		return one(c)
	}
	return passed("sriov.vfs", "sriov", T("Las particiones están listas para usarse", "The partitions are ready to use"))
}

// sriovHost warns when the host is left with too little VRAM for its own work.
func sriovHost(e *env, g *model.GPU) []model.Check {
	if len(g.VFs) == 0 || g.SRIOV.UsableVRAM == 0 {
		return nil
	}
	left := g.SRIOV.UsableVRAM
	for _, v := range g.VFs {
		if v.VRAM < 0 {
			return nil
		}
		left -= v.VRAM
	}
	if left >= 1<<30 {
		return passed("sriov.host", "sriov", T("El host conserva VRAM para lo suyo", "The host keeps VRAM for itself"))
	}
	var who []string
	for _, u := range g.Users {
		if u.Kind != "vm" && u.Via == "dri" {
			who = append(who, u.Kind+" "+cmp.Or(u.Name, u.ID))
		}
	}
	c := model.Check{ID: "sriov.host", Area: "sriov", Page: "sriov", Status: worse(len(who) > 0, warn, info),
		Title:    F("Al host solo le quedan %s de VRAM", "The host only has %s of VRAM left", size(max(left, 0))),
		Detail:   T("El resto está repartido entre las particiones, se use o no. Es normal si solo la usan las VM. Un contenedor o un escritorio que use la tarjeta del host fallará por falta de memoria.", "The rest is shared among the partitions, used or not. This is normal if only VMs use it. A container or a desktop that uses the host's card will fail for lack of memory."),
		Fix:      T("Reduce la VRAM de alguna partición, o dale al contenedor una partición propia en lugar de la tarjeta.", "Reduce the VRAM of some partition, or give the container a partition of its own instead of the card."),
		Evidence: strings.Join(who, ", ")}
	return one(c)
}

func sriovVRAM(e *env, g *model.GPU) []model.Check {
	s := g.SRIOV
	if l := e.st.Host.Lockdown; g.Driver != "xe" || s.Method == "" || l != "" && l != "none" && s.Method != "sysfs" {
		return nil // platform.lockdown tells the second case
	}
	switch {
	case !s.CanVRAM:
		return one(model.Check{ID: "sriov.vram", Area: "sriov", Status: warn,
			Title:    T("No se puede elegir la VRAM de cada partición", "The VRAM of each partition cannot be chosen"),
			Detail:   T("El driver no da acceso al reparto de la memoria, así que todas las particiones reciben la misma cantidad.", "The driver gives no access to how memory is shared, so every partition gets the same amount."),
			Fix:      T("Actualiza a un kernel 7.1 o posterior. En uno anterior, asegúrate de que debugfs está montado.", "Update to kernel 7.1 or later. On an earlier one, make sure debugfs is mounted."),
			Evidence: s.Method})
	case s.Method != "sysfs":
		return one(model.Check{ID: "sriov.vram", Area: "sriov", Status: info,
			Title:    T("El reparto de VRAM usa una vía de pruebas del kernel", "VRAM is assigned through a kernel testing route"),
			Detail:   T("Funciona, y Cefiro conoce sus trampas, pero no es una interfaz estable y deja de estar disponible con Secure Boot. Desde el kernel 7.1 hay una oficial.", "It works, and Cefiro knows its pitfalls, but it is not a stable interface, and it is not available with Secure Boot. Since kernel 7.1 there is an official one."),
			Fix:      T("No corre prisa. Cuando actualices a un kernel 7.1 o posterior, Cefiro usará la vía oficial.", "There is no rush. When you update to kernel 7.1 or later, Cefiro will use the official route."),
			Evidence: s.Method})
	}
	return passed("sriov.vram", "sriov", T("El kernel deja elegir la VRAM de cada partición", "The kernel lets you choose the VRAM of each partition"))
}
