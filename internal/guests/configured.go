package guests

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// configured lists, by device, the guests whose configuration names it.
func configured(h host.Host, bdfs []string) map[string][]model.User {
	c := &conf{h: h, bdfs: bdfs, nodes: nodes(h, bdfs), out: map[string][]model.User{}}
	c.proxmox()
	c.libvirt()
	return c.out
}

// Defined lists the guests of the host, whatever they use.
func Defined(h host.Host) Roster {
	r := Roster{}
	for _, f := range []struct{ kind, dir, key string }{{"vm", "/etc/pve/qemu-server", "name"}, {"container", "/etc/pve/lxc", "hostname"}} {
		for _, p := range host.Glob(h, f.dir, "*.conf") {
			r.add(f.kind, field(h, p, f.key), strings.TrimSuffix(path.Base(p), ".conf"))
		}
	}
	for _, d := range Domains(h) {
		r.add("vm", d.Name, d.ID)
	}
	return r
}

type conf struct {
	h     host.Host
	bdfs  []string
	nodes map[string]*node
	out   map[string][]model.User
	// mappings of Proxmox's data center, read when some VM uses one.
	mappings map[string][]string
}

// add gives a device to a guest once.
func (c *conf) add(u model.User, bdfs ...string) {
	u.Via = "config"
	for _, b := range bdfs {
		if !slices.ContainsFunc(c.out[b], func(o model.User) bool { return same(o, u) }) {
			c.out[b] = append(c.out[b], u)
		}
	}
}

var address = regexp.MustCompile(`^(?:([0-9a-f]{4}):)?([0-9a-f]{2}:[0-9a-f]{2})(?:\.([0-7]))?$`)

// match finds our devices for an address as people write them. Without a
// function it means all of them: "03:00" takes the card and its first 7 VFs.
func (c *conf) match(id string) []string {
	m := address.FindStringSubmatch(strings.ToLower(strings.TrimSpace(id)))
	if m == nil {
		return nil
	}
	if m[1] == "" {
		m[1] = "0000"
	}
	want := m[1] + ":" + m[2] + "." + m[3]
	var out []string
	for _, b := range c.bdfs {
		if b == want || m[3] == "" && strings.HasPrefix(b, want) {
			out = append(out, b)
		}
	}
	return out
}

// current reads the "key: value" lines of a Proxmox configuration, up to the
// first section: what follows are snapshots and pending changes.
func current(h host.Host, p string) [][2]string {
	s, err := host.ReadString(h, p)
	if err != nil {
		return nil
	}
	var out [][2]string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "[") {
			break
		}
		// Raw LXC options may also use "=".
		if i := strings.IndexAny(l, ":="); i > 0 && l[0] != '#' {
			out = append(out, [2]string{strings.TrimSpace(l[:i]), strings.TrimSpace(l[i+1:])})
		}
	}
	return out
}

func (c *conf) proxmox() {
	for _, p := range host.Glob(c.h, "/etc/pve/qemu-server", "*.conf") {
		u := model.User{Kind: "vm", ID: strings.TrimSuffix(path.Base(p), ".conf")}
		var devs []string
		for _, kv := range current(c.h, p) {
			if kv[0] == "name" {
				u.Name = kv[1]
			} else if strings.HasPrefix(kv[0], "hostpci") {
				devs = append(devs, c.hostpci(kv[1])...)
			}
		}
		c.add(u, devs...)
	}
	for _, p := range host.Glob(c.h, "/etc/pve/lxc", "*.conf") {
		u := model.User{Kind: "container", ID: strings.TrimSuffix(path.Base(p), ".conf")}
		var devs []string
		for _, kv := range current(c.h, p) {
			switch {
			case kv[0] == "hostname":
				u.Name = kv[1]
			case strings.HasPrefix(kv[0], "dev"), kv[0] == "lxc.mount.entry":
				devs = append(devs, c.dri(kv[1])...)
			}
		}
		c.add(u, devs...)
	}
}

// hostpci reads "[host=]03:00.1[;03:00.2...],pcie=1" or "mapping=name,pcie=1".
func (c *conf) hostpci(v string) []string {
	var ids []string
	for i, o := range strings.Split(v, ",") {
		k, val, named := strings.Cut(o, "=")
		switch {
		case !named && i == 0:
			ids = append(ids, strings.Split(o, ";")...)
		case k == "host":
			ids = append(ids, strings.Split(val, ";")...)
		case k == "mapping":
			ids = append(ids, c.mapping(val)...)
		}
	}
	var out []string
	for _, id := range ids {
		out = append(out, c.match(id)...)
	}
	return out
}

// mapping resolves a name of the data center to the addresses it has here. With
// several, Proxmox gives the VM a free one: any of them may be taken.
func (c *conf) mapping(name string) []string {
	if c.mappings != nil {
		return c.mappings[name]
	}
	c.mappings = map[string][]string{}
	here := host.LinkBase(c.h, "/etc/pve/local")
	if here == "" {
		here, _ = host.ReadString(c.h, "/etc/hostname")
	}
	s, _ := host.ReadString(c.h, "/etc/pve/mapping/pci.cfg")
	var section string
	for l := range strings.Lines(s) {
		if l[0] != ' ' && l[0] != '\t' {
			section = strings.TrimSpace(l)
			continue
		}
		v, ok := strings.CutPrefix(strings.TrimSpace(l), "map ")
		if !ok {
			continue
		}
		node, paths := here, ""
		for _, o := range strings.Split(v, ",") {
			switch k, val, _ := strings.Cut(o, "="); k {
			case "node":
				node = val
			case "path":
				paths = val
			}
		}
		if node == here && paths != "" {
			c.mappings[section] = append(c.mappings[section], strings.Split(paths, ";")...)
		}
	}
	return c.mappings[name]
}

var byPath = regexp.MustCompile(`^/dev/dri/by-path/pci-([0-9a-f:.]+)-(?:card|render)$`)

// dri finds the device behind the graphics node given to a container. The whole
// directory counts as the card alone: the VFs come along without being asked for.
func (c *conf) dri(v string) []string {
	var src string
	for i, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if p, ok := strings.CutPrefix(part, "path="); ok {
			src = p
			break
		}
		if i == 0 && !strings.Contains(part, "=") {
			src = part
		}
	}
	src, _, _ = strings.Cut(src, " ")
	if src == "" {
		return nil
	}
	if m := byPath.FindStringSubmatch(src); m != nil {
		return c.match(m[1])
	}
	var out []string
	whole := strings.TrimSuffix(src, "/") == "/dev/dri"
	for p, n := range c.nodes {
		if n.via == "dri" && (p == src || whole && !pci.IsVF(c.h, n.bdfs[0])) {
			out = append(out, n.bdfs...)
		}
	}
	return out
}

// libvirt covers virt-manager, Cockpit, Unraid and TrueNAS.
func (c *conf) libvirt() {
	for _, d := range Domains(c.h) {
		for _, a := range d.PCI {
			c.add(model.User{Kind: "vm", ID: d.ID, Name: d.Name}, c.match(a)...)
		}
	}
}

// Expected lists, by address, the guests whose configuration names it, whether or not
// there is anything there now.
func Expected(h host.Host, addrs []string) map[string][]model.User {
	out := configured(h, addrs)
	var all []*model.User
	for _, us := range out {
		for i := range us {
			all = append(all, &us[i])
		}
	}
	if len(all) > 0 {
		distinct(all, Defined(h))
	}
	return out
}

// Guest is a virtual machine or a container that the host knows.
type Guest struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Names lists the guests of the host in order, to offer them where one has to be named.
func Names(h host.Host) []Guest {
	out := []Guest{}
	for k := range Defined(h) {
		if kind, name, _ := strings.Cut(k, "/"); name != "" {
			out = append(out, Guest{kind, name})
		}
	}
	slices.SortFunc(out, func(a, b Guest) int { return strings.Compare(b.Kind+a.Name, a.Kind+b.Name) })
	return out
}
