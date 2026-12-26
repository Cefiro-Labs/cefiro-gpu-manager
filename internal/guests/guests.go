// Package guests finds out who uses the cards and their VFs: virtual machines,
// containers and host processes, running or merely configured.
package guests

import (
	"cefiro-gpu-manager/internal/i18n"
	"cmp"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// Fill sets Users of every card and every VF. It never fails: what cannot be
// read is left out.
func Fill(h host.Host, gpus []*model.GPU) { fill(h, gpus, false) }

// FillExact is Fill as strict as Open, for what is decided with it.
func FillExact(h host.Host, gpus []*model.GPU) { fill(h, gpus, true) }

func fill(h host.Host, gpus []*model.GPU, exact bool) {
	var bdfs []string
	for _, g := range gpus {
		if bdfs = append(bdfs, g.BDF); g.Audio != "" {
			bdfs = append(bdfs, g.Audio)
		}
		for _, v := range g.VFs {
			bdfs = append(bdfs, v.BDF)
		}
	}
	open, _ := scan(h, bdfs, exact)
	conf, ids := configured(h, bdfs), Defined(h)
	var all []*model.User
	users := func(bdf string) []model.User {
		us := Merge(open[bdf], conf[bdf])
		for i := range us {
			all = append(all, &us[i])
		}
		return us
	}
	for _, g := range gpus {
		g.Users = users(g.BDF)
		if g.Audio != "" {
			g.Sound = users(g.Audio)
		}
		for _, v := range g.VFs {
			v.Users = users(v.BDF)
		}
	}
	distinct(all, ids)
}

// Roster is every guest by its kind and name, with the ids that go by that name.
type Roster map[string]map[string]bool

func (r Roster) add(kind, name, id string) {
	k := kind + "/" + name
	if r[k] == nil {
		r[k] = map[string]bool{}
	}
	r[k][id] = true
}

// Twins tells whether several guests of this kind go by a name.
func (r Roster) Twins(kind, name string) bool { return name != "" && len(r[kind+"/"+name]) > 1 }

// distinct adds the hypervisor's number to the guests that share their name with
// another one, even if that one has nothing to do with the cards: so each is called
// the same everywhere. Nobody else needs it: people know their machines by name.
func distinct(us []*model.User, all Roster) {
	for _, u := range us {
		if u.Kind != "process" {
			all.add(u.Kind, u.Name, u.ID)
		}
	}
	for _, u := range slices.DeleteFunc(us, func(u *model.User) bool { return !all.Twins(u.Kind, u.Name) }) {
		u.Name += " (" + u.ID + ")"
	}
}

// Holders re-reads who has a device open right now (vfio group or cdev, DRM
// nodes, MEI). Plans call it again right before touching the device.
func Holders(h host.Host, bdf string) []model.User { return Open(h, bdf)[bdf] }

// Open is Holders for several devices, in a single pass over the processes.
//
// It is stricter than Fill: a container may see /dev/dri/renderD129 under the
// name renderD128, so the real device is asked to the driver. That may wake the
// GPU, which is why Fill settles for the name.
func Open(h host.Host, bdfs ...string) map[string][]model.User {
	out, _ := CheckedOpen(h, bdfs...)
	return out
}

// CheckedOpen distinguishes an idle device from an incomplete process list.
// Callers about to change the host must check the error.
func CheckedOpen(h host.Host, bdfs ...string) (map[string][]model.User, error) {
	out, err := scan(h, bdfs, true)
	var all []*model.User
	for _, us := range out {
		for i := range us {
			all = append(all, &us[i])
		}
	}
	if len(all) > 0 {
		distinct(all, Defined(h))
	}
	return out, err
}

// Merge joins who has a device open with who is configured to use it. A guest in
// both lists appears once, as running.
func Merge(open, conf []model.User) []model.User {
	out := append([]model.User{}, open...)
	for _, u := range conf {
		if i := slices.IndexFunc(out, func(o model.User) bool { return same(o, u) }); i < 0 {
			out = append(out, u)
		} else if u.Name != "" {
			out[i].Name = u.Name // the one its owner gave it
		}
	}
	slices.SortStableFunc(out, func(a, b model.User) int {
		if a.Running != b.Running {
			if a.Running {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(len(a.ID), len(b.ID)), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind))
	})
	return out
}

func same(a, b model.User) bool { return a.Kind == b.Kind && a.ID == b.ID }

// node is a device file and the devices reached through it: a vfio group may
// hold several.
type node struct {
	via  string
	bdfs []string
}

func nodes(h host.Host, bdfs []string) map[string]*node {
	out := map[string]*node{}
	add := func(p, via, bdf string) {
		if out[p] == nil {
			out[p] = &node{via: via}
		}
		out[p].bdfs = append(out[p].bdfs, bdf)
	}
	for _, b := range bdfs {
		// The group only speaks for the devices vfio has: a card that shares it with
		// its VFs stays with xe.
		if strings.Contains(pci.Driver(h, b), "vfio") {
			if g := pci.Group(h, b); g != "" {
				add("/dev/vfio/"+g, "vfio", b)
			}
			cdevs, _ := h.ReadDir(pci.Dev(b, "vfio-dev"))
			for _, c := range cdevs {
				add("/dev/vfio/devices/"+c, "vfio", b)
			}
		}
		drm, _ := h.ReadDir(pci.Dev(b, "drm"))
		for _, n := range drm {
			if strings.HasPrefix(n, "card") || strings.HasPrefix(n, "renderD") {
				add("/dev/dri/"+n, "dri", b)
			}
		}
		if !pci.IsVF(h, b) {
			if m := pci.MEI(h, b); m != "" {
				add(m, "mei", b)
			}
		}
	}
	return out
}

// scan looks for the devices among the open files of every process.
func scan(h host.Host, bdfs []string, exact bool) (map[string][]model.User, error) {
	out := make(map[string][]model.User, len(bdfs))
	for _, b := range bdfs {
		out[b] = []model.User{}
	}
	starting(h, out)
	nodes := nodes(h, bdfs)
	incomplete := h.Info().Problem != ""
	if len(nodes) == 0 && !incomplete {
		return out, nil
	}
	self := ""
	if !h.Info().Simulated {
		self = strconv.Itoa(os.Getpid())
	}
	pids, err := h.ReadDir("/proc")
	incomplete = incomplete || err != nil || len(pids) == 0
	for _, pid := range pids {
		if pid[0] < '1' || pid[0] > '9' || pid == self {
			continue
		}
		dir := "/proc/" + pid
		fds, err := h.ReadDir(dir + "/fd")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			incomplete = true
		}
		var who *model.User
		for _, fd := range fds {
			t, err := h.Readlink(dir + "/fd/" + fd)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				incomplete = true
			}
			if err != nil || !strings.HasPrefix(t, "/dev/") {
				continue
			}
			t = strings.TrimSuffix(t, " (deleted)")
			n := nodes[t]
			if exact && strings.HasPrefix(t, "/dev/dri/") {
				if b := drmDevice(h, dir+"/fdinfo/"+fd); b != "" {
					n = &node{"dri", []string{b}}
				}
			}
			if n == nil {
				continue
			}
			if who == nil {
				u := identify(h, pid)
				who = &u
			}
			for _, b := range n.bdfs {
				us, ours := out[b]
				if ours && !slices.ContainsFunc(us, func(o model.User) bool { return same(o, *who) }) {
					u := *who
					u.Via = n.via
					out[b] = append(us, u)
				}
			}
		}
	}
	if incomplete {
		return out, i18n.Err("No se puede comprobar qué procesos del host están usando la tarjeta.", "Cannot check which host processes are using the card.")
	}
	return out, nil
}

// drmDevice reads the PCI address behind an open DRM file.
func drmDevice(h host.Host, fdinfo string) string {
	s, _ := host.ReadString(h, fdinfo)
	for l := range strings.Lines(s) {
		if v, ok := strings.CutPrefix(l, "drm-pdev:"); ok {
			if v = strings.TrimSpace(v); pci.IsBDF(v) {
				return v
			}
		}
	}
	return ""
}
