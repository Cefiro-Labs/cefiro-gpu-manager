package firmware

import (
	"cmp"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// Package is something published after this version of Cefiro, whose origin has been
// checked: LVFS signs the hash of its packages, and Intel its installers.
type Package struct {
	ID    string `json:"id"`   // "lvfs-21.1190", "intel-9400"
	Name  string `json:"name"` // "LVFS 21.1190"
	Tag   string `json:"tag"`  // how its images name where they come from
	URL   string `json:"url"`
	Bytes int64  `json:"bytes"`
	Exact bool   `json:"exact"`
	Date  string `json:"date"` // when it was first offered to everybody
	// SHA256 is of the whole file. Signed is what Intel signs of an installer instead.
	SHA256 string `json:"sha256,omitempty"`
	Signed string `json:"signed,omitempty"`
	// Taken: its images are, or were, in the library.
	Taken bool `json:"taken"`
	// Odd are the files in it that this version of Cefiro does not understand.
	Odd []string `json:"odd,omitempty"`
}

// findings is what has been learned since this version of Cefiro came out. It is only a
// file of the app: a damaged one is as good as none.
type findings struct {
	Packages []*Package `json:"packages"`
	Images   []*entry   `json:"images"`
	// Unwanted are the images that somebody deleted from the library: they are not
	// downloaded again unless they are asked for.
	Unwanted []string `json:"unwanted"`
}

func (m *Manager) findingsPath() string { return filepath.Join(m.dir, "found.json") }

// loadFindings drops what this version of Cefiro has come to know by itself.
func (m *Manager) loadFindings() {
	b, err := os.ReadFile(m.findingsPath())
	if err != nil {
		return
	}
	var f findings
	if err := json.Unmarshal(b, &f); err != nil {
		log.Printf("%s: %v", m.findingsPath(), err)
		return
	}
	f.Packages = slices.DeleteFunc(f.Packages, func(p *Package) bool {
		return p == nil || p.ID == "" || p.Tag == "" || p.SHA256 == "" && p.Signed == "" || slices.ContainsFunc(sources, func(s source) bool { return p.source().same(&s) })
	})
	f.Images = slices.DeleteFunc(f.Images, func(e *entry) bool {
		return e == nil || !isSHA(e.SHA256) || e.Dates == nil || slices.ContainsFunc(catalogue(), func(o *entry) bool { return o.SHA256 == e.SHA256 })
	})
	m.found = f
}

// saveFindings is called with the lock held.
func (m *Manager) saveFindings() error {
	b, err := json.MarshalIndent(m.found, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(m.findingsPath(), b)
}

func (p *Package) source() *source {
	s := &source{Source: model.Source{ID: p.ID, Name: p.Name, Bytes: p.Bytes, Date: p.Date, Late: true, Odd: len(p.Odd)},
		url: p.URL, sum: p.SHA256, signed: p.Signed, exact: p.Exact, tag: p.Tag, taken: p.Taken}
	s.Notes = i18n.T("Ha salido después de esta versión de Cefiro. LVFS, que es de donde lo toma fwupd, lo ofrece con su firma.",
		"It came out after this version of Cefiro. LVFS, which is where fwupd takes it from, offers it with its signature.")
	if s.driver() {
		s.Notes = i18n.T("Driver de Windows que ha salido después de esta versión de Cefiro, firmado por Intel. Trae firmware que Cefiro no conocía, y solo se guarda eso.",
			"A Windows driver that came out after this version of Cefiro, signed by Intel. It has firmware that Cefiro did not know, and only that is kept.")
	}
	return s
}

// same tells whether a published source is this same package.
func (s *source) same(o *source) bool {
	return s.url == o.url || s.sum != "" && s.sum == o.sum || s.signed != "" && s.signed == o.signed
}

// Found adds a package to the ones that can be downloaded, and tells whether it was not
// among them.
func (m *Manager) Found(p Package) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := m.sourcesLocked()
	if slices.ContainsFunc(all, p.source().same) {
		return false, nil
	}
	// The same number with other contents: a corrected one, or two for different cards.
	if slices.ContainsFunc(all, func(s *source) bool { return s.ID == p.ID || s.tag == p.Tag }) {
		mark := "-" + (p.SHA256 + p.Signed)[:6]
		p.ID, p.Name, p.Tag = p.ID+mark, p.Name+mark, p.Tag+mark
	}
	prev := m.found.Packages
	m.found.Packages = append(slices.Clone(prev), &p)
	if err := m.saveFindings(); err != nil {
		m.found.Packages = prev
		return false, err
	}
	return true, nil
}

// sources are all the packages, the fixed ones first.
func (m *Manager) sources() []*source {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sourcesLocked()
}

func (m *Manager) sourcesLocked() []*source {
	out := make([]*source, 0, len(sources)+len(m.found.Packages))
	for i := range sources {
		out = append(out, &sources[i])
	}
	for _, p := range m.found.Packages {
		out = append(out, p.source())
	}
	return out
}

// Knows tells whether an image has been published, as far as Cefiro knows.
func (m *Manager) Knows(sha string) bool { return m.lookup(sha) != nil }

// KnowsCRC tells the same from the little that an installer lists of its files.
func (m *Manager) KnowsCRC(sum uint32) bool {
	text := fmt.Sprintf("%08x", sum)
	return slices.ContainsFunc(m.all(), func(e *entry) bool { return e.CRC32 == text })
}

// KnowsDriver tells whether this version of Cefiro knows what firmware a driver has.
func (m *Manager) KnowsDriver(build string) bool { return published["driver "+build] != "" }

// all is the catalogue and what has been learned since.
func (m *Manager) all() []*entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Concat(catalogue(), m.found.Images)
}

// late tells that an image came out after this version of Cefiro.
func (e *entry) late() bool { return e.Dates != nil }

// ripe tells that an image has been out for a while, or that somebody looked at it before
// putting it in the catalogue.
func (e *entry) ripe(now time.Time) bool {
	d := e.offered()
	return !e.late() || d != "" && d <= day(now.Add(-settled))
}

// plausible are the numbers of VFs of Intel's images. Another one is more likely a
// format that has changed than news.
var plausible = []int{0, 2, 4, 7, 12, 24}

// learn makes the images of a package known, by the names they had in it. It returns the
// files that are not understood.
func (m *Manager) learn(s *source, h *haul) error {
	kind := func(name string) string {
		low := strings.ToLower(name)
		switch {
		case strings.Contains(low, "golden-fwdata/") || strings.Contains(low, "_golden"):
			return "golden"
		case strings.Contains(low, "_recovery"):
			return "recovery"
		}
		return "main"
	}
	odd := slices.Clone(h.odd)
	m.mu.Lock()
	defer m.mu.Unlock()
	prevImages := slices.Clone(m.found.Images)
	prevPackages := slices.Clone(m.found.Packages)
	prevItems := maps.Clone(m.items)
	ok := false
	defer func() {
		if !ok {
			m.found.Images = prevImages
			m.found.Packages = prevPackages
			m.items = prevItems
		}
	}()
	for sha, names := range h.names {
		it := m.items[sha]
		if it == nil || slices.ContainsFunc(catalogue(), func(e *entry) bool { return e.SHA256 == sha }) {
			continue
		}
		if i := it.info; i.Component == model.FWData && !slices.Contains(plausible, i.VFs) {
			odd = append(odd, cleanName(names[0]))
			continue
		}
		var from []string
		for _, n := range names {
			if t := s.tag + " " + kind(n); !slices.Contains(from, t) {
				from = append(from, t)
			}
		}
		i := slices.IndexFunc(m.found.Images, func(e *entry) bool { return e.SHA256 == sha })
		if i < 0 {
			e, err := m.entryOf(it)
			if err != nil {
				return err
			}
			i, m.found.Images = len(m.found.Images), append(m.found.Images, e)
		}
		e := *m.found.Images[i] // others may be reading the old one
		e.Dates = map[string]string{s.tag: s.Date}
		for t, d := range m.found.Images[i].Dates {
			e.Dates[t] = cmp.Or(e.Dates[t], d)
		}
		for _, t := range from {
			if !slices.Contains(e.Sources, t) {
				e.Sources = append(slices.Clone(e.Sources), t)
			}
		}
		m.found.Images[i] = &e
		m.items[sha] = describe(it.info, kept{it.img.File, it.img.AddedAt}, &e)
	}
	for i, p := range m.found.Packages {
		if p.ID == s.ID {
			cp := *p
			slices.Sort(odd)
			cp.Taken, cp.Date, cp.Odd = true, s.Date, slices.Compact(odd)
			m.found.Packages[i] = &cp
		}
	}
	if err := m.saveFindings(); err != nil {
		return err
	}
	ok = true
	return nil
}

// entryOf writes down an image of the library as the catalogue would.
func (m *Manager) entryOf(it *item) (*entry, error) {
	data, err := os.ReadFile(m.imagePath(it.info.SHA256))
	if err != nil {
		return nil, err
	}
	e := entryOf(it.info)
	e.CRC32, e.Dates, e.Sources = fmt.Sprintf("%08x", crc32.ChecksumIEEE(data)), map[string]string{}, []string{}
	return e, nil
}

// Want is a package that somebody with these cards should have at hand, and has not.
type Want struct {
	Source model.Source `json:"source"`
	Why    i18n.Text    `json:"why"`
}

// Wanted lists what is worth downloading before anybody asks: every image that a
// ready-made choice may write on one of the cards, the configuration they have now and the
// one with the most VFs, also when the card has it, because Intel takes files down.
func (m *Manager) Wanted(gpus []*model.GPU, states map[string]*model.FirmwareState, now time.Time) []Want {
	type need struct {
		*entry
		why  int
		gpus []string
	}
	const golden, present, usual = 0, 1, 2
	var needs []*need
	add := func(e *entry, why int, g *model.GPU) {
		if e == nil || e.SHA256 == "" || m.item(e.SHA256) != nil || m.unwanted(e.SHA256) {
			return
		}
		i := slices.IndexFunc(needs, func(n *need) bool { return n.entry == e })
		if i < 0 {
			i, needs = len(needs), append(needs, &need{entry: e, why: why})
		}
		n := needs[i]
		if n.why = min(n.why, why); !slices.Contains(n.gpus, g.Model) {
			n.gpus = append(n.gpus, g.Model)
		}
	}
	all := m.all()
	for _, g := range gpus {
		c := &current{g: g, r: &reading{}, all: all}
		for _, want := range c.choices(now) {
			for _, e := range want {
				why := usual
				if e.Component == model.FWData && e.VFs == 24 {
					why = golden
				}
				add(e, why, g)
			}
		}
		f := states[g.BDF]
		if f == nil {
			continue
		}
		if p := f.Profile; p != nil && p.Exact {
			add(m.lookup(p.SHA256), present, g)
		}
		for _, p := range f.Presets {
			for _, x := range p.Parts {
				if x.Via != nil {
					add(c.last(model.FWData, func(e *entry) bool { return e.Version == x.Via.Version && e.VFs == x.Via.VFs }), usual, g)
				}
			}
		}
	}
	// What a light package has should not wait for a driver of 800 MB that has it too.
	var light, heavy []*need
	for _, n := range needs {
		if s := m.lightest(func(s *source) bool { return s.has(n.entry) }); s != nil && s.Bytes <= maxCab {
			light = append(light, n)
		} else if s != nil {
			heavy = append(heavy, n)
		}
	}
	out := []Want{}
	for _, group := range [][]*need{light, heavy} {
		var images []*entry
		for _, n := range group {
			images = append(images, n.entry)
		}
		for _, s := range m.packages(images) {
			why, names := usual, []string{}
			for _, n := range group {
				if slices.ContainsFunc(m.sources(), func(o *source) bool { return o.ID == s.ID && o.has(n.entry) }) {
					why, names = min(why, n.why), append(names, n.gpus...)
				}
			}
			slices.Sort(names)
			names = slices.Compact(names)
			w := Want{Source: s}
			switch who := i18n.T(i18n.And(names, " y "), i18n.And(names, " and ")); why {
			case golden:
				w.Why = i18n.T("Trae la configuración golden, la de 24 particiones, para "+who.ES+". Intel retira archivos de vez en cuando, y así la tienes",
					"It has the golden configuration, the one with 24 partitions, for "+who.EN+". Intel takes files down now and then, and this way you have it")
			case present:
				w.Why = i18n.T("Trae la configuración que lleva ahora "+who.ES+", para poder volver a ella", "It has the configuration that "+who.EN+" has now, to be able to go back to it")
			default:
				w.Why = i18n.T("Trae firmware para "+who.ES, "It has firmware for "+who.EN)
			}
			out = append(out, w)
		}
	}
	for _, s := range m.sources() {
		if s.Late && !s.taken && !slices.ContainsFunc(out, func(w Want) bool { return w.Source.ID == s.ID }) {
			out = append(out, Want{m.source(s), i18n.T("Ha salido después de esta versión de Cefiro. Al descargarlo se sabrá si trae algo para tus tarjetas", "It came out after this version of Cefiro. Downloading it will tell whether it has something for your cards")})
		}
	}
	return out
}

func (m *Manager) unwanted(sha string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.found.Unwanted, sha)
}

// want notes down, with the lock held, whether an image is to be downloaded by itself if
// it is missing.
func (m *Manager) want(sha string, yes bool) error {
	prev := m.found.Unwanted
	i := slices.Index(prev, sha)
	switch {
	case yes && i >= 0:
		m.found.Unwanted = slices.Delete(slices.Clone(prev), i, i+1)
	case !yes && i < 0:
		m.found.Unwanted = append(slices.Clone(prev), sha)
	default:
		return nil
	}
	if err := m.saveFindings(); err != nil {
		m.found.Unwanted = prev
		return err
	}
	return nil
}
