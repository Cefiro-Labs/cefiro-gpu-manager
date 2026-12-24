package firmware

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// Presets, in the order they are offered.
const (
	flexible = "flexible" // the FWDATA with the most VFs, and the rest up to date
	newest   = "newest"
	stable   = "stable" // the last one that has been out for a while
)

// settled is how long an image has to have been offered to everybody to count as
// stable. It says nothing of how well it works: nobody publishes that.
const settled = 90 * 24 * time.Hour

// choice is the image that a preset wants for each part. nil: there is none.
type choice map[model.Component]*entry

// last is the published image with the highest version for a part of the card. The
// number of an image does not rank it against those of another board, so only the
// ones signed for this one count.
func (c *current) last(k model.Component, ok func(*entry) bool) (best *entry) {
	all := c.all
	if all == nil {
		all = catalogue()
	}
	for _, e := range all {
		if e.Component == k && e.SHA256 != "" && e.fits(c.g) && ok(e) && (best == nil || older(best.Version, e.Version)) {
			best = e
		}
	}
	return best
}

// choices are the presets that exist for the card.
func (c *current) choices(now time.Time) map[string]choice {
	out := map[string]choice{newest: {}, stable: {}}
	limit := day(now.Add(-settled))
	for _, k := range order {
		if e := c.last(k, func(e *entry) bool { return e.since(false) != "" }); e != nil {
			out[newest][k] = e
		}
		onLVFS := c.last(k, func(e *entry) bool { return e.since(true) != "" }) != nil
		if e := c.last(k, func(e *entry) bool { d := e.since(onLVFS); return d != "" && d <= limit }); e != nil {
			out[stable][k] = e
		}
	}
	// What came out after this version of Cefiro waits here too: this is the choice for
	// those who have something to lose.
	if e := c.last(model.FWData, func(e *entry) bool { return e.profile().Golden && e.ripe(now) }); e != nil {
		out[flexible] = choice{model.FWData: e}
		for _, k := range order {
			if k == model.FWData {
				continue
			}
			if e := c.last(k, func(e *entry) bool { return e.since(false) != "" && e.ripe(now) }); e != nil {
				out[flexible][k] = e
			}
		}
	}
	return out
}

// presets tells what each ready-made choice would do to the card. In rescue mode
// there is none: the FW code goes first and alone. Nor when nothing is known of it.
func (c *current) presets(m *Manager, list []model.Candidate, protected bool, now time.Time) ([]model.FWPreset, i18n.Text) {
	out := []model.FWPreset{}
	if c.rescue() || len(c.r.parts) == 0 && len(c.seen) == 0 {
		return out, i18n.Text{}
	}
	all := c.choices(now)
	for _, id := range []string{flexible, newest, stable} {
		want := all[id]
		if len(want) == 0 {
			continue
		}
		if i := slices.IndexFunc(out, func(p model.FWPreset) bool { return id == stable && p.ID == newest && alike(all[newest], want) }); i >= 0 {
			out[i].Also = append(out[i].Also, id)
			continue
		}
		p := model.FWPreset{ID: id, Changes: []plan.Change{}, Sources: []model.Source{}}
		var absent []*entry
		left := c.profile
		for _, k := range order {
			part, later := c.part(k, want[k], list, id), false
			if k == model.FWData && id == flexible {
				absent = append(absent, c.byWayOf(&part, want[k], list)...)
				later = c.first || c.afterRestart(&part, want[k])
			}
			if e := want[k]; part.Status == "change" {
				if part.SHA256 == "" {
					absent = append(absent, e)
				}
				o := c.effects(e)
				part.Loss = c.loss(e, o)
				if k == model.FWData {
					p.Changes = append(p.Changes, o.changes...)
					if !protected {
						left = e.profile()
					}
				}
			} else if later && held(e, list) == nil {
				absent = append(absent, e)
			}
			p.Parts = append(p.Parts, part)
		}
		p.Sources = m.packages(absent)
		if slow(c.g, left) {
			p.Problem = i18n.T(
				"Problema conocido: con la configuración pública, varios dueños de una B50 ven cómo se frena al llegar a 60 °C con carga sostenida. Intel no ha publicado un arreglo.",
				"Known problem: with the public configuration, several B50 owners see it slow down on reaching 60 °C under sustained load. Intel has not published a fix.")
		}
		out = append(out, p)
	}
	if len(out) > 0 { // the golden, where there is one; if not, the one that has been out for longest
		best := &out[0]
		if best.ID != flexible {
			best = &out[len(out)-1]
		}
		best.Recommended = !slices.ContainsFunc(best.Parts, c.takesVFs)
	}
	return out, c.lacks(all)
}

// takesVFs tells that a part would leave the card with fewer VFs, or that it might.
func (c *current) takesVFs(p model.FWPresetPart) bool {
	if p.Component != model.FWData || p.Status != "change" {
		return false
	}
	now := c.g.HWTotalVFs
	if c.profile != nil {
		now = max(now, c.profile.VFs)
	}
	unknown := now == 0 && (c.profile == nil || c.profile.VFs < 0)
	return p.VFs < now || unknown && !p.Golden
}

func alike(a, b choice) bool {
	for _, k := range order {
		if a[k] != b[k] {
			return false
		}
	}
	return true
}

// part tells what a preset does with a part of the card. An image that is not in the
// library is judged too, by what the catalogue tells of it: nobody has to download it to
// learn that it would be refused.
func (c *current) part(k model.Component, e *entry, list []model.Candidate, id string) model.FWPresetPart {
	p := model.FWPresetPart{Component: k}
	now := c.version(k)
	if now != nil {
		p.Now = now.String()
	}
	if e == nil {
		p.Status = "none"
		p.Why = i18n.T("Intel no la publica para esta placa", "Intel does not publish it for this board")
		if c.last(k, func(e *entry) bool { return e.since(false) != "" }) != nil {
			p.Why = i18n.T("Ninguna lleva publicada tres meses todavía", "None has been out for three months yet")
		}
		return p
	}
	p.Version, p.Published = e.Version, cmp.Or(e.since(false), e.offered())
	if k == model.FWData {
		p.VFs, p.Golden = e.VFs, e.profile().Golden
	}
	// Nothing goes back to a lower number, except to the FWDATA with more VFs.
	more := id == flexible && k == model.FWData && c.gains(e)
	if now != nil && !more && older(e.Version, now.String()) {
		p.Status = "keep"
		return p
	}
	var verdict string
	var notices []plan.Notice
	if x := held(e, list); x != nil {
		verdict, notices, p.SHA256 = x.Verdict, x.Notices, x.Image.SHA256
	} else {
		o := c.judge(e.absent(now))
		verdict, notices = o.verdict, o.notices
	}
	block := slices.IndexFunc(notices, blocks)
	switch {
	case verdict == equal:
		p.Status = "same"
	case verdict == olderThan && k != model.FWData:
		p.Status = "keep"
	case block >= 0:
		p.Status, p.Why, p.Fix = "blocked", notices[block].Title, notices[block].Fix
	default:
		p.Status = "change"
		return p
	}
	p.SHA256 = ""
	return p
}

// byWayOf finds how to get to an FWDATA with the number of the one the card has, which igsc
// does not take: through another one with a different number, that the card takes as it is
// now, that takes no VFs away and that lets this one in afterwards. It returns what the
// library lacks for that, since nobody should be left halfway.
func (c *current) byWayOf(p *model.FWPresetPart, e *entry, list []model.Candidate) (absent []*entry) {
	now := c.version(model.FWData)
	twins := func(n plan.Notice) bool { return n.Code == "fwdata-hop" }
	if p.Status != "blocked" || !slices.ContainsFunc(c.judge(e.absent(now)).notices, twins) {
		return nil
	}
	first := c.last(model.FWData, func(x *entry) bool {
		return x.Version != e.Version && x.ArbSVN <= e.ArbSVN && x.VFs >= c.profile.VFs && !c.judge(x.absent(now)).blocked()
	})
	via := c.part(model.FWData, first, list, newest)
	if via.Status != "change" {
		return nil
	}
	via.Loss = c.loss(first, c.effects(first))
	p.Status, p.Why, p.Fix, p.Via = "change", i18n.Text{}, i18n.Text{}, &via
	if x := held(e, list); x != nil {
		p.SHA256 = x.Image.SHA256
	}
	if via.SHA256 == "" {
		absent = append(absent, first)
	}
	return absent
}

// afterRestart holds back an FWDATA while the one before it waits for the restart, as in
// the way through another one. If the restart takes VFs away there is no waiting.
func (c *current) afterRestart(p *model.FWPresetPart, e *entry) bool {
	if p.Status != "change" || !c.waits || c.profile == nil || c.profile.VFs < c.g.HWTotalVFs {
		return false
	}
	p.Status, p.SHA256 = "blocked", ""
	p.Why = i18n.T("Falta reiniciar antes de escribir la golden", "A restart is due before writing the golden")
	p.Fix = i18n.F("La %[1]s ya está escrita, pero la tarjeta no la usa hasta que el equipo arranque de nuevo. Cuando lo haga, esta misma página te ofrecerá la golden, con %[2]d particiones.",
		"%[1]s is already written, but the card does not use it until the machine starts again. When it has, this same page will offer you the golden, with %[2]d partitions.", c.profile.Version, e.VFs)
	return true
}

// gains tells that an FWDATA has more VFs than the one the card has. When nobody knows
// that one, the PCI bus tells, unless it is still showing the one before.
func (c *current) gains(e *entry) bool {
	if c.profile != nil && c.profile.VFs >= 0 {
		return c.profile.VFs < e.VFs
	}
	return c.waits || c.g.HWTotalVFs < e.VFs
}

func blocks(n plan.Notice) bool { return n.Level == plan.Block }

// held finds an image in the library. In the demo they are made up, and only look
// like the published ones.
func held(e *entry, list []model.Candidate) *model.Candidate {
	for i, x := range list {
		if x.Image.SHA256 == e.SHA256 {
			return &list[i]
		}
	}
	for i, x := range list {
		m := x.Image
		if m.Known && slices.Contains(m.Sources, "demo") && m.Component == e.Component && m.Version == e.Version && m.Chip == e.Chip && slices.Equal(m.Devices, e.Devices) && (m.Profile == nil || m.Profile.VFs == e.VFs) {
			return &list[i]
		}
	}
	return nil
}

// absent stands for an image that is not in the library. The catalogue does not have its
// format, its series nor the build of an OPROM: they are taken to be those of the card.
func (e *entry) absent(now *version) *item {
	i := &fwimage.Info{
		SHA256: e.SHA256, Component: e.Component, Version: e.Version, Date: e.Build, ArbSVN: e.ArbSVN, VFs: e.VFs, VFBarMiB: e.VFBarMiB,
		TempMin: e.Temp[0], TempMax: e.Temp[1], PowerMin: e.Power[0], PowerMax: e.Power[1],
	}
	fmt.Sscanf(e.Version, "%d.%d", &i.Major, &i.Minor)
	if now != nil {
		i.Format, i.VCN, i.Build = now.Format, now.VCN, now.Build
	}
	return &item{info: i, img: &model.Image{SHA256: e.SHA256, Component: e.Component, Version: e.Version, Devices: e.Devices, Chip: e.Chip, Known: true, Late: e.late()}}
}

// offered is the day a package first had the image, in whatever folder.
func (e *entry) offered() string {
	first := ""
	for _, s := range e.Sources {
		tag := s[:max(strings.LastIndexByte(s, ' '), 0)]
		if d := e.dated(tag); d != "" && (first == "" || d < first) {
			first = d
		}
	}
	return first
}

// effects are the gains and losses of writing a published image, which need not be
// in the library.
func (c *current) effects(e *entry) *opinion {
	o := &opinion{}
	switch now := c.version(e.Component); e.Component {
	case model.FWData:
		c.compare(o, c.profile, e.profile())
		if now != nil {
			o.oneWay(now.ArbSVN, e.ArbSVN)
		}
	case model.FWCode:
		if c.brakeless(now) {
			o.change("loss-throttle", brake)
		}
	}
	o.changes = slices.DeleteFunc(o.changes, func(r plan.Change) bool {
		return r.Effect != plan.Gain && r.Effect != plan.Loss && r.Before != known("") // that may be a loss
	})
	return o
}

// loss says in one sentence what is lost by writing a published image.
func (c *current) loss(e *entry, o *opinion) i18n.Text {
	if e.Component == model.FWData && (c.profile == nil || c.profile.VFs < 0) {
		return i18n.T("No se sabe cuántas particiones da la que llevas, así que tampoco qué perderías", "Nobody knows how many partitions the one you have gives, nor what you would lose")
	}
	var es, en []string
	add := func(t i18n.Text) { es, en = append(es, t.ES), append(en, t.EN) }
	fewer, oneWay := false, false
	for _, l := range o.losses {
		switch l.Code {
		case "loss-vfs":
			fewer = true
			n := i18n.Partitions(e.VFs)
			add(i18n.F(n.ES+" en lugar de %[1]d", n.EN+" instead of %[1]d", c.profile.VFs))
		case "loss-window":
			if !fewer { // they take their windows with them
				add(i18n.T("menos espacio para las ventanas de las particiones", "less space for the partitions' windows"))
			}
		case "loss-throttle":
			if e.Component == model.FWCode {
				return i18n.T("Con la nueva es posible el freno a 60 °C; con la tuya no se ha visto", "With the new one the brake at 60 °C is possible; with yours it has not been seen")
			}
			add(i18n.T("un posible freno a 60 °C", "a possible brake at 60 °C"))
		case "loss-temp":
			if e.Temp[1] == 0 {
				add(i18n.T("un límite de temperatura que no se puede mover", "a temperature limit that cannot be moved"))
			} else {
				add(i18n.T("menos margen para mover el límite de temperatura", "less room to move the temperature limit"))
			}
		case "one-way":
			oneWay = true
		default:
			add(l.Title)
		}
	}
	t := i18n.T("Con la nueva tienes "+i18n.And(es, " y "), "With the new one you get "+i18n.And(en, " and "))
	switch {
	case len(es) == 0 && oneWay:
		return i18n.T("Después no podrás volver a la que llevas ahora", "Afterwards you cannot go back to the one you have now")
	case len(es) == 0:
		return i18n.Text{}
	case oneWay:
		return i18n.T(t.ES+", y después no podrás volver a la de ahora", t.EN+", and afterwards you cannot go back to the present one")
	}
	return t
}

// packages is the least to download for some images: the smallest package with all of
// them or, if none has, the smallest for each.
func (m *Manager) packages(images []*entry) []model.Source {
	out := []model.Source{}
	if len(images) == 0 {
		return out
	}
	if s := m.lightest(func(s *source) bool { return !slices.ContainsFunc(images, func(e *entry) bool { return !s.has(e) }) }); s != nil {
		return append(out, m.source(s))
	}
	for _, e := range images {
		if s := m.lightest(func(s *source) bool { return s.has(e) }); s != nil && !slices.ContainsFunc(out, func(o model.Source) bool { return o.ID == s.ID }) {
			out = append(out, m.source(s))
		}
	}
	return out
}

// lightest is the smallest package with something, nil when there is none.
func (m *Manager) lightest(has func(*source) bool) (best *source) {
	for _, s := range m.sources() {
		if has(s) && (best == nil || s.Bytes < best.Bytes) {
			best = s
		}
	}
	return best
}

func (s *source) has(e *entry) bool {
	return slices.ContainsFunc(e.Sources, func(t string) bool { return strings.HasPrefix(t, s.tag+" ") })
}

// lacks explains what a card of this kind may be expected to have, and why this one
// does not.
func (c *current) lacks(all map[string]choice) i18n.Text {
	public := all[newest][model.FWData]
	switch {
	case all[flexible] != nil:
		return i18n.Text{}
	case public != nil && c.g.HWTotalVFs > public.VFs:
		return i18n.F(
			"Tu tarjeta ofrece %[1]d particiones, más que cualquier configuración publicada para ella, que da %[2]d. No se sabe de dónde se puede descargar la tuya: si la cambias, no podrás volver a ella.",
			"Your card offers %[1]d partitions, more than any configuration published for it, which gives %[2]d. Nobody knows where yours can be downloaded: if you change it, you will not be able to go back.", c.g.HWTotalVFs, public.VFs)
	case public != nil:
		return i18n.F(
			"Para esta tarjeta no se conoce ninguna configuración con más particiones que la pública, que da %[1]d.",
			"No configuration with more partitions than the public one, which gives %[1]d, is known for this card.", public.VFs)
	}
	maker := c.g.Maker
	note := i18n.T(
		"Intel no publica la configuración de esta placa: solo puede darla su fabricante. Lo que se puede ofrecer aquí es el firmware principal y el arranque de vídeo (código), que Intel publica iguales para todas. Si la tuya no los admite, igsc lo dirá antes de escribir nada.",
		"Intel does not publish the configuration for this board: only its maker can provide it. What can be offered here is the main firmware and the boot display (code), which Intel publishes alike for all of them. If yours does not take them, igsc will say so before anything is written.")
	add := func(es, en string, a ...any) { note = i18n.F(note.ES+" "+es, note.EN+" "+en, a...) }
	switch {
	case c.g.Device == b50 && maker == "Intel":
	case c.g.Device == b50 && maker == "":
		add("La imagen golden, la de 24 particiones, está firmada para la B50 que vende Intel y esta no la acepta.",
			"The golden image, the one with 24 partitions, is signed for the B50 that Intel sells, and this one does not take it.")
	case c.g.Device == b50:
		add("La imagen golden, la de 24 particiones, está firmada para la B50 que vende Intel y la de %[1]s no la acepta.",
			"The golden image, the one with 24 partitions, is signed for the B50 that Intel sells, and the one from %[1]s does not take it.", maker)
	}
	switch id := c.g.SubVendor + ":" + c.g.SubDevice; {
	case id == "1ef7:2522" && c.g.HWTotalVFs == 0: // it would take a newer card back
		add("Gunnir ofrece en su web una imagen completa, con su propia herramienta, para las que salieron sin particiones: trae 4. Cefiro no la escribe.",
			"Gunnir offers a complete image on its website, with its own tool, for the ones that came without partitions: it brings 4. Cefiro does not write it.")
	case id == "6688:806c":
		add("Las imágenes públicas de la Maxsun Dual están firmadas para otros identificadores, y hay dueños a quienes la tarjeta se las ha rechazado.",
			"The public images for the Maxsun Dual are signed for other identifiers, and there are owners whose card has rejected them.")
	}
	return note
}

// Rare reports whether the card runs a FWDATA that public updates would replace
// with one of fewer VFs.
func Rare(g *model.GPU, f *model.FirmwareState) bool {
	return f != nil && f.Profile != nil && f.Profile.Golden || rare(g, g.HWTotalVFs)
}

// rare tells the same of a FWDATA with so many VFs.
func rare(g *model.GPU, vfs int) bool {
	intel := g.Device == b50 && g.SubVendor == "8086" && g.SubDevice == "1114"
	return vfs == 24 || intel && vfs > 2
}

// Shrinks reports whether the FWDATA that waits for a restart offers fewer VFs than the
// card has now, and how many: -1 when nobody knows, and then it only may.
func Shrinks(g *model.GPU, f *model.FirmwareState) (to int, yes bool) {
	if f == nil || !slices.Contains(slices.Concat(f.RestartPending, f.ColdBootPending), model.FWData) {
		return 0, false
	}
	p := f.Profile
	if p != nil && p.VFs >= 0 {
		return p.VFs, p.VFs < g.HWTotalVFs
	}
	named, fewer := false, false // there may be two with its number, and none of them smaller
	for _, e := range catalogue() {
		if p != nil && e.Component == model.FWData && e.Version == p.Version && e.fits(g) {
			named, fewer = true, fewer || e.VFs < g.HWTotalVFs
		}
	}
	return -1, g.HWTotalVFs > 0 && (fewer || !named)
}

// Lowered tells about an FWDATA that waits for the restart and may leave the card with
// fewer partitions. first: there is something to do before restarting.
func Lowered(g *model.GPU, f *model.FirmwareState) (t i18n.Text, first, yes bool) {
	to, yes := Shrinks(g, f)
	if !yes {
		return i18n.Text{}, false, false
	}
	t = i18n.F("Está cambiada, pero aún no se usa: al reiniciar, la tarjeta pasará de %d particiones a %d.", "It has been changed but is not in use yet: with the reboot, the card will go from %d partitions to %d.", g.HWTotalVFs, to)
	first = true
	next := i18n.T("Si no lo quieres, vuelve a escribir la de antes en Firmware y reinicia después.", "If you do not want that, write the previous one again on Firmware and reboot afterwards.")
	if to < 0 {
		t = i18n.F("Está cambiada, pero aún no se usa. Ahora hay %d particiones, y no se sabe cuántas dará al reiniciar.", "It has been changed but is not in use yet. There are %d partitions now, and it is not known how many it will give after the reboot.", g.HWTotalVFs)
	}
	if RestartFirst(f) {
		next = i18n.T("Ten antes en la biblioteca de Firmware la imagen de la que llevaba. Así, si al reiniciar pierdes particiones, podrás volver a escribirla.", "First have the image of the one it had in the library, on Firmware. That way, if you lose partitions with the reboot, you can write it again.")
		if !f.ImageFirst {
			first, next = false, Spare
		}
	}
	if f.NoReturn {
		first, next = false, i18n.T("La tarjeta ya no admite la de antes, así que no se puede evitar.", "The card no longer takes the previous one, so it cannot be avoided.")
	}
	return i18n.T(t.ES+" "+next.ES, t.EN+" "+next.EN), first, true
}

// RestartFirst reports whether no FWDATA can be written before a restart.
func RestartFirst(f *model.FirmwareState) bool { return f != nil && f.RestartFirst }
