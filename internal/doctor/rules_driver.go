package doctor

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
)

func driverSurvivability(e *env, g *model.GPU) []model.Check {
	c := model.Check{ID: "driver.survivability", Area: "firmware", Status: fail, Page: "firmware", Evidence: "survivability_mode: " + g.Survivability}
	switch g.Survivability {
	case "":
		return nil
	case "Runtime":
		c.Title = T("La tarjeta pide que se reescriba su firmware", "The card asks for its firmware to be rewritten")
		c.Detail = T("El driver detectó un fallo interno grave y ha dejado la tarjeta en modo de recuperación. No funcionará hasta que se le vuelva a escribir el firmware.", "The driver found a serious internal failure and left the card in recovery mode. It will not work until its firmware is written again.")
	default:
		// The driver can be asked for it, to try it out: the card is then fine.
		if ask := "/sys/kernel/config/xe/" + g.BDF + "/survivability_mode"; host.ReadIntOr(e.h, ask, 0) == 1 {
			c.Status, c.Page, c.Evidence = warn, "", ask+": 1"
			c.Title = T("La tarjeta está en modo de recuperación porque alguien lo ha pedido", "The card is in recovery mode because somebody asked for it")
			c.Detail = T("Nada indica que esté averiada. En este modo no da imagen ni calcula: solo acepta firmware.", "Nothing suggests that it is broken. In this mode it gives no picture and does no work: it only takes firmware.")
			c.Fix = T("No hace falta escribir ningún firmware. Reinicia el equipo: esa petición no se guarda.", "There is no need to write any firmware. Restart the machine: that request is not kept.")
			return one(c)
		}
		c.Title = T("La tarjeta ha arrancado en modo de recuperación", "The card started in recovery mode")
		c.Detail = T("No pudo cargar su firmware normal. Ahora mismo no da imagen ni calcula, pero en este modo sigue aceptando que se le escriba un firmware nuevo.", "It could not load its normal firmware. Right now it gives no picture and does no work, but in this mode it still accepts new firmware.")
	}
	// igsc refuses the version that the card says it has unless it is forced to.
	c.Fix = T("Primero apaga el equipo, corta la corriente 30 segundos y enciéndelo. Si sigue igual, busca en la página Firmware una versión más nueva que la que dice tener la tarjeta: la misma no se puede volver a escribir desde Cefiro. Si no la hay, queda fwupd, que en este modo sí debería poder reescribirla. Mira los identificadores con «fwupdmgr get-devices» y actualiza solo el código (FW) y, si hace falta, los OPROM, uno a uno, con «fwupdmgr update IDENTIFICADOR». Deja los datos de la placa (FWDATA) como último recurso: los públicos pueden dejarte con menos particiones, 2 en la B50.",
		"First shut the machine down, cut the power for 30 seconds and turn it on. If nothing changes, look on the Firmware page for a version newer than the one the card says it has: the same one cannot be written again from Cefiro. If there is none, fwupd is left, which should be able to rewrite it in this mode. See the identifiers with \"fwupdmgr get-devices\" and update only the code (FW) and, if needed, the OPROMs, one by one, with \"fwupdmgr update IDENTIFIER\". Leave the board data (FWDATA) as the last resort: the public one may leave you with fewer partitions, 2 on the B50.")
	if since := platform.FwupdSince(g.Device); !since.Empty() {
		c.Fix = join([]i18n.Text{c.Fix, since}, " ")
	}
	if f := e.in.Firmware[g.BDF]; f != nil && !f.Fwupd.Installed {
		c.Fix = join([]i18n.Text{c.Fix, platform.Fwupd(e.st.Host.Platform, false)}, " ")
	}
	return one(c)
}

var (
	probeFailed = regexp.MustCompile(`probe with driver xe failed with error|failed to map registers|Failed to map GTTMMADR_BAR|probe of \S+ failed`)
	asVF        = regexp.MustCompile(`Running in SR-IOV VF mode`)
)

// driverSeparate tells about Intel's own xe, a package apart from the kernel: with it
// the number of the kernel no longer says what the driver can do.
func driverSeparate(e *env) []model.Check {
	v, err := host.ReadString(e.h, "/sys/module/xe/version")
	if err != nil || !strings.Contains(v, "xebr_") {
		return nil
	}
	return one(model.Check{ID: "driver.separate", Area: "driver", Status: info, Evidence: "/sys/module/xe/version: " + v,
		Title:  T("El driver xe no es el de tu kernel", "The xe driver is not the one of your kernel"),
		Detail: T("Es el que Intel publica aparte (xekmd-backports), con funciones que tu kernel todavía no trae. Intel avisa de que no da imagen por los monitores conectados a la tarjeta.", "It is the one Intel publishes separately (xekmd-backports), with features your kernel does not have yet. Intel warns that it gives no picture on monitors plugged into the card."),
		Fix:    T("Si funciona, no hagas nada. Cuando Cefiro hable de lo que admite tu versión del kernel, puede que con este driver no sea así.", "If it works, do nothing. When Cefiro speaks of what your kernel version can do, this driver may be different.")})
}

// driverBound compares who drives the card with what was chosen.
func driverBound(e *env, g *model.GPU) []model.Check {
	c := model.Check{ID: "driver.bound", Area: "driver", Page: "boot"}
	mode := e.mode(g)
	next := mode
	if b := e.bootCard(g); b != nil {
		next = b.Next
	}
	switch g.Driver {
	case "xe":
		// A dead link reads as ones, and xe then takes the card for a VF.
		if l := grep(e.log().lines, asVF, g.BDF); len(l) > 0 && !pci.IsVF(e.h, g.BDF) {
			c.Status, c.Page, c.Evidence = fail, "", evidence(l)
			c.Title = T("La tarjeta no contesta por el bus PCIe", "The card does not answer over the PCIe bus")
			c.Detail = T("El driver la ha confundido con una partición, algo que pasa cuando las lecturas llegan vacías. Se ha visto con la tarjeta en una caja Thunderbolt que se apaga al quedar en reposo.", "The driver mistook it for a partition, which happens when reads come back empty. It has been seen with the card in a Thunderbolt enclosure that powers down when idle.")
			c.Fix = T("Apaga el equipo del todo, revisa la conexión de la tarjeta y enciéndelo.", "Shut the machine down completely, check the card's connection and turn it on.")
			return one(c)
		}
		if mode == model.ModeVFIO && next != model.ModeVFIO {
			c.Status = warn
			c.Title = T("La tarjeta debería estar reservada para una VM, pero la usa el host", "The card should be reserved for a VM, but the host is using it")
			c.Detail = T("El modo elegido está guardado, pero el arranque del sistema no lo tiene en cuenta.", "The chosen mode is saved, but the system's boot does not follow it.")
			c.Fix = T("Vuelve a aplicar el modo en la página Arranque y reinicia.", "Apply the mode again on the Boot page and restart.")
			return one(c)
		}
		return passed("driver.bound", "driver", T("El host maneja la tarjeta con el driver xe", "The host drives the card with the xe driver"))
	case "":
		blocks := e.blocks(g)
		if c := e.saved(g); g.Override == "none" || c != nil && c.Mode == model.ModeNone || (c == nil || c.Mode == "") && next == model.ModeNone && len(blocks) == 0 {
			return passed("driver.bound", "driver", T("La tarjeta está sin driver, como elegiste", "The card has no driver, as you chose"))
		}
		if g.Survivability != "" {
			return nil // told by driver.survivability
		}
		l := grep(e.log().lines, probeFailed, g.BDF)
		c.Status, c.Evidence = fail, evidence(l)
		c.Title = T("Ningún driver se ha hecho cargo de la tarjeta", "No driver has taken charge of the card")
		c.Detail = T("Mientras siga así no funciona para nada: ni el host, ni los contenedores, ni las particiones pueden usarla.", "While it stays like this it is of no use: neither the host, nor containers, nor partitions can use it.")
		_, nomodeset := e.param("nomodeset")
		why, fix := platform.Older(e.h, g.Device)
		switch {
		case nomodeset:
			c.Evidence = "nomodeset"
			c.Fix = join([]i18n.Text{T("El arranque lleva el parámetro «nomodeset», que apaga todos los drivers gráficos.", "The boot carries the \"nomodeset\" parameter, which turns off every graphics driver."), e.without("nomodeset")}, " ")
			if e.st.Host.Platform == model.Proxmox {
				c.Fix = join([]i18n.Text{c.Fix, T("Suele dejarlo ahí el instalador de Proxmox.", "The Proxmox installer tends to leave it there.")}, " ")
			}
		case next == model.ModeNone && len(blocks) > 0:
			var lines []string
			for _, b := range blocks {
				lines = append(lines, b.File+": "+b.Line)
			}
			c.Evidence = strings.Join(lines, "\n")
			c.Fix = T("No deja arrancar a xe el ajuste que se ve abajo. Quítalo de ese archivo y reinicia.", "The setting shown below keeps xe from starting. Remove it from that file and restart.")
			if e.st.Boot.Supported {
				c.Fix = T("No deja arrancar a xe el ajuste que se ve abajo. Elige un modo en la página Arranque, que lo aparta por ti, y reinicia. Si lo pusiste a propósito, elige «Apartada» y este aviso desaparecerá.", "The setting shown below keeps xe from starting. Choose a mode on the Boot page, which sets it aside for you, and restart. If you made it on purpose, choose \"Set aside\" and this warning will go away.")
			}
		case next == model.ModeVFIO:
			c.Page = ""
			c.Fix = T("Ya elegiste reservarla para una VM: reinicia el host para que se aplique.", "You already chose to reserve it for a VM: restart the host for it to take effect.")
		case !why.Empty() && len(l) == 0:
			c.Page, c.Evidence, c.Fix = "", "", join([]i18n.Text{why, fix}, " ")
		case !e.h.Exists("/sys/module/xe"):
			c.Fix = T("El driver xe no está cargado. Prueba «modprobe xe» en el host. Si dice que no existe, tu kernel es demasiado antiguo; si carga, algún archivo de /etc/modprobe.d lo está bloqueando al arrancar.", "The xe driver is not loaded. Try \"modprobe xe\" on the host. If it says there is no such module, your kernel is too old; if it loads, some file in /etc/modprobe.d is blocking it at boot.")
		case len(l) > 0:
			c.Fix = T("El driver lo intentó y falló; el motivo está en las líneas de abajo. Las causas más comunes son una BIOS sin «Above 4G Decoding» y archivos de firmware del sistema antiguos.", "The driver tried and failed; the reason is in the lines below. The most common causes are a BIOS without \"Above 4G Decoding\" and old firmware files on the system.")
		case !e.st.Boot.Supported || next == model.ModeXe || next == model.ModeSRIOV:
			c.Page = ""
			c.Fix = T("Reinicia: xe debería hacerse cargo de ella al arrancar. Si sigue igual, el motivo suele estar en «dmesg | grep xe».", "Restart: xe should take charge of it at boot. If nothing changes, the reason is usually in \"dmesg | grep xe\".")
		default:
			c.Fix = T("Elige un modo en la página Arranque y reinicia.", "Choose a mode on the Boot page and restart.")
		}
		return one(c)
	case "vfio-pci", "xe-vfio-pci":
		c.Evidence = "driver: " + g.Driver
		if !e.splits(g) {
			if mode == model.ModeXe && !inUse(g) {
				c.Status = info
				c.Title = T("La tarjeta sigue reservada para una VM que no está en marcha", "The card is still reserved for a VM that is not running")
				c.Detail = T("Suele quedarse así después de apagar la VM que la usaba. Mientras tanto, el host no puede usarla ni leer sus sensores.", "It usually stays like this after shutting down the VM that used it. Meanwhile, the host can neither use it nor read its sensors.")
				c.Fix = T("Si solo la usa esa VM, no hagas nada. Para que vuelva al host, reinícialo: devolverla en caliente puede colgar el equipo.", "If only that VM uses it, do nothing. To give it back to the host, restart it: returning it while running can hang the machine.")
				return one(c)
			}
			return passed("driver.bound", "driver", T("La tarjeta está reservada entera para una VM", "The card is reserved whole for a VM"))
		}
		c.Status = fail
		c.Title = T("La tarjeta está en manos de una VM, no del host", "The card is in the hands of a VM, not the host")
		c.Detail = T("La tiene vfio-pci, el driver que la reserva para una VM. Así no hay particiones, ni sensores, ni actualización de firmware. Suele pasar cuando una VM tiene asignada la tarjeta en lugar de una partición, cuando la tarjeta y sus particiones comparten grupo IOMMU, o por un ajuste antiguo de «vfio-pci ids=», que atrapa también a la tarjeta porque sus particiones tienen el mismo identificador.", "vfio-pci has it: the driver that reserves it for a VM. This way there are no partitions, no sensors and no firmware updates. It usually happens when a VM was given the card instead of a partition, when the card and its partitions share an IOMMU group, or because of an old \"vfio-pci ids=\" setting, which also catches the card because its partitions have the same identifier.")
		c.Fix = T("Asigna a las VM una partición ("+short(bus(g))+"00.1 en adelante, no "+short(g.BDF)+"), quita los ajustes que indique la página Arranque y reinicia el host. No la devuelvas al host en caliente: puede colgar el equipo.", "Give the VMs a partition ("+short(bus(g))+"00.1 onwards, not "+short(g.BDF)+"), remove the settings listed on the Boot page and restart the host. Do not return it to the host while running: it can hang the machine.")
		return one(c)
	}
	c.Status, c.Evidence = warn, "driver: "+g.Driver
	c.Title = T("Un driver inesperado tiene la tarjeta", "An unexpected driver has the card")
	c.Detail = T("Estas tarjetas solo funcionan con xe. Otro driver la mantiene ocupada sin poder usarla.", "These cards only work with xe. Another driver keeps it busy without being able to use it.")
	c.Fix = T("Elige un modo en la página Arranque y reinicia.", "Choose a mode on the Boot page and restart.")
	return one(c)
}

// blocks are the settings of others that decide about the card at boot, without those
// that only split it.
func (e *env) blocks(g *model.GPU) []model.Conflict {
	b := e.bootCard(g)
	if b == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(b.Conflicts), func(c model.Conflict) bool { return c.Harmless || c.Splits })
}

// inUse reports whether something has the card itself open.
func inUse(g *model.GPU) bool {
	return slices.ContainsFunc(g.Users, func(u model.User) bool { return u.Running })
}

var (
	// The words change from one kernel to the next: these go from 6.12 to 7.4.
	wedged   = regexp.MustCompile(`declared device \S+ as wedged|WEDGED: Device declared wedged|device wedged, needs recovery`)
	revived  = regexp.MustCompile(`Initialized xe \d`)
	gpuHangs = regexp.MustCompile(`Timedout job|Check job timeout|GPU HANG|[Ee]ngine reset|coredump has been created|TLB invalidation fence timeout|Fault response: Unsuccessful|PAGEFAULT: Unsuccessful response|GT\d: trying reset|reset queued from`)
)

func driverWedged(e *env, g *model.GPU) []model.Check {
	k := e.log()
	if !k.read || g.Driver != "xe" {
		return nil
	}
	at := last(k.lines, wedged, g.BDF)
	if at < 0 || last(k.lines, revived, g.BDF) > at {
		return passed("driver.wedged", "driver", T("La tarjeta no está bloqueada", "The card is not blocked"))
	}
	return one(model.Check{ID: "driver.wedged", Area: "driver", Status: fail,
		Title:    T("El driver ha dado la tarjeta por perdida", "The driver has given the card up for lost"),
		Detail:   T("Se colgó y no pudo recuperarla. Desde entonces rechaza cualquier trabajo, también el de las VM que usan sus particiones.", "It hung and could not be recovered. Since then it refuses any work, including that of the VMs that use its partitions."),
		Fix:      T("Apaga las VM que la usan y reinicia el host. El mensaje del kernel sugiere que basta con recargar el driver, pero en los casos conocidos solo funcionó reiniciar. Si se repite, actualiza el kernel y los archivos de firmware del sistema.", "Shut down the VMs that use it and restart the host. The kernel's message suggests that reloading the driver is enough, but in the known cases only a restart worked. If it happens again, update the kernel and the system's firmware files."),
		Evidence: evidence(k.lines[max(0, at-3) : at+1])})
}

func driverHangs(e *env, g *model.GPU) []model.Check {
	k := e.log()
	if !k.read || g.Driver != "xe" {
		return nil
	}
	l := grep(k.lines, gpuHangs, bus(g))
	if len(l) == 0 {
		return passed("driver.hangs", "driver", T("Sin cuelgues de la GPU desde el arranque", "No GPU hangs since boot"))
	}
	c := model.Check{ID: "driver.hangs", Area: "driver", Status: warn, Page: "logs", Evidence: evidence(l),
		Title:  F("La GPU se ha atascado desde el arranque (%d avisos)", "The GPU has stalled since boot (%d messages)", len(l)),
		Detail: T("Un trabajo no terminó a tiempo y el driver tuvo que cortarlo. El programa afectado falla; el resto sigue funcionando. Uno suelto no preocupa, muchos sí.", "A job did not finish in time and the driver had to cut it short. The affected program fails; everything else goes on. One now and then is no concern, many are."),
		Fix:    T("Actualiza el kernel del host y el de los invitados Linux: varias causas conocidas se corrigieron en 6.19 y 7.0.", "Update the kernel of the host and of the Linux guests: several known causes were fixed in 6.19 and 7.0.")}
	if g.NumVFs > 1 {
		c.Page = "sriov"
		c.Fix = join([]i18n.Text{c.Fix, T("Con varias particiones, revisa también que ninguna tenga el turno sin límite.", "With several partitions, also check that none has an unlimited turn.")}, " ")
	}
	return one(c)
}

var (
	blobMissing = regexp.MustCompile(`Direct firmware load for (?:xe|i915)/\S+ failed|failed to load (?:xe|i915)/\S+|(?:GuC|HuC|DMC) firmware \S+(?:: fetch failed| not found)`)
	optional    = regexp.MustCompile(`fan_control|voltage_regulator`)
	needed      = regexp.MustCompile(`guc|huc`) // xe gives up without them
	gucVersion  = regexp.MustCompile(`GuC firmware from \S+ version (\d+)\.(\d+)\.(\d+)`)
	gucFailed   = regexp.MustCompile(`GuC (?:init|load|firmware).*(?:failed|-EIO)|GuC.*ERROR|\*ERROR\*.*GuC`)
	gucOld      = regexp.MustCompile(`firmware \(\S+\) is recommended, but only`)
)

// driverFirmware checks the files the system hands to the card at every boot.
// They have nothing to do with the firmware stored in the card.
func driverFirmware(e *env, g *model.GPU) []model.Check {
	k := e.log()
	if !k.read || g.Driver == "vfio-pci" || g.Driver == "xe-vfio-pci" {
		return nil
	}
	var missing []string
	for _, l := range grep(k.lines, blobMissing, g.BDF) {
		if !optional.MatchString(l) { // only the B580 has those: normal elsewhere
			missing = append(missing, l)
		}
	}
	c := model.Check{ID: "driver.firmware", Area: "driver"}
	version := ""
	old := false
	if l := grep(k.lines, gucVersion, g.BDF); len(l) > 0 {
		m := gucVersion.FindStringSubmatch(l[len(l)-1])
		version = m[1] + "." + m[2] + "." + m[3]
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		old = major < 70 || major == 70 && minor < 55
		c.Evidence = "GuC " + version
	}
	failed := grep(k.lines, gucFailed, g.BDF)
	warned := grep(k.lines, gucOld, g.BDF)
	switch {
	case len(missing) > 0:
		c.Evidence = evidence(missing)
		stops := slices.ContainsFunc(missing, needed.MatchString)
		c.Status = worse(stops && g.Driver != "xe", fail, warn)
		c.Title = T("Al sistema le faltan archivos de firmware de la tarjeta", "The system lacks firmware files for the card")
		c.Detail = T("Son archivos que el host carga en la tarjeta en cada arranque; no tienen que ver con el firmware que se graba en ella. Sin el GuC o el HuC el driver no llega a arrancar; sin el DMC se pierde ahorro de energía.", "These are files the host loads into the card at every boot; they are unrelated to the firmware written in it. Without the GuC or the HuC the driver does not start; without the DMC some power saving is lost.")
		c.Fix = newerBlobs(e, true)
	case g.Driver != "xe" && len(failed) > 0:
		c.Status, c.Evidence = fail, evidence(failed)
		c.Title = T("El firmware GuC del sistema no arranca en la tarjeta", "The system's GuC firmware does not start on the card")
		c.Detail = T("El GuC reparte el trabajo dentro de la GPU, y sin él el driver se rinde. Ha pasado con la versión que trae Debian 13, la 70.40.2, pero no es seguro que fuera la culpable.", "The GuC schedules the work inside the GPU, and without it the driver gives up. It has happened with the version that Debian 13 carries, 70.40.2, but it is not certain that it was to blame.")
		c.Fix = join([]i18n.Text{T("Puede que un GuC más nuevo no lo arregle, pero es lo primero que probar.", "A newer GuC may not solve it, but it is the first thing to try."), newerBlobs(e, false),
			T("Si sigue igual, apaga el equipo y borra la CMOS de la placa base: a una persona con este mismo error se lo arregló eso.", "If nothing changes, shut the machine down and clear the motherboard's CMOS: that solved it for somebody with this same error.")}, " ")
	case old || len(warned) > 0:
		c.Status = info
		c.Title = T("El firmware GuC del sistema es antiguo", "The system's GuC firmware is old")
		c.Detail = T("El GuC reparte el trabajo dentro de la GPU y entre las particiones. Funciona, pero quien ha tenido cuelgues con particiones recomienda una más nueva, e Intel pide la 70.55.3 para repartir la tarjeta.", "The GuC schedules the work inside the GPU and among the partitions. It works, but people who had hangs with partitions recommend a newer one, and Intel asks for 70.55.3 to split the card.")
		c.Fix = newerBlobs(e, false)
		if c.Evidence == "" {
			c.Evidence = evidence(warned)
		}
	case version != "":
		return one(model.Check{ID: "driver.firmware", Area: "driver", Status: ok, Title: T("Archivos de firmware del sistema cargados", "System firmware files loaded"), Evidence: c.Evidence})
	default:
		return nil
	}
	return one(c)
}

var powerTrouble = regexp.MustCompile(`failed to ack (?:wake|sleep)|Runtime PM usage count underflow|runtime suspend failed`)

func driverPower(e *env, g *model.GPU) []model.Check {
	if g.Driver != "xe" {
		return nil
	}
	l := grep(e.log().lines, powerTrouble, g.BDF)
	if g.Runtime != "error" && len(l) == 0 {
		return passed("driver.power", "driver", T("La tarjeta se duerme y se despierta sin errores", "The card goes to sleep and wakes up without errors"))
	}
	return one(model.Check{ID: "driver.power", Area: "driver", Status: warn,
		Title:    T("La tarjeta falla al dormirse o despertarse", "The card fails to go to sleep or wake up"),
		Detail:   T("El driver intentó pasarla a bajo consumo, o sacarla de él, y no contestó. A partir de ahí pueden fallar los sensores y las aplicaciones hasta el próximo reinicio.", "The driver tried to put it into low power, or bring it back, and it did not answer. From then on, sensors and applications may fail until the next restart."),
		Fix:      F("Reinicia el host para limpiar el error. Para evitar que vuelva, impide que se duerma con «echo on > %s»; gastará algo más en reposo, y hay que repetirlo en cada arranque.", "Restart the host to clear the error. To keep it from coming back, stop it from sleeping with \"echo on > %s\"; it will use a little more when idle, and it has to be repeated at every boot.", pci.Dev(g.BDF, "power/control")),
		Evidence: strings.TrimSpace(fmt.Sprintf("runtime_status: %s\n%s", g.Runtime, evidence(l)))})
}

func driverMEI(e *env, g *model.GPU) []model.Check {
	if g.Driver != "xe" {
		return nil
	}
	if g.MEI != "" {
		return one(model.Check{ID: "driver.mei", Area: "firmware", Status: ok, Title: T("El canal para leer y actualizar el firmware funciona", "The channel to read and update the firmware works"), Evidence: g.MEI})
	}
	return one(model.Check{ID: "driver.mei", Area: "firmware", Status: warn, Page: "firmware",
		Title:  T("No hay canal para leer ni actualizar el firmware", "There is no channel to read or update the firmware"),
		Detail: T("La tarjeta funciona, pero falta el dispositivo por el que se habla con su chip de gestión. Cefiro no puede saber qué versiones tiene ni escribir otras.", "The card works, but the device used to talk to its management chip is missing. Cefiro cannot tell which versions it has, nor write others."),
		Fix:    T("Ejecuta «modprobe mei_gsc» en el host y repite el diagnóstico. Si dice que no existe, tu kernel se compiló sin él. Dentro de un contenedor, comprueba que montas «/dev:/dev».", "Run \"modprobe mei_gsc\" on the host and run the diagnosis again. If it says there is no such module, your kernel was built without it. Inside a container, check that you mount \"/dev:/dev\".")})
}

// newerBlobs tells how to get newer files for xe to load into the card, or those that are
// missing, with what the system itself says of the package that brings them.
func newerBlobs(e *env, missing bool) i18n.Text {
	how, command := platform.NewerFiles(e.h)
	p, known := platform.Drivers(context.Background(), e.h).Files() // it has its own time limit
	switch {
	case known && p.Newer():
		how, command = join([]i18n.Text{p.Says(), T("Actualízala y reinicia con las VM apagadas.", "Update it and restart with the VMs shut down.")}, " "), platform.Install("--only-upgrade", p.Name)
	case known && missing && p.Offered:
		how, command = F("Vienen en el paquete «%s», que ya tienes al día según apt: reinstálalo y reinicia con las VM apagadas.", "They come in the \"%s\" package, which is up to date according to apt: reinstall it and restart with the VMs shut down.", p.Name), platform.Install("--reinstall", p.Name)
	case known:
		how = join([]i18n.Text{how, p.Says()}, " ")
	}
	if command == "" {
		return how
	}
	return join([]i18n.Text{how, F("Orden: «%s».", "Command: \"%s\".", command)}, " ")
}
