package firmware

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// reading is what igsc told about a card.
type reading struct {
	mei    string
	tool   string
	parts  map[model.Component]version
	minArb int
	label  string
	busy   bool // it is being written, or restarting after that: what is here is from before
	at     time.Time
	why    i18n.Text // what prevented reading it, or part of it
}

func (r *reading) list() []model.FWPart {
	out := []model.FWPart{}
	for _, c := range order {
		if v, ok := r.parts[c]; ok {
			out = append(out, model.FWPart{Component: c, Version: v.String(), Raw: v.Raw})
		}
	}
	return out
}

func (r *reading) version(c model.Component) *version {
	if v, ok := r.parts[c]; ok {
		return &v
	}
	return nil
}

// fresh: the readings are kept because asking wakes the card. A day is enough to
// notice what others may have written; a failure is worth another try soon. And with
// something waiting for the restart a few minutes count: people are told to restart, and
// if somebody else writes in between that may no longer be right.
func (r *reading) fresh(mei string, waits bool) bool {
	max := 24 * time.Hour
	if waits {
		max = 5 * time.Minute
	}
	if len(r.parts) < len(order) {
		max = 30 * time.Second
	}
	return r.mei == mei && time.Since(r.at) < max
}

// read asks the card for its versions, or explains why it cannot.
func (m *Manager) read(ctx context.Context, g *model.GPU, refresh bool) *reading {
	s := m.session(g.BDF)
	busy := func(why i18n.Text) *reading {
		r := reading{at: time.Now()}
		if last := s.last.Load(); last != nil {
			r = *last
		}
		r.busy, r.why = true, why
		return &r
	}
	writing := i18n.T("Se está escribiendo su firmware ahora mismo. No apagues ni reinicies el equipo.", "Its firmware is being written right now. Do not turn off or restart the machine.")
	if s.flashing.Load() {
		return busy(writing)
	}
	r := &reading{mei: g.MEI, at: time.Now(), parts: map[model.Component]version{}}
	if r.why = noChannel(g); !r.why.Empty() {
		return r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flashing.Load() {
		return busy(writing)
	}
	if m.otherWrite(g.MEI) { // also when the versions need not be asked again
		s.alone.Store(false)
		s.wrote = time.Now()
		if last := s.last.Load(); last != nil { // to be shown, but not to be believed later
			old := *last
			old.mei = ""
			s.last.Store(&old)
		}
		return busy(writing)
	}
	waits := slices.ContainsFunc(m.store.Card(g).Written, func(w config.Written) bool { return w.BootID == m.bootID() })
	if last := s.last.Load(); last != nil && !refresh && last.fresh(g.MEI, waits) {
		return last
	}
	if r.tool, r.why = m.toolVersion(ctx, g.Chip); r.why.Empty() {
		patience := min(m.patience, 3*m.pause)
		for _, c := range order {
			v, err := m.query(ctx, g.MEI, c, patience)
			if err != nil {
				patience = 0
				if r.why.Empty() {
					r.why = i18n.F("La tarjeta no contesta sobre su %[1]s: %[2]v.", "The card does not answer about its %[1]s: %[2]v.", title(c), err)
				}
				continue
			}
			r.parts[c] = v
		}
		if len(r.parts) > 0 {
			out, err := host.Output(ctx, m.h, host.Cmd{Name: "igsc", Args: []string{"arbsvn", "get-min-allowed-svn", "--device", g.MEI}, Safe: true, Timeout: 2 * time.Minute})
			if n := num(reMinArb, out); err == nil && n != notAvailable {
				r.minArb = n
			}
			if out, err := host.Output(ctx, m.h, host.Cmd{Name: "igsc", Args: []string{"oem", "version", "--device", g.MEI}, Safe: true, Timeout: 2 * time.Minute}); err == nil {
				r.label = parseLabel(out)
			}
		}
	}
	if len(r.parts) == 0 && r.tool != "" && g.Survivability == "" && time.Since(s.wrote) < m.patience { // in rescue mode it never answers
		return busy(i18n.T("Acaban de escribir su firmware y la tarjeta se está reiniciando por dentro: todavía no contesta. No apagues ni reinicies el equipo.", "Its firmware has just been written and the card is restarting inside: it does not answer yet. Do not turn off or restart the machine."))
	}
	if ctx.Err() == nil {
		s.last.Store(r)
	}
	return r
}

// noChannel explains why igsc cannot reach a card.
func noChannel(g *model.GPU) i18n.Text {
	switch {
	case g.Driver == "vfio-pci" || g.Driver == "xe-vfio-pci":
		return i18n.T(
			"La tarjeta está reservada para una VM (driver vfio-pci) y así el host no puede leer ni escribir su firmware. Elige «Entera en el host» o «Repartida para varias VM» en la página Arranque, reinicia y vuelve aquí.",
			"The card is reserved for a VM (vfio-pci driver), so the host can neither read nor write its firmware. Choose \"Whole on the host\" or \"Split for several VMs\" on the Boot page, restart and come back.")
	case g.Driver != "xe":
		return i18n.T(
			"Ningún driver lleva la tarjeta, y el firmware se lee a través de xe. Elige «Entera en el host» o «Repartida para varias VM» en la página Arranque y reinicia.",
			"No driver runs the card, and the firmware is reached through xe. Choose \"Whole on the host\" or \"Split for several VMs\" on the Boot page and restart.")
	case g.MEI == "":
		return i18n.T(
			"El driver xe lleva la tarjeta, pero falta su canal de firmware (/dev/mei). Suele ser que el módulo mei_gsc del kernel no está cargado: prueba «modprobe mei_gsc».",
			"The xe driver runs the card, but its firmware channel (/dev/mei) is missing. Usually the kernel module mei_gsc is not loaded: try \"modprobe mei_gsc\".")
	}
	return i18n.Text{}
}

func (m *Manager) bootID() string {
	return host.BootID(m.h)
}

// State reads what a card runs and evaluates every image of the library against
// it. The versions are cached, because reading them wakes the card; refresh
// reads them again.
//
// Reason may come with Available too: then it is something worth knowing, such as
// a firmware change made by somebody else, for the page and the diagnostics.
func (m *Manager) State(ctx context.Context, g *model.GPU, refresh bool) *model.FirmwareState {
	st, _ := m.inspect(ctx, g, refresh)
	return st
}

// answer is a reading that somebody may stop waiting for.
type answer struct {
	done chan struct{}
	st   *model.FirmwareState
}

// Within is State for whoever is about to plan something with the cards, from readings no
// older than age. A card that hangs must not hold back what has little to do with it: for
// those that take longer than wait it is what was known of them, marked as unread. Their
// reading goes on, for whoever asks next.
func (m *Manager) Within(ctx context.Context, gpus []*model.GPU, age, wait time.Duration) map[string]*model.FirmwareState {
	all := map[string]*answer{}
	for _, g := range gpus {
		s := m.session(g.BDF)
		m.mu.Lock()
		a := s.asked
		if a == nil {
			a = &answer{done: make(chan struct{})}
			s.asked = a
			go func() {
				ctx := context.WithoutCancel(ctx)
				if last := s.last.Load(); last != nil && time.Since(last.at) > age {
					m.read(ctx, g, true)
				}
				a.st = m.State(ctx, g, false)
				m.mu.Lock()
				s.asked = nil
				m.mu.Unlock()
				close(a.done)
			}()
		}
		m.mu.Unlock()
		all[g.BDF] = a
	}
	out := map[string]*model.FirmwareState{}
	late, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for _, g := range gpus {
		a := all[g.BDF]
		select {
		case <-a.done:
		case <-late.Done():
		}
		select {
		case <-a.done:
			out[g.BDF] = a.st
		default:
			out[g.BDF] = m.recall(context.WithoutCancel(ctx), g)
		}
	}
	return out
}

// StillCurrent validates a planning snapshot without waking a sleeping card.
func (m *Manager) StillCurrent(g *model.GPU, st *model.FirmwareState) func() bool {
	session := m.session(g.BDF)
	base := session.last.Load()
	saved := m.store.Card(g)
	return func() bool {
		latest := session.last.Load()
		if latest != base && (latest == nil || base == nil || latest.busy != base.busy || !slices.Equal(latest.list(), base.list())) {
			return false
		}
		if latest != nil && len(latest.parts) > 0 && !st.Unread && !slices.Equal(latest.list(), st.Parts) {
			return false
		}
		c := m.store.Card(g)
		return c.FWDataSHA == saved.FWDataSHA && slices.Equal(c.Written, saved.Written)
	}
}

// recall is State from the last reading, without asking the card.
func (m *Manager) recall(ctx context.Context, g *model.GPU) *model.FirmwareState {
	r := m.session(g.BDF).last.Load()
	if r == nil {
		r = &reading{mei: g.MEI, at: time.Now(), parts: map[model.Component]version{}}
	}
	st, _ := m.evaluate(ctx, g, r, false)
	st.Unread = true
	return st
}

func (m *Manager) inspect(ctx context.Context, g *model.GPU, refresh bool) (*model.FirmwareState, *current) {
	return m.evaluate(ctx, g, m.read(ctx, g, refresh), refresh)
}

func (m *Manager) evaluate(ctx context.Context, g *model.GPU, r *reading, refresh bool) (*model.FirmwareState, *current) {
	saved := m.store.Card(g)
	m.settle(g, saved, r)
	last := m.last(g, saved)
	st := &model.FirmwareState{
		BDF: g.BDF, Writing: r.busy, IGSC: r.tool, Label: r.label, Parts: r.list(), MinArbSVN: r.minArb, Protected: !saved.UnlockFWData, ReadAt: r.at,
		ColdBootPending: []model.Component{}, RestartPending: []model.Component{}, Candidates: []model.Candidate{}, Presets: []model.FWPreset{}, HasBackup: m.copies(g) > 0,
		Fwupd: m.fwupdState(ctx, g, refresh),
	}
	st.Unread = noChannel(g).Empty() && !r.busy && r.tool != "" && r.version(model.FWData) == nil
	st.Available = noChannel(g).Empty() && !r.busy && r.tool != "" && (len(r.parts) > 0 || g.Survivability != "")
	var say []i18n.Text
	if !r.why.Empty() {
		say = append(say, r.why)
	}

	pending, unsure := m.waiting(g, saved, r)
	for _, w := range pending {
		if w.Needs == string(plan.ColdBoot) {
			st.ColdBootPending = append(st.ColdBootPending, w.Component)
		} else {
			st.RestartPending = append(st.RestartPending, w.Component)
		}
	}
	data, readable := r.version(model.FWData), m.readable(g)
	waits, moved := false, false
	if !r.busy { // otherwise the version is the one from before
		waits, moved = slices.Contains(st.RestartPending, model.FWData), m.moved(g, last, data, readable)
	}
	count := readable && !waits && !m.unsettled(g)
	fwdata := data
	if data == nil && !r.busy && last != nil && !replaced(g, last, count) {
		// The card says nothing, as when it is in a VM: it is taken to have what it had.
		fwdata, moved = seenData(last), m.unsettled(g)
	}
	profile, swapped := m.identify(g, saved, last, fwdata, waits, moved)
	if swapped && !waits {
		st.RestartPending = append(st.RestartPending, model.FWData)
	}
	st.Profile, st.RestartFirst = profile, swapped && !profile.Exact
	if data != nil {
		st.DataArbSVN = data.ArbSVN
	}
	if was := seenData(saved.Seen); was != nil && was.ArbSVN > 0 && fwdata != nil {
		st.NoReturn = fwdata.ArbSVN > was.ArbSVN
	}
	if g.Survivability != "" {
		say = append(say, i18n.T(
			"La tarjeta ha arrancado en modo de rescate: no ha podido con su firmware. Apaga primero, corta la corriente 30 segundos y enciende. Si sigue igual, en este modo acepta un FW code más nuevo que el que dice llevar; el mismo no, porque igsc no lo escribe otra vez y Cefiro no lo fuerza. Si ya llevas el último, elige esa imagen y verás qué otra salida hay.",
			"The card started in rescue mode: it could not run its firmware. First shut down, cut the power for 30 seconds and turn it on. If nothing changes, in this mode it takes an FW code newer than the one it says it has; not the same one, because igsc does not write it again and Cefiro does not force it. If you already have the latest, choose that image to see what other way out there is."))
	}
	if n := g.HWTotalVFs; swapped && readable && profile.VFs >= 0 && profile.VFs < n {
		say = append(say, i18n.F(
			"Al reiniciar, la tarjeta pasará de ofrecer %[1]d particiones a ofrecer %[2]d: tiene escrita la FWDATA %[3]s, y no ha sido Cefiro.",
			"After a restart the card will go from offering %[1]d partitions to offering %[2]d: FWDATA %[3]s has been written to it, and not by Cefiro.",
			n, profile.VFs, profile.Version))
		if st.Available && profile.Exact && !st.NoReturn { // otherwise the card does not take it yet, or ever
			say = append(say, i18n.F(
				"Si quieres conservar las %[1]d, vuelve a escribir la anterior desde esta página antes de reiniciar.",
				"If you want to keep the %[1]d, write the previous one again from this page before restarting.", n))
		}
	}
	doubt := fwdata != nil && m.unheard(g, fwdata.String(), readable)
	if doubt || fwdata != nil && readable && moved && !swapped && !m.heard(g, fwdata.String()) {
		say = append(say, i18n.F(
			"La tarjeta lleva la FWDATA %[1]s, que Cefiro no conoce, y ahora mismo ofrece %[2]d particiones. Si has reiniciado desde que se escribió, son las suyas. Si no, todavía son las de la anterior y pueden cambiar al reiniciar.",
			"The card has FWDATA %[1]s, which Cefiro does not know, and right now it offers %[2]d partitions. If you have restarted since it was written, they are its own. If not, they still belong to the previous one and may change after a restart.",
			fwdata, g.HWTotalVFs))
	}
	_, fewer := Shrinks(g, st)
	switch {
	case !swapped || !fewer:
	case st.NoReturn:
		say = append(say, NoReturn)
	case profile.Exact:
	case m.spare(g, st.DataArbSVN):
		say = append(say, Spare)
	default:
		st.ImageFirst = true
		say = append(say, imageFirst)
	}
	for _, w := range unsure {
		say = append(say, i18n.F(
			"El %[1]s %[2]s ya está escrito y el equipo ha reiniciado desde entonces, pero desde aquí no se puede saber si se cortó la corriente, que es lo que hace que empiece a usarse. Si solo reiniciaste, apaga, desenchufa 30 segundos y enciende. Si ya lo hiciste, no hay nada más que hacer.",
			"%[1]s %[2]s is written and the machine has restarted since, but there is no way to tell from here whether the power was cut, which is what puts it to use. If you only restarted, shut down, unplug for 30 seconds and turn it on. If you did that already, there is nothing left to do.",
			title(w.Component), w.Version))
	}
	if !r.busy {
		vfs := g.HWTotalVFs
		if d := seenData(last); waits || swapped || doubt || !readable {
			if vfs = -1; profile != nil {
				vfs = profile.VFs
			} else if d != nil && data != nil && d.String() == data.String() {
				vfs = last.TotalVFs
			}
		}
		m.remember(g, r, vfs)
		if t := m.watch(g, saved, last, r, waits || swapped, readable, count); !t.Empty() {
			say = append(say, t)
		}
	}
	if len(r.parts) == 0 && last != nil && len(last.Parts) > 0 {
		st.Parts, st.ReadAt = append([]model.FWPart{}, last.Parts...), last.At
		say = append(say, i18n.F("Las versiones que se muestran son las que tenía el %[1]s.", "The versions shown are the ones it had on %[1]s.", day(last.At)))
		if replaced(g, last, count) {
			st.Parts = slices.DeleteFunc(st.Parts, func(p model.FWPart) bool { return p.Component == model.FWData })
			say = append(say, i18n.F("Falta la de la FWDATA: entonces ofrecía %[1]d particiones y ahora la tarjeta declara %[2]d, así que lleva otra.", "The FWDATA one is missing: it offered %[1]d partitions then and the card declares %[2]d now, so it has another one.", last.TotalVFs, g.HWTotalVFs))
		}
		if g.Survivability != "" {
			say = append(say, i18n.T("Mientras la tarjeta no diga qué lleva, igsc no escribe nada en ella: corta la corriente 30 segundos y vuelve a mirar.", "Until the card says what it has, igsc writes nothing to it: cut the power for 30 seconds and look again."))
		}
	}
	st.Reason = join(say)

	system, _ := platform.Detect(m.h)
	c := &current{g: g, r: r, moves: m.h.Exists(pci.Dev(g.BDF, "tile0/gt0/oc/temp_limit")), profile: profile, waits: slices.Contains(st.RestartPending, model.FWData), blind: st.RestartFirst, first: st.ImageFirst, saved: saved, fwupd: platform.Fwupd(system, st.Fwupd.Installed), all: m.all()}
	if len(r.parts) == 0 {
		c.seen = remembered(g, last, count)
	}
	st.Candidates = append(st.Candidates, c.candidates(m.library())...)
	for i := range st.Candidates {
		st.Candidates[i].Newest = m.newest(g, st.Candidates[i].Image)
	}
	st.Rare = Rare(g, st)
	st.Presets, st.BoardNote = c.presets(m, st.Candidates, st.Protected, time.Now())
	return st, c
}

// NoReturn is why the FWDATA that the card had before somebody replaced it stays behind.
var NoReturn = i18n.T(
	"La configuración anterior ya no se puede volver a poner: el número antirretroceso (ARB SVN) de la tarjeta ha subido, y nunca baja.",
	"The previous configuration can no longer be put back: the card's anti-rollback number (ARB SVN) has gone up, and it never goes down.")

// Spare is for when a restart may take partitions away, and the library can give them back.
var Spare = i18n.T(
	"Si al reiniciar se pierden particiones, podrás recuperarlas: en la biblioteca ya hay una imagen que las da.",
	"If partitions are lost with the restart, you can get them back: the library already has an image that gives them.")

// spare tells whether the library has an FWDATA that the card takes, with as many VFs as
// it shows now.
func (m *Manager) spare(g *model.GPU, arb int) bool {
	return slices.ContainsFunc(m.library(), func(it *item) bool {
		return it.img.Component == model.FWData && slices.Contains(it.img.Devices, identity(g)) && it.info.VFs >= g.HWTotalVFs && it.info.ArbSVN >= arb
	})
}

// imageFirst is for when the previous FWDATA can only be written after the restart.
var imageFirst = i18n.T(
	"Antes de reiniciar, ten en la biblioteca la imagen de la configuración que llevaba la tarjeta: si se pierden particiones, es lo que permite volver a ponerla después.",
	"Before restarting, have in the library the image of the configuration the card had: if partitions are lost, it is what lets you put it back afterwards.")

func join(t []i18n.Text) (out i18n.Text) {
	for i, x := range t {
		if i > 0 {
			out.ES, out.EN = out.ES+"\n", out.EN+"\n"
		}
		out.ES, out.EN = out.ES+x.ES, out.EN+x.EN
	}
	return out
}

func day(t time.Time) string { return t.Format("2006-01-02") }

// unsureFor is how long the reminder about the power cut stays after a restart.
const unsureFor = 7 * 24 * time.Hour

// waiting tells which written parts are not running yet, and which may not be.
//
// A restart, seen in the kernel's boot id, is all that FWDATA and the option ROMs
// need. New FW code needs the power removed, and nothing in the machine records
// that. There is evidence only against it: a card that still reports the previous
// version. Without it, after the first restart the part stops counting as pending
// and becomes "unsure" (saved with an empty BootID) for a week, in which the page
// repeats what was needed.
func (m *Manager) waiting(g *model.GPU, saved *config.Card, r *reading) (pending, unsure []config.Written) {
	boot, now := m.bootID(), time.Now()
	var left []config.Written
	changed := false
	for _, w := range saved.Written {
		switch v := r.version(w.Component); {
		case w.BootID == boot:
			if w.Component == model.FWData && w.VFs != 0 && v != nil && v.String() != w.Version && !r.at.Before(w.At) {
				w.VFs, changed = 0, true // somebody else has written another one since: this one will not be in use
			}
			pending = append(pending, w)
		case w.Needs != string(plan.ColdBoot):
			changed = true
			continue
		case v != nil && older(v.String(), w.Version):
			pending = append(pending, w)
		case v != nil && v.String() != w.Version: // replaced by somebody else
			changed = true
			continue
		case w.BootID != "":
			w.BootID, w.At, changed = "", now, true
			unsure = append(unsure, w)
		case now.Sub(w.At) < unsureFor:
			unsure = append(unsure, w)
		default:
			changed = true
			continue
		}
		left = append(left, w)
	}
	if changed {
		original := slices.Clone(saved.Written)
		saved.Written = left
		_ = m.store.UpdateCard(g, func(c *config.Card) {
			// A newer reading or a finished job may already have changed the list.
			if slices.Equal(c.Written, original) {
				c.Written = left
			}
		})
	}
	return pending, unsure
}

// older compares "21.1177" with "21.1182".
func older(a, b string) bool {
	var x, y [2]int
	fmt.Sscanf(a, "%d.%d", &x[0], &x[1])
	fmt.Sscanf(b, "%d.%d", &y[0], &y[1])
	return slices.Compare(x[:], y[:]) < 0
}

// noticeFor is how long a change made by others is reported.
const noticeFor = 7 * 24 * time.Hour

// watch compares the card with what it was last time and tells about changes that
// this app did not make. moving: a new FWDATA waits for a restart, so the number
// of VFs in force is still the old one. readable: the number of VFs can be trusted.
// last, count: what it had when it last answered, and whether the VFs can deny it; for
// the parts about which it says nothing now, as when it is in a VM.
func (m *Manager) watch(g *model.GPU, saved *config.Card, last *config.Seen, r *reading, moving, readable, count bool) i18n.Text {
	now := time.Now()
	seen := config.Seen{TotalVFs: g.HWTotalVFs, Parts: r.list(), At: now.UTC().Truncate(time.Second)}
	complete := len(seen.Parts) == len(order)
	keep := func() { _ = m.store.UpdateCard(g, func(c *config.Card) { c.Seen = &seen }) }
	was := saved.Seen
	if was == nil {
		if complete && readable {
			keep()
		}
		return i18n.Text{}
	}
	if last != nil {
		for _, p := range last.Parts {
			if r.version(p.Component) == nil && !(p.Component == model.FWData && replaced(g, last, count)) {
				seen.Parts = append(seen.Parts, p)
			}
		}
	}
	var diff []string
	for _, p := range was.Parts {
		for _, n := range seen.Parts {
			if n.Component == p.Component && n.Version != p.Version {
				diff = append(diff, fmt.Sprintf("%s %s → %s", title(p.Component), p.Version, n.Version))
			}
		}
	}
	if !moving && readable && g.HWTotalVFs > 0 && g.HWTotalVFs != was.TotalVFs {
		diff = append(diff, fmt.Sprintf("VF %d → %d", was.TotalVFs, g.HWTotalVFs))
	}
	// The week starts with the restart: until then nobody has seen what it takes away.
	settled := len(diff) > 0 && !moving
	accept := m.notice(g, settled, now) > noticeFor && settled
	if accept || complete && len(diff) == 0 && now.Sub(was.At) > 24*time.Hour {
		if moving || !readable {
			seen.TotalVFs = was.TotalVFs
		}
		keep()
	}
	if len(diff) == 0 || accept {
		return i18n.Text{}
	}
	return i18n.F(
		"El firmware ha cambiado desde el %[1]s y no ha sido Cefiro: %[2]s. Suele ser fwupd, o el instalador del driver de Intel dentro de una VM con Windows que tenía la tarjeta entera. Si has sido tú, no hay nada que hacer.",
		"The firmware has changed since %[1]s and Cefiro did not do it: %[2]s. It is usually fwupd, or Intel's driver installer inside a Windows VM that had the whole card. If it was you, there is nothing to do.",
		day(was.At), strings.Join(diff, ", "))
}

// replaced tells that the card has another FWDATA than last time: the VFs on the PCI
// bus count, and are not the ones it had.
func replaced(g *model.GPU, last *config.Seen, count bool) bool {
	return count && last.TotalVFs >= 0 && g.HWTotalVFs != last.TotalVFs
}

// remembered is what the card had last time, by part, without an FWDATA that has been
// replaced since.
func remembered(g *model.GPU, last *config.Seen, count bool) map[model.Component]version {
	if last == nil {
		return nil
	}
	out := map[model.Component]version{}
	for _, p := range last.Parts {
		v, err := parseVersion(p.Component, p.Raw)
		if err == nil && !(p.Component == model.FWData && replaced(g, last, count)) {
			out[p.Component] = v
		}
	}
	return out
}

// readable tells whether the number of VFs on the PCI bus means anything. Without
// root, or with the card asleep, its capabilities cannot be read, and in rescue
// mode nobody knows whether it still declares them all.
func (m *Manager) readable(g *model.GPU) bool {
	cfg := pci.ReadConfig(m.h, g.BDF)
	return g.Survivability == "" && (cfg.TotalVFs() > 0 || cfg.ATS() != "")
}

// identify finds out which FWDATA a card carries. The version is not enough (two
// images are 203.37), so it is matched with the VFs and the address space that
// the card itself declares to the PCI bus, and with what this app wrote last. When
// the card does not say, what it had last time is used.
//
// waits: the FWDATA was written by us and the card still works with the previous
// one. moved: its version is new in this boot and it was not us. swapped: because of
// that, the card still works with the previous one.
func (m *Manager) identify(g *model.GPU, saved *config.Card, last *config.Seen, v *version, waits, moved bool) (p *model.Profile, swapped bool) {
	readable, vfs, ver := m.readable(g), g.HWTotalVFs, ""
	if v != nil {
		ver = v.String()
	}
	if !readable {
		if vfs == 0 {
			vfs = -1
		}
		if s := seenData(last); s != nil && (ver == "" || ver == s.String()) {
			ver, vfs = s.String(), last.TotalVFs
		}
	}
	if ver == "" && (waits || !readable) {
		ver = saved.FWDataVersion
	}
	fits := func(p *model.Profile) bool {
		return vfs < 0 || p.VFs == vfs && (!readable || g.VFWindow == 0 || g.VFWindow == int64(p.VFs)*p.VFBarMiB<<20)
	}
	seeded, all := m.known(g)
	pick := func(from []*model.Profile, ok func(*model.Profile) bool) (out []*model.Profile) {
		for _, p := range from {
			if (ver == "" || p.Version == ver) && ok(p) {
				out = append(out, p)
			}
		}
		return out
	}
	whatever := func(*model.Profile) bool { return true }
	named := pick(all, whatever)
	switch {
	case !moved:
	case len(named) > 0:
		// The bus may still show the previous one, so it cannot choose between two.
		if !readable {
			vfs = m.shown(g)
		}
		if p = m.merge(named); p.VFs < 0 || !fits(p) {
			return p, true
		}
		return p, false
	case !readable || !m.usual(g):
		return &model.Profile{Version: ver, VFs: -1}, true
	}
	if ver != "" && saved.FWDataSHA != "" && saved.FWDataVersion == ver {
		for _, p := range all {
			if p.SHA256 == saved.FWDataSHA && (waits || fits(p)) {
				return p, false
			}
		}
	}
	match := fits
	if waits {
		match = whatever
	}
	if ver == "" && vfs < 0 {
		return nil, false
	}
	for _, from := range [][]*model.Profile{seeded, all} {
		if c := pick(from, match); len(c) > 0 {
			return m.merge(c), false
		}
	}
	// The number of VFs only vouches for a version that nobody knows: of the others it
	// is known that they offer something else.
	other := len(named) > 0 && !slices.ContainsFunc(named, func(p *model.Profile) bool { return p.VFs == vfs })
	p = &model.Profile{Version: ver, VFs: vfs, Golden: vfs == 24 && !other}
	if waits || m.unheard(g, ver, readable) {
		p.VFs, p.Golden = -1, false
	}
	if p.VFs > 0 {
		p.VFBarMiB = g.VFWindow >> 20 / int64(p.VFs)
	}
	return p, false
}

// unheard tells that the VFs on the PCI bus do not vouch for the FWDATA yet: nobody knows
// its version, it has just been found, and the card shows the 24 VFs that are lost by
// writing a public one. Once it has started with it, they do.
func (m *Manager) unheard(g *model.GPU, ver string, readable bool) bool {
	return ver != "" && readable && g.HWTotalVFs == 24 && m.justFound(g) && !m.heard(g, ver)
}

// heard tells whether some image known for the board has that version.
func (m *Manager) heard(g *model.GPU, ver string) bool {
	_, all := m.known(g)
	return slices.ContainsFunc(all, func(p *model.Profile) bool { return p.Version == ver })
}

// usual tells that the card shows the VFs of the newest image known for its board. They
// do not change from one public version to the next, so with one that nobody knows there
// is no telling whether it has restarted, and little to lose if it has not.
func (m *Manager) usual(g *model.GPU) bool {
	_, all := m.known(g)
	var top *model.Profile
	for _, p := range all {
		if top == nil || older(top.Version, p.Version) {
			top = p
		}
	}
	return top != nil && top.VFs == g.HWTotalVFs && top.VFs != 24
}

// merge keeps what all the candidates agree on. The rest is unknown.
func (m *Manager) merge(c []*model.Profile) *model.Profile {
	var kinds []*model.Profile
	for _, p := range c {
		i := slices.IndexFunc(kinds, func(o *model.Profile) bool { return same(o, p) && o.Version == p.Version && o.BuildDate == p.BuildDate })
		if i < 0 {
			kinds = append(kinds, p)
		} else if m.item(kinds[i].SHA256) == nil && p.SHA256 != "" {
			kinds[i] = p // the one at hand is more useful
		}
	}
	out := *kinds[0]
	for _, p := range kinds[1:] {
		out.Exact, out.SHA256, out.BuildDate = false, "", ""
		if p.Version != out.Version {
			out.Version = ""
		}
		if p.VFBarMiB != out.VFBarMiB || p.VFs != out.VFs {
			out.VFBarMiB, out.VFs, out.Golden = 0, -1, false
		}
		if p.TempMin != out.TempMin || p.TempMax != out.TempMax || p.PowerMinW != out.PowerMinW || p.PowerMaxW != out.PowerMaxW {
			out.TempMin, out.TempMax, out.PowerMinW, out.PowerMaxW, out.LimitsKnown = 0, 0, 0, 0, false
		}
	}
	return &out
}

// same tells whether two FWDATA make the same card.
func same(a, b *model.Profile) bool {
	return a.VFs == b.VFs && a.VFBarMiB == b.VFBarMiB && a.TempMin == b.TempMin && a.TempMax == b.TempMax && a.PowerMinW == b.PowerMinW && a.PowerMaxW == b.PowerMaxW
}
