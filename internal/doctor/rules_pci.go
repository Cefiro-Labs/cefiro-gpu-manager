package doctor

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
)

var (
	timedOut   = regexp.MustCompile(`Completion-Wait loop timed out|IOTLB_INV_TIMEOUT|Invalidation Time-out Error`)
	namesOther = regexp.MustCompile(`device=((?:[0-9a-f]{4}:)?[0-9a-f]{2}:)[0-9a-f]{2}\.[0-7]`)
)

// pciHang looks for the trace of the hangs caused by ATS: the IOMMU waits for an
// answer that the card, in the middle of a reset, never gives.
func pciHang(e *env) []model.Check {
	k := e.log()
	if len(e.gpus) == 0 || !k.read {
		return nil
	}
	ours := func(lines []string) (out []string) {
		for _, l := range grep(lines, timedOut) {
			m := namesOther.FindStringSubmatch(l)
			if m == nil || slices.ContainsFunc(e.gpus, func(g *model.GPU) bool {
				b := bus(g)
				if len(m[1]) == 3 {
					return b[5:] == m[1]
				}
				return b == m[1]
			}) {
				out = append(out, l)
			}
		}
		return out
	}
	now, before := ours(k.lines), ours(k.prev)
	c := model.Check{ID: "pci.hang", Area: "pci", Status: fail, Page: "boot",
		Title:    T("La IOMMU se quedó esperando a un dispositivo", "The IOMMU got stuck waiting for a device"),
		Detail:   T("Es la señal que dejan los cuelgues completos del host al arrancar, apagar o reiniciar una VM que usa la tarjeta. Está ligado a ATS, una función con la que la tarjeta y la IOMMU se pasan direcciones de memoria: si la tarjeta se está reiniciando no contesta, y el host se bloquea.", "This is the trace left by full host hangs when a VM that uses the card starts, stops or restarts. It is tied to ATS, a feature that lets the card and the IOMMU exchange memory addresses: while the card is resetting it does not answer, and the host locks up."),
		Fix:      join([]i18n.Text{e.with("pci=noats"), T("Varias personas con estas tarjetas resolvieron así los cuelgues; no es un arreglo oficial de Intel. Hasta entonces, no cambies la tarjeta de driver en caliente.", "Several people with these cards solved the hangs this way; it is not an official Intel fix. Until then, do not switch the card's driver while the host is running.")}, " "),
		Evidence: evidence(append(before, now...))}
	switch {
	case len(now) == 0 && len(before) == 0:
		return passed("pci.hang", "pci", T("Sin rastro de cuelgues de la IOMMU", "No trace of IOMMU hangs"))
	case len(now) == 0 && e.noATS():
		c.Status = info
		c.Title = T("Hubo un cuelgue en el arranque anterior, y ya tienes puesto el remedio", "There was a hang in the previous boot, and the remedy is already in place")
		c.Fix = T("No tienes que hacer nada. «pci=noats» ya está activo; si se repite, vuelve a pasar el diagnóstico.", "Nothing to do. \"pci=noats\" is already active; if it happens again, run the diagnosis once more.")
	case e.noATS():
		c.Fix = T("«pci=noats» ya está activo y aun así ha ocurrido. Actualiza la BIOS de la placa y el kernel. En algunos equipos (Minisforum MS-A2) se resolvió desactivando Secure Boot.", "\"pci=noats\" is already active and it happened anyway. Update the motherboard's BIOS and the kernel. On some machines (Minisforum MS-A2) turning Secure Boot off solved it.")
	case len(now) == 0:
		c.Title = T("El arranque anterior terminó con un bloqueo de la IOMMU", "The previous boot ended with the IOMMU stuck")
	}
	return one(c)
}

var (
	noRoom   = regexp.MustCompile(`BAR \d+.*(?:can't assign; no space|failed to assign)|not enough MMIO resources for SR-IOV|IOV BARS not allocated|PF: Failed to enable \d+ VFs? ?\(`)
	noMemory = regexp.MustCompile(`not enough MMIO resources for SR-IOV|IOV BARS not allocated|PF: Failed to enable \d+ VFs?.*(?:ENOMEM|-12)`)
)

// Indexes in the resource file of a card.
const (
	barVRAM   = 2
	barVFVRAM = 9
)

// pciWindow checks the address space the BIOS gave to the card and to its VFs. A
// region that did not fit keeps its size and starts at 0, so the size proves
// nothing. The kernel log is only the evidence: it retries, and an early "no
// space" may be followed by a success.
func pciWindow(e *env, g *model.GPU) []model.Check {
	r := pci.Regions(e.h, g.BDF)
	if len(r) <= barVFVRAM {
		return nil
	}
	k := e.log()
	c := model.Check{ID: "pci.window", Area: "pci", Status: fail, Evidence: evidence(grep(k.lines, noRoom, bus(g)))}
	bios := T("En la BIOS, activa «Above 4G Decoding» y «Resizable BAR», desactiva «CSM» y sube «MMIO High Size» si existe. Después prueba a actualizar la BIOS o a usar otra ranura.", "In the BIOS, turn on \"Above 4G Decoding\" and \"Resizable BAR\", turn off \"CSM\", and raise \"MMIO High Size\" if it exists. Then try updating the BIOS or using another slot.")
	if r[0].Size > 0 && r[0].Start == 0 || r[barVRAM].Size > 0 && r[barVRAM].Start == 0 {
		c.Title = T("El equipo no ha dado espacio de direcciones a la tarjeta", "The machine gave the card no address space")
		c.Detail = T("La placa base no encontró hueco en el mapa de memoria para la tarjeta, así que ningún driver puede usarla. Puede aparecer tras actualizar el firmware, porque las versiones con más particiones piden más espacio.", "The motherboard found no room for the card in the memory map, so no driver can use it. It can show up after a firmware update, because versions with more partitions ask for more space.")
		c.Fix = bios
		return one(c)
	}
	if !e.hasSRIOV(g) {
		return passed("pci.window", "pci", T("La tarjeta tiene su espacio de direcciones", "The card has its address space"))
	}
	refused := g.NumVFs == 0 && last(k.lines, noMemory, g.BDF) >= 0
	if r[barVFVRAM].Start != 0 && !refused {
		return one(model.Check{ID: "pci.window", Area: "pci", Status: ok,
			Title:    T("Hay espacio de direcciones para todas las particiones", "There is address space for every partition"),
			Evidence: size(r[barVFVRAM].Size)})
	}
	c.Status = worse(e.splits(g), fail, warn)
	c.Title = T("No hay espacio de direcciones para las particiones", "There is no address space for the partitions")
	c.Detail = F("Al arrancar, el equipo reserva sitio para las %d particiones que declara el firmware, aunque uses menos. La placa base no lo encontró, así que ahora no se puede crear ninguna. Pedir menos particiones no lo soluciona.", "At boot, the machine sets aside room for the %d partitions the firmware declares, even if you use fewer. The motherboard did not find it, so none can be created now. Asking for fewer partitions does not solve it.", g.HWTotalVFs)
	c.Fix = join([]i18n.Text{bios, T("Si nada funciona, un firmware que declare menos particiones necesita menos espacio.", "If nothing works, firmware that declares fewer partitions needs less room.")}, " ")
	if !g.ReBAR && g.PFBar > 0 {
		c.Fix = join([]i18n.Text{bios, T("Si tu placa no tiene Resizable BAR, añade el parámetro «xe.vram_bar_size=-1» al arranque: a dos personas les bastó.", "If your board has no Resizable BAR, add the \"xe.vram_bar_size=-1\" boot parameter: it was enough for two people.")}, " ")
	}
	return one(c)
}

func pciGroup(e *env, g *model.GPU) []model.Check {
	if g.IOMMUGroup == "" {
		return nil
	}
	c := model.Check{ID: "pci.group", Area: "pci", Evidence: "IOMMU group " + g.IOMMUGroup}
	fix := T("Prueba la tarjeta en la ranura conectada al procesador y busca en la BIOS las opciones «ACS» y «ARI».", "Try the card in the slot wired to the processor, and look for the \"ACS\" and \"ARI\" options in the BIOS.")
	if last := platform.SplitGroups(e.st.Host.Platform); !last.Empty() {
		fix = join([]i18n.Text{fix, last}, " ")
	}
	var with, others []string
	seen := map[string]string{}
	var pairs []string
	for _, v := range g.VFs {
		if v.IOMMUGroup == g.IOMMUGroup {
			with = append(with, short(v.BDF))
		} else if o := seen[v.IOMMUGroup]; o != "" && v.IOMMUGroup != "" {
			pairs = append(pairs, short(o)+" + "+short(v.BDF))
		}
		seen[v.IOMMUGroup] = v.BDF
	}
	for _, p := range g.GroupPeers {
		if p != g.Audio && !strings.HasPrefix(p, bus(g)) {
			others = append(others, short(p))
		}
	}
	switch {
	case len(with) > 0:
		c.Status, c.Fix = fail, fix
		c.Title = T("Las particiones no están aisladas de la tarjeta", "The partitions are not isolated from the card")
		c.Detail = T("Están en el mismo grupo IOMMU, la unidad mínima que se puede dar a una VM. Al arrancar una VM con una partición, el hipervisor se lleva el grupo entero, tarjeta incluida: desaparecen todas las particiones y las demás VM pierden su gráfica.", "They are in the same IOMMU group, the smallest unit that can be given to a VM. When a VM with a partition starts, the hypervisor takes the whole group, card included: every partition disappears and the other VMs lose their GPU.")
		c.Evidence += ": " + short(g.BDF) + ", " + strings.Join(with, ", ")
	case len(pairs) > 0:
		c.Status, c.Fix = warn, fix
		c.Title = T("Hay particiones que no se pueden dar a VM distintas", "Some partitions cannot be given to different VMs")
		c.Detail = T("Comparten grupo IOMMU, la unidad mínima que se puede dar a una VM: la primera VM que arranque se las lleva juntas.", "They share an IOMMU group, the smallest unit that can be given to a VM: the first VM to start takes them together.")
		c.Evidence = strings.Join(pairs, ", ")
	case len(others) > 0:
		c.Status, c.Fix = worse(g.NumVFs == 0 && (e.splits(g) || e.mode(g) == model.ModeVFIO), warn, info), fix
		c.Title = T("La tarjeta comparte grupo con otros dispositivos", "The card shares its group with other devices")
		c.Detail = T("El grupo IOMMU es la unidad mínima que se puede dar a una VM. Si pasas la tarjeta entera, estos dispositivos se van con ella y el host los pierde; comprueba que no sean el disco o la red.", "The IOMMU group is the smallest unit that can be given to a VM. If you pass the whole card, these devices go with it and the host loses them; make sure they are not the disk or the network.")
		c.Evidence += ": " + strings.Join(others, ", ")
	case g.NumVFs > 0:
		return passed("pci.group", "pci", T("Cada partición está aislada en su propio grupo", "Each partition is isolated in its own group"))
	default:
		return passed("pci.group", "pci", T("La tarjeta está sola en su grupo IOMMU", "The card is alone in its IOMMU group"))
	}
	return one(c)
}

func pciReBAR(e *env, g *model.GPU) []model.Check {
	switch {
	case g.PFBar == 0:
		return nil
	case g.ReBAR:
		return one(model.Check{ID: "pci.rebar", Area: "pci", Status: ok, Title: T("Resizable BAR activado", "Resizable BAR on"), Evidence: size(g.PFBar)})
	}
	return one(model.Check{ID: "pci.rebar", Area: "pci", Status: warn,
		Title:    T("Resizable BAR está desactivado", "Resizable BAR is off"),
		Detail:   F("El procesador solo ve %s de los %s de VRAM a la vez. La tarjeta rinde bastante menos, y si la pasas entera a una VM con Windows lo normal es que dé el error «Código 43». Las particiones suelen funcionar igualmente, aunque en algunos equipos no arrancan.", "The processor only sees %s of the %s of VRAM at a time. The card performs noticeably worse, and if you pass it whole to a Windows VM it usually fails with \"Code 43\". Partitions tend to work anyway, although on some machines they do not start.", size(g.PFBar), size(g.VRAMBytes)),
		Fix:      T("En la BIOS, activa «Resizable BAR» y «Above 4G Decoding» y desactiva «CSM». Si no aparecen, actualiza la BIOS.", "In the BIOS, turn on \"Resizable BAR\" and \"Above 4G Decoding\", and turn off \"CSM\". If they are not there, update the BIOS."),
		Evidence: size(g.PFBar) + " / " + size(g.VRAMBytes)})
}

// gts reads "32.0 GT/s" as 32.
func gts(s string) float64 {
	n, _, _ := strings.Cut(s, " ")
	f, _ := strconv.ParseFloat(n, 64)
	return f
}

// parent is the port of the motherboard the card is plugged into.
func parent(h host.Host, g *model.GPU) string {
	if g.Upstream == "" {
		return ""
	}
	if a := pci.Ancestors(h, g.Upstream); len(a) > 0 {
		return a[len(a)-1]
	}
	return ""
}

// pciLink compares the link of the slot with what both ends can do. Only the
// card's upstream port tells the truth: the GPU always claims 2.5 GT/s x1.
func pciLink(e *env, g *model.GPU) []model.Check {
	l := g.Link
	if g.Upstream == "" || l.Width == 0 || l.MaxWidth == 0 {
		return nil
	}
	width, speed := l.MaxWidth, gts(l.MaxSpeed)
	if p := parent(e.h, g); p != "" {
		if s := pci.Link(e.h, p); s.MaxWidth > 0 {
			width = min(width, s.MaxWidth)
			if v := gts(s.MaxSpeed); v > 0 {
				speed = min(speed, v)
			}
		}
	}
	c := model.Check{ID: "pci.link", Area: "pci",
		Evidence: fmt.Sprintf("%s x%d (slot + card: %g GT/s x%d)", l.Speed, l.Width, speed, width)}
	reseat := T("Apaga, saca la tarjeta y vuelve a ponerla con firmeza. Si usas un adaptador o cable riser, prueba sin él. Mira también en la BIOS cómo se reparten las líneas de esa ranura.", "Power off, take the card out and seat it again firmly. If you use a riser card or cable, try without it. Also check in the BIOS how the lanes of that slot are shared.")
	busy := false
	if s := e.sample(g); s != nil {
		busy = slices.ContainsFunc(s.GTs, func(t model.GT) bool { return t.N == 0 && t.ActMHz > 0 })
	}
	switch {
	case l.Width < width:
		c.Status, c.Fix = warn, reseat
		c.Title = T("La ranura funciona con menos líneas de las que podría", "The slot runs with fewer lanes than it could")
		c.Detail = F("La tarjeta usa %d líneas PCIe y tanto ella como la ranura admiten %d. Cargar modelos o texturas tardará más; con el trabajo ya en la VRAM se nota poco.", "The card uses %d PCIe lanes, and both it and the slot support %d. Loading models or textures will take longer; once the work is in VRAM it makes little difference.", l.Width, width)
	case gts(l.Speed) < speed && busy:
		c.Status, c.Fix = warn, join([]i18n.Text{reseat, T("Si es una placa Gen5 con problemas, fijar la ranura a Gen4 en la BIOS suele dar estabilidad sin pérdida apreciable.", "If it is a troublesome Gen5 board, setting the slot to Gen4 in the BIOS usually gives stability with no noticeable loss.")}, " ")
		c.Title = T("La ranura va más lenta de lo que podría, con la tarjeta trabajando", "The slot runs slower than it could, with the card working")
		c.Detail = T("Con carga debería estar a su velocidad máxima. Si no llega, suele ser por mala señal: un riser, un mal contacto o la placa.", "Under load it should be at full speed. When it is not, the cause is usually a poor signal: a riser, a bad contact, or the board.")
	case gts(l.Speed) < speed:
		c.Status = info
		c.Title = T("La ranura está por debajo de su velocidad máxima", "The slot is below its top speed")
		c.Detail = T("Puede ser normal: con la tarjeta en reposo, algunos equipos bajan la velocidad para ahorrar energía.", "It may be normal: while the card is idle, some machines lower the speed to save power.")
		c.Fix = T("Repite el diagnóstico con la tarjeta trabajando. Si sigue igual, revisa la ranura y el riser.", "Run the diagnosis again while the card is working. If nothing changes, check the slot and the riser.")
	case width < l.MaxWidth:
		c.Status = info
		c.Title = T("La ranura tiene menos líneas que la tarjeta", "The slot has fewer lanes than the card")
		c.Detail = F("La tarjeta admite %d líneas PCIe y la ranura solo da %d. Funciona bien, pero los datos tardan más en llegar a la VRAM.", "The card supports %d PCIe lanes and the slot only offers %d. It works fine, but data takes longer to reach the VRAM.", l.MaxWidth, width)
		c.Fix = T("Si tienes una ranura más larga conectada al procesador, úsala para la tarjeta.", "If you have a longer slot wired to the processor, use it for the card.")
	default:
		c.Status, c.Title = ok, T("La conexión PCIe va a su velocidad máxima", "The PCIe link runs at full speed")
	}
	return one(c)
}

var errorTotal = regexp.MustCompile(`TOTAL_ERR_\w+ (\d+)`)

// pciErrors reads the error counters of both ends of the slot. The kernel keeps
// them: reading them does not touch the card.
func pciErrors(e *env, g *model.GPU) []model.Check {
	up := g.Upstream
	if up == "" {
		return nil
	}
	ports := []string{up}
	if p := parent(e.h, g); p != "" {
		ports = append(ports, p)
	}
	var minor, serious int64
	known := false
	var ev []string
	for _, p := range ports {
		for _, f := range []string{"aer_dev_correctable", "aer_dev_nonfatal", "aer_dev_fatal"} {
			s, err := host.ReadString(e.h, pci.Dev(p, f))
			m := errorTotal.FindStringSubmatch(s)
			if err != nil || m == nil {
				continue
			}
			known = true
			n, _ := strconv.ParseInt(m[1], 10, 64)
			if n == 0 {
				continue
			}
			ev = append(ev, fmt.Sprintf("%s %s: %d", short(p), strings.TrimPrefix(f, "aer_dev_"), n))
			if f == "aer_dev_correctable" {
				minor += n
			} else {
				serious += n
			}
		}
	}
	if !known {
		return nil
	}
	hours := 1.0
	if s, err := host.ReadString(e.h, "/proc/uptime"); err == nil {
		f, _, _ := strings.Cut(s, " ")
		if v, err := strconv.ParseFloat(f, 64); err == nil {
			hours = max(hours, v/3600)
		}
	}
	c := model.Check{ID: "pci.errors", Area: "pci", Evidence: strings.Join(ev, "\n")}
	switch {
	case serious > 0 || float64(minor)/hours > 60:
		c.Status = warn
		c.Title = T("La conexión PCIe de la tarjeta da errores", "The card's PCIe link has errors")
		c.Detail = T("Parte de los datos llega mal y hay que repetirla. Con pocos errores no se nota; con muchos hay tirones, reinicios del driver en Windows o una tarjeta que desaparece.", "Some of the data arrives damaged and has to be sent again. A few errors go unnoticed; many cause stutter, driver resets in Windows, or a card that vanishes.")
		c.Fix = T("Fija la ranura a Gen4 (o Gen3) en la BIOS: es lo que más ha funcionado con estas tarjetas. Si usas un riser, prueba sin él, y vuelve a asentar la tarjeta.", "Set the slot to Gen4 (or Gen3) in the BIOS: it is what has worked most often with these cards. If you use a riser, try without it, and seat the card again.")
	default:
		c.Status, c.Title = ok, T("La conexión PCIe no da errores que preocupen", "The PCIe link has no worrying errors")
	}
	return one(c)
}

func pciATS(e *env, g *model.GPU) []model.Check {
	switch g.ATS {
	case "off":
		return passed("pci.ats", "pci", T("ATS desactivado: sin riesgo de cuelgue por esta vía", "ATS off: no risk of hanging this way"))
	case "on":
		return one(model.Check{ID: "pci.ats", Area: "pci", Status: info, Page: "boot",
			Title:  T("ATS está activo: no cambies de driver en caliente", "ATS is on: do not switch drivers while running"),
			Detail: T("ATS permite que la tarjeta guarde direcciones de memoria por su cuenta. Es lo habitual y a la mayoría no le da problemas, pero hay varios casos de hosts que se cuelgan enteros al arrancar o parar una VM, o al pasar la tarjeta entre el host y una VM.", "ATS lets the card keep memory addresses on its own. It is the usual setting and most people have no trouble with it, but there are several reports of whole hosts hanging when a VM starts or stops, or when the card moves between the host and a VM."),
			Fix:    join([]i18n.Text{T("Si nunca se te ha colgado, no hace falta que hagas nada: Cefiro prepara los cambios de driver para el próximo arranque. El remedio es la opción pci=noats.", "If it has never hung, you do not need to do anything: Cefiro leaves driver changes for the next boot. The remedy is the pci=noats option."), boot.NoATS, e.with("pci=noats")}, " ")})
	}
	return nil
}

// pciMoved checks that the saved configuration still belongs to the card at each
// address: adding a disk or updating the BIOS renumbers the bus.
func pciMoved(e *env) []model.Check {
	if e.in.Config == nil || len(e.in.Config.Cards) == 0 {
		return nil
	}
	at := map[string]*model.GPU{}
	for _, g := range e.gpus {
		at[g.BDF] = g
	}
	var lost []i18n.Text
	var ev []string
	for _, bdf := range sortedKeys(e.in.Config.Cards) {
		c := e.in.Config.Cards[bdf]
		if c == nil || c.Mode == "" && c.SRIOV == nil && c.Tuning == nil || at[bdf] != nil && c.Matches(at[bdf]) {
			continue
		}
		moved := ""
		for _, g := range e.gpus {
			if c.Matches(g) && e.saved(g) == nil {
				moved = g.BDF
			}
		}
		ev = append(ev, fmt.Sprintf("%s: %s/%s:%s", bdf, c.Device, c.SubVendor, c.SubDevice))
		switch {
		case moved != "":
			lost = append(lost, F("La tarjeta que estaba en %s parece ser la que ahora está en %s.", "The card that was at %s seems to be the one now at %s.", short(bdf), short(moved)))
		case at[bdf] != nil:
			lost = append(lost, F("En %s hay ahora una tarjeta de otro modelo.", "A card of a different model is now at %s.", short(bdf)))
		default:
			lost = append(lost, F("La tarjeta configurada en %s no aparece.", "The card configured at %s is not there.", short(bdf)))
		}
	}
	if len(lost) == 0 {
		return passed("pci.moved", "pci", T("La configuración guardada corresponde a tus tarjetas", "The saved configuration belongs to your cards"))
	}
	return one(model.Check{ID: "pci.moved", Area: "pci", Status: warn, Page: "boot",
		Title:    T("Una configuración guardada ya no corresponde a su tarjeta", "A saved configuration no longer belongs to its card"),
		Detail:   join(append(lost, T("Las direcciones PCI cambian al añadir hardware o tocar la BIOS. Cefiro no aplica una configuración a una tarjeta que no es la suya, así que al arrancar se la salta.", "PCI addresses change when hardware is added or the BIOS is changed. Cefiro does not apply a configuration to a card that is not its own, so it skips it at boot.")), " "),
		Fix:      T("Vuelve a elegir el modo y el reparto de la tarjeta en su nueva dirección, y corrige la dirección en las VM que la usan.", "Choose the mode and the split of the card again at its new address, and correct the address in the VMs that use it."),
		Evidence: strings.Join(ev, "\n")})
}
