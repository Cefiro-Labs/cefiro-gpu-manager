package firmware

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// brief writes a preset in one line: "flexible! code 21.1182 change, …".
func brief(p model.FWPreset) string {
	s := strings.Join(append([]string{p.ID}, p.Also...), "+")
	if p.Recommended {
		s += "!"
	}
	for _, x := range p.Parts {
		if x.Via != nil {
			x.Version = x.Via.Version + " > " + x.Version
		}
		s += fmt.Sprintf(" | %s %s %s", x.Component, x.Version, x.Status)
	}
	return s
}

func briefs(st *model.FirmwareState) (out []string) {
	for _, p := range st.Presets {
		out = append(out, brief(p))
	}
	return out
}

func preset(t *testing.T, st *model.FirmwareState, id string) model.FWPreset {
	t.Helper()
	for _, p := range st.Presets {
		if p.ID == id || slices.Contains(p.Also, id) {
			return p
		}
	}
	t.Fatalf("no %s among %q", id, briefs(st))
	return model.FWPreset{}
}

// empty leaves the library as on the first start.
func (b *bench) empty() *bench {
	b.Helper()
	for _, i := range b.m.Images() {
		if err := b.m.Delete(i.SHA256); err != nil {
			b.Fatal(err)
		}
	}
	return b
}

func part(p model.FWPreset, k model.Component) model.FWPresetPart {
	return p.Parts[slices.IndexFunc(p.Parts, func(x model.FWPresetPart) bool { return x.Component == k })]
}

func rows(p model.FWPreset, e plan.Effect) (out []string) {
	for _, c := range p.Changes {
		if c.Effect == e {
			out = append(out, c.Label.EN)
		}
	}
	return out
}

func TestPresets(t *testing.T) {
	t.Parallel()
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	current := sim.B50(3)
	current.FWCode, current.OpromCode, current.OpromData = [2]int{21, 1182}, [2]int{23, 1066}, [2]int{23, 1066}
	future := sim.B60(3)
	future.FWCode, future.FWData.Minor = [2]int{21, 1200}, 11
	ahead := sim.B50(3)
	ahead.FWCode, ahead.OpromCode, ahead.OpromData = [2]int{21, 1190}, [2]int{23, 1070}, [2]int{23, 1070}
	hop := sim.B50(3)
	hop.FWData = sim.Public37B50
	rare, unheard := sim.B60(3), sim.B60(3)
	rare.FWData.Minor, rare.FWData.VFs = 6, 24
	unheard.FWData.Minor, unheard.FWData.VFs = 8, 24
	for name, c := range map[string]struct {
		card sim.CardOptions
		want []string
	}{
		"golden": {sim.B50(3), []string{
			"flexible! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.37 same",
			"newest+stable | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.41 change"}},
		"public": {public, []string{
			"flexible! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.37 change",
			"newest+stable | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.41 same"}},
		"up to date": {current, []string{
			"flexible! | fwcode 21.1182 same | opromcode 23.1066 same | opromdata 23.1066 same | fwdata 203.37 same",
			"newest+stable | fwcode 21.1182 same | opromcode 23.1066 same | opromdata 23.1066 same | fwdata 203.41 change"}},
		"another maker": {sim.B60(3), []string{
			"newest+stable! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata  none | fwdata 203.7 change"}},
		"newer than any": {future, []string{
			"newest+stable! | fwcode 21.1182 keep | opromcode 23.1066 change | opromdata  none | fwdata 203.7 keep"}},
		"nothing public": {sim.GunnirB50(3), []string{
			"newest+stable! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata  none | fwdata  none"}},
		"golden, the rest newer than any": {ahead, []string{
			"flexible! | fwcode 21.1182 keep | opromcode 23.1066 keep | opromdata 23.1066 keep | fwdata 203.37 same",
			"newest+stable | fwcode 21.1182 keep | opromcode 23.1066 keep | opromdata 23.1066 keep | fwdata 203.41 change"}},
		"it takes a hop": {hop, []string{
			"flexible! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.41 > 203.37 change",
			"newest+stable | fwcode 21.1182 change | opromcode 23.1066 change | opromdata 23.1066 change | fwdata 203.41 change"}},
		"more partitions than the public one": {rare, []string{
			"newest+stable | fwcode 21.1182 change | opromcode 23.1066 change | opromdata  none | fwdata 203.7 change"}},
		"24 partitions, or fewer after a restart": {unheard, []string{
			"newest+stable! | fwcode 21.1182 change | opromcode 23.1066 change | opromdata  none | fwdata 203.7 keep"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
			// What cannot be written is told before it is downloaded.
			for _, library := range []string{"with the images", "without them"} {
				if got := briefs(b.state()); !slices.Equal(got, c.want) {
					t.Errorf("%s: got\n%s\nwant\n%s", library, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
				}
				b.empty()
			}
		})
	}
}

func TestWhatPresetsCost(t *testing.T) {
	t.Parallel()
	b := golden(t)
	st := b.state()
	flex, last := preset(t, st, flexible), preset(t, st, newest)
	if got := rows(flex, plan.Loss); len(got) != 0 || !flex.Problem.Empty() {
		t.Errorf("the golden loses %q, problem %q", got, flex.Problem.EN)
	}
	if got := rows(last, plan.Loss); !slices.Contains(got, "Partitions it offers") || !slices.Contains(got, "Brake at 60 °C") {
		t.Errorf("the public one loses %q", got)
	}
	if !last.Problem.Empty() { // with the lock on, the golden stays
		t.Errorf("locked: %q", last.Problem.EN)
	}
	b.unlock()
	if last = preset(t, b.state(), newest); !strings.Contains(last.Problem.EN, "60 °C") {
		t.Errorf("unlocked: %q", last.Problem.EN)
	}
	var images []string
	for _, x := range last.Parts {
		if x.Status != "change" || x.SHA256 == "" || x.Published == "" {
			t.Errorf("%+v", x)
		}
		images = append(images, x.SHA256)
	}
	if p := b.plan(images...); slices.Contains(codes(p, plan.Block), "other-board") {
		t.Errorf("the plan refuses it: %v", codes(p, plan.Block))
	}
}

// TestMoreAlready: a FWDATA with 24 VFs that nobody knows is not changed for the golden,
// which has a lower number and brings nothing.
func TestMoreAlready(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData.Minor = 43
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	// Nor before the restart that shows whether they are its own.
	if d := part(preset(t, b.state(), flexible), model.FWData); d.Status != "keep" {
		t.Errorf("just met: %+v", d)
	}
	b.h.Reboot(false)
	for range 2 {
		st := b.state()
		if d := part(preset(t, st, flexible), model.FWData); !st.Profile.Golden || d.Status != "keep" {
			t.Errorf("%+v\n%+v", st.Profile, d)
		}
		b.empty()
	}
}

// TestUnknownLosses: a profile does not keep quiet about what nobody knows.
func TestUnknownLosses(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData.Minor = 35
	p := preset(t, setup(t, sim.Options{Cards: []sim.CardOptions{o}}).state(), newest)
	if d := part(p, model.FWData); d.Status != "change" || !strings.Contains(d.Loss.ES, "No se sabe cuántas particiones") || !strings.Contains(d.Loss.EN, "Nobody knows how many partitions") {
		t.Errorf("%+v", d)
	}
	if got := rows(p, plan.Neutral); !slices.Contains(got, "Partitions it offers") {
		t.Errorf("%q", got)
	}
}

// TestImageBeforeTheRestart: with a golden replaced by one that nobody knows, there is one
// order to follow everywhere: to have its image, to restart and to write it back.
func TestImageBeforeTheRestart(t *testing.T) {
	t.Parallel()
	const first, alone = "Antes de reiniciar, ten en la biblioteca la imagen de la configuración que llevaba la tarjeta", "Reinicia el equipo y vuelve aquí"
	b := golden(t)
	b.state()
	b.h.Cards[0].Flash.Data = later(sim.Public41B50, 43)
	b.unlock()
	fix := func(image fwimage.Info) string {
		ns := b.plan(sha(image)).Notices
		return ns[slices.IndexFunc(ns, func(n plan.Notice) bool { return n.Code == "restart-first" })].Fix.ES
	}
	if st := b.state(); st.ImageFirst || !strings.Contains(st.Reason.ES, Spare.ES) || strings.Contains(st.Reason.ES, first) || !RestartFirst(st) {
		t.Errorf("%s", st.Reason.ES)
	}
	if got := fix(sim.GoldenB50); !strings.HasPrefix(got, alone) {
		t.Errorf("the plan: %q", got)
	}
	sources := func() (out []string) {
		for _, s := range preset(t, b.state(), flexible).Sources {
			out = append(out, s.ID)
		}
		return out
	}
	if got := sources(); len(got) > 0 { // it is in the library
		t.Errorf("%q", got)
	}
	if err := b.m.Delete(sha(sim.GoldenB50)); err != nil {
		t.Fatal(err)
	}
	if got := fix(sim.Public41B50); !strings.HasPrefix(got, first) {
		t.Errorf("the plan without the image: %q", got)
	}
	b.empty()
	if st := b.state(); !st.ImageFirst || !strings.Contains(st.Reason.ES, first) {
		t.Errorf("%s", st.Reason.ES)
	}
	if d := part(preset(t, b.state(), flexible), model.FWData); d.Status != "blocked" || !strings.HasPrefix(d.Fix.ES, first) || d.Fix.EN == "" {
		t.Errorf("%+v", d)
	}
	if got := sources(); !slices.Equal(got, []string{"intel-8804"}) {
		t.Errorf("to download: %q", got)
	}
	b.h.Reboot(false)
	if d := part(preset(t, b.state(), flexible), model.FWData); d.Status != "change" || !slices.Equal(sources(), []string{"intel-8804"}) {
		t.Errorf("after the restart: %+v, %q", d, sources())
	}

	// With nothing to lose, a restart is all it takes.
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	b = setup(t, sim.Options{Cards: []sim.CardOptions{public}})
	b.state()
	b.h.Cards[0].Flash.Data = sim.Public37B50
	st := b.state()
	if d := part(preset(t, st, flexible), model.FWData); d.Status != "blocked" || !strings.HasPrefix(d.Fix.ES, alone) || st.ImageFirst {
		t.Errorf("%+v\n%s", d, st.Reason.ES)
	}
}

// TestLossOfAPart: each part says by itself what the plan would ask to accept.
func TestLossOfAPart(t *testing.T) {
	t.Parallel()
	factory := sim.B50(3)
	factory.FWData, factory.FWCode = sim.Old31B50, [2]int{21, 1162}
	b60, rare := sim.B60(3), sim.B60(3)
	rare.FWData.VFs = 24
	for name, c := range map[string]struct {
		card sim.CardOptions
		id   string
		code string // what the FW code says
		data []string
	}{
		"factory, flexible": {factory, flexible, "brake at 60 °C is possible", nil},
		"factory, newest":   {factory, newest, "brake at 60 °C is possible", []string{"2 partitions instead of 12"}},
		"golden, newest":    {sim.B50(3), newest, "", []string{"With the new one you get 2 partitions instead of 24 and a possible brake at 60 °C"}},
		"B60":               {b60, newest, "", []string{"Afterwards you cannot go back"}},
		"B60 with 24":       {rare, newest, "", []string{"7 partitions instead of 24", ", and afterwards you cannot go back"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
			b.unlock()
			p := preset(t, b.state(), c.id)
			if got := part(p, model.FWCode).Loss.EN; !strings.Contains(got, c.code) || (got == "") != (c.code == "") {
				t.Errorf("FW code: %q", got)
			}
			data := part(p, model.FWData).Loss
			for _, w := range c.data {
				if !strings.Contains(data.EN, w) {
					t.Errorf("FWDATA: no %q in %q", w, data.EN)
				}
			}
			if got := rows(p, plan.Loss); c.data == nil && len(got) > 0 { // the others tell their own
				t.Errorf("FWDATA loses %q", got)
			}
			for _, x := range p.Parts {
				if (x.Loss.ES == "") != (x.Loss.EN == "") {
					t.Errorf("%+v", x.Loss)
				}
				if x.Status != "change" {
					if !x.Loss.Empty() {
						t.Errorf("%s is not written and loses %q", x.Component, x.Loss.EN)
					}
					continue
				}
				losses := slices.DeleteFunc(b.plan(x.SHA256).Changes, func(r plan.Change) bool { return r.Effect != plan.Loss })
				if (len(losses) > 0) != !x.Loss.Empty() {
					t.Errorf("%s says %q, and the plan %+v", x.Component, x.Loss.EN, losses)
				}
			}
		})
	}
}

// TestShrinks: whoever is about to restart has to know that partitions will be gone.
func TestShrinks(t *testing.T) {
	t.Parallel()
	public, factory := sim.B50(3), sim.B50(3)
	public.FWData, factory.FWData = sim.Public41B50, sim.Old31B50
	for name, c := range map[string]struct {
		card  sim.CardOptions
		write fwimage.Info
		to    int
		yes   bool
	}{
		"golden to public":                 {sim.B50(3), sim.Public41B50, 2, true},
		"golden to one that nobody knows":  {sim.B50(3), later(sim.Public41B50, 43), -1, true},
		"12 to one of the two 203.37":      {factory, sim.Public37B50, -1, true},
		"public to one of the two 203.37":  {public, sim.Public37B50, -1, false}, // neither has fewer than 2
		"B60 to the next public one":       {sim.B60(3), sim.ASRockB60v7, 0, false},
		"factory to the public one with 2": {factory, sim.Public41B50, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
			if to, yes := Shrinks(b.gpu(), b.state()); to != 0 || yes {
				t.Errorf("nothing written: %d %t", to, yes)
			}
			b.h.Cards[0].Flash.Data = c.write
			if to, yes := Shrinks(b.gpu(), b.state()); yes != c.yes || yes && to != c.to {
				t.Errorf("%d %t", to, yes)
			}
			b.h.Reboot(false)
			if to, yes := Shrinks(b.gpu(), b.state()); yes {
				t.Errorf("after the restart: %d", to)
			}
		})
	}

	b := golden(t)
	b.unlock()
	if j := b.accept(b.plan(sha(sim.Public41B50))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if to, yes := Shrinks(b.gpu(), b.state()); to != 2 || !yes {
		t.Errorf("written by Cefiro: %d %t", to, yes)
	}
	if to, yes := Shrinks(b.gpu(), nil); to != 0 || yes {
		t.Errorf("nothing known: %d %t", to, yes)
	}
}

func TestRareIsTold(t *testing.T) {
	t.Parallel()
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	for name, c := range map[string]struct {
		card sim.CardOptions
		want bool
	}{"golden": {sim.B50(3), true}, "public": {public, false}, "B60": {sim.B60(3), false}} {
		if st := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}}).state(); st.Rare != c.want {
			t.Errorf("%s: %t", name, st.Rare)
		}
	}
}

func TestPresetsToDownload(t *testing.T) {
	t.Parallel()
	b := golden(t).empty()
	from := func(id string) string {
		var out []string
		for _, s := range preset(t, b.state(), id).Sources {
			out = append(out, s.ID)
		}
		return strings.Join(out, " ")
	}
	if got := from(flexible); got != "lvfs-21.1180" { // it already has the golden
		t.Errorf("the golden card needs %q", got)
	}
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	b = setup(t, sim.Options{Cards: []sim.CardOptions{public}}).empty()
	if got := from(flexible); got != "intel-8804" { // one download with everything
		t.Errorf("the public card needs %q", got)
	}
	public.FWData = sim.Public37B50
	b = setup(t, sim.Options{Cards: []sim.CardOptions{public}}).empty()
	if got := from(flexible); got != "intel-8804" { // the two steps, before the first one
		t.Errorf("the public card with 203.37 needs %q", got)
	}
}

// The two 203.37 of the B50 share the number: from one to the other it takes two steps, and
// the profile leads through them.
func TestTwoSteps(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData = sim.Public37B50
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	data := func() (model.FWPresetPart, string) {
		p := preset(t, b.state(), flexible)
		var from []string
		for _, s := range p.Sources {
			from = append(from, s.ID)
		}
		if !p.Recommended || !slices.Contains(rows(p, plan.Gain), "Partitions it offers") && part(p, model.FWData).Status == "change" {
			t.Errorf("%s, gains %q", brief(p), rows(p, plan.Gain))
		}
		return part(p, model.FWData), strings.Join(from, " ")
	}
	write := func(image string) {
		t.Helper()
		b.unlock()
		if j := b.accept(b.plan(image)); j.Status != plan.Done {
			t.Fatal(j.Error)
		}
	}
	d, from := data()
	if d.Status != "change" || !d.Golden || d.SHA256 != sha(sim.GoldenB50) || !d.Why.Empty() || d.Via == nil || d.Via.SHA256 != sha(sim.Public41B50) || d.Via.VFs != 2 || !d.Via.Loss.Empty() || from != "" {
		t.Fatalf("%+v, via %+v, from %q", d, d.Via, from)
	}
	// Nobody starts without having what the second step takes.
	if err := b.m.Delete(d.SHA256); err != nil {
		t.Fatal(err)
	}
	if d, from := data(); d.SHA256 != "" || d.Via.SHA256 == "" || from != "intel-8804" {
		t.Errorf("without the golden: %+v, from %q", d, from)
	}
	write(d.Via.SHA256)
	if d, from := data(); d.Status != "blocked" || d.Via != nil || !strings.Contains(d.Why.ES, "Falta reiniciar") || !strings.Contains(d.Fix.ES, "La 203.41 ya está escrita") || from != "intel-8804" {
		t.Errorf("before the restart: %+v, from %q", d, from)
	}
	if err := b.m.Seed(sim.GoldenB50); err != nil {
		t.Fatal(err)
	}
	if d, from := data(); d.Status != "blocked" || from != "" {
		t.Errorf("with the golden back: %+v, from %q", d, from)
	}
	b.h.Reboot(false)
	if d, _ = data(); d.Status != "change" || d.Via != nil || d.SHA256 != sha(sim.GoldenB50) {
		t.Fatalf("the second step: %+v", d)
	}
	write(d.SHA256)
	b.h.Reboot(false)
	if d, _ := data(); d.Status != "same" || b.gpu().HWTotalVFs != 24 {
		t.Errorf("in the end: %+v", d)
	}
}

// Through another one, only if the golden can follow and nothing is lost on the way.
func TestNoWayThrough(t *testing.T) {
	t.Parallel()
	ahead, more := sim.B50(3), sim.B50(3)
	ahead.FWData, more.FWData = sim.Public37B50, sim.Public37B50
	ahead.FWData.ArbSVN = 2 // the golden has 1
	more.FWData.VFs, more.FWData.VFBarMiB = 12, 2048
	for name, c := range map[string]struct {
		card sim.CardOptions
		says string
	}{"its number went up": {ahead, "no longer accepts"}, "the public ones have fewer partitions": {more, "are called 203.37"}} {
		b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
		b.state()
		b.h.Reboot(false) // now its partitions are its own for sure
		for range 2 {
			if d := part(preset(t, b.state(), flexible), model.FWData); d.Status != "blocked" || d.Via != nil || d.SHA256 != "" || !strings.Contains(d.Why.EN, c.says) {
				t.Errorf("%s: %+v", name, d)
			}
			b.empty()
		}
	}
}

// TestOursAndGone: an FWDATA that nobody knows, written by Cefiro and deleted before the
// restart. The golden can go back at once, and nobody says that it is in the library.
func TestOursAndGone(t *testing.T) {
	t.Parallel()
	b := golden(t)
	odd := later(sim.Public41B50, 43)
	if _, err := b.m.Import(t.Context(), "x.bin", strings.NewReader(string(fwimage.Build(odd)))); err != nil {
		t.Fatal(err)
	}
	b.unlock()
	if j := b.accept(b.plan(sha(odd))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	b.empty()
	st := b.state()
	if RestartFirst(st) || st.ImageFirst {
		t.Errorf("%t %t", RestartFirst(st), st.ImageFirst)
	}
	p := preset(t, st, flexible)
	if d := part(p, model.FWData); d.Status != "change" || len(p.Sources) != 1 || p.Sources[0].ID != "intel-8804" {
		t.Errorf("%s, from %+v", brief(p), p.Sources)
	}
}

func TestNoPresets(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.h.Cards[0].Survive()
	if st := b.state(); st.Presets == nil || len(st.Presets) != 0 {
		t.Errorf("in rescue mode: %q", briefs(st))
	}
}

// What a person sees of another maker's board.
func TestBoards(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.GunnirB50(3)}})
	g, st := b.gpu(), b.state()
	if g.Maker != "Gunnir" || g.Board != "Gunnir LP" || st.Label != "GBHB3_261721" {
		t.Errorf("%q %q %q", g.Maker, g.Board, st.Label)
	}
	for _, w := range []string{"only its maker", "24 partitions"} {
		if !strings.Contains(st.BoardNote.EN, w) {
			t.Errorf("no %q in %q", w, st.BoardNote.EN)
		}
	}
	if strings.Contains(st.BoardNote.EN, "Gunnir offers") { // its image is older than this card
		t.Error(st.BoardNote.EN)
	}
	bare := sim.GunnirB50(3)
	bare.FWData.VFs = 0
	if s := setup(t, sim.Options{Cards: []sim.CardOptions{bare}}).state(); !strings.Contains(s.BoardNote.EN, "Cefiro does not write it") {
		t.Errorf("without VFs: %q", s.BoardNote.EN)
	}
	rare := sim.B60(3)
	rare.FWData.VFs = 24
	if s := setup(t, sim.Options{Cards: []sim.CardOptions{rare}}).state(); !strings.Contains(s.BoardNote.EN, "offers 24 partitions, more than any") {
		t.Errorf("a B60 with 24 VFs: %q", s.BoardNote.EN)
	}
	if s := golden(t).state(); !s.BoardNote.Empty() || s.Label != "" {
		t.Errorf("Intel's: %q %q", s.BoardNote.EN, s.Label)
	}
	odd := sim.GunnirB50(3)
	odd.SubVendor, odd.SubDevice = "abcd", "0001"
	b = setup(t, sim.Options{Cards: []sim.CardOptions{odd}})
	if g, st := b.gpu(), b.state(); g.Board != "" || len(st.Presets) != 1 || strings.Contains(st.BoardNote.EN, "one from") {
		t.Errorf("%q %d %q", g.Board, len(st.Presets), st.BoardNote.EN)
	}
}

// Every preset of every board in the catalogue can be had from one of our sources, and
// what counts as stable changes with time.
func TestChoices(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, e := range catalogue() {
		for _, d := range e.Devices {
			if seen[d] {
				continue
			}
			seen[d] = true
			f := strings.FieldsFunc(d, func(r rune) bool { return r == ':' || r == '/' })
			g := &model.GPU{Vendor: f[0], Device: f[1], SubVendor: f[2], SubDevice: f[3], Chip: "G21"}
			if f[1] == "e222" || f[1] == "e223" {
				g.Chip = "G31"
			}
			c := &current{g: g, r: &reading{}}
			all := c.choices(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC))
			for id, want := range all {
				if want[model.FWCode] == nil || want[model.FWData] == nil || want[model.OpromCode] == nil {
					t.Errorf("%s: %s lacks a part", d, id)
				}
				for k, x := range want {
					if !slices.ContainsFunc(sources, func(s source) bool { return s.has(x) }) {
						t.Errorf("%s: nobody gives %s %s %s", d, id, k, x.Version)
					}
				}
			}
			if dual := f[2] == "6688" && strings.HasPrefix(f[3], "807"); alike(all[newest], all[stable]) == dual {
				t.Errorf("%s: newest and stable alike: %v", d, !dual)
			}
			if golden := d == "8086:e212/8086:1114" || d == "8086:e20b/8086:1100"; (all[flexible] != nil) != golden {
				t.Errorf("%s: flexible: %v", d, all[flexible])
			}
		}
	}
	b50 := &current{g: &model.GPU{Vendor: "8086", Device: "e212", SubVendor: "8086", SubDevice: "1114", Chip: "G21"}, r: &reading{}}
	code := func(day string) string {
		at, _ := time.Parse(time.DateOnly, day)
		if e := b50.choices(at)[stable][model.FWCode]; e != nil {
			return e.Version
		}
		return ""
	}
	for day, want := range map[string]string{"2026-03-18": "", "2026-03-19": "21.1174", "2026-06-12": "21.1177", "2026-09-08": "21.1177", "2026-09-09": "21.1182"} {
		if got := code(day); got != want {
			t.Errorf("on %s the stable one is %q, not %q", day, got, want)
		}
	}
	for _, e := range catalogue() {
		for _, s := range e.Sources {
			if i := strings.LastIndexByte(s, ' '); published[s[:max(i, 0)]] == "" {
				t.Fatalf("%q has no date", s)
			}
		}
	}
}

func TestLabel(t *testing.T) {
	t.Parallel()
	for out, want := range map[string]string{
		"OEM Version: 47424842335f323631373231\n": "GBHB3_261721", "OEM Version: \n": "", "": "",
		"OEM Version: 0000\n": "", "OEM Version: 41000a42\n": "", "OEM Version: 2401000041420000463630435450523200\n": "F60CTPR2", "Illegal OEM Version: length 300 bigger than 256\n": "",
	} {
		if got := parseLabel(out); got != want {
			t.Errorf("%q: %q", out, got)
		}
	}
}
