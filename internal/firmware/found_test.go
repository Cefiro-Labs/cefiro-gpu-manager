package firmware

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/fetch/fetchtest"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// b50Device is the board of Intel's B50.
var b50Device = []fwimage.Device{{Vendor: 0x8086, Device: 0xe212, SubVendor: 0x8086, SubDevice: 0x1114}}

// late is a package that came out after this version, and what it takes to have it.
func late(b *bench, date string, files ...file) Package {
	pkg := cabinet(files...)
	b.m.Client = fetch.New("1", fetchtest.Transport(b, func(w http.ResponseWriter, r *http.Request) { w.Write(pkg) }))
	p := Package{ID: "lvfs-21.1200", Name: "LVFS 21.1200", Tag: "LVFS 21.1200", URL: "https://fwupd.org/downloads/x.cab", Bytes: int64(len(pkg)), Date: date, SHA256: sum256(pkg)}
	if added, err := b.m.Found(p); err != nil || !added {
		b.Fatal(added, err)
	}
	return p
}

func (b *bench) fetch(id string) *plan.Job {
	b.Helper()
	p, err := b.m.PlanFetch(id)
	if err != nil {
		b.Fatal(err)
	}
	bilingual(b.T, p)
	return b.run(p, plan.Approval{})
}

func has(list []Want, id string) bool {
	return slices.ContainsFunc(list, func(w Want) bool { return w.Source.ID == id })
}

// What comes out after this version of Cefiro is known once it has been downloaded, but
// it is not pushed on anybody until it has been out for a while.
func TestLatePackage(t *testing.T) {
	t.Parallel()
	b := golden(t)
	code := fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1200, HWSku: 2, Date: "2026-12-20"})
	old := fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1199, HWSku: 2, Date: "2026-12-10"})
	odd := fwimage.Build(fwimage.Info{Component: model.FWData, Format: 1, Major: 203, Minor: 90, VFs: 63, VFBarMiB: 256, Devices: b50Device})
	today := time.Now().Format(time.DateOnly)
	p := late(b, today, file{"bmg_g21_fwupdate.bin", code}, file{"bmg_g21_fwupdate_recovery.bin", old}, file{"new_format.bin", []byte("what is this")}, file{"fwdata.bin", odd})

	gpus := []*model.GPU{b.gpu()}
	if w := b.m.Wanted(gpus, nil, time.Now()); !has(w, p.ID) || w[len(w)-1].Why.Empty() {
		t.Fatalf("it is not wanted: %+v", w)
	}
	find := func(m *Manager) model.Source {
		s := m.Sources()
		return s[slices.IndexFunc(s, func(s model.Source) bool { return s.ID == p.ID })]
	}
	if s := find(b.m); s.Have || !s.Late || s.Notes.Empty() {
		t.Errorf("before: %+v", s)
	}
	if b.m.Knows(sum256(code)) {
		t.Error("known before it was downloaded")
	}
	if j := b.fetch(p.ID); j.Status != plan.Done {
		t.Fatalf("%+v", j.Error)
	}
	check := func(m *Manager) {
		t.Helper()
		if s := find(m); !s.Have || s.Odd != 2 || s.Date != today {
			t.Errorf("after: %+v", s)
		}
		if has(m.Wanted(gpus, nil, time.Now()), p.ID) {
			t.Error("still wanted")
		}
		i := m.item(sum256(code)).img
		if !i.Known || !i.Late || !slices.Equal(i.Sources, []string{"LVFS 21.1200 main"}) {
			t.Errorf("%+v", i)
		}
		if i := m.item(sum256(old)).img; !slices.Equal(i.Sources, []string{"LVFS 21.1200 recovery"}) {
			t.Errorf("%+v", i)
		}
		if m.Knows(sum256(odd)) {
			t.Error("an image with 63 partitions passed for a known one")
		}
		f := m.State(context.Background(), b.gpu(), true)
		if d := part(preset(t, f, newest), model.FWCode); d.Version != "21.1200" || d.Published != today {
			t.Errorf("newest: %+v", d)
		}
		for _, id := range []string{flexible, stable} {
			if d := part(preset(t, f, id), model.FWCode); d.Version == "21.1200" {
				t.Errorf("%s: %+v", id, d)
			}
		}
		for _, x := range f.Candidates {
			if x.Image.SHA256 == sum256(code) && (x.Recommended || !x.Newest || !slices.ContainsFunc(x.Notices, func(n plan.Notice) bool { return n.Code == "late-image" })) {
				t.Errorf("%+v", x)
			}
		}
	}
	check(b.m)
	again, err := New(b.h, b.m.dir, b.store)
	if err != nil {
		t.Fatal(err)
	}
	again.pause, again.patience, again.quiet, again.extra = b.m.pause, b.m.patience, b.m.quiet, b.m.extra
	check(again)

	// Three months later it is one like the others.
	c := &current{g: b.gpu(), r: &reading{}, all: b.m.all()}
	later := c.choices(time.Now().Add(settled + 24*time.Hour))
	for _, id := range []string{flexible, stable} {
		if v := later[id][model.FWCode].Version; v != "21.1200" {
			t.Errorf("%s after three months: %s", id, v)
		}
	}

	// A damaged file of findings costs only what it had.
	os.WriteFile(b.m.findingsPath(), []byte(`{"packages":[null,{"id":"x"}],"images":[null]}`), 0o600)
	if m, err := New(b.h, b.m.dir, b.store); err != nil || len(m.Sources()) != len(sources) || len(m.all()) != len(catalogue()) {
		t.Errorf("%v, %+v", err, m.found)
	}
}

// A package that this version knows from its catalogue is not news.
func TestFoundKnown(t *testing.T) {
	t.Parallel()
	b := golden(t)
	s := sources[0]
	for _, p := range []Package{
		{ID: "x", Tag: "y", URL: "https://fwupd.org/other.cab", SHA256: s.sum},
		{ID: "x", Tag: "y", URL: s.url, SHA256: strings.Repeat("0", 64)},
	} {
		if added, err := b.m.Found(p); err != nil || added || len(b.m.Sources()) != len(sources) {
			t.Errorf("%+v: %v", p, err)
		}
	}
	// With the same number and other contents it is.
	added, err := b.m.Found(Package{ID: s.ID, Name: s.Name, Tag: s.tag, URL: "https://fwupd.org/other.cab", SHA256: strings.Repeat("0", 64)})
	if last := b.m.Sources()[len(sources)]; err != nil || !added || last.ID != s.ID+"-000000" || last.Have {
		t.Errorf("%+v: %v", last, err)
	}
	if !b.m.KnowsDriver("8804") || b.m.KnowsDriver("9999") {
		t.Error("8804 is in the catalogue and 9999 is not")
	}
	if !b.m.KnowsCRC(0x82a72f16) || b.m.KnowsCRC(0x82a72f17) {
		t.Error("the golden of the B50 is known by its CRC")
	}
}

func TestWanted(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.m.items = map[string]*item{} // the images of the demo stand for the published ones
	g := b.gpu()
	ids := func(m *Manager, gpus ...*model.GPU) string {
		var out []string
		for _, w := range m.Wanted(gpus, nil, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)) {
			out = append(out, w.Source.ID)
			if w.Why.Empty() || w.Why.ES == w.Why.EN {
				t.Errorf("%s: why? %+v", w.Source.ID, w.Why)
			}
		}
		return strings.Join(out, " ")
	}
	if got := ids(b.m, g); got != "lvfs-21.1180 intel-8804" {
		t.Errorf("golden B50: %s", got)
	}
	if got := ids(b.m); got != "" {
		t.Errorf("without cards: %s", got)
	}
	foreign := *g
	foreign.SubVendor, foreign.SubDevice = "1234", "5678"
	if got := ids(b.m, &foreign); got != "lvfs-21.1180" {
		t.Errorf("a board nobody knows: %s", got)
	}
	// One with an FWDATA that only an old driver has.
	w := b.m.Wanted([]*model.GPU{g}, map[string]*model.FirmwareState{g.BDF: {Profile: b.m.lookup(oldB50(t)).profile()}}, time.Now())
	if !has(w, "intel-6979") || !strings.Contains(w[len(w)-1].Why.ES+w[len(w)-2].Why.ES, "para poder volver") {
		t.Errorf("the one it has now: %+v", w)
	}

	// What somebody deletes does not come back by itself.
	for _, e := range catalogue() {
		if e.VFs == 24 && e.fits(g) {
			b.m.items[e.SHA256] = &item{img: &model.Image{SHA256: e.SHA256}}
			if got := ids(b.m, g); got != "lvfs-21.1180" {
				t.Errorf("with the golden: %s", got)
			}
			if err := b.m.Delete(e.SHA256); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := ids(b.m, g); got != "lvfs-21.1180" {
		t.Errorf("after deleting the golden: %s", got)
	}
	again, err := New(b.h, b.m.dir, b.store)
	if err != nil || ids(again, g) != "lvfs-21.1180" {
		t.Errorf("after a restart: %v", err)
	}
}

// oldB50 is the FWDATA of the B50 with 12 VFs.
func oldB50(t *testing.T) string {
	for _, e := range catalogue() {
		if e.VFs == 12 && e.SHA256 != "" {
			return e.SHA256
		}
	}
	t.Fatal("there is none")
	return ""
}

// Deleting an image and adding it again leaves everything as it was.
func TestUnwanted(t *testing.T) {
	t.Parallel()
	b := golden(t)
	i := b.m.Images()[0]
	data, err := os.ReadFile(b.m.imagePath(i.SHA256))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.m.Delete(i.SHA256); err != nil || !b.m.unwanted(i.SHA256) {
		t.Fatal(err)
	}
	if _, err := b.m.Import(context.Background(), "x.bin", strings.NewReader(string(data))); err != nil || b.m.unwanted(i.SHA256) {
		t.Errorf("it is back and still unwanted: %v", err)
	}
}

// What Cefiro brings by itself does not bring back what somebody deleted, and what a
// person asks for does.
func TestDeletedStaysAway(t *testing.T) {
	t.Parallel()
	b := golden(t)
	code := fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1200, HWSku: 2, Date: "2026-12-20"})
	gone := b.m.Images()[0].SHA256
	data, err := os.ReadFile(b.m.imagePath(gone))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.m.Delete(gone); err != nil {
		t.Fatal(err)
	}
	p := late(b, "2026-12-20", file{"new.bin", code}, file{"old.bin", data})
	own, err := b.m.PlanBring(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j := b.run(own, plan.Approval{}); j.Status != plan.Done || b.m.item(sum256(code)) == nil || b.m.item(gone) != nil || !b.m.unwanted(gone) {
		t.Errorf("%+v", j)
	}
	if j := b.fetch(p.ID); j.Status != plan.Done || b.m.item(gone) == nil || b.m.unwanted(gone) {
		t.Errorf("asked for by a person: %+v", j)
	}
}
