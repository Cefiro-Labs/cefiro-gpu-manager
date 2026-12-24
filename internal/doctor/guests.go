package doctor

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// guest is a virtual machine with PCI devices, as configured in Proxmox or libvirt.
type guest struct {
	id, name string
	auto     bool // it starts with the host
	machine  string
	windows  bool
	// suspects are the settings that people link to Code 43.
	suspects []string
	pci      []passthrough
}

// passthrough is one device given to a guest.
type passthrough struct {
	line string // as configured
	pcie bool   // the guest sees a PCIe device
	// addrs are full addresses. A mapping may list several: Proxmox then gives the
	// guest one that is free.
	addrs  []string
	mapped bool
	// whole: the line names the slot without a function, which means all of them:
	// the card itself and its first seven VFs.
	whole bool
}

func (g guest) String() string { return "VM " + cmp.Or(g.name, g.id) }

const pveGuests = "/etc/pve/qemu-server"

var (
	slotForm  = regexp.MustCompile(`^(?:[0-9a-f]{4}:)?[0-9a-f]{2}:[0-9a-f]{2}$`)
	indexed   = regexp.MustCompile(`^hostpci\d+$`)
	nodeInMap = regexp.MustCompile(`(?:^|,)node=([^,]+)`)
	pathInMap = regexp.MustCompile(`(?:^|,)path=([^,]+)`)
)

// readGuests lists the virtual machines that have PCI devices assigned. Of other
// hypervisors only what is running is known, and that is in the state.
func readGuests(h host.Host) []guest {
	var out []guest
	maps := readMappings(h)
	for _, p := range host.Glob(h, pveGuests, "*.conf") {
		id := strings.TrimSuffix(path.Base(p), ".conf")
		s, err := host.ReadString(h, p)
		if err == nil && strings.Trim(id, "0123456789") == "" {
			out = append(out, proxmoxGuest(id, s, maps))
		}
	}
	for _, d := range guests.Domains(h) {
		out = append(out, libvirtGuest(d))
	}
	out = slices.DeleteFunc(out, func(g guest) bool { return len(g.pci) == 0 })
	slices.SortFunc(out, func(a, b guest) int { return cmp.Or(cmp.Compare(len(a.id), len(b.id)), cmp.Compare(a.id, b.id)) })
	all := guests.Defined(h)
	for i, g := range out {
		if all.Twins("vm", g.name) {
			out[i].name += " (" + g.id + ")"
		}
	}
	return out
}

func libvirtGuest(d guests.Domain) guest {
	g := guest{id: d.ID, name: d.Name, auto: d.Auto, machine: d.Machine, windows: d.Windows}
	if d.CPU != "host-passthrough" {
		g.suspects = append(g.suspects, "cpu mode: "+cmp.Or(d.CPU, "-"))
	}
	if d.Hidden {
		g.suspects = append(g.suspects, "hypervisor hidden")
	}
	for _, a := range d.PCI {
		// On a q35 machine libvirt puts the devices behind a PCIe port by itself.
		g.pci = append(g.pci, passthrough{line: "hostdev " + short(a), addrs: []string{a}, pcie: strings.Contains(d.Machine, "q35")})
	}
	return g
}

func proxmoxGuest(id, s string, maps map[string][]string) guest {
	g := guest{id: id}
	conf := map[string]string{}
	for l := range strings.Lines(s) {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			break // snapshots and pending changes
		}
		k, v, found := strings.Cut(l, ":")
		if !found || strings.HasPrefix(l, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		conf[k] = v
		if indexed.MatchString(k) {
			g.pci = append(g.pci, parseHostpci(l, v, maps))
		}
	}
	g.name, g.auto, g.machine, g.windows = conf["name"], conf["onboot"] == "1", cmp.Or(conf["machine"], "i440fx"), strings.HasPrefix(conf["ostype"], "win")
	cpu := conf["cpu"]
	if !strings.HasPrefix(cpu, "host") && !strings.Contains(cpu, "cputype=host") {
		g.suspects = append(g.suspects, "cpu: "+cpu)
	}
	if strings.Contains(cpu, "hidden=1") {
		g.suspects = append(g.suspects, "hidden=1")
	}
	for _, w := range []string{"kvm=off", "-hypervisor"} {
		if strings.Contains(conf["args"], w) {
			g.suspects = append(g.suspects, w)
		}
	}
	for i := range g.pci {
		opts := "," + g.pci[i].line + ","
		g.pci[i].pcie = strings.Contains(g.machine, "q35") && strings.Contains(opts, ",pcie=1,")
		if strings.Contains(opts, ",x-vga=1,") && !slices.Contains(g.suspects, "x-vga=1") {
			g.suspects = append(g.suspects, "x-vga=1")
		}
	}
	return g
}

func parseHostpci(line, v string, maps map[string][]string) passthrough {
	p := passthrough{line: line}
	var ids []string
	for i, f := range strings.Split(v, ",") {
		k, val, found := strings.Cut(f, "=")
		switch {
		case i == 0 && !found:
			ids = strings.Split(f, ";")
		case k == "host":
			ids = strings.Split(val, ";")
		case k == "mapping":
			p.mapped, ids = true, maps[val]
		}
	}
	for _, a := range ids {
		a = strings.ToLower(strings.TrimSpace(a))
		if slotForm.MatchString(a) {
			p.whole, a = true, a+".0"
		}
		if strings.Count(a, ":") == 1 {
			a = "0000:" + a
		}
		if pci.IsBDF(a) {
			p.addrs = append(p.addrs, a)
		}
	}
	return p
}

// readMappings reads the resource mappings of the datacenter, those of this node.
func readMappings(h host.Host) map[string][]string {
	s, err := host.ReadString(h, "/etc/pve/mapping/pci.cfg")
	if err != nil {
		return nil
	}
	node, _ := host.ReadString(h, "/etc/hostname")
	node, _, _ = strings.Cut(node, ".")
	out := map[string][]string{}
	name := ""
	for l := range strings.Lines(s) {
		f := strings.TrimSpace(l)
		if f == "" || strings.HasPrefix(f, "#") {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' {
			name = f
			continue
		}
		v, is := strings.CutPrefix(f, "map ")
		if !is {
			continue
		}
		if m := nodeInMap.FindStringSubmatch(v); m != nil && node != "" && !strings.EqualFold(m[1], node) {
			continue
		}
		if m := pathInMap.FindStringSubmatch(v); m != nil {
			out[name] = append(out[name], strings.Split(m[1], ";")...)
		}
	}
	return out
}

// uses tells how the guest uses a card: as a whole, or through VFs.
func (p passthrough) uses(g *model.GPU) (card bool, vfs []string) {
	for _, a := range p.addrs {
		switch {
		case a == g.BDF:
			card = true
		case strings.HasPrefix(a, bus(g)):
			vfs = append(vfs, a)
		}
	}
	return
}

// WindowsVM is a Windows VM that has a card or a partition assigned.
type WindowsVM struct {
	Name  string `json:"name"`
	GPU   string `json:"gpu"`   // PCI address of the card
	Whole bool   `json:"whole"` // the card itself, not a partition
}

// WindowsVMs lists the Windows VMs that have one of the cards, or a partition of it, in
// their configuration, whether they are running or not. One with several cards is there
// once for each.
func WindowsVMs(h host.Host, gpus []*model.GPU) []WindowsVM {
	out := []WindowsVM{}
	for _, v := range readGuests(h) {
		if !v.windows {
			continue
		}
		for _, g := range gpus {
			if g != nil && pci.IsBDF(g.BDF) && v.touches(g) {
				out = append(out, WindowsVM{Name: cmp.Or(v.name, v.id), GPU: g.BDF, Whole: v.takes(g)})
			}
		}
	}
	return out
}

func names(gs []guest) string {
	var out []string
	for _, g := range gs {
		out = append(out, g.String())
	}
	return strings.Join(out, ", ")
}
