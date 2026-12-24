package firmware

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
)

//go:embed catalog.json
var catalogJSON []byte

// entry is an image published by Intel. The version does not identify one: two
// B50 images are both 203.37, one with 24 VFs and one with 2, and Intel's
// packages even keep them under the same file name. Only the SHA-256 does.
type entry struct {
	SHA256 string `json:"sha256"`
	// Short stands for SHA256 on an image nobody here has held: it can explain what
	// a card carries, never vouch for a file.
	Short     string          `json:"short"`
	CRC32     string          `json:"crc32"` // the only thing an installer lists of its files
	Component model.Component `json:"component"`
	Board     string          `json:"board"`
	Devices   []string        `json:"devices"`
	Chip      string          `json:"chip"`
	Version   string          `json:"version"`
	Build     string          `json:"build"`
	VFs       int             `json:"vfs"`
	VFBarMiB  int64           `json:"vfBarMib"`
	Temp      [2]int          `json:"temp"`
	Power     [2]float64      `json:"power"`
	ArbSVN    int             `json:"arbSvn"`
	Sources   []string        `json:"sources"`
	// Dates, by source, only for what came out after this version of Cefiro.
	Dates map[string]string `json:"dates,omitempty"`
}

var catalogue = sync.OnceValue(func() []*entry {
	var c []*entry
	if err := json.Unmarshal(catalogJSON, &c); err != nil {
		panic(err) // embedded: a test reads it
	}
	return c
})

func (e *entry) profile() *model.Profile {
	return &model.Profile{
		SHA256: e.SHA256, Version: e.Version, VFs: e.VFs, VFBarMiB: e.VFBarMiB,
		TempMin: e.Temp[0], TempMax: e.Temp[1], PowerMinW: e.Power[0], PowerMaxW: e.Power[1],
		BuildDate: e.Build, Golden: e.VFs == 24, LimitsKnown: true, Exact: true,
	}
}

// lookup finds a published image by its SHA-256.
func (m *Manager) lookup(sha string) *entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lookupLocked(sha)
}

func (m *Manager) lookupLocked(sha string) *entry {
	if e := m.extra[sha]; e != nil {
		return e
	}
	for _, list := range [][]*entry{catalogue(), m.found.Images} {
		if i := slices.IndexFunc(list, func(e *entry) bool { return e.SHA256 == sha }); i >= 0 {
			return list[i]
		}
	}
	return nil
}

// Seed adds made-up images to the library and makes the catalogue recognise them
// while the process lives. The demo mode and the tests use it, because Intel's
// images may not be redistributed.
func (m *Manager) Seed(images ...fwimage.Info) error {
	for _, i := range images {
		data := fwimage.Build(i)
		info, err := fwimage.Parse(data)
		if err != nil {
			return err
		}
		e := entryOf(info)
		e.Sources = []string{"demo"}
		m.mu.Lock()
		m.extra[e.SHA256] = e
		delete(m.items, e.SHA256) // so that it is described again, as known
		m.mu.Unlock()
		if _, err := m.add(fmt.Sprintf("%s_%s.bin", info.Component, strings.ReplaceAll(info.Version, ".", "-")), data); err != nil {
			return err
		}
	}
	return nil
}

// entryOf is what the catalogue would say of an image, except for where it comes from.
func entryOf(i *fwimage.Info) *entry {
	return &entry{
		SHA256: i.SHA256, Component: i.Component, Board: board(i), Chip: i.Chip(), Devices: devices(i),
		Version: i.Version, Build: i.Date, VFs: i.VFs, VFBarMiB: i.VFBarMiB, Temp: [2]int{i.TempMin, i.TempMax},
		Power: [2]float64{i.PowerMin, i.PowerMax}, ArbSVN: i.ArbSVN,
	}
}

func devices(i *fwimage.Info) []string {
	out := []string{}
	for _, d := range i.Devices {
		out = append(out, d.String())
	}
	return out
}

// newest tells whether an image is known and no later one is for that part of a card,
// also among those that are not in the library.
func (m *Manager) newest(g *model.GPU, img *model.Image) bool {
	m.mu.Lock()
	all := slices.Concat(catalogue(), m.found.Images, slices.Collect(maps.Values(m.extra)))
	m.mu.Unlock()
	return img.Known && !slices.ContainsFunc(all, func(e *entry) bool {
		return e.Component == img.Component && older(img.Version, e.Version) && e.fits(g)
	})
}

// fits tells whether an image is for a card.
func (e *entry) fits(g *model.GPU) bool {
	return (e.Chip == "" || e.Chip == g.Chip) && (len(e.Devices) == 0 || slices.Contains(e.Devices, identity(g)))
}

// since is the day an image was first published as the current one, or "": in the
// "recovery" and "golden" folders goes the one before it. Of LVFS alone, if asked.
func (e *entry) since(onLVFS bool) string {
	first := ""
	for _, s := range e.Sources {
		tag, main := strings.CutSuffix(s, " main")
		if d := e.dated(tag); main && d != "" && (first == "" || d < first) && (!onLVFS || strings.HasPrefix(tag, "LVFS ")) {
			first = d
		}
	}
	return first
}

// dated is when a package was offered to everybody.
func (e *entry) dated(tag string) string { return cmp.Or(published[tag], e.Dates[tag]) }

// identity is how images name the board they are signed for.
func identity(g *model.GPU) string {
	return g.Vendor + ":" + g.Device + "/" + g.SubVendor + ":" + g.SubDevice
}

// known is every FWDATA that can be recognised on a card like this one.
func (m *Manager) known(g *model.GPU) (seeded, all []*model.Profile) {
	id := identity(g)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.extra {
		if e.Component == model.FWData && slices.Contains(e.Devices, id) {
			seeded = append(seeded, e.profile())
		}
	}
	for _, e := range slices.Concat(catalogue(), m.found.Images) {
		if e.Component == model.FWData && slices.Contains(e.Devices, id) {
			all = append(all, e.profile())
		}
	}
	for _, it := range m.items {
		if !it.img.Known && it.img.Component == model.FWData && slices.Contains(it.img.Devices, id) {
			all = append(all, it.info.Profile())
		}
	}
	return seeded, append(all, seeded...)
}
