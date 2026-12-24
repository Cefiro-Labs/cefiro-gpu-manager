package sriov

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/platform"
)

// Preset is a ready-made partitioning the UI offers as a starting point.
type Preset struct {
	ID     string            `json:"id"`
	Title  i18n.Text         `json:"title"`
	Body   i18n.Text         `json:"body"`
	Note   i18n.Text         `json:"note"` // what to know before choosing it, always in sight
	Config model.SRIOVConfig `json:"config"`
}

// carve shares the VRAM out by weight, leaving some for the host. No VF gets
// more than its window. It returns nil when there is too little for that many.
func carve(g *model.GPU, weights ...int) []int64 { return carveWith(g, 0, weights...) }

// carveWith also gives the host a share of its own, by weight like the others. It is nil
// too when the windows leave the heavy ones no larger than the rest: that is another split.
func carveWith(g *model.GPU, host int, weights ...int) []int64 {
	n := len(weights)
	if n > g.TotalVFs {
		return nil
	}
	pool := g.SRIOV.UsableVRAM
	if pool == 0 {
		pool = g.VRAMBytes - g.VRAMBytes/200
	}
	// A host with a screen or containers on the card needs more for itself.
	if g.BootVGA || len(ofKind(g.Users, false)) > 0 {
		pool -= 512 * mib
	}
	pool -= 512 * mib
	window := pool
	if n <= len(g.SRIOV.BarFor) && g.SRIOV.BarFor[n-1] > 0 {
		window = g.SRIOV.BarFor[n-1]
	}
	total := host
	for _, w := range weights {
		total += w
	}
	var out []int64
	for _, w := range weights {
		q := min(window, pool*int64(w)/int64(total))
		pool -= q
		total -= w
		if step := 256 * mib; q >= 2048*mib {
			q = q / step * step
		} else {
			q = q / (64 * mib) * (64 * mib)
		}
		if q < 512*mib {
			return nil
		}
		out = append(out, q/mib)
	}
	if weights[0] > weights[n-1] && out[0] <= out[n-1] {
		return nil
	}
	return out
}

// capped adds to what an example says of itself that the windows of the card keep its parts
// small, when that is why much of the memory stays with the host.
func capped(g *model.GPU, body i18n.Text, vram []int64) i18n.Text {
	if !small(g, vram) {
		return body
	}
	n := len(vram)
	window := Size(g.SRIOV.BarFor[n-1])
	note := msg("Con %d particiones, esta tarjeta solo deja ver %s de cada una a la vez, así que no se les da más y el resto se queda en el host.",
		"With %d partitions, this card only lets %s of each be seen at a time, so they get no more and the rest stays with the host.", n, window)
	if n == 1 {
		note = msg("Con una sola partición, esta tarjeta solo deja ver %s a la vez, así que no se le da más y el resto se queda en el host.",
			"With a single partition, this card only lets %s be seen at a time, so it gets no more and the rest stays with the host.", window)
	}
	return msg("%s. %s", "%s. %s", i18n.T(strings.TrimSuffix(body.ES, "."), strings.TrimSuffix(body.EN, ".")), note)
}

// little says the same in a few words.
func little(g *model.GPU, vram []int64) i18n.Text {
	if !small(g, vram) {
		return i18n.Text{}
	}
	return msg("Con poca memoria: esta tarjeta solo deja ver %s de cada una a la vez", "Little memory: this card only lets %s of each be seen at a time", Size(g.SRIOV.BarFor[len(vram)-1]))
}

// small tells that the windows of the card, and not the memory it has, decide how much each
// part gets, and that much is left. Then no example can speak of halves nor of nearly all.
func small(g *model.GPU, vram []int64) bool {
	n := len(vram)
	if n == 0 || n > len(g.SRIOV.BarFor) {
		return false
	}
	left := g.SRIOV.UsableVRAM
	for _, q := range vram {
		left -= q * mib
	}
	return left >= 2048*mib && g.SRIOV.BarFor[n-1] == vram[n-1]*mib
}

// Cutoffs of the presets, in microseconds. The short one is the driver's own from
// 7.2 on; the long one gives computations time to stop, and still stays far from
// the 2 seconds that Windows tolerates.
const (
	shortCutoff = 16_000
	longCutoff  = 500_000
)

// awaited is the split that the VMs of the host are set up for, when what they ask for
// is not there: after a restart, or after writing firmware. Each partition goes where
// its VM looks for it.
func awaited(h host.Host, g *model.GPU, driver string) *Preset {
	l := &live{port: port{h: h, bdf: g.BDF}, g: g}
	var addrs []string
	for n := 1; n <= g.TotalVFs; n++ {
		addrs = append(addrs, l.address(n))
	}
	who := guests.Expected(h, append(addrs, g.BDF))
	whole := func(u model.User) bool { // it asks for the card itself: that is something else
		return slices.ContainsFunc(who[g.BDF], func(o model.User) bool { return o.Kind == u.Kind && o.ID == u.ID })
	}
	places := map[string]int{} // of each VM: with several, it takes the first one free
	last := 0
	for i, a := range addrs {
		who[a] = slices.DeleteFunc(who[a], func(u model.User) bool { return u.Kind != "vm" || whole(u) })
		for _, u := range who[a] {
			places[u.ID]++
			last = i + 1
		}
	}
	if last <= len(g.VFs) {
		return nil
	}
	c := model.SRIOVConfig{HostQuantumMS: QuantumUnit, HostTimeoutUS: shortCutoff, PaceMS: QuantumUnit}
	var vram []int64
	if d := g.SRIOV.Desired; d != nil && len(d.VFs) >= last && len(d.VFs) <= g.TotalVFs {
		c = *d
		c.Noted, c.VFs = false, slices.Clone(d.VFs)
	} else {
		if vram = carve(g, slices.Repeat([]int{1}, last)...); vram == nil {
			return nil
		}
		for _, q := range vram {
			c.VFs = append(c.VFs, model.VFConfig{VRAMMiB: q, QuantumMS: QuantumUnit, TimeoutUS: shortCutoff, Driver: driver})
		}
	}
	var names []string
	for i, a := range addrs[:last] {
		for _, u := range who[a] {
			if n := cmp.Or(u.Name, "VM "+u.ID); !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		if len(who[a]) == 1 && places[who[a][0].ID] == 1 && c.VFs[i].Label == "" {
			c.VFs[i].Label = who[a][0].Name
		}
	}
	body := msg("%s están configuradas para usar una partición que ahora no existe. Este reparto crea la de cada una donde la busca, sin tocar las VM.",
		"%s are set to use a partition that does not exist right now. This split creates each one where they look for it, without touching the VMs.", list(names))
	if len(names) == 1 {
		body = i18n.F("%s está configurada para usar una partición que ahora no existe. Este reparto la crea donde la busca, sin tocar la VM.",
			"%s is set to use a partition that does not exist right now. This split creates it where it looks for it, without touching the VM.", names[0])
	}
	p := &Preset{ID: "expected", Title: i18n.T("Lo que esperan tus VM", "What your VMs expect"), Body: body, Config: c}
	if vram != nil {
		p.Body, p.Note = capped(g, body, vram), little(g, vram)
	}
	return p
}

// list writes names one after another, as in a sentence.
func list(names []string) i18n.Text {
	n := len(names) - 1
	if n < 1 {
		return i18n.Same(strings.Join(names, ""))
	}
	first := strings.Join(names[:n], ", ")
	return i18n.T(first+" y "+names[n], first+" and "+names[n])
}

// Presets for this card, given its firmware, its VRAM and the VMs of the host.
func Presets(h host.Host, g *model.GPU) []Preset {
	out := []Preset{}
	driver := "vfio-pci"
	if g.IOMMUGroup == "" {
		driver = "xe" // without an IOMMU no VM can take them
	}
	add := func(id string, title, body, note i18n.Text, vram []int64, turn, cutoff func(int) int) {
		if vram == nil {
			return
		}
		c := model.SRIOVConfig{HostQuantumMS: QuantumUnit, HostTimeoutUS: shortCutoff, PaceMS: QuantumUnit}
		for i, q := range vram {
			c.VFs = append(c.VFs, model.VFConfig{VRAMMiB: q, QuantumMS: QuantumUnit * turn(i), TimeoutUS: cutoff(i), Driver: driver})
		}
		notes := []i18n.Text{}
		for _, n := range []i18n.Text{note, little(g, vram)} {
			if !n.Empty() {
				notes = append(notes, n)
			}
		}
		if len(notes) == 2 {
			notes[0] = i18n.T(notes[0].ES+". "+notes[1].ES, notes[0].EN+". "+notes[1].EN)
		} else if len(notes) == 0 {
			notes = append(notes, i18n.Text{})
		}
		out = append(out, Preset{ID: id, Title: title, Body: capped(g, body, vram), Note: notes[0], Config: c})
	}
	none := i18n.Text{}
	always := func(v int) func(int) int { return func(int) int { return v } }
	same := func(n int) []int64 { return carve(g, slices.Repeat([]int{1}, n)...) }

	if g.TotalVFs > 0 {
		if p := awaited(h, g, driver); p != nil {
			out = append(out, *p)
		}
	}
	whole := i18n.T("Una sola partición con casi toda la memoria. Para jugar o para IA en una VM", "A single partition with nearly all the memory. For games or AI in a VM")
	if small(g, same(1)) {
		whole = i18n.T("Una sola partición, para jugar o para IA en una VM", "A single partition, for games or AI in a VM")
	}
	add("whole", i18n.T("Toda la GPU para una VM", "The whole GPU for one VM"),
		i18n.T(whole.ES+" sin que el host pierda la tarjeta: sigues viendo temperaturas, consumo y ventilador. Comparado con pasar la tarjeta entera, pierdes las salidas de vídeo.",
			whole.EN+" without the host losing the card: you still see temperatures, power and fan. Compared with passing the whole card through, you lose the video outputs."),
		i18n.T("Sin las salidas de vídeo de la tarjeta", "Without the video outputs of the card"),
		same(1), always(8), always(longCutoff))
	add("desktop-service", i18n.T("Un escritorio y un servicio", "A desktop and a service"),
		i18n.T("La primera partición, para una VM de escritorio o juegos, recibe más memoria y turnos el triple de largos. La segunda, para Jellyfin, Frigate u Ollama, recibe menos y tiene medio segundo para soltar la GPU, porque sus cálculos se interrumpen peor. Si el servicio va en un contenedor, elige «El host o un contenedor» en «Para usarla en».",
			"The first partition, for a desktop or gaming VM, gets more memory and turns three times as long. The second, for Jellyfin, Frigate or Ollama, gets less and has half a second to let go of the GPU, because its computations are harder to interrupt. If the service runs in a container, choose \"The host or a container\" under \"To be used in\"."),
		i18n.T("Si el servicio va en un contenedor, cámbialo en «Para usarla en»", "If the service runs in a container, change it under \"To be used in\""),
		carve(g, 5, 3), func(i int) int { return []int{3, 1}[i] }, func(i int) int { return []int{shortCutoff, longCutoff}[i] })
	// Before 7.0, the host and the VMs working at once have crashed for some people.
	early, brief := none, none
	if _, recent := platform.Kernel(h, 7, 0); !recent {
		early = i18n.T(" Con Linux 6.17 a 6.19 hubo fallos al trabajar el host y las VM a la vez: mejor con 7.0 o posterior.",
			" With Linux 6.17 to 6.19 there were failures when the host and the VMs worked at once: better on 7.0 or later.")
		brief = i18n.T("Mejor con Linux 7.0 o posterior: de 6.17 a 6.19 hubo fallos al trabajar el host y las VM a la vez", "Better on Linux 7.0 or later: from 6.17 to 6.19 there were failures when the host and the VMs worked at once")
	}
	half := i18n.T("La VM recibe la mitad de la memoria y el host se queda la otra mitad para sus contenedores, que la usan sin partición.",
		"The VM gets half of the memory and the host keeps the other half for its containers, which use it without a partition.")
	if small(g, carveWith(g, 1, 1)) {
		half = i18n.T("La VM recibe una partición y los contenedores del host usan el resto de la memoria, sin partición.",
			"The VM gets a partition and the host's containers use the rest of the memory, without one.")
	}
	add("shared-1", i18n.T("Una VM y contenedores", "A VM and containers"),
		i18n.T(half.ES+early.ES, half.EN+early.EN), brief, carveWith(g, 1, 1), always(1), always(longCutoff))
	third := i18n.T("Un tercio de la memoria para cada VM y otro para los contenedores del host, que la usan sin partición.",
		"A third of the memory for each VM and another for the host's containers, which use it without a partition.")
	if small(g, carveWith(g, 1, 1, 1)) {
		third = i18n.T("Una partición para cada VM y el resto de la memoria para los contenedores del host, que la usan sin partición.",
			"A partition for each VM and the rest of the memory for the host's containers, which use it without one.")
	}
	add("shared-2", i18n.T("Dos VM y contenedores", "Two VMs and containers"),
		i18n.T(third.ES+early.ES, third.EN+early.EN), brief, carveWith(g, 1, 1, 1), always(1), always(shortCutoff))
	add("large-small", i18n.T("Una grande y dos pequeñas", "A large one and two small ones"),
		i18n.T("Una partición grande, para IA o juegos, y dos pequeñas para servicios como Jellyfin. La grande tiene medio segundo para soltar la GPU, porque sus cálculos se interrumpen peor.",
			"One large partition, for AI or games, and two small ones for services such as Jellyfin. The large one has half a second to let go of the GPU, because its computations are harder to interrupt."), none,
		carve(g, 6, 1, 1), always(1), func(i int) int { return []int{longCutoff, shortCutoff, shortCutoff}[i] })
	for _, n := range []int{2, 3, 4} {
		add(fmt.Sprintf("equal-%d", n), i18n.F("%d partes iguales", "%d equal parts", n),
			i18n.F("La misma memoria y los mismos turnos para %d máquinas. Si solo trabaja una, aprovecha toda la potencia; la memoria, en cambio, es fija.",
				"The same memory and the same turns for %d machines. If only one is busy, it gets the full power; the memory, however, is fixed.", n), none,
			same(n), always(1), always(shortCutoff))
	}
	// As many as fit with 2 GiB each, which is enough for a browser and office work.
	desks := 0
	for n := min(g.TotalVFs, 8); n >= 5; n-- {
		if vram := same(n); vram != nil && vram[0] >= 2048 {
			desks = n
			add("office", i18n.F("Escritorios de oficina (%d)", "Office desktops (%d)", n),
				i18n.T("Para escritorios de Windows con navegador y ofimática", "For Windows desktops with a browser and office work"), none,
				vram, always(1), always(shortCutoff))
			break
		}
	}
	// Firmware with room for 12 or 24.
	for n := g.TotalVFs; n >= 7 && n != desks; n-- {
		if vram := same(n); vram != nil {
			add("many", i18n.F("Muchas pequeñas (%d)", "Many small ones (%d)", n),
				i18n.T("Para vídeo por hardware en muchos contenedores o escritorios de oficina ligeros. No sirven para juegos ni para IA: les falta memoria.",
					"For hardware video in many containers or light office desktops. They are no good for games or AI: they lack the memory."),
				i18n.T("Con poca memoria para juegos o para IA", "Too little memory for games or AI"),
				vram, always(1), always(shortCutoff))
			break
		}
	}
	return out
}
