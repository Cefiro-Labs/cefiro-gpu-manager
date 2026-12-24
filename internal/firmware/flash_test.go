package firmware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/sriov"
)

type bench struct {
	*testing.T
	h     *sim.Host
	m     *Manager
	store *config.Store
	data  string // where the store keeps its file
	e     *plan.Engine
}

func setup(t *testing.T, o sim.Options, extra ...fwimage.Info) *bench {
	t.Helper()
	dir := t.TempDir()
	store, err := config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := sim.New(o)
	m, err := New(h, t.TempDir(), store)
	if err != nil {
		t.Fatal(err)
	}
	m.pause, m.patience, m.quiet = time.Millisecond, 50*time.Millisecond, 300*time.Millisecond
	if err := m.Seed(append(sim.DemoImages(), extra...)...); err != nil {
		t.Fatal(err)
	}
	return &bench{t, h, m, store, dir, plan.NewEngine(h, "", nil)}
}

func golden(t *testing.T) *bench {
	return setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
}

func (b *bench) gpu() *model.GPU { return pci.Discover(b.h)[0] }

func (b *bench) state() *model.FirmwareState {
	return b.m.State(context.Background(), b.gpu(), true)
}

func sha(i fwimage.Info) string {
	info, _ := fwimage.Parse(fwimage.Build(i))
	return info.SHA256
}

func (b *bench) pick(c model.Component, v string) string {
	b.Helper()
	for _, i := range b.m.Images() {
		if i.Component == c && i.Version == v {
			return i.SHA256
		}
	}
	b.Fatalf("no image of %s %s", c, v)
	return ""
}

func (b *bench) plan(images ...string) *plan.Plan {
	b.Helper()
	p, err := b.m.PlanFlash(context.Background(), b.gpu(), images)
	if err != nil {
		b.Fatal(err)
	}
	return p
}

// accept applies a plan ticking everything it asks for.
func (b *bench) accept(p *plan.Plan) *plan.Job {
	b.Helper()
	a := plan.Approval{Phrase: p.Phrase}
	for _, n := range p.Notices {
		if n.Ack {
			a.Acks = append(a.Acks, n.Code)
		}
	}
	return b.run(p, a)
}

func (b *bench) run(p *plan.Plan, a plan.Approval) *plan.Job {
	b.Helper()
	b.e.Submit(p)
	j, err := b.e.Apply(p.ID, a)
	if err != nil {
		b.Fatalf("%v (blocks: %v)", err, codes(p, plan.Block))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := b.e.WaitIdle(ctx); err != nil {
		b.Fatal(err)
	}
	return b.e.Job(j.ID)
}

func codes(p *plan.Plan, l plan.Level) []string {
	var out []string
	for _, n := range p.Notices {
		if n.Level == l {
			out = append(out, n.Code)
		}
	}
	return out
}

func acks(p *plan.Plan) []string {
	var out []string
	for _, n := range p.Notices {
		if n.Ack {
			out = append(out, n.Code)
		}
	}
	slices.Sort(out)
	return out
}

func (b *bench) unlock() {
	b.Helper()
	if err := b.store.UpdateCard(b.gpu(), func(c *config.Card) { c.UnlockFWData = true }); err != nil {
		b.Fatal(err)
	}
}

func versions(s *model.FirmwareState) string {
	var out []string
	for _, p := range s.Parts {
		out = append(out, p.Version)
	}
	return strings.Join(out, " ")
}

func (b *bench) safeImages() []string {
	return []string{b.pick(model.OpromData, "23.1066"), b.pick(model.FWCode, "21.1182"), b.pick(model.OpromCode, "23.1066")}
}

// bilingual fails when a text lacks one of the languages or shows a formatting
// mistake.
func bilingual(t *testing.T, p *plan.Plan) {
	t.Helper()
	check := func(where string, x i18n.Text) {
		if (x.ES == "") != (x.EN == "") || strings.Contains(x.ES+x.EN, "%!") || strings.ContainsAny(x.ES+x.EN, "!¡") {
			t.Errorf("%s: %+v", where, x)
		}
	}
	check("title", p.Title)
	check("summary", p.Summary)
	check("rollback", p.Rollback)
	for _, n := range append(slices.Clone(p.Notices), p.AfterDo...) {
		check(n.Code, n.Title)
		check(n.Code, n.Body)
		check(n.Code, n.Fix)
		if n.Title.Empty() || n.Body.Empty() {
			t.Errorf("notice %s says nothing", n.Code)
		}
	}
	for _, c := range p.Changes {
		check("change", c.Label)
		check("change", c.Before)
		check("change", c.After)
		check("change", c.Note)
	}
	for _, s := range p.Steps {
		check("step", s.Title)
	}
}

func TestGoldenUpdateKeepsTheVFs(t *testing.T) {
	t.Parallel()
	b := golden(t)
	st := b.state()
	if !st.Available || !st.Protected || versions(st) != "21.1177 23.1065 23.1065 203.37" || !st.Reason.Empty() || st.DataArbSVN != 1 || st.IGSC != "1.4.2" {
		t.Fatalf("%+v", st)
	}
	if p := st.Profile; p == nil || !p.Golden || !p.Exact || p.VFs != 24 || p.SHA256 != sha(sim.GoldenB50) {
		t.Fatalf("%+v", st.Profile)
	}
	var recommended []string
	for _, c := range st.Candidates {
		if c.Recommended {
			recommended = append(recommended, c.Image.SHA256)
		}
	}
	want := b.safeImages()
	slices.Sort(want)
	slices.Sort(recommended)
	if !slices.Equal(want, recommended) {
		t.Fatalf("recommended %v", recommended)
	}

	b.h.Changes()
	p := b.plan(b.safeImages()...)
	bilingual(t, p)
	if p.Blocked() || p.Phrase != "" || p.After != plan.ColdBoot || p.Risk != plan.RiskCritical || !slices.Equal(acks(p), []string{"flash-risk"}) {
		t.Fatalf("blocks %v, acks %v, %+v", codes(p, plan.Block), acks(p), p)
	}
	for _, c := range p.Changes {
		if c.Effect == plan.Loss {
			t.Errorf("a safe update announces a loss: %+v", c)
		}
	}
	if l := b.h.Changes(); len(l) != 0 {
		t.Errorf("making the plan changed the machine: %v", l)
	}
	j := b.accept(p)
	if j.Status != plan.Done {
		t.Fatalf("%s: %v", j.Status, j.Error)
	}
	var writes []string
	log := b.h.Changes()
	for _, l := range log {
		if strings.Contains(l, " update ") {
			writes = append(writes, strings.Fields(l)[2])
			if !strings.Contains(l, " --device /dev/mei0 ") {
				t.Errorf("the card is not named: %s", l)
			}
		}
	}
	if !slices.Equal(writes, []string{"fw", "oprom-code", "oprom-data"}) {
		t.Errorf("order of writing: %v", writes)
	}
	power := pci.Dev(b.gpu().BDF, "power/control")
	if log[0] != "attr "+power+"=on" || log[len(log)-1] != "attr "+power+"=auto" {
		t.Errorf("power/control: %v", log)
	}

	st = b.state()
	if versions(st) != "21.1182 23.1066 23.1066 203.37" || !slices.Equal(st.ColdBootPending, []model.Component{model.FWCode}) || !slices.Equal(st.RestartPending, []model.Component{model.OpromCode, model.OpromData}) || !st.Reason.Empty() {
		t.Fatalf("%+v", st)
	}
	b.h.Reboot(true)
	g := b.gpu()
	st = b.state()
	if g.TotalVFs != 24 || g.VFWindow != 48<<30 || !st.Profile.Golden || len(st.ColdBootPending)+len(st.RestartPending) != 0 || b.h.Cards[0].Running.Code != [2]int{21, 1182} {
		t.Fatalf("%+v\n%+v", g, st)
	}
	if !strings.Contains(st.Reason.ES, "30 segundos") {
		t.Errorf("nothing is said about the power cut: %+v", st.Reason)
	}
	for _, c := range st.Candidates {
		if c.Recommended {
			t.Errorf("still recommended: %+v", c.Image)
		}
	}
}

func TestReminderOfThePowerCutEnds(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	b.accept(b.plan(b.pick(model.FWCode, "21.1182")))
	b.h.Reboot(false)
	b.state()
	b.store.UpdateCard(b.gpu(), func(c *config.Card) {
		if len(c.Written) != 1 || c.Written[0].BootID != "" {
			t.Errorf("%+v", c.Written)
		}
		c.Written[0].At = time.Now().Add(-8 * 24 * time.Hour)
	})
	if st := b.state(); !st.Reason.Empty() || len(st.ColdBootPending) != 0 || len(b.store.Card(b.gpu()).Written) != 0 {
		t.Errorf("%+v", st.Reason)
	}
}

func TestOldCodeAfterRestartIsStillPending(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	b.accept(b.plan(b.pick(model.FWCode, "21.1182")))
	b.h.Reboot(false)
	b.h.Cards[0].Flash.Code = [2]int{21, 1177} // the card reports what it runs
	if st := b.state(); !slices.Equal(st.ColdBootPending, []model.Component{model.FWCode}) {
		t.Errorf("%+v", st)
	}
}

func TestReplacingGoldenTakesEffort(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	public := b.pick(model.FWData, "203.41")
	p := b.plan(public)
	bilingual(t, p)
	if got := codes(p, plan.Block); !slices.Equal(got, []string{"fwdata-locked"}) {
		t.Fatalf("blocks %v", got)
	}
	b.unlock()
	b.store.UpdateCard(b.gpu(), func(c *config.Card) { c.SRIOV = &model.SRIOVConfig{VFs: make([]model.VFConfig, 3)} })
	p = b.plan(public)
	bilingual(t, p)
	if p.Blocked() || p.After != plan.Reboot || p.Phrase != "FWDATA 203.41 2 VF" {
		t.Fatalf("blocks %v, phrase %q", codes(p, plan.Block), p.Phrase)
	}
	if got := acks(p); !slices.Equal(got, []string{"flash-risk", "loss-throttle", "loss-vfs", "loss-window"}) {
		t.Errorf("acks %v", got)
	}
	for _, n := range p.Notices {
		if n.Code == "loss-vfs" && (n.Title.ES != "Particiones que ofrece: 24 particiones → 2 particiones" || !strings.Contains(n.Body.ES, "usa 3")) {
			t.Errorf("%+v", n)
		}
	}
	b.e.Submit(p)
	if _, err := b.e.Apply(p.ID, plan.Approval{Phrase: p.Phrase, Acks: []string{"flash-risk"}}); err != plan.ErrAck {
		t.Errorf("applied without accepting the losses: %v", err)
	}
	if _, err := b.e.Apply(p.ID, plan.Approval{Acks: acks(p)}); err != plan.ErrPhrase {
		t.Errorf("applied without the phrase: %v", err)
	}
	j := b.accept(b.plan(public))
	if j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}
	st := b.state()
	if i := slices.IndexFunc(j.AfterDo, func(n plan.Notice) bool { return n.Code == "check-vfs" }); i < 0 || !st.Protected || !strings.HasPrefix(j.AfterDo[i].Body.ES, "La página Firmware debe mostrar 2 particiones. ") || !strings.Contains(j.AfterDo[i].Body.ES, "ya se ha vuelto a activar") {
		t.Errorf("%+v", j.AfterDo)
	}
	if st.Profile.SHA256 != public || st.Profile.VFs != 2 || !st.Profile.Exact || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) || len(st.ColdBootPending) != 0 || !st.Reason.Empty() || b.gpu().HWTotalVFs != 24 {
		t.Fatalf("%+v %+v", st, st.Profile)
	}
	b.h.Reboot(false)
	if st = b.state(); b.gpu().TotalVFs != 2 || st.Profile.VFs != 2 || len(st.RestartPending) != 0 || !st.Reason.Empty() {
		t.Fatalf("%+v", st)
	}
	// And the way back, which igsc accepts although the number is lower. The
	// permission was for one change only.
	if got := codes(b.plan(sha(sim.GoldenB50)), plan.Block); !st.Protected || !slices.Equal(got, []string{"fwdata-locked"}) {
		t.Fatalf("still unlocked after a change: blocks %v", got)
	}
	b.unlock()
	if j := b.accept(b.plan(sha(sim.GoldenB50))); j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}
	b.h.Reboot(false)
	if g := b.gpu(); g.TotalVFs != 24 || !b.state().Profile.Golden {
		t.Errorf("%+v", g)
	}
}

// TestNoWayBack: whoever leaves an FWDATA behind should have a copy of it.
func TestNoWayBack(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.unlock()
	find := func(p *plan.Plan, code string) *plan.Notice {
		if i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == code }); i >= 0 {
			return &p.Notices[i]
		}
		return nil
	}
	images := []string{b.pick(model.FWData, "203.41"), b.pick(model.FWCode, "21.1182")}
	p := b.plan(images...)
	if find(p, "no-way-back") != nil || find(p, "two-goes") == nil || p.After != plan.ColdBoot {
		t.Errorf("%+v", p.Notices)
	}
	if err := b.m.Delete(sha(sim.GoldenB50)); err != nil {
		t.Fatal(err)
	}
	p = b.plan(images...)
	bilingual(t, p)
	if n := find(p, "no-way-back"); n == nil || n.Level != plan.Danger {
		t.Errorf("%+v", n)
	}
	for _, e := range catalogue() {
		if e.Component != model.FWData || !slices.Contains(e.Devices, "8086:e212/8086:1114") || e.SHA256 == "" {
			continue
		}
		want := map[string]string{"203.31": "Intel driver 101.6979", "203.39": "LVFS 21.1174", "203.41": "LVFS 21.1177"}[e.Version]
		if e.VFs == 24 {
			want = "Intel driver 101.8804"
		}
		if got := b.m.origin(e.SHA256); want != "" && got != want {
			t.Errorf("%s with %d VFs: %q", e.Version, e.VFs, got)
		}
	}
	if got := b.m.origin("x"); got != "" {
		t.Errorf("%q", got)
	}
}

func TestTwoImagesWithTheSameNumber(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData = sim.Public37B50
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}}, sim.Public37B50)
	b.unlock()
	st := b.state()
	if p := st.Profile; p == nil || p.Golden || p.VFs != 2 || !p.Exact || p.SHA256 != sha(sim.Public37B50) {
		t.Fatalf("%+v", st.Profile)
	}
	p := b.plan(sha(sim.GoldenB50))
	bilingual(t, p)
	if got := codes(p, plan.Block); !slices.Equal(got, []string{"fwdata-hop"}) {
		t.Fatalf("blocks %v", got)
	}
	if p := b.plan(sha(sim.Public37B50)); !slices.Equal(codes(p, plan.Block), []string{"same-version"}) {
		t.Errorf("blocks %v", codes(p, plan.Block))
	}
	for _, step := range []fwimage.Info{sim.Public41B50, sim.GoldenB50} {
		b.unlock()
		p := b.plan(sha(step))
		if j := b.accept(p); j.Status != plan.Done {
			t.Fatalf("%v", j.Error)
		}
		b.h.Reboot(false)
	}
	if g := b.gpu(); g.TotalVFs != 24 {
		t.Errorf("%d VFs after the hop", g.TotalVFs)
	}
	if p := b.state().Profile; !p.Golden || !p.Exact {
		t.Errorf("%+v", p)
	}
}

// public41 is a B50 with the public 203.41, where both 203.37 can be told apart
// only by their VFs.
func public41(t *testing.T) *bench {
	o := sim.B50(3)
	o.FWData = sim.Public41B50
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}}, sim.Public37B50)
	b.state()
	b.unlock()
	return b
}

// TestSilenceAfterWriting: the card may answer again long after the job gave up on
// it, and then it is known what it was given, and by whom.
func TestSilenceAfterWriting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		image   fwimage.Info
		took    bool
		restart bool // the machine restarts before the card is looked at again
	}{
		{"24 partitions", sim.GoldenB50, true, false},
		{"2 partitions with the same number", sim.Public37B50, true, false},
		{"24 partitions, after a restart", sim.GoldenB50, true, true},
		{"the card did not take it", sim.GoldenB50, false, false},
	} {
		for _, died := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, Cefiro died %v", c.name, died), func(t *testing.T) {
				b := public41(t)
				b.h.Fake = sim.IGSCFaults{Deaf: 1 << 30}
				if j := b.accept(b.plan(sha(c.image))); j.Status != plan.Failed || !strings.Contains(j.Error.ES, "no contesta") {
					t.Fatalf("%s: %+v", j.Status, j.Error)
				}
				if st := b.state(); len(st.RestartPending) != 0 || st.Available {
					t.Errorf("silent: %+v", st)
				}
				if !c.took {
					b.h.Cards[0].Flash.Data = sim.Public41B50
				}
				b.h.Fake = sim.IGSCFaults{}
				if c.restart {
					b.h.Reboot(false)
				}
				if died {
					m, err := New(b.h, b.m.dir, b.store)
					if err != nil {
						t.Fatal(err)
					}
					m.extra, m.pause, m.patience, m.quiet = b.m.extra, b.m.pause, b.m.patience, b.m.quiet
					b.m = m
				}
				st := b.state()
				want, pending := c.image, 1
				if c.restart {
					pending = 0
				}
				if !c.took {
					want, pending = sim.Public41B50, 0
				}
				if p := st.Profile; p == nil || p.SHA256 != sha(want) || p.VFs != want.VFs || !p.Exact || st.Protected != c.took || len(st.RestartPending) != pending {
					t.Errorf("%+v\n%+v", st, st.Profile)
				}
				if !st.Reason.Empty() {
					t.Errorf("somebody is blamed: %s", st.Reason.ES)
				}
				b.h.Reboot(false)
				if st = b.state(); st.Profile.SHA256 != sha(want) || len(st.RestartPending) != 0 || !st.Reason.Empty() {
					t.Errorf("after a restart: %+v\n%+v", st, st.Profile)
				}
			})
		}
	}
}

// TestCodeAfterSilence: the power is cut because the card went silent, and nobody
// else is to blame for the version it comes back with.
func TestCodeAfterSilence(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	b.h.Fake = sim.IGSCFaults{Deaf: 1 << 30}
	if j := b.accept(p); j.Status != plan.Failed {
		t.Fatalf("%s", j.Status)
	}
	b.h.Fake = sim.IGSCFaults{}
	b.h.Reboot(true)
	if st := b.state(); !st.Profile.Golden || len(st.ColdBootPending) != 0 || strings.Contains(st.Reason.ES, "no ha sido Cefiro") || !strings.Contains(st.Reason.ES, "30 segundos") {
		t.Errorf("%+v", st)
	}
}

// TestNothingWrittenWithoutANote: if Cefiro could not remember the write, it does
// not make it.
func TestNothingWrittenWithoutANote(t *testing.T) {
	t.Parallel()
	b := golden(t)
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	os.Remove(b.m.notesPath())
	if err := os.Mkdir(b.m.notesPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	b.h.Changes()
	if j := b.accept(p); j.Status != plan.Failed || strings.Contains(strings.Join(b.h.Changes(), "\n"), " update ") {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
}

func TestFailuresWhileWriting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		fault  sim.IGSCFaults
		status plan.Status
		says   string
		code   string // what the card has afterwards
	}{
		{"refuses without saying so", sim.IGSCFaults{SilentRefusal: true}, plan.Failed, "sin explicarlo", "21.1177"},
		{"stops at 40 %", sim.IGSCFaults{FailAt: 40}, plan.Failed, "sigue contestando", "21.1177"},
		{"silent for a while", sim.IGSCFaults{Deaf: 4}, plan.Done, "", "21.1182"},
		{"silent for good", sim.IGSCFaults{Deaf: 1 << 30}, plan.Failed, "no contesta", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := golden(t)
			if c.status == plan.Done {
				b.m.patience = 10 * time.Second // this machine may be busy too
			}
			p := b.plan(b.safeImages()...)
			b.h.Fake = c.fault
			b.h.Changes()
			j := b.accept(p)
			if j.Status != c.status {
				t.Fatalf("%s: %v", j.Status, j.Error)
			}
			log := b.h.Changes()
			if c.status == plan.Failed {
				if !strings.Contains(j.Error.ES, c.says) || j.Error.EN == j.Error.ES {
					t.Errorf("%+v", j.Error)
				}
				if n := strings.Count(strings.Join(log, "\n"), " update "); n != 1 {
					t.Errorf("%d writes after a failure", n)
				}
				if w := b.store.Card(b.gpu()).Written; len(w) != 0 {
					t.Errorf("noted down as written: %+v", w)
				}
			}
			if last := log[len(log)-1]; !strings.HasSuffix(last, "power/control=auto") {
				t.Errorf("not restored: %s", last)
			}
			st := b.state()
			if c.code == "" {
				if st.Available || st.Reason.Empty() {
					t.Errorf("%+v", st)
				}
			} else if !st.Available || st.Parts[0].Version != c.code {
				t.Errorf("%+v", st.Parts)
			}
		})
	}
}

// TestIgscThatCannotStart: its exit code is then 0, and that is not the reason.
func TestIgscThatCannotStart(t *testing.T) {
	t.Parallel()
	b := golden(t)
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if len(c.Args) > 1 && c.Args[1] == "update" {
			return host.Result{}, fmt.Errorf("fork/exec /usr/local/bin/igsc: cannot allocate memory")
		}
		return b.h.IGSC(ctx, c)
	})
	j := b.accept(p)
	if j.Status != plan.Failed || !strings.Contains(j.Error.ES, "cannot allocate memory") || strings.Contains(j.Error.ES, "exit status 0") {
		t.Errorf("%+v", j.Error)
	}
	if !slices.ContainsFunc(j.Log, func(l plan.Line) bool { return l.Kind == "warn" && strings.Contains(l.Text, "cannot allocate memory") }) {
		t.Errorf("%+v", j.Log)
	}
}

// TestPartialSuccess: what was written before a failure is remembered.
func TestPartialSuccess(t *testing.T) {
	t.Parallel()
	b := golden(t)
	p := b.plan(b.safeImages()...)
	writes := 0
	b.h.Handle("igsc", faulty(b.h, func(c host.Cmd) bool {
		if c.Args[1] == "update" {
			writes++
		}
		return writes >= 2 && c.Args[1] == "update"
	}))
	j := b.accept(p)
	if j.Status != plan.Failed || j.Steps[1].Status != plan.Done || j.Steps[2].Status != plan.Failed || j.Steps[3].Status != plan.Skipped {
		t.Fatalf("%+v", j.Steps)
	}
	w := b.store.Card(b.gpu()).Written
	if len(w) != 1 || w[0].Component != model.FWCode || w[0].Needs != string(plan.ColdBoot) {
		t.Errorf("%+v", w)
	}
}

// faulty runs the simulated igsc except when broken says so.
func faulty(h *sim.Host, broken func(host.Cmd) bool) sim.Handler {
	return func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if broken(c) {
			return host.Result{Code: 1, Stderr: "Error: Update process failed\n"}, nil
		}
		return h.IGSC(ctx, c)
	}
}

// TestDataRefused: the FW code goes in and the FWDATA does not. Nothing of what is left
// to do may take for granted that it did.
func TestDataRefused(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.unlock()
	b.split(3)
	p := b.plan(b.pick(model.FWCode, "21.1182"), sha(sim.Public41B50))
	b.h.Handle("igsc", faulty(b.h, func(c host.Cmd) bool { return c.Args[0] == "fw-data" && c.Args[1] == "update" }))
	j := b.accept(p)
	var got []string
	for _, n := range j.AfterDo {
		got = append(got, n.Code)
	}
	if j.Status != plan.Failed || !slices.Equal(got, []string{"cold-boot", "vfs-again"}) || b.state().Protected {
		t.Errorf("%s: %v", j.Status, got)
	}
}

// split makes n VFs the way a script of the owner would, telling Cefiro nothing.
func (b *bench) split(n int) {
	b.Helper()
	bdf := b.gpu().BDF
	for k := 1; k <= n; k++ {
		of := pci.Dev(bdf, "sriov_admin", "vf"+strconv.Itoa(k), "profile")
		if err := errors.Join(b.h.WriteAttr(of+"/vram_quota", strconv.Itoa(k<<30)), b.h.WriteAttr(of+"/exec_quantum_ms", "4")); err != nil {
			b.Fatal(err)
		}
	}
	if err := b.h.WriteAttr(pci.Dev(bdf, "sriov_numvfs"), strconv.Itoa(n)); err != nil {
		b.Fatal(err)
	}
}

func text(ns []plan.Notice, code string) string {
	for _, n := range ns {
		if n.Code == code {
			return n.Title.ES + "\n" + n.Body.ES + "\n" + n.Fix.ES
		}
	}
	return ""
}

// TestSplitIsRemembered: whoever arrives with VFs made by a script of his own does not
// lose the split with the first update.
func TestSplitIsRemembered(t *testing.T) {
	t.Parallel()
	latest := sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}}
	b := setup(t, latest)
	b.split(3)
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	bilingual(t, p)
	if s := text(p.Notices, "adopted"); !strings.Contains(s, "3 particiones") || !strings.Contains(s, "los mismos turnos") || !strings.Contains(p.Steps[1].Title.ES, "Guardar el reparto") {
		t.Errorf("%q, %q", s, p.Steps[1].Title.ES)
	}
	if b.store.Card(b.gpu()).SRIOV != nil {
		t.Error("saved before anybody accepted the plan")
	}
	// It is the one there is when the VFs go that counts.
	vf1 := pci.Dev(b.gpu().BDF, "sriov_admin/vf1/profile/exec_quantum_ms")
	if err := b.h.WriteAttr(vf1, "8"); err != nil {
		t.Fatal(err)
	}
	if j := b.accept(p); j.Status != plan.Done || !strings.Contains(text(j.AfterDo, "vfs-again"), "Aplica el reparto") {
		t.Fatalf("%s: %+v, %+v", j.Status, j.Error, j.AfterDo)
	}
	c := b.store.Card(b.gpu())
	if s := c.SRIOV; c.Mode != "" || s == nil || len(s.VFs) != 3 || s.VFs[0].QuantumMS != 8 || s.VFs[1].QuantumMS != 4 || s.VFs[2].VRAMMiB != 3072 || b.gpu().NumVFs != 0 {
		t.Errorf("mode %q, %+v", c.Mode, s)
	}

	// What the person saved is not replaced, not even if it was after making the plan.
	mine := &model.SRIOVConfig{VFs: []model.VFConfig{{VRAMMiB: 4096, Driver: "vfio-pci", Label: "mine"}}}
	for _, before := range []bool{true, false} {
		b = setup(t, latest)
		save := func() { b.store.UpdateCard(b.gpu(), func(c *config.Card) { c.SRIOV = mine }) }
		b.split(2)
		if before {
			save()
		}
		p = b.plan(b.pick(model.FWCode, "21.1182"))
		if said := text(p.Notices, "adopted") != ""; said == before {
			t.Errorf("saved before %v, and it says that it saves it: %v", before, said)
		}
		save()
		if err := p.Steps[1].Run(plan.NewExec(context.Background(), b.h, nil)); err != nil {
			t.Fatal(err)
		}
		if s := b.store.Card(b.gpu()).SRIOV; len(s.VFs) != 1 || s.VFs[0].Label != "mine" || b.gpu().NumVFs != 0 {
			t.Errorf("%+v", s)
		}
	}

	// If it cannot be saved, the VFs stay.
	b = setup(t, latest)
	b.split(2)
	p = b.plan(b.pick(model.FWCode, "21.1182"))
	if err := os.RemoveAll(b.data); err != nil {
		t.Fatal(err)
	}
	if err := p.Steps[1].Run(plan.NewExec(context.Background(), b.h, nil)); err == nil || !strings.Contains(i18n.FromError(err).ES, "no se han quitado las particiones") || b.gpu().NumVFs != 2 {
		t.Errorf("%v, %d VFs left", err, b.gpu().NumVFs)
	}
}

// TestOnePartition: one is not several.
func TestOnePartition(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.split(1)
	b.unlock()
	for _, image := range []string{b.pick(model.FWCode, "21.1182"), sha(sim.Public41B50)} {
		p := b.plan(image)
		bilingual(t, p)
		all, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if bad := regexp.MustCompile(`\b1 (active )?(particiones|partitions)[^"]*`).Find(all); bad != nil {
			t.Errorf("%s", bad)
		}
		if s := p.Steps[1].Title; !strings.HasSuffix(s.ES, "quitar 1 partición") || !strings.HasSuffix(s.EN, "remove 1 partition") {
			t.Errorf("%+v", s)
		}
	}
}

// TestSplitThatCannotBeKept: what is said about the split is true also when it cannot be
// read, when its turns are not the same everywhere, and when it will not fit.
func TestSplitThatCannotBeKept(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.split(3)
	b.unlock()
	p := b.plan(sha(sim.Public41B50))
	bilingual(t, p)
	for code, want := range map[string]string{"loss-vfs": "Tu reparto usa 3 y dejará de caber", "vfs-removed": "Tu reparto usa 3 particiones y con la FWDATA nueva la tarjeta solo ofrecerá 2", "adopted": "Se guarda el reparto"} {
		if got := text(p.Notices, code); !strings.Contains(got, want) || strings.Contains(got, "las crea otra vez") {
			t.Errorf("%s: %q", code, got)
		}
	}
	if got := text(p.AfterDo, "vfs-again"); !strings.Contains(got, "el tuyo usa 3 particiones y con ella la tarjeta solo ofrece 2") || strings.Contains(got, "se crean solas") {
		t.Errorf("%q", got)
	}
	b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "0")
	b.split(2)
	if p = b.plan(sha(sim.Public41B50)); strings.Contains(text(p.Notices, "loss-vfs")+text(p.Notices, "vfs-removed"), "Tu reparto") {
		t.Errorf("it does fit: %+v", p.Notices)
	}

	// An older kernel under Secure Boot shares the VRAM out by itself and does not tell.
	b = setup(t, sim.Options{Kernel: "6.17", Cards: []sim.CardOptions{sim.B50(3)}})
	b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "2")
	b.h.Set("/sys/kernel/security/lockdown", "none [integrity] confidentiality\n")
	p = b.plan(b.pick(model.FWCode, "21.1182"))
	bilingual(t, p)
	if got := text(p.Notices, "vfs-removed"); !strings.Contains(got, "no va a recordar este reparto") || text(p.Notices, "adopted") != "" {
		t.Errorf("%q", got)
	}
	j := b.accept(p)
	if got := text(j.AfterDo, "vfs-again"); j.Status != plan.Done || !strings.Contains(got, "Vuelve a hacer el reparto") || b.store.Card(b.gpu()).SRIOV != nil {
		t.Errorf("%s: %q", j.Status, got)
	}

	// A script that only sets the turns of one unit.
	b = setup(t, sim.Options{Kernel: "6.17", Cards: []sim.CardOptions{sim.B50(3)}})
	b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "1")
	if err := b.h.WriteAttr("/sys/kernel/debug/dri/"+b.gpu().BDF+"/gt0/vf1/exec_quantum_ms", "7"); err != nil {
		t.Fatal(err)
	}
	p = b.plan(b.pick(model.FWCode, "21.1182"))
	bilingual(t, p)
	if got := text(p.Notices, "adopted"); !strings.Contains(got, "no eran iguales") || !strings.Contains(got, "7 ms") {
		t.Errorf("%q", got)
	}
}

// TestAnotherSplitIsSaved: the split of the card is not the one the person saved. That one
// is not replaced, so the present one is lost, and the plan has to say so and which of the
// two will be on the Partitions page.
func TestAnotherSplitIsSaved(t *testing.T) {
	t.Parallel()
	latest := sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}}
	now := func(b *bench) *model.SRIOVConfig {
		g := b.gpu()
		sriov.Fill(b.h, g, nil)
		c := sriov.Current(g)
		c.VFs[0].Driver, c.VFs[0].Label = "vfio-pci", "win11" // neither makes it another split
		return c
	}
	for _, c := range []struct {
		name string
		save func(*model.SRIOVConfig)
		says string // of the saved one; "" when it is the same
	}{
		{"the same", func(*model.SRIOVConfig) {}, ""},
		{"fewer partitions", func(c *model.SRIOVConfig) { c.VFs = c.VFs[:1]; c.VFs[0].VRAMMiB = 8192 }, "Partición 1: 8 GiB de VRAM"},
		{"other VRAM", func(c *model.SRIOVConfig) { c.VFs[1].VRAMMiB = 2500 }, "Partición 2: 2500 MiB de VRAM"},
		{"other turns", func(c *model.SRIOVConfig) { c.VFs[2].QuantumMS = 9 }, "Partición 3: 3 GiB de VRAM, turno de 9 ms"},
		{"another turn for the host", func(c *model.SRIOVConfig) { c.HostQuantumMS = 7 }, "El host: turno de 7 ms"},
	} {
		b := setup(t, latest)
		b.split(3)
		s := now(b)
		c.save(s)
		b.store.UpdateCard(b.gpu(), func(k *config.Card) { k.SRIOV = s })
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		bilingual(t, p)
		told, gone, after := text(p.Notices, "other-split"), text(p.Notices, "vfs-removed"), text(p.AfterDo, "vfs-again")
		if c.says == "" {
			if told != "" || !strings.Contains(gone, "las crea otra vez") || strings.Contains(after, "te ofrece") {
				t.Errorf("%s: %q\n%q\n%q", c.name, told, gone, after)
			}
			continue
		}
		before, saved, _ := strings.Cut(told, "El guardado")
		if !slices.Contains(codes(p, plan.Warn), "other-split") || !strings.Contains(before, "Partición 2: 2 GiB de VRAM, turno de 4 ms") || !strings.Contains(saved, c.says) || !strings.Contains(saved, "Apunta el de ahora") {
			t.Errorf("%s: %q", c.name, told)
		}
		if strings.Contains(gone, "las crea otra vez") || !strings.Contains(gone, "las del reparto guardado") || !strings.Contains(after, "te ofrece el reparto guardado, de "+i18n.Partitions(len(s.VFs)).ES+", y no el que había") {
			t.Errorf("%s: %q\n%q", c.name, gone, after)
		}
		if j := b.accept(p); j.Status != plan.Done || !sriov.Same(*b.store.Card(b.gpu()).SRIOV, *s) {
			t.Errorf("%s: %s %+v, saved %+v", c.name, j.Status, j.Error, b.store.Card(b.gpu()).SRIOV)
		}
	}

	// It is the saved one that does not fit, and the advice to save the present one works.
	b := golden(t)
	b.split(2)
	b.unlock()
	s := now(b)
	s.VFs = append(s.VFs, s.VFs[0])
	b.store.UpdateCard(b.gpu(), func(k *config.Card) { k.SRIOV = s })
	p := b.plan(sha(sim.Public41B50))
	bilingual(t, p)
	if got := text(p.Notices, "vfs-removed"); !strings.Contains(got, "Tu reparto guardado usa 3 particiones") || text(p.Notices, "other-split") == "" {
		t.Errorf("%q", got)
	}
	b.e.Submit(p)
	save, err := sriov.PlanApply(b.h, b.gpu(), *now(b), b.store.Saver(b.gpu()))
	if err != nil || b.accept(save).Status != plan.Done {
		t.Fatal(err)
	}
	if _, err := b.e.Apply(p.ID, plan.Approval{Phrase: p.Phrase, Acks: acks(p)}); err != plan.ErrStale {
		t.Errorf("what the plan says about the split is no longer true: %v", err)
	}
	if p = b.plan(sha(sim.Public41B50)); text(p.Notices, "other-split") != "" {
		t.Errorf("%q", text(p.Notices, "other-split"))
	}

	// When it cannot be read, its number of VFs may still tell.
	b = setup(t, sim.Options{Kernel: "6.17", Cards: []sim.CardOptions{sim.B50(3)}})
	b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "3")
	b.h.Set("/sys/kernel/security/lockdown", "none [integrity] confidentiality\n")
	for _, n := range []int{1, 3} {
		b.store.UpdateCard(b.gpu(), func(k *config.Card) { k.SRIOV = &model.SRIOVConfig{VFs: slices.Clone(s.VFs[:n])} })
		p = b.plan(b.pick(model.FWCode, "21.1182"))
		bilingual(t, p)
		if got := text(p.Notices, "other-split"); (got != "") != (n == 1) || n == 1 && !strings.Contains(got, "3 particiones, y Cefiro no puede leer") {
			t.Errorf("%d saved: %q", n, got)
		}
	}
}

// TestScriptMakesThemAgain: a split that Cefiro noted down by itself says which driver
// each VF happened to have that day. The script that makes them again at the next start
// does not know about that, and it is no reason for a warning.
func TestScriptMakesThemAgain(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Kernel: "7.2", Cards: []sim.CardOptions{sim.B50(3)}})
	toVM := func(ns ...int) {
		for _, n := range ns {
			if err := pci.Bind(plan.NewExec(context.Background(), b.h, nil), b.gpu().VFs[n-1].BDF, "vfio-pci"); err != nil {
				t.Fatal(err)
			}
		}
	}
	card := func() *model.GPU {
		g := b.gpu()
		sriov.Fill(b.h, g, b.store.Card(g))
		return g
	}
	b.split(3)
	toVM(1, 2) // two VMs ran, and are off now
	if j := b.accept(b.plan(b.pick(model.FWCode, "21.1182"))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	b.h.Reboot(true)
	b.split(3)
	for _, ran := range [][]int{nil, {3}} { // since then
		toVM(ran...)
		if d := card().SRIOV.Drift; len(d) != 0 {
			t.Errorf("VMs that ran %v: %v", ran, d)
		}
	}
	// What each one was for is not forgotten, and the page gets it without marks.
	if v := card().SRIOV.Desired.VFs; v[0].Driver != "vfio-pci" || v[1].Driver != "vfio-pci" || v[2].Driver != "xe" {
		t.Errorf("%+v", v)
	}
	if err := b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_admin/vf1/profile/exec_quantum_ms"), "9"); err != nil {
		t.Fatal(err)
	}
	if d := card().SRIOV.Drift; len(d) != 1 || !strings.Contains(d[0].ES, "turno de 9 ms") {
		t.Errorf("the rest is still compared: %v", d)
	}
}

// TestUnevenScriptMakesThemAgain: on older kernels scripts often set the turns of one GT
// only. What was noted down comes back just the same.
func TestUnevenScriptMakesThemAgain(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Kernel: "6.17", Cards: []sim.CardOptions{sim.B50(3)}})
	set := func(file, v string) {
		if err := b.h.WriteAttr(file, v); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(ms string) { set("/sys/kernel/debug/dri/"+b.gpu().BDF+"/gt0/vf1/exec_quantum_ms", ms) }
	script := func() { set(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "3"); turn("7") }
	drift := func() []i18n.Text {
		g := b.gpu()
		sriov.Fill(b.h, g, b.store.Card(g))
		return g.SRIOV.Drift
	}
	script()
	if j := b.accept(b.plan(b.pick(model.FWCode, "21.1182"))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	b.h.Reboot(true)
	script()
	if d := drift(); len(d) != 0 {
		t.Errorf("%v", d)
	}
	if turn("9"); len(drift()) != 1 {
		t.Errorf("another turn: %v", drift())
	}
}

// TestKeptRowIsOnlyForPlansThatKeepIt: the FW code does not touch the VFs, but a plan
// that also writes the FWDATA does.
func TestKeptRowIsOnlyForPlansThatKeepIt(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.unlock()
	for _, data := range []bool{false, true} {
		images := b.safeImages()
		if data {
			images = append(images, sha(sim.Public41B50))
		}
		p := b.plan(images...)
		bilingual(t, p)
		kept := slices.ContainsFunc(p.Changes, func(c plan.Change) bool { return c.Label.ES == "Particiones y límites (FWDATA)" })
		lost := slices.ContainsFunc(p.Changes, func(c plan.Change) bool { return c.Label.ES == "Particiones que ofrece" && c.Effect == plan.Loss })
		if kept == data || lost != data {
			t.Errorf("FWDATA %v: %+v", data, p.Changes)
		}
	}
}

// TestNothingIsLostUntilTheRestart: a plan that leaves the FWDATA alone does not promise its
// partitions while another one waits for the restart it ends with.
func TestNothingIsLostUntilTheRestart(t *testing.T) {
	t.Parallel()
	// says is what the plan for the FW code tells about the partitions.
	says := func(b *bench) (row string, kept bool) {
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		bilingual(t, p)
		for _, c := range p.Changes {
			if c.Label.ES == "Particiones y límites (FWDATA)" {
				row = c.After.ES
			}
		}
		return row, slices.Contains(codes(p, plan.Info), "fwdata-kept")
	}
	for name, write := range map[string]fwimage.Info{"public": sim.Public41B50, "nobody knows it": later(sim.Public41B50, 43)} {
		b := golden(t)
		if row, kept := says(b); row != "24 particiones, sin cambios" || !kept {
			t.Errorf("nothing waits: %q %t", row, kept)
		}
		b.h.Cards[0].Flash.Data = write
		if row, kept := says(b); row != "sin cambios" || kept {
			t.Errorf("%s: %q %t", name, row, kept)
		}
	}
	b := public41(t)
	b.unlock()
	if j := b.accept(b.plan(sha(sim.GoldenB50))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if row, kept := says(b); row != "sin cambios" || !kept { // there will be 24, and not 2
		t.Errorf("ours, with more: %q %t", row, kept)
	}
}

// TestDeclaredRanges: what the FWDATA declares about temperature and power is told, but
// having it or not is neither a gain nor a loss: with any of them the same can be set.
func TestDeclaredRanges(t *testing.T) {
	t.Parallel()
	row := func(p *plan.Plan, label string) plan.Change {
		i := slices.IndexFunc(p.Changes, func(c plan.Change) bool { return strings.HasPrefix(c.Label.ES, label) })
		if i < 0 {
			t.Fatalf("no %q in %+v", label, p.Changes)
		}
		return p.Changes[i]
	}
	b := golden(t)
	b.unlock()
	p := b.plan(sha(sim.Public41B50))
	for label, before := range map[string]string{"Rango de temperatura declarado": "60–100 °C", "Rango de consumo declarado": "35–84 W"} {
		if r := row(p, label); r.Effect != plan.Neutral || r.Before.ES != before || r.After.ES != "ninguno" {
			t.Errorf("%+v", r)
		}
	}
	if r := row(p, "Ventana de cada partición"); r.Effect != plan.Neutral {
		t.Errorf("%+v", r)
	}
	if r := row(p, "Freno a 60 °C"); r.Before.ES != "no se ha visto" || r.Effect != plan.Loss {
		t.Errorf("nobody has confirmed that it is gone: %+v", r)
	}
	b = setup(t, sim.Options{Cards: []sim.CardOptions{{Bus: 3, Device: "e212", SubVendor: "8086", SubDevice: "1114", FWCode: [2]int{21, 1177}, FWData: sim.Public37B50, OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065}}}})
	b.unlock()
	p = b.plan(sha(sim.Public41B50))
	for _, label := range []string{"Rango de temperatura declarado", "Rango de consumo declarado", "Ventana de cada partición"} {
		if r := row(p, label); r.Effect != plan.Keep {
			t.Errorf("nothing changes: %+v", r)
		}
	}
}

func TestVFsMustBeFree(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}, VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.1"}}}})
	attr := pci.Dev(b.gpu().BDF, "sriov_numvfs")
	if err := b.h.WriteAttr(attr, "3"); err != nil {
		t.Fatal(err)
	}
	vf := pci.Dev("0000:03:00.1")
	b.h.WriteAttr(vf+"/driver/unbind", "0000:03:00.1")
	b.h.WriteAttr(vf+"/driver_override", "vfio-pci")
	b.h.WriteAttr("/sys/bus/pci/drivers_probe", "0000:03:00.1")
	b.h.Start(101)
	img := b.pick(model.FWCode, "21.1182")
	p := b.plan(img)
	bilingual(t, p)
	if got := codes(p, plan.Block); !slices.Equal(got, []string{"vfs-in-use"}) {
		t.Fatalf("blocks %v", got)
	}

	b.h.Stop(101)
	p = b.plan(img)
	if p.Blocked() || !slices.Contains(acks(p), "vfs-removed") || p.Steps[1].Commands[0] != "echo 0 > "+attr {
		t.Fatalf("blocks %v, acks %v, %v", codes(p, plan.Block), acks(p), p.Steps[1].Commands)
	}
	// The VM starts between the review and the approval.
	b.e.Submit(p)
	b.h.Start(101)
	if _, err := b.e.Apply(p.ID, plan.Approval{Acks: acks(p)}); err != plan.ErrStale {
		t.Errorf("%v", err)
	}
	// And right before the step runs.
	b.h.Changes()
	e := plan.NewExec(context.Background(), b.h, nil)
	if err := p.Steps[1].Run(e); err == nil || len(b.h.Changes()) != 0 {
		t.Errorf("tried to remove VFs in use (%v)", err)
	}
	b.h.Stop(101)
	if j := b.accept(b.plan(img)); j.Status != plan.Done || b.gpu().NumVFs != 0 {
		t.Fatalf("%v", j.Error)
	}
}

// TestVFsAreMissedAfterAFailure: a job that removed the VFs and then failed left
// something to do, and it is not a restart.
func TestVFsAreMissedAfterAFailure(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		b := golden(t)
		if err := b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "3"); err != nil {
			t.Fatal(err)
		}
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		bilingual(t, p)
		want, after := []string{"cold-boot", "vfs-again"}, plan.ColdBoot
		if fails {
			b.h.Fake = sim.IGSCFaults{FailAt: 40}
			want, after = want[1:], plan.NoReboot
		}
		j := b.accept(p)
		var got []string
		for _, n := range j.AfterDo {
			got = append(got, n.Code)
			// Neither text may promise that the boot service creates them on its own.
			if n.Code == "vfs-again" && !strings.Contains(n.Body.ES, "Aplica el reparto en la página Particiones") {
				t.Errorf("%s", n.Body.ES)
			}
		}
		if (j.Status == plan.Failed) != fails || !slices.Equal(got, want) || j.After != after {
			t.Errorf("%s: %v, then %q", j.Status, got, j.After)
		}
		if i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "vfs-removed" }); !strings.Contains(p.Notices[i].Fix.ES, "«Repartida para varias VM»") || !strings.Contains(p.Notices[i].Fix.ES, "Si no, aplica de nuevo") {
			t.Errorf("%s", p.Notices[i].Fix.ES)
		}
	}
}

func TestImageChangedOnDisk(t *testing.T) {
	t.Parallel()
	b := golden(t)
	img := b.pick(model.FWCode, "21.1182")
	p := b.plan(img)
	if err := os.WriteFile(b.m.imagePath(img), fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 9999, HWSku: 2}), 0o600); err != nil {
		t.Fatal(err)
	}
	b.h.Changes()
	j := b.accept(p)
	if j.Status != plan.Failed || strings.Contains(strings.Join(b.h.Changes(), "\n"), " update ") {
		t.Fatalf("wrote an image that had changed on disk (%s)", j.Status)
	}
	if got := codes(b.plan(img), plan.Block); !slices.Equal(got, []string{"damaged-image"}) {
		t.Errorf("blocks %v", got)
	}
}

// TestSomebodyElseWritesDuringTheReview: whatever was changed, also a part that the plan
// does not write, the plan is no longer true, and the VFs do not go for nothing.
func TestSomebodyElseWritesDuringTheReview(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		does func(*sim.Firmware)
		says string
	}{
		{func(f *sim.Firmware) { f.Code = [2]int{21, 1180} }, "FW code 21.1177 → 21.1180"},
		{func(f *sim.Firmware) { f.Data = sim.Public41B50 }, "FWDATA 203.37 → 203.41"},
	} {
		b := golden(t)
		b.split(3)
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		c.does(&b.h.Cards[0].Flash)
		b.h.Changes()
		j := b.accept(p)
		if j.Status != plan.Failed || !strings.Contains(j.Error.ES, c.says) || !strings.Contains(j.Error.EN, "no partitions were removed") || strings.Contains(strings.Join(b.h.Changes(), "\n"), " update ") || b.gpu().NumVFs != 3 {
			t.Errorf("%s: %+v, %d VFs left", j.Status, j.Error, b.gpu().NumVFs)
		}
	}

	// And between two writes of the same plan.
	b := golden(t)
	p := b.plan(b.pick(model.FWCode, "21.1182"), b.pick(model.OpromCode, "23.1066"))
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if c.Args[0] == "fw" && c.Args[1] == "update" {
			b.h.Cards[0].Flash.OpromCode = [2]int{23, 1070}
		}
		return b.h.IGSC(ctx, c)
	})
	if j := b.accept(p); j.Status != plan.Failed || !strings.Contains(j.Error.ES, "alguien la ha cambiado") {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
}

func TestOneWayNumber(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B60(0x43)}})
	b.unlock()
	b.state()
	next := sha(sim.ASRockB60v7)
	p := b.plan(next)
	bilingual(t, p)
	if p.Blocked() || !slices.Equal(acks(p), []string{"flash-risk", "one-way"}) {
		t.Fatalf("blocks %v, acks %v", codes(p, plan.Block), acks(p))
	}
	for _, c := range b.state().Candidates {
		if c.Image.SHA256 == next && (c.Recommended || c.Verdict != upgrade) {
			t.Errorf("%+v", c)
		}
	}
	if j := b.accept(p); j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}
	b.unlock()
	if got := codes(b.plan(sha(sim.ASRockB60v5)), plan.Block); !slices.Equal(got, []string{"arb-svn"}) {
		t.Errorf("blocks %v", got)
	}
}

func TestUnknownImage(t *testing.T) {
	t.Parallel()
	b := golden(t)
	made, err := b.m.Import(context.Background(), "../../etc/fw.bin", strings.NewReader(string(fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1200, HWSku: 2}))))
	if err != nil || len(made) != 1 || made[0].Known || made[0].File != "fw.bin" {
		t.Fatalf("%+v %v", made, err)
	}
	for _, c := range b.state().Candidates {
		if c.Image.SHA256 == made[0].SHA256 && (c.Recommended || c.Verdict != upgrade) {
			t.Errorf("%+v", c)
		}
	}
	p := b.plan(made[0].SHA256)
	bilingual(t, p)
	if !slices.Equal(acks(p), []string{"flash-risk", "unknown-image"}) {
		t.Errorf("acks %v", acks(p))
	}
}

func TestVerdicts(t *testing.T) {
	t.Parallel()
	g31 := sim.CardOptions{Bus: 3, Device: "e223", SubVendor: "8086", SubDevice: "1701", FWCode: [2]int{31, 1058}, OpromCode: [2]int{23, 1066}, OpromData: [2]int{23, 1066},
		FWData: fwimage.Info{Component: model.FWData, Major: 203, Minor: 44, Format: 2, ArbSVN: 1, VFs: 4, VFBarMiB: 8192, Date: "2026-01-29"}}
	old := sim.B50(3)
	old.FWCode, old.FWData = [2]int{21, 1162}, sim.Old31B50
	series := sim.B50(3)
	series.OpromCode = [2]int{22, 1066}
	other := sim.B50(3)
	other.SubVendor, other.SubDevice = "1ef7", "2522"
	for _, c := range []struct {
		name        string
		card        sim.CardOptions
		part        model.Component
		version     string
		verdict     string
		block       string
		recommended bool
	}{
		{"G21 code on a G31", g31, model.FWCode, "21.1182", incompatible, "other-chip", false},
		{"same option ROM", g31, model.OpromCode, "23.1066", equal, "same-version", false},
		{"option ROM of another board", g31, model.OpromData, "23.1066", incompatible, "other-board", false},
		{"option ROM of another series", series, model.OpromCode, "23.1066", incompatible, "other-major", false},
		{"FWDATA of another board", other, model.FWData, "203.41", incompatible, "other-board", false},
		{"new code brings the brake at 60 degrees", old, model.FWCode, "21.1182", upgrade, "", false},
		{"from 12 to 24 partitions", old, model.FWData, "203.37", sidegrade, "", false},
		{"from 12 to 2 partitions", old, model.FWData, "203.41", sidegrade, "", false},
		{"from 24 to 12 partitions", sim.B50(3), model.FWData, "203.31", sidegrade, "", false},
		{"what it has", sim.B50(3), model.FWData, "203.37", equal, "same-version", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
			want := b.pick(c.part, c.version)
			for _, k := range b.state().Candidates {
				if k.Image.SHA256 != want {
					continue
				}
				block := ""
				for _, n := range k.Notices {
					if n.Level == plan.Block {
						block = n.Code
					}
				}
				if k.Verdict != c.verdict || block != c.block || k.Recommended != c.recommended || k.Changes == nil {
					t.Errorf("verdict %s, block %q, recommended %v", k.Verdict, block, k.Recommended)
				}
			}
			bilingual(t, b.plan(want))
		})
	}
}

func TestOlderIsNeverForced(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWCode = [2]int{21, 1190}
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	if got := codes(b.plan(b.pick(model.FWCode, "21.1182")), plan.Block); !slices.Equal(got, []string{"older-version"}) {
		t.Errorf("blocks %v", got)
	}
}

func TestBadRequests(t *testing.T) {
	t.Parallel()
	b := golden(t)
	for _, images := range [][]string{nil, {"../x"}, {strings.Repeat("0", 64)}, {sha(sim.GoldenB50), sha(sim.Public41B50)}} {
		if p, err := b.m.PlanFlash(context.Background(), b.gpu(), images); err == nil {
			t.Errorf("%v: %+v", images, p)
		}
	}
}
