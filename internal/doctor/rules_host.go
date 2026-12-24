package doctor

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

func appAccess(e *env) []model.Check {
	c := model.Check{ID: "app.access", Area: "app", Status: fail}
	problem := e.h.Info().Problem
	if problem == "" {
		problem = e.st.Host.Problem
	}
	switch problem {
	case "":
		c.Status = ok
		c.Title = T("Cefiro se ejecuta directamente en el host", "Cefiro runs directly on the host")
		if e.st.Host.Container || e.h.Info().Container {
			c.Title = T("El contenedor tiene acceso al host", "The container can reach the host")
		}
		return one(c)
	case "pid-host":
		c.Title = T("El contenedor no puede ver el host", "The container cannot see the host")
		c.Detail = T("Le falta el permiso para ver los procesos del host. Sin él, Cefiro solo ve su propio contenedor: no puede cambiar el driver, preparar el arranque ni saber qué VM está usando la tarjeta.", "It lacks permission to see the host's processes. Without it, Cefiro only sees its own container: it cannot change the driver, prepare the boot, or tell which VM is using the card.")
		c.Fix = T("Añade «pid: host» y «privileged: true» al servicio en tu compose.yaml y vuelve a crearlo con «docker compose up -d».", "Add \"pid: host\" and \"privileged: true\" to the service in your compose.yaml and create it again with \"docker compose up -d\".")
	case "privileged":
		c.Title = T("Al contenedor le faltan privilegios", "The container lacks privileges")
		c.Detail = T("Docker no le deja leer los archivos del host ni escribir en los ajustes del kernel, que es justo lo que hace falta para gestionar la tarjeta.", "Docker does not let it read the host's files or write kernel settings, which is exactly what managing the card needs.")
		c.Fix = T("Añade «privileged: true» y «pid: host» al servicio en tu compose.yaml y vuelve a crearlo con «docker compose up -d». Si usas Docker sin root, no basta: tiene que ser el Docker del sistema.", "Add \"privileged: true\" and \"pid: host\" to the service in your compose.yaml and create it again with \"docker compose up -d\". Rootless Docker is not enough: it has to be the system's Docker.")
	case "rootless":
		c.Title = T("Docker funciona sin permisos de root", "Docker runs without root permissions")
		c.Detail = T("En Docker o Podman «rootless», o con «userns-remap», el root del contenedor no es el del host. Por eso el kernel no le deja tocar la tarjeta, aunque el contenedor sea privilegiado.", "In rootless Docker or Podman, or with \"userns-remap\", root inside the container is not root on the host. That is why the kernel does not let it touch the card, even in a privileged container.")
		c.Fix = T("Usa el Docker del sistema, o instala Cefiro directamente en el host con «deploy/install.sh». Con «userns-remap», añade «userns_mode: host» al servicio.", "Use the system's Docker, or install Cefiro directly on the host with \"deploy/install.sh\". With \"userns-remap\", add \"userns_mode: host\" to the service.")
	default:
		c.Title = T("La instalación de Cefiro está incompleta", "The Cefiro installation is incomplete")
		c.Detail = T("Algo de lo que necesita para llegar al host no está disponible, así que parte de las funciones no van a funcionar.", "Something it needs to reach the host is not available, so some features will not work.")
		c.Fix = T("Compara tu compose.yaml con el de la documentación y vuelve a crear el contenedor.", "Compare your compose.yaml with the one in the documentation and create the container again.")
		c.Evidence = problem
	}
	return one(c)
}

func appVirtual(e *env) []model.Check {
	v := e.st.Host.Virtual
	c := model.Check{ID: "app.virtual", Area: "app", Evidence: v}
	switch {
	case v == "":
		return nil
	case strings.Contains(v, "lxc") || strings.Contains(v, "container") || strings.Contains(v, "nspawn"):
		c.Status = fail
		c.Title = T("Cefiro está dentro de un contenedor del sistema (LXC)", "Cefiro is inside a system container (LXC)")
		c.Detail = T("Un LXC comparte el kernel con el host, pero no puede cambiar sus drivers ni su arranque. Desde aquí no se puede repartir la tarjeta ni elegir quién la usa.", "An LXC shares the kernel with the host, but cannot change its drivers or its boot. From here the card cannot be split, nor can you choose who uses it.")
		c.Fix = T("Instala Cefiro en el propio host, con Docker o como programa suelto.", "Install Cefiro on the host itself, with Docker or as a standalone program.")
	default:
		c.Status = warn
		c.Title = T("Cefiro está dentro de una máquina virtual", "Cefiro is inside a virtual machine")
		c.Detail = T("Desde una VM solo se ve lo que el host le presta. Si le has pasado la tarjeta entera podrás ver sus sensores y su firmware, pero repartirla entre otras VM y decidir el arranque solo se puede hacer desde el host.", "A VM only sees what the host lends it. If you passed it the whole card you can see its sensors and firmware, but splitting it among other VMs and choosing what happens at boot can only be done from the host.")
		c.Fix = T("Instala Cefiro en el host que tiene la tarjeta.", "Install Cefiro on the host that has the card.")
	}
	return one(c)
}

func appDebugfs(e *env) []model.Check {
	var missing []string
	needed, onXe := false, 0
	for _, g := range e.gpus {
		if g.Driver != "xe" {
			continue
		}
		onXe++
		if !e.h.Exists("/sys/kernel/debug/dri/" + g.BDF) {
			missing = append(missing, short(g.BDF))
			needed = needed || g.SRIOV.Method == "debugfs" || g.SRIOV.Method == "mixed"
		}
	}
	switch {
	case onXe == 0:
		return nil
	case len(missing) == 0:
		return passed("app.debugfs", "app", T("Los datos internos del driver están a mano", "The driver's internal data is reachable"))
	}
	c := model.Check{ID: "app.debugfs", Area: "app", Status: worse(needed, warn, info),
		Title:    T("No se llega a los datos internos del driver", "The driver's internal data cannot be reached"),
		Detail:   T("Falta debugfs, la carpeta donde el kernel publica datos de diagnóstico. Sin ella no se puede despertar el sensor de temperatura cuando se queda congelado.", "debugfs is missing: the folder where the kernel publishes diagnostic data. Without it the temperature sensor cannot be woken up when it freezes."),
		Fix:      T("Móntala en el host con «mount -t debugfs none /sys/kernel/debug».", "Mount it on the host with \"mount -t debugfs none /sys/kernel/debug\"."),
		Evidence: strings.Join(missing, ", ")}
	if needed {
		c.Detail = T("Falta debugfs, la carpeta donde el kernel publica datos de diagnóstico. En tu versión del kernel es también la única forma de elegir cuánta VRAM recibe cada partición.", "debugfs is missing: the folder where the kernel publishes diagnostic data. On your kernel it is also the only way to choose how much VRAM each partition gets.")
	}
	if e.h.Info().Container {
		c.Fix = T("Añade el volumen «/sys/kernel/debug:/sys/kernel/debug:rslave» al servicio en tu compose.yaml y vuelve a crearlo.", "Add the volume \"/sys/kernel/debug:/sys/kernel/debug:rslave\" to the service in your compose.yaml and create it again.")
	}
	return one(c)
}

func appLog(e *env) []model.Check {
	k := e.log()
	c := model.Check{ID: "app.log", Area: "app"}
	switch {
	case !k.read:
		c.Status = info
		c.Title = T("No se puede leer el registro del kernel", "The kernel log cannot be read")
		c.Detail = T("Ahí es donde se anotan los cuelgues y los errores de la tarjeta. Sin él, este diagnóstico no puede descartarlos.", "That is where hangs and card errors are written down. Without it, this diagnosis cannot rule them out.")
		c.Fix = T("Ejecuta «dmesg» en el host para ver si funciona. Dentro de un contenedor hacen falta «pid: host» y «privileged: true».", "Run \"dmesg\" on the host to see whether it works. Inside a container, \"pid: host\" and \"privileged: true\" are needed.")
	case !k.whole:
		c.Status = info
		c.Title = T("El registro del kernel ya no guarda el arranque", "The kernel log no longer holds the boot")
		c.Detail = T("Los mensajes nuevos han desplazado a los antiguos. Un error ocurrido al arrancar podría no aparecer en este diagnóstico.", "New messages have pushed the old ones out. An error that happened at boot may not show up in this diagnosis.")
		c.Fix = T("Si algo falla desde el arranque, reinicia y repite el diagnóstico enseguida.", "If something fails from boot, restart and run the diagnosis again right away.")
	default:
		c.Status, c.Title = ok, T("Registro del kernel leído desde el arranque", "Kernel log read from boot")
	}
	return one(c)
}

func platformIOMMU(e *env) []model.Check {
	if len(e.gpus) == 0 {
		return nil
	}
	if e.st.Host.IOMMU {
		return passed("platform.iommu", "platform", T("IOMMU activada: las VM pueden recibir dispositivos", "IOMMU on: VMs can be given devices"))
	}
	needed := false
	for _, g := range e.gpus {
		needed = needed || e.splits(g) || e.mode(g) == model.ModeVFIO
	}
	c := model.Check{ID: "platform.iommu", Area: "platform", Status: worse(needed, fail, warn), Page: "boot",
		Title:  T("La IOMMU está desactivada", "The IOMMU is off"),
		Detail: T("La IOMMU es la función del procesador que aísla la memoria de cada VM. Sin ella no se puede pasar la tarjeta ni una partición a ninguna VM. Los contenedores no la necesitan.", "The IOMMU is the processor feature that isolates the memory of each VM. Without it neither the card nor a partition can be given to any VM. Containers do not need it."),
		Fix:    T("Activa en la BIOS «IOMMU» o «AMD-Vi» (AMD) o «VT-d» (Intel) y reinicia. En AMD no hace falta ningún parámetro del kernel.", "Turn on \"IOMMU\" or \"AMD-Vi\" (AMD), or \"VT-d\" (Intel), in the BIOS and restart. AMD needs no kernel parameter.")}
	if v, _ := e.param("intel_iommu"); e.st.Host.CPUVendor == "intel" && strings.HasPrefix(v, "on") {
		c.Fix = T("Activa «VT-d» en la BIOS y reinicia.", "Turn on \"VT-d\" in the BIOS and restart.")
	} else if e.st.Host.CPUVendor == "intel" {
		c.Fix = join([]i18n.Text{T("Activa «VT-d» en la BIOS.", "Turn on \"VT-d\" in the BIOS."), e.with("intel_iommu=on")}, " ")
	}
	return one(c)
}

func platformLockdown(e *env) []model.Check {
	l := e.st.Host.Lockdown
	if l == "" || l == "none" {
		return nil
	}
	var hit []string
	for _, g := range e.gpus {
		if g.SRIOV.Method == "debugfs" || g.SRIOV.Method == "mixed" {
			hit = append(hit, short(g.BDF))
		}
	}
	c := model.Check{ID: "platform.lockdown", Area: "platform", Status: info, Evidence: "lockdown: " + l,
		Title:  T("El arranque seguro limita el acceso al kernel", "Secure Boot restricts access to the kernel"),
		Detail: T("Con Secure Boot, el kernel cierra debugfs, su carpeta de diagnóstico. En tu versión del kernel el reparto de la tarjeta usa otra vía y no se ve afectado; solo se pierde algún dato de diagnóstico y el botón de refrescar sensores.", "With Secure Boot, the kernel closes debugfs, its diagnostics folder. On your kernel, splitting the card uses another route and is not affected; only some diagnostic data and the refresh sensors button are lost."),
		Fix:    T("No hace falta que cambies nada.", "You do not need to change anything.")}
	if len(hit) > 0 {
		c.Status = warn
		c.Title = T("El arranque seguro impide elegir la VRAM de cada partición", "Secure Boot prevents choosing the VRAM of each partition")
		c.Detail = T("En tu versión del kernel, la VRAM se reparte desde debugfs, y Secure Boot lo tiene cerrado. Las particiones se crean, pero todas con la misma cantidad.", "On your kernel, VRAM is assigned through debugfs, and Secure Boot keeps it closed. Partitions are created, but all with the same amount.")
		c.Fix = T("Desactiva Secure Boot en la BIOS, o actualiza a un kernel 7.1 o posterior, que trae una vía oficial para repartir la VRAM.", "Turn off Secure Boot in the BIOS, or update to kernel 7.1 or later, which has an official way to assign VRAM.")
	}
	return one(c)
}

// xeParams are the parameters the driver has. Those of newer kernels are found
// by the file they create.
var xeParams = []string{"svm_notifier_size", "force_execlist", "probe_display", "vram_bar_size", "guc_log_level", "guc_firmware_path",
	"huc_firmware_path", "gsc_firmware_path", "force_probe", "max_vfs", "wedged_mode"}

var plainName = regexp.MustCompile(`^[a-z0-9_]+$`)

func platformParams(e *env) []model.Check {
	c := model.Check{ID: "platform.params", Area: "platform", Status: info, Page: "boot",
		Title: T("Hay parámetros de arranque que no hacen lo que parece", "Some boot parameters do not do what they seem to"),
		Fix:   T("Quítalos en la página Arranque o en la configuración de tu gestor de arranque. No corre prisa: no hacen daño.", "Remove them on the Boot page or in your bootloader's configuration. There is no rush: they do no harm.")}
	var why []i18n.Text
	var bad []string
	add := func(p, es, en string) { bad, why = append(bad, p), append(why, F(es, en, p)) }
	for _, p := range e.params {
		k, v, _ := strings.Cut(p, "=")
		name, isXe := strings.CutPrefix(k, "xe.")
		switch {
		case slices.Contains(bad, p):
		case p == "amd_iommu=on" && e.st.Host.Platform == model.TrueNAS: // it sets it by itself, always
		case p == "amd_iommu=on":
			add(p, "«%s» no existe: en AMD la IOMMU ya viene activada.", "\"%s\" does not exist: on AMD the IOMMU is already on.")
		case p == "pcie_aspm=off":
			add(p, "«%s» no apaga el ahorro de energía del bus PCIe: deja lo que haya puesto la BIOS.", "\"%s\" does not turn off PCIe power saving: it keeps whatever the BIOS set.")
		case p == "pcie_aspm=force":
			c.Status = warn
			c.Fix = join([]i18n.Text{e.without(p), T("Los demás, si los hay, no corren prisa.", "The others, if any, can wait.")}, " ")
			add(p, "«%s» fuerza el ahorro de energía en dispositivos que no lo admiten; el propio kernel avisa de que puede colgar el equipo.", "\"%s\" forces power saving on devices that do not support it; the kernel itself warns that it may hang the machine.")
		case k == "drm.xe.force_probe":
			add(p, "«%s» está mal escrito, y además no hace falta con estas tarjetas.", "\"%s\" is misspelled, and is not needed with these cards anyway.")
		case isXe && plainName.MatchString(name) && !slices.Contains(xeParams, name) && !e.h.Exists("/sys/module/xe/parameters/"+name):
			add(p, "«%s» no es un parámetro del driver xe, que lo ignora.", "\"%s\" is not a parameter of the xe driver, which ignores it.")
		case k == "xe.force_probe" && !strings.Contains(v, "!"):
			add(p, "«%s» no hace falta: el driver ya reconoce estas tarjetas.", "\"%s\" is not needed: the driver already recognises these cards.")
		}
	}
	if len(bad) == 0 {
		return passed("platform.params", "platform", T("Ningún parámetro de arranque equivocado", "No mistaken boot parameters"))
	}
	c.Detail, c.Evidence = join(why, " "), strings.Join(bad, " ")
	return one(c)
}

func bootService(e *env) []model.Check {
	s := e.st.Boot.Service
	needed, tight, again, told := false, false, false, true
	var lost []string
	for _, g := range e.gpus {
		c := e.saved(g)
		whole := c != nil && c.Mode != "" && c.Mode != model.ModeSRIOV
		tight = tight || !fits(g) && !whole
		again = again || !whole && g.Cured(e.st.Host.IOMMU)
		needed = needed || desired(g) > 0 && fits(g) && !whole || e.mode(g) == model.ModeSRIOV || c != nil && c.Tuning.AtBoot()
		if e.forgets(g) {
			lost, told = append(lost, short(g.BDF)), told && e.unsplits(g)
		}
	}
	c := model.Check{ID: "boot.service", Area: "app", Page: "boot"}
	other := s.Legacy
	for _, b := range e.st.Boot.Cards {
		for _, x := range b.Conflicts {
			if other == "" && x.Splits {
				other = x.File
			}
		}
	}
	switch {
	case s.Failed:
		c.Status = fail
		c.Title = T("El servicio de arranque falló la última vez", "The boot service failed last time")
		c.Detail = T("Es el que prepara la tarjeta antes de que arranquen las VM. Al fallar, las particiones guardadas pueden no existir y las VM que las usan no arrancarán.", "It prepares the card before the VMs start. When it fails, the saved partitions may not exist and the VMs that use them will not start.")
		c.Fix = F("Mira el motivo en el host con «%s». Después aplica otra vez el reparto en la página Particiones.", "See the reason on the host with \"%s\". Then apply the split again on the Partitions page.", e.bootLog())
		if again && !tight { // with another card short of room, it would fail again
			c.Fix = T("No tienes que cambiar nada: lo que has escrito después en la tarjeta admite tu reparto, y se crea al reiniciar.", "You do not have to change anything: what you have written to the card since takes your split, and it is created with the restart.")
		} else if tight {
			c.Fix = F("Tu reparto guardado usa más particiones de las que ofrece la tarjeta: haz otro en la página Particiones. Si el servicio vuelve a fallar, mira el motivo en el host con «%s».", "Your saved split uses more partitions than the card offers: make another one on the Partitions page. If the service fails again, see the reason on the host with \"%s\".", e.bootLog())
		}
	case len(lost) > 0 && told:
		return nil // the same, said by boot.pending
	case len(lost) > 0:
		c.Status = warn
		c.Title = T("Las particiones no volverán después de reiniciar", "The partitions will not come back after a restart")
		c.Detail = T("El kernel las olvida en cada arranque, y en el próximo nadie va a crearlas otra vez.", "The kernel forgets them on every boot, and at the next one nobody will create them again.")
		c.Fix = e.splitAtBoot()
		c.Evidence = strings.Join(lost, ", ")
	case !needed && !s.Installed:
		return nil
	case !s.Installed && other != "":
		c.Status = info
		c.Title = T("Otro programa reparte la tarjeta al arrancar", "Another program splits the card at boot")
		c.Detail = T("El arranque lo gestiona algo que no es de Cefiro. Lo que guardes aquí no se aplicará solo al reiniciar.", "Boot is handled by something that does not belong to Cefiro. What you save here will not be applied by itself after a restart.")
		c.Fix = T("Si prefieres que se ocupe Cefiro, elige «Repartida para varias VM» en la página Arranque: el plan aparta lo otro.", "If you would rather have Cefiro take care of it, choose \"Split for several VMs\" on the Boot page: the plan sets the other one aside.")
		if s.Legacy != "" { // the service plan disables other services, not scripts
			c.Fix = join([]i18n.Text{c.Fix, T("No instales solo el servicio, porque la tarjeta arrancaría sin repartir.", "Do not just install the service, because the card would start unsplit.")}, " ")
		}
		if !e.st.Boot.Supported {
			c.Fix = T("Déjalo como está: en este sistema Cefiro no puede sustituirlo. El motivo está en la página Arranque.", "Leave it as it is: on this system Cefiro cannot replace it. The Boot page says why.")
		}
		c.Evidence = other
	case !s.Installed || !s.Enabled:
		c.Status = warn
		c.Title = T("La configuración se perderá al reiniciar", "The configuration will be lost on restart")
		c.Detail = T("El kernel olvida las particiones y los ajustes en cada arranque. Falta el servicio que los vuelve a aplicar antes de que arranquen las VM.", "The kernel forgets partitions and settings on every boot. The service that applies them again before the VMs start is missing.")
		c.Fix = T("Instala el servicio en la página Arranque.", "Install the service on the Boot page.")
	case s.Outdated:
		c.Status = warn
		c.Title = T("El servicio de arranque es de otra versión de Cefiro", "The boot service comes from another version of Cefiro")
		c.Detail = T("Al reiniciar se ejecutará la copia antigua, que puede no entender la configuración de esta versión.", "On restart the old copy will run, and it may not understand the configuration of this version.")
		c.Fix = T("Actualízalo en la página Arranque.", "Update it on the Boot page.")
	default:
		c.Status, c.Title = ok, T("El servicio de arranque está instalado y al día", "The boot service is installed and up to date")
	}
	return one(c)
}

// bootTwice looks for somebody else creating VFs at boot.
func bootTwice(e *env) []model.Check {
	var found []string
	if l := e.st.Boot.Service.Legacy; l != "" {
		found = append(found, l)
	}
	for _, b := range e.st.Boot.Cards {
		for _, c := range b.Conflicts {
			if l := c.File + ": " + c.Line; c.Splits && !slices.Contains(found, l) && !slices.ContainsFunc(found, func(f string) bool { return f == path.Base(c.File) || f == c.File }) {
				found = append(found, l)
			}
		}
	}
	const menu = "/etc/proxmenux/vfio-bind.bdfs"
	s, err := host.ReadString(e.h, menu)
	if err == nil && slices.ContainsFunc(e.gpus, func(g *model.GPU) bool { return strings.Contains(s, short(g.BDF)) }) {
		found = append(found, menu)
	}
	installed := e.st.Boot.Service.Installed
	switch {
	case len(found) == 0 && installed:
		return passed("boot.twice", "app", T("Nadie más toca la tarjeta al arrancar", "Nothing else touches the card at boot"))
	case len(found) == 0 || !installed && len(found) == 1:
		return nil // boot.service already tells about it
	}
	return one(model.Check{ID: "boot.twice", Area: "app", Status: worse(installed, warn, info), Page: "boot",
		Title:    T("Más de un programa configura la tarjeta al arrancar", "More than one program sets up the card at boot"),
		Detail:   T("El kernel no deja cambiar el número de particiones cuando ya hay alguna, así que gana el primero que llega y el otro falla. El resultado puede variar de un arranque a otro.", "The kernel does not allow changing the number of partitions once there are some, so the first one to arrive wins and the other fails. The result may vary from one boot to the next."),
		Fix:      T("Quédate con uno solo. Para dejarlo en manos de Cefiro, elige otra vez el modo de la tarjeta en la página Arranque: el plan aparta lo que puede. Lo que siga saliendo aquí, quítalo a mano.", "Keep only one. To leave it to Cefiro, choose the mode of the card again on the Boot page: the plan sets aside what it can. Remove by hand whatever is still shown here."),
		Evidence: strings.Join(found, "\n")})
}

func bootConflicts(e *env, g *model.GPU) []model.Check {
	b := e.bootCard(g)
	if b == nil || !e.st.Boot.Supported {
		return nil
	}
	if len(b.Conflicts) == 0 {
		return passed("boot.conflicts", "driver", T("Ningún ajuste del sistema contradice el arranque elegido", "No system setting contradicts the chosen boot mode"))
	}
	var why []i18n.Text
	var lines []string
	serious := slices.DeleteFunc(slices.Clone(b.Conflicts), func(c model.Conflict) bool { return c.Harmless })
	if len(serious) == 0 {
		for _, c := range b.Conflicts {
			lines = append(lines, c.File+": "+c.Line)
		}
		return one(model.Check{ID: "boot.conflicts", Area: "driver", Status: info, Page: "boot",
			Title:    T("Hay ajustes de arranque que quizá sean de esta tarjeta", "Some boot settings may be about this card"),
			Detail:   T("No nombran la tarjeta de una forma que Cefiro pueda comprobar, así que ni los toca ni cuenta con ellos.", "They do not name the card in a way Cefiro can check, so it neither touches them nor counts on them."),
			Fix:      T("Si los pusiste para esta tarjeta, quítalos a mano y elige el modo en la página Arranque.", "If you made them for this card, remove them by hand and choose the mode on the Boot page."),
			Evidence: strings.Join(lines, "\n")})
	}
	for _, c := range serious {
		if !c.Explain.Empty() && !slices.Contains(why, c.Explain) {
			why = append(why, c.Explain)
		}
		lines = append(lines, c.File+": "+c.Line)
	}
	return one(model.Check{ID: "boot.conflicts", Area: "driver", Status: warn, Page: "boot",
		Title:    T("Hay ajustes del sistema que compiten por la tarjeta", "Some system settings compete for the card"),
		Detail:   join(append([]i18n.Text{T("Alguien los puso fuera de Cefiro, y al reiniciar podrían imponerse a lo que elijas aquí.", "Someone made them outside Cefiro, and on restart they could override what you choose here.")}, why...), " "),
		Fix:      T("Elige el modo que quieras en la página Arranque: si alguna de estas líneas lo impide, el plan la aparta y guarda una copia. Las demás, quítalas a mano si ya no las necesitas.", "Choose the mode you want on the Boot page: if any of these lines prevents it, the plan sets it aside and keeps a copy. Remove the others by hand if you no longer need them."),
		Evidence: strings.Join(lines, "\n")})
}

func bootPending(e *env, g *model.GPU) []model.Check {
	b := e.bootCard(g)
	if b == nil || b.Now == b.Next || b.Now == "" || b.Next == "" {
		return nil
	}
	if b.Now == model.ModeXe && b.Next == model.ModeSRIOV && !fits(g) {
		return nil // a restart will not split it: sriov.drift tells
	}
	if b.Now == model.ModeXe && b.Next == model.ModeSRIOV && desired(g) > 0 && e.st.Boot.Service.Failed && !g.SRIOV.Staged && !e.st.Boot.Waits() && !g.Cured(e.st.Host.IOMMU) {
		return nil // nor will it now, if it could not at the last one and nothing has changed: boot.service and sriov.drift tell
	}
	now, next := modeName(b.Now), modeName(b.Next)
	if k := e.saved(g); b.Now == model.ModeXe && b.Next == model.ModeSRIOV && desired(g) == 0 && k != nil && k.Mode == model.ModeSRIOV {
		return one(model.Check{ID: "boot.pending", Area: "driver", Status: info, Page: "sriov",
			Title:  T("Falta decidir cómo repartir la tarjeta", "How to split the card is still undecided"),
			Detail: T("Elegiste repartirla en particiones, pero no hay ningún reparto guardado. Mientras no lo haya, arranca entera.", "You chose to split it into partitions, but no split is saved. Until there is one, it starts whole."),
			Fix:    T("Haz el reparto en la página Particiones. Desde entonces se repetirá en cada arranque.", "Split it on the Partitions page. From then on it is repeated at every boot.")})
	}
	if e.unsplits(g) {
		return one(model.Check{ID: "boot.pending", Area: "driver", Status: warn, Page: "boot",
			Title:  T("Si reinicias ahora, la tarjeta dejará de estar repartida", "If you restart now, the card will no longer be split"),
			Detail: T("Ahora la tarjeta está repartida en particiones. Desde el próximo arranque la usará el host entera, y las VM que tienen una partición no arrancarán.", "The card is split into partitions now. From the next boot the host uses it whole, and the VMs that have a partition will not start."),
			Fix:    join([]i18n.Text{e.splitAtBoot(), T("Si lo que quieres es la tarjeta entera, no hagas nada.", "If you do want the card whole, do nothing.")}, " ")})
	}
	c := model.Check{ID: "boot.pending", Area: "driver", Status: info, Page: "boot",
		Title:  T("Hay un cambio de modo esperando a que reinicies", "A mode change is waiting for a restart"),
		Detail: T("Ahora la tarjeta está así: "+now.ES+". Desde el próximo arranque: "+next.ES+".", "Now the card is: "+now.EN+". From the next boot: "+next.EN+"."),
		Fix:    T("Reinicia el host cuando te venga bien. Si ya has reiniciado y sigues viendo esto, algún otro ajuste está ganando: mira la página Arranque.", "Restart the host whenever it suits you. If you already did and still see this, some other setting is winning: check the Boot page.")}
	if _, yes := firmware.Shrinks(g, e.in.Firmware[g.BDF]); yes {
		c.Fix = T("Mira antes el aviso sobre el firmware: al reiniciar, la tarjeta puede perder particiones.", "First see the warning about the firmware: after a restart the card may lose partitions.")
	}
	return one(c)
}

// modeName says what a mode means for the card.
func modeName(m model.Mode) i18n.Text {
	switch m {
	case model.ModeXe:
		return T("la usa el host", "used by the host")
	case model.ModeSRIOV:
		return T("repartida en particiones", "split into partitions")
	case model.ModeVFIO:
		return T("reservada entera para una VM", "reserved whole for one VM")
	case model.ModeNone:
		return T("apartada, sin driver", "set aside, with no driver")
	}
	return i18n.Same(string(m))
}
