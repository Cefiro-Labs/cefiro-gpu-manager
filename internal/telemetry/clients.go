package telemetry

import (
	"cmp"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

const (
	// scanEvery is how often every process is searched for the card. In between,
	// only those already known are read.
	scanEvery  = 15 * time.Second
	maxHandles = 256
)

// clients follows the host processes that have the card open.
type clients struct {
	nodes   map[string]bool
	handles []handle
	scanned time.Time
	cycles  map[string]cycles // by client id and engine
	last    []model.Client
}

type handle struct {
	pid int
	fd  string
}

type cycles struct{ busy, total float64 }

// fdClasses are the engine names of fdinfo, in the order of classes.
var fdClasses = [len(classes)]string{"rcs", "ccs", "bcs", "vcs", "vecs"}

// scan searches /proc. Only the links that point to this card's nodes are
// followed: reading the fdinfo of another card would wake that one.
func (c *clients) scan(h host.Host, bdf string) {
	nodes := map[string]bool{}
	for _, n := range host.Glob(h, pci.Dev(bdf, "drm"), "*") {
		if b := path.Base(n); strings.HasPrefix(b, "card") || strings.HasPrefix(b, "renderD") {
			nodes["/dev/dri/"+b] = true
		}
	}
	c.nodes = nodes
	c.handles = nil
	pids, _ := h.ReadDir("/proc")
	for _, p := range pids {
		pid, err := strconv.Atoi(p)
		if err != nil {
			continue
		}
		fds, _ := h.ReadDir("/proc/" + p + "/fd")
		for _, fd := range fds {
			if t, err := h.Readlink("/proc/" + p + "/fd/" + fd); err == nil && nodes[t] && len(c.handles) < maxHandles {
				c.handles = append(c.handles, handle{pid, fd})
			}
		}
	}
}

// readClients lists the processes with what they use. A process may hold the
// same client through several descriptors, and share it with its children.
func (r *reader) readClients(s *model.Sample, now time.Time) {
	c := &r.clients
	if c.scanned.IsZero() || now.Sub(c.scanned) >= scanEvery {
		c.scan(r.h, r.bdf)
		c.scanned = now
	}
	seen := map[string]bool{}
	next := map[string]cycles{}
	byPID := map[int]*model.Client{}
	for _, d := range c.handles {
		proc := "/proc/" + strconv.Itoa(d.pid)
		if t, err := r.h.Readlink(proc + "/fd/" + d.fd); err != nil || !c.nodes[t] {
			continue
		}
		b, err := r.h.ReadFile(proc + "/fdinfo/" + d.fd)
		if err != nil {
			continue
		}
		f := fields(string(b))
		id := f["drm-client-id"]
		if f["drm-driver"] != "xe" || f["drm-pdev"] != r.bdf || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		m := byPID[d.pid]
		if m == nil {
			name, _ := host.ReadString(r.h, proc+"/comm")
			m = &model.Client{PID: d.pid, Name: name, Engines: []model.Engine{}}
			byPID[d.pid] = m
		}
		mem, ok := f["drm-resident-vram0"]
		if !ok {
			mem = f["drm-total-vram0"]
		}
		m.VRAM += size(mem)
		for i, e := range fdClasses {
			total, err := strconv.ParseFloat(f["drm-total-cycles-"+e], 64)
			if err != nil {
				continue
			}
			busy, _ := strconv.ParseFloat(f["drm-cycles-"+e], 64)
			key := id + "/" + e
			next[key] = cycles{busy, total}
			old, ok := c.cycles[key]
			if !ok || total <= old.total || busy < old.busy {
				continue
			}
			units, _ := strconv.ParseFloat(f["drm-engine-capacity-"+e], 64)
			pct := 100 * (busy - old.busy) / (total - old.total) / max(1, units)
			k := slices.IndexFunc(m.Engines, func(o model.Engine) bool { return o.Class == classes[i].name })
			if k < 0 {
				m.Engines = append(m.Engines, model.Engine{Class: classes[i].name})
				k = len(m.Engines) - 1
			}
			m.Engines[k].Pct = round1(min(100, m.Engines[k].Pct+pct))
		}
	}
	c.cycles = next
	for _, m := range byPID {
		s.Clients = append(s.Clients, *m)
	}
	slices.SortFunc(s.Clients, func(a, b model.Client) int {
		return cmp.Or(cmp.Compare(b.VRAM, a.VRAM), cmp.Compare(a.PID, b.PID))
	})
	c.last = s.Clients
}

// rest repeats the clients of a card at rest, minus those that have ended.
func (c *clients) rest(h host.Host, s *model.Sample) {
	for _, m := range c.last {
		if !h.Exists("/proc/" + strconv.Itoa(m.PID)) {
			continue
		}
		m.Engines = slices.Clone(m.Engines)
		for i := range m.Engines {
			m.Engines[i].Pct = 0
		}
		s.Clients = append(s.Clients, m)
	}
}

// fields parses the "key: value" lines of an fdinfo file.
func fields(s string) map[string]string {
	out := map[string]string{}
	for l := range strings.Lines(s) {
		if k, v, ok := strings.Cut(l, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// size parses "123 MiB", "123 KiB" or plain bytes.
func size(s string) int64 {
	n, unit, _ := strings.Cut(s, " ")
	v, _ := strconv.ParseInt(n, 10, 64)
	switch unit {
	case "KiB":
		v <<= 10
	case "MiB":
		v <<= 20
	case "GiB":
		v <<= 30
	}
	return v
}
