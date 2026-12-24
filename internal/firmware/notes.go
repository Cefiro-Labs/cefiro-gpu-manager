package firmware

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// note is what must be remembered of a card even if this process dies halfway.
type note struct {
	Card string `json:"card"` // its identity: another card at that address starts afresh
	// Tried are the writes that were started and whose outcome nobody has seen yet.
	Tried []try `json:"tried,omitempty"`
	// Data is the FWDATA version the card gave last, and VFs what it showed on the PCI
	// bus then. Since is the boot in which that version turned up without the VFs
	// changing, or was first seen with VFs that are not its own: until it ends, the bus
	// may still show the previous FWDATA.
	Data  string `json:"data,omitempty"`
	VFs   int    `json:"vfs"`
	Since string `json:"since,omitempty"`
	// Found is the boot in which that version was seen for the first time or, with Ours, in
	// which we wrote it.
	Found string `json:"found,omitempty"`
	Ours  bool   `json:"ours,omitempty"`
	// Noticed is when a change made by others was first told.
	Noticed time.Time `json:"noticed,omitzero"`
	// Last is what the card had the last time it answered, with the VFs of its FWDATA
	// even if they are not in force yet, or -1. The configuration keeps an older one for
	// days, to tell what has changed since.
	Last *config.Seen `json:"last,omitempty"`
}

// try is a write: enough to recognise it when the card answers again.
type try struct {
	Component model.Component `json:"component"`
	SHA256    string          `json:"sha256"`
	Version   string          `json:"version"`
	Build     int             `json:"build,omitempty"` // OPROM only
	VFs       int             `json:"vfs,omitempty"`   // FWDATA only
	BootID    string          `json:"bootId"`
	At        time.Time       `json:"at"`
}

func (m *Manager) attempt(it *item) try {
	t := try{Component: it.img.Component, SHA256: it.img.SHA256, Version: it.img.Version, BootID: m.bootID(), At: time.Now()}
	switch t.Component {
	case model.FWData:
		t.VFs = it.info.VFs
	case model.OpromCode, model.OpromData:
		t.Build = it.info.Build
	}
	return t
}

// took tells whether what the card reports is what was written. The FITB flag still
// set after a write is how igsc's own source tells that a new FWDATA did not take.
func (t try) took(v version) bool {
	return v.String() == t.Version && v.Build == t.Build && !v.FITB
}

func (n *note) drop(c model.Component) {
	n.Tried = slices.DeleteFunc(n.Tried, func(t try) bool { return t.Component == c })
}

func (m *Manager) notesPath() string { return filepath.Join(m.dir, "notes.json") }

func (m *Manager) loadNotes() {
	if b, err := os.ReadFile(m.notesPath()); err == nil {
		_ = json.Unmarshal(b, &m.notes)
	}
	if m.notes == nil {
		m.notes = map[string]note{}
	}
}

// jot changes the note of a card and saves it. Nothing changes on error.
func (m *Manager) jot(g *model.GPU, f func(*note)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.noted(g)
	n := old
	n.Tried = slices.Clone(old.Tried)
	if f(&n); reflect.DeepEqual(n, old) {
		return nil
	}
	m.notes[g.BDF] = n
	b, err := json.MarshalIndent(m.notes, "", "  ")
	if err == nil {
		err = WriteFile(m.notesPath(), b)
	}
	if err != nil {
		m.notes[g.BDF] = old
	}
	return err
}

// noted is called with the lock held.
func (m *Manager) noted(g *model.GPU) note {
	if n := m.notes[g.BDF]; n.Card == identity(g) {
		return n
	}
	return note{Card: identity(g)}
}

func (m *Manager) tried(g *model.GPU) []try {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.noted(g).Tried
}

// settle closes the writes whose outcome was not seen at the time, once the card
// answers. saved is brought up to date even if it cannot be kept on disk.
func (m *Manager) settle(g *model.GPU, saved *config.Card, r *reading) {
	for _, t := range m.tried(g) {
		switch v := r.version(t.Component); {
		case v == nil || r.at.Before(t.At): // still silent, or a reading from before
		case t.took(*v):
			t.note(saved, *v)
			_ = m.record(g, t, *v)
		default:
			_ = m.jot(g, func(n *note) { n.drop(t.Component) })
		}
	}
}

// record notes down each part as soon as it is written, so that what was done
// before a failure, or before this process dies, is not forgotten.
func (m *Manager) record(g *model.GPU, t try, v version) error {
	err := m.store.UpdateCard(g, func(c *config.Card) { t.note(c, v) })
	return errors.Join(err, m.jot(g, func(n *note) {
		if err == nil {
			n.drop(t.Component)
		}
		if n.Last != nil {
			s := *n.Last
			s.Parts = slices.Clone(s.Parts)
			t.seen(&s, v)
			n.Last = &s
		}
		if t.Component == model.FWData {
			n.Data, n.Since, n.Found, n.Ours = t.Version, "", t.BootID, true
		}
	}))
}

// note writes down a finished write in the configuration of its card.
func (t try) note(c *config.Card, v version) {
	needs, at := plan.Reboot, t.At.UTC().Truncate(time.Second)
	if t.Component == model.FWCode {
		needs = plan.ColdBoot
	}
	c.Written = slices.DeleteFunc(c.Written, func(w config.Written) bool { return w.Component == t.Component })
	c.Written = append(c.Written, config.Written{Component: t.Component, Version: t.Version, VFs: t.VFs, Needs: string(needs), BootID: t.BootID, At: at})
	if t.Component == model.FWData {
		c.FWDataSHA, c.FWDataVersion = t.SHA256, t.Version
		c.UnlockFWData = false // unlocking is good for one change
	}
	if c.Seen != nil {
		t.seen(c.Seen, v)
	}
}

// seen brings a snapshot up to date with a finished write.
func (t try) seen(s *config.Seen, v version) {
	for i := range s.Parts {
		if s.Parts[i].Component == t.Component {
			s.Parts[i] = model.FWPart{Component: t.Component, Version: v.String(), Raw: v.Raw}
		}
	}
	if t.Component == model.FWData {
		s.TotalVFs = t.VFs
	}
	s.At = t.At.UTC().Truncate(time.Second)
}

// last is what the card had the last time it answered, nil when it never has.
func (m *Manager) last(g *model.GPU, saved *config.Card) *config.Seen {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.noted(g); n.Last != nil {
		return n.Last
	}
	return saved.Seen
}

// remember keeps a complete reading. vfs are the ones its FWDATA offers, -1 when nobody
// knows. Nothing is written while the card stays the same, except for the day.
func (m *Manager) remember(g *model.GPU, r *reading, vfs int) {
	now := &config.Seen{TotalVFs: vfs, Parts: r.list(), At: time.Now().UTC().Truncate(time.Second)}
	if len(now.Parts) != len(order) {
		return
	}
	_ = m.jot(g, func(n *note) {
		if l := n.Last; l == nil || l.TotalVFs != vfs || !slices.Equal(l.Parts, now.Parts) || day(l.At) != day(now.At) {
			n.Last = now
		}
	})
}

// unsettled tells whether the FWDATA is new in this boot, so that the PCI bus may still
// show the VFs of the previous one.
func (m *Manager) unsettled(g *model.GPU) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.noted(g)
	return n.Since != "" && n.Since == m.bootID()
}

// justFound tells whether the FWDATA version was seen for the first time in this boot, on
// a card met now or on one that had another.
func (m *Manager) justFound(g *model.GPU) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.noted(g)
	return n.Found != "" && n.Found == m.bootID() && !n.Ours
}

// shown is how many VFs the PCI bus showed the last time they could be read, -1 when
// nobody knows.
func (m *Manager) shown(g *model.GPU) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cmp.Or(m.noted(g).VFs, -1)
}

// notice tells for how long a change made by others has been told. It is kept on disk
// because there are machines that are turned off every night.
func (m *Manager) notice(g *model.GPU, changed bool, now time.Time) (told time.Duration) {
	_ = m.jot(g, func(n *note) {
		switch {
		case !changed:
			n.Noticed = time.Time{}
		case n.Noticed.IsZero() || n.Noticed.After(now): // the clock may have been wrong
			n.Noticed = now.UTC().Truncate(time.Second)
		}
		told = now.Sub(n.Noticed)
	})
	return told
}

// moved follows the FWDATA version from one look to the next, and tells whether the
// present one turned up in this boot. The card may then be waiting for a restart,
// with the VFs of the previous one still on the PCI bus.
func (m *Manager) moved(g *model.GPU, last *config.Seen, v *version, readable bool) (yes bool) {
	if v == nil {
		return false
	}
	boot, odd := m.bootID(), readable && m.odd(g, v.String())
	_ = m.jot(g, func(n *note) {
		d := seenData(last)
		if n.Data == "" && d != nil {
			n.Data, n.VFs = d.String(), last.TotalVFs
		}
		// Other VFs on the bus mean that it has restarted. That tells nothing about a
		// new version when they are those of the last one we saw: that one may have
		// started, and then somebody wrote this one. Nor when nobody knows which are those.
		restarted := readable && g.HWTotalVFs != n.VFs
		explained := d != nil && d.String() == n.Data && (last.TotalVFs == g.HWTotalVFs || last.TotalVFs < 0)
		changed := n.Data != "" && n.Data != v.String()
		if n.Data == "" || changed {
			n.Found, n.Ours = boot, false
		}
		// Either it has just been found, or it is ours and has had a restart to start in.
		fresh := (n.Found == boot) != n.Ours
		switch {
		case odd && (fresh || restarted):
			n.Since = boot
		case changed && (explained || !restarted):
			n.Since = boot
		case restarted:
			n.Since = ""
		}
		n.Data = v.String()
		if readable {
			n.VFs = g.HWTotalVFs
		}
		yes = n.Since != "" && n.Since == boot
	})
	return yes
}

// odd tells that the VFs on the PCI bus are those of another version, and not the ones of
// the images known by this one. If the version has just been found, or the VFs have just
// changed, somebody has written that FWDATA and has not restarted. If it stays like that
// after a restart, it is an image that nobody knows, unless it is the one we wrote.
//
// None at all also means that, except with 203.31: some cards left the factory with one
// that has no VFs.
func (m *Manager) odd(g *model.GPU, ver string) bool {
	own, others := false, g.HWTotalVFs == 0 && ver != "203.31"
	_, all := m.known(g)
	for _, p := range all {
		if p.Version == ver {
			if p.VFs == g.HWTotalVFs {
				return false
			}
			own = true
		} else if p.VFs == g.HWTotalVFs {
			others = true
		}
	}
	return own && others
}

// seenData is the FWDATA the card had last time, nil when there was no last time.
func seenData(last *config.Seen) *version {
	if last == nil {
		return nil
	}
	for _, p := range last.Parts {
		if p.Component != model.FWData {
			continue
		}
		v, err := parseVersion(p.Component, p.Raw)
		if err != nil {
			v = version{}
			fmt.Sscanf(p.Version, "%d.%d", &v.Major, &v.Minor)
		}
		return &v
	}
	return nil
}
