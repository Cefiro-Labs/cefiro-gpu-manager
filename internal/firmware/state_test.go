package firmware

import (
	"context"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func TestParseVersions(t *testing.T) {
	t.Parallel()
	const fitb = "Device: Fw Data Version: Format 2, Major Version: 203, OEM Manufacturing Data Version: 41, Major VCN: 0\n    OEM Manufacturing Data Version FITB: 31, Flags: 0X00000001, ARB SVN: 1, ARB SVN FITB: 2\n"
	for _, c := range []struct {
		part model.Component
		out  string
		want version
		bad  bool
	}{
		{model.FWCode, "Device: FW Version: BMG__21.1182\n", version{Major: 21, Minor: 1182}, false},
		{model.FWCode, "Device: FW Version: DG02_1.3259\n", version{}, true},
		{model.FWCode, "", version{}, true},
		{model.FWData, "Device: Fw Data Version: Format 2, Major Version: 203, OEM Manufacturing Data Version: 37, Major VCN: 0\n    OEM Manufacturing Data Version FITB: 999999, Flags: 0X00000000, ARB SVN: 1, ARB SVN FITB: 999999\n", version{Major: 203, Minor: 37, Format: 2, ArbSVN: 1}, false},
		{model.FWData, fitb, version{Major: 203, Minor: 31, Format: 2, ArbSVN: 2, FITB: true}, false},
		{model.FWData, "Device: Fw Data Version: Major Version: 203, OEM Manufacturing Data Version: 31, Major VCN: 0\n", version{}, true},
		{model.OpromCode, "OPROM CODE Version: 17 00 2A 04 00 00 00 00\n", version{Major: 23, Minor: 1066}, false},
		{model.OpromData, "OPROM CODE Version: 17 00 2A 04 00 00 00 00\n", version{}, true},
		{model.OpromData, "OPROM DATA Version: 17 00 29 04 00 00 02 00\n", version{Major: 23, Minor: 1065, Build: 2}, false},
	} {
		got, err := parseVersion(c.part, c.out)
		if (err != nil) != c.bad {
			t.Errorf("%q: %v", c.out, err)
		} else if got.Raw = ""; !c.bad && got != c.want {
			t.Errorf("%q: %+v", c.out, got)
		}
	}
}

func TestToolVersion(t *testing.T) {
	t.Parallel()
	b := golden(t)
	for _, c := range []struct {
		out, chip string
		ok        bool
	}{
		{"igsc version 1.4.2.0\nigsc library version 1.4.2.0\n", "G31", true},
		{"igsc version 0.9.0\n", "G21", true},
		{"igsc version 0.9.2\n", "G31", false},
		{"igsc version 0.8.20\n", "G21", false},
		{"", "G21", false},
	} {
		b.h.Handle("igsc", func(context.Context, host.Cmd) (host.Result, error) { return sim.OK(c.out) })
		if _, why := b.m.toolVersion(context.Background(), c.chip); why.Empty() != c.ok {
			t.Errorf("%q %s: %+v", c.out, c.chip, why)
		}
	}
	b.h.Handle("igsc", func(context.Context, host.Cmd) (host.Result, error) { return host.Result{}, fmt.Errorf("not found") })
	st := b.state()
	if st.Available || !strings.Contains(st.Reason.ES, "PATH") || st.Profile == nil || !st.Profile.Golden {
		t.Errorf("%+v", st)
	}
	if got := codes(b.plan(b.pick(model.FWCode, "21.1182")), plan.Block); !slices.Equal(got, []string{"unavailable"}) {
		t.Errorf("blocks %v", got)
	}
}

func TestVersionsAreCached(t *testing.T) {
	t.Parallel()
	b := golden(t)
	calls := 0
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) { calls++; return b.h.IGSC(ctx, c) })
	b.m.State(context.Background(), b.gpu(), false)
	first := calls
	b.m.State(context.Background(), b.gpu(), false)
	if first == 0 || calls != first {
		t.Errorf("%d queries, then %d", first, calls)
	}
	b.m.State(context.Background(), b.gpu(), true)
	if calls != 2*first {
		t.Errorf("refresh made %d queries", calls-first)
	}
}

func TestCardGivenToAVM(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fwdata func(*sim.CardOptions)
		vfs    int
		exact  bool
		golden bool
		ver    string
	}{
		{func(o *sim.CardOptions) {}, 24, true, true, "203.37"},
		{func(o *sim.CardOptions) { o.FWData = sim.Public41B50 }, 2, true, false, "203.41"}, // the only one of them seeded
		{func(o *sim.CardOptions) { o.SubVendor, o.SubDevice = "1ef7", "2522"; o.FWData.VFs = 4 }, 4, false, false, ""},
	} {
		o := sim.B50(3)
		o.Driver = "vfio-pci"
		c.fwdata(&o)
		b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
		st := b.state()
		if p := st.Profile; st.Available || !strings.Contains(st.Reason.ES, "vfio-pci") || p == nil || p.VFs != c.vfs || p.Exact != c.exact || p.Golden != c.golden || p.Version != c.ver {
			t.Errorf("%+v %+v", st, st.Profile)
		}
		if st.Parts == nil || st.ColdBootPending == nil || st.RestartPending == nil || st.Candidates == nil {
			t.Error("null lists")
		}
	}
}

// TestRealCatalogue: without made-up images, the public B50 ones cannot be told
// apart from the bus alone, and with the version they can.
func TestRealCatalogue(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData = sim.Public41B50
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.m.extra = map[string]*entry{}
	b.m.items = map[string]*item{}
	g := b.gpu()
	card := b.store.Card(g)
	if p, _ := b.m.identify(g, card, card.Seen, nil, false, false); p.Exact || p.VFs != 2 || p.VFBarMiB != 8192 || p.Version != "" || p.SHA256 != "" {
		t.Errorf("%+v", p)
	}
	if p, _ := b.m.identify(g, card, card.Seen, &version{Major: 203, Minor: 41}, false, false); !p.Exact || !strings.HasPrefix(p.SHA256, "f6fb89205325") {
		t.Errorf("%+v", p)
	}
	if p, _ := b.m.identify(g, card, card.Seen, &version{Major: 203, Minor: 37}, false, false); !p.Exact || !strings.HasPrefix(p.SHA256, "8d5ca67789d8") {
		t.Errorf("%+v", p)
	}
	g.HWTotalVFs, g.VFWindow = 24, 48<<30
	if p, _ := b.m.identify(g, card, card.Seen, &version{Major: 203, Minor: 37}, false, false); !p.Exact || !strings.HasPrefix(p.SHA256, "5c3add2dc8ea") {
		t.Errorf("%+v", p)
	}
	g.HWTotalVFs, g.VFWindow = 12, 24<<30
	if p, _ := b.m.identify(g, card, card.Seen, &version{Major: 203, Minor: 30}, false, false); !p.Exact || p.VFs != 12 || p.SHA256 != "" {
		t.Errorf("%+v", p)
	}
}

func TestChangedBySomebodyElse(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	c := b.h.Cards[0]
	c.Flash.Data = sim.Public41B50 // fwupdmgr update
	st := b.state()
	if !strings.Contains(st.Reason.ES, "FWDATA 203.37 → 203.41") || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) || st.Profile.VFs != 2 {
		t.Errorf("%+v %+v", st, st.Profile)
	}
	b.h.Reboot(false)
	st = b.state()
	if !strings.Contains(st.Reason.ES, "VF 24 → 2") || len(st.RestartPending) != 0 || st.Profile.VFs != 2 {
		t.Errorf("%+v", st)
	}
	b.aWeekLater()
	b.state()
	if st = b.state(); !st.Reason.Empty() || b.store.Card(b.gpu()).Seen.TotalVFs != 2 {
		t.Errorf("reported for ever: %+v", st.Reason)
	}
}

// TestSwappedByHand: two images share a number, and until the machine restarts the
// PCI bus shows the VFs of the one that was there before.
func TestSwappedByHand(t *testing.T) {
	t.Parallel()
	for _, now := range []fwimage.Info{sim.GoldenB50, sim.Public37B50} {
		b := public41(t)
		b.h.Cards[0].Flash.Data = now
		b.state()
		st := b.state() // looking twice changes nothing
		if p := st.Profile; p == nil || p.VFs != -1 || p.Exact || p.Golden || p.LimitsKnown || p.Version != "203.37" || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) {
			t.Errorf("%d VFs: %+v\n%+v", now.VFs, st, st.Profile)
		}
		p := b.plan(sha(sim.Public41B50))
		bilingual(t, p)
		if got := codes(p, plan.Block); !slices.Equal(got, []string{"restart-first"}) {
			t.Errorf("%d VFs: blocks %v", now.VFs, got)
		}
		b.h.Reboot(false)
		if st = b.state(); st.Profile.SHA256 != sha(now) || !st.Profile.Exact || len(st.RestartPending) != 0 {
			t.Errorf("%d VFs, after a restart: %+v\n%+v", now.VFs, st, st.Profile)
		}
		p = b.plan(sha(sim.Public41B50))
		if lost := slices.Contains(acks(p), "loss-vfs"); p.Blocked() || lost != (now.VFs == 24) {
			t.Errorf("%d VFs: blocks %v, acks %v", now.VFs, codes(p, plan.Block), acks(p))
		}
	}
}

// TestSwappedAfterOurs: Cefiro writes an FWDATA, the machine restarts, and somebody
// (fwupd, a Windows VM) writes another one before Cefiro looks again.
func TestSwappedAfterOurs(t *testing.T) {
	t.Parallel()
	b := public41(t)
	b.unlock()
	if j := b.accept(b.plan(sha(sim.GoldenB50))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	b.h.Reboot(false)
	b.h.Cards[0].Flash.Data = sim.Public41B50
	st := b.state()
	if p := st.Profile; p.Golden || p.VFs != 2 || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) {
		t.Errorf("golden gone at the next restart: %+v, pending %v", p, st.RestartPending)
	}

	b = golden(t)
	b.unlock()
	if j := b.accept(b.plan(sha(sim.Public41B50))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	b.h.Reboot(false)
	b.h.Cards[0].Flash.Data = sim.GoldenB50
	if st = b.state(); st.Profile.VFs != -1 || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) {
		t.Errorf("one of the two 203.37, nobody knows which: %+v, pending %v", st.Profile, st.RestartPending)
	}
	b.h.Reboot(false)
	if st = b.state(); !st.Profile.Golden || !st.Profile.Exact || len(st.RestartPending) != 0 {
		t.Errorf("after the restart: %+v, pending %v", st.Profile, st.RestartPending)
	}
}

// TestByHandAndBack: somebody writes another FWDATA and puts the first one back, each
// time with its restart. What Cefiro remembered from before is then right again.
func TestByHandAndBack(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.state()
	for _, i := range []fwimage.Info{sim.Public41B50, sim.GoldenB50} {
		b.h.Cards[0].Flash.Data = i
		b.h.Reboot(false)
		if st := b.state(); st.Profile.VFs != i.VFs || !st.Profile.Exact || len(st.RestartPending) != 0 {
			t.Errorf("%s: %+v, pending %v", i.Version, st.Profile, st.RestartPending)
		}
	}
	b.unlock()
	if p := b.plan(sha(sim.Public41B50)); p.Blocked() {
		t.Errorf("blocks %v", codes(p, plan.Block))
	}
	// Written again without a restart, it still waits for one.
	b.h.Cards[0].Flash.Data = sim.Public41B50
	if st := b.state(); !slices.Equal(st.RestartPending, []model.Component{model.FWData}) {
		t.Errorf("%+v", st)
	}

	// The one that comes after may be new to Cefiro and have the VFs of the first one.
	b = public41(t)
	next := sim.Public41B50
	next.Minor = 43
	for _, i := range []fwimage.Info{sim.GoldenB50, next} {
		b.h.Cards[0].Flash.Data = i
		b.h.Reboot(false)
		if st := b.state(); st.Profile.VFs != i.VFs || len(st.RestartPending) != 0 {
			t.Errorf("%d: %+v, pending %v", i.Minor, st.Profile, st.RestartPending)
		}
	}
	if got := codes(b.plan(sha(sim.GoldenB50)), plan.Block); len(got) != 0 {
		t.Errorf("blocks %v", got)
	}
}

// look is what the page offers: the verdict on each image and how many are recommended.
func (b *bench) look() (verdicts map[string]string, recommended int) {
	verdicts = map[string]string{}
	for _, c := range b.state().Candidates {
		verdicts[string(c.Image.Component)+" "+c.Image.Version] = c.Verdict
		if c.Recommended {
			recommended++
		}
	}
	return verdicts, recommended
}

// TestJudgedByMemory: a card that cannot be asked is compared with what it had last
// time, which is what the page shows. What it already has is not offered as newer.
func TestJudgedByMemory(t *testing.T) {
	t.Parallel()
	toVM := func(b *bench) {
		b.h.Set("/etc/driverctl.d/"+b.gpu().BDF, "vfio-pci")
		b.h.Reboot(true)
	}
	b := golden(t)
	b.state()
	if j := b.accept(b.plan(b.pick(model.FWCode, "21.1182"), b.pick(model.OpromCode, "23.1066"))); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	toVM(b)
	got, n := b.look()
	if st := b.state(); st.Available || versions(st) != "21.1182 23.1066 23.1065 203.37" {
		t.Fatalf("%+v", st)
	}
	for image, want := range map[string]string{"fwcode 21.1182": equal, "opromcode 23.1066": equal, "opromdata 23.1066": upgrade, "fwdata 203.37": equal, "fwdata 203.41": sidegrade} {
		if got[image] != want {
			t.Errorf("%s: %s", image, got[image])
		}
	}
	if n != 1 { // the only one that is newer than what it had
		t.Errorf("%d recommended", n)
	}
	b.unlock()
	for _, i := range []string{b.pick(model.FWCode, "21.1182"), b.pick(model.OpromData, "23.1066"), sha(sim.Public41B50)} {
		p := b.plan(i)
		bilingual(t, p)
		if !slices.Contains(codes(p, plan.Block), "unavailable") {
			t.Errorf("blocks %v", codes(p, plan.Block))
		}
	}

	// The VM changed the FWDATA: the VFs on the bus say so, and the memory is wrong.
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.h.Reboot(false)
	if got, _ := b.look(); got["fwdata 203.41"] != upgrade || got["fwdata 203.37"] != sidegrade {
		t.Errorf("%v", got)
	}
	if st := b.state(); versions(st) != "21.1182 23.1066 23.1065" || !strings.Contains(st.Reason.ES, "ofrecía 24 particiones y ahora la tarjeta declara 2") {
		t.Errorf("it still shows the FWDATA it no longer has: %s\n%s", versions(st), st.Reason.ES)
	}
	if p := b.plan(sha(sim.GoldenB50)); slices.Contains(codes(p, plan.Block), "fwdata-hop") {
		t.Error("it says that the card has a 203.37")
	}

	// Nothing is recommended to a card that Cefiro has never been able to ask.
	b = golden(t)
	toVM(b)
	if _, n := b.look(); n != 0 {
		t.Errorf("%d recommended without knowing what it has", n)
	}
}

// TestSilentInRescueMode: what the card had is what the images are compared with, but
// only its silence blocks the plan.
func TestSilentInRescueMode(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWCode = [2]int{21, 1182}
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.state()
	b.h.Cards[0].Survive()
	b.h.Fake.Mute = []string{"fw", "fw-data", "oprom-code", "oprom-data"}
	if got, n := b.look(); got["fwcode 21.1182"] != equal || got["opromcode 23.1066"] != upgrade || n != 0 {
		t.Errorf("%v, %d recommended", got, n)
	}
	for _, i := range b.safeImages() {
		p := b.plan(i)
		bilingual(t, p)
		if got := codes(p, plan.Block); !slices.Equal(got, []string{"version-unread"}) {
			t.Errorf("blocks %v", got)
		}
	}
}

func TestRescueMode(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.h.Cards[0].Survive()
	b.h.Fake.Mute = []string{"fw", "fw-data", "oprom-code", "oprom-data"}
	st := b.state()
	if !st.Available || !strings.Contains(st.Reason.ES, "modo de rescate") || st.Profile == nil {
		t.Fatalf("%+v", st)
	}
	// igsc writes nothing on a card that does not say what it has.
	for _, c := range st.Candidates {
		if c.Recommended {
			t.Errorf("recommended: %+v", c)
		}
	}
	for _, image := range b.safeImages() {
		p := b.plan(image)
		bilingual(t, p)
		if got := codes(p, plan.Block); !slices.Equal(got, []string{"version-unread"}) || p.Changes[0].Effect != plan.Neutral {
			t.Errorf("blocks %v, %+v", got, p.Changes)
		}
	}
	b.h.Fake.Mute = nil
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	bilingual(t, p)
	if j := b.accept(p); j.Status != plan.Done {
		t.Errorf("%v", j.Error)
	}
}

// TestLossesAreNeverHidden: when the card does not say what it has, the plan tells
// what it had last time, or that nobody knows. It never shows a gain.
func TestLossesAreNeverHidden(t *testing.T) {
	t.Parallel()
	unreadable := func(b *bench) {
		dir, _ := b.h.Readlink(pci.Dev(b.gpu().BDF))
		b.h.Set2(path.Join(path.Dir(pci.Dev("x")), dir, "config"), strings.Repeat("\x00", 64))
	}
	silent := func(b *bench) { b.h.Fake.Mute = []string{"fw-data"} }
	rescue := func(b *bench) { b.h.Cards[0].Survive() }
	for _, c := range []struct {
		name   string
		breaks []func(*bench)
		shown  bool // the PCI bus shows the 24 VFs all the same
		block  string
	}{
		{"rescue mode", []func(*bench){rescue}, true, ""},
		{"rescue mode without PCI capabilities", []func(*bench){unreadable, rescue}, false, ""},
		{"rescue mode, silent about its FWDATA", []func(*bench){rescue, silent}, true, "version-unread"},
		{"rescue mode with nothing at all", []func(*bench){unreadable, rescue, silent}, false, "version-unread"},
		{"capabilities that cannot be read", []func(*bench){unreadable}, false, ""},
		{"silent about its FWDATA", []func(*bench){silent}, true, "version-unread"},
	} {
		for _, seen := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, seen before %v", c.name, seen), func(t *testing.T) {
				b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3)}}, sim.Public37B50)
				if seen {
					b.state()
				}
				b.unlock()
				for _, f := range c.breaks {
					f(b)
				}
				st := b.state()
				p := b.plan(sha(sim.Public41B50))
				bilingual(t, p)
				if blocks := strings.Join(codes(p, plan.Block), " "); blocks != c.block {
					t.Errorf("blocks %v", blocks)
				}
				for _, r := range p.Changes {
					if r.Effect == plan.Gain {
						t.Errorf("announced as a gain: %+v", r)
					}
				}
				got := acks(p)
				if seen || c.shown {
					if !st.Profile.Golden || st.Profile.VFs != 24 || !slices.Contains(got, "loss-vfs") || !slices.Contains(got, "loss-throttle") || slices.Contains(got, "unknown-losses") {
						t.Errorf("acks %v, %+v", got, st.Profile)
					}
				} else if i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "unknown-losses" }); i >= 0 && !strings.Contains(p.Notices[i].Body.ES, "cuántas particiones") || st.Profile != nil && st.Profile.VFs != -1 || slices.Contains(got, "unknown-losses") != (c.block == "") || p.Changes[0].Before.ES != "desconocido" || p.Changes[0].Before.EN != "unknown" {
					t.Errorf("acks %v, %+v, %+v", got, st.Profile, p.Changes[0])
				}
				if last := b.gpu().Survivability != "" && c.block == ""; last != slices.Contains(got, "last-resort") {
					t.Errorf("acks %v", got)
				}
				// A look at the card in this condition must not spoil what was known.
				if s := b.store.Card(b.gpu()).Seen; seen && s.TotalVFs != 24 {
					t.Errorf("remembered %d VFs", s.TotalVFs)
				}
			})
		}
	}
}

// TestCardFallsSilentAfterThePlan: igsc would refuse, and its refusal could not be
// told from a write that went wrong.
func TestCardFallsSilentAfterThePlan(t *testing.T) {
	t.Parallel()
	for _, part := range []string{"fw", "oprom-code"} {
		b := golden(t)
		p := b.plan(b.pick(model.OpromCode, "23.1066"))
		b.h.Fake.Mute = []string{part}
		b.h.Changes()
		j := b.accept(p)
		if j.Status != plan.Failed || !strings.Contains(j.Error.ES, "no se ha escrito nada") || strings.Contains(strings.Join(b.h.Changes(), "\n"), " update ") {
			t.Errorf("%s: %s, %+v", part, j.Status, j.Error)
		}
	}
}

// TestRescueWithTheLatest: igsc does not write the same version again and Cefiro
// does not force it, so the page tells what else there is.
func TestRescueWithTheLatest(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWCode, o.OpromCode, o.OpromData = [2]int{21, 1182}, [2]int{23, 1066}, [2]int{23, 1066}
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.state()
	b.h.Cards[0].Survive()
	if st := b.state(); !strings.Contains(st.Reason.ES, "Apaga primero") || slices.ContainsFunc(st.Candidates, func(c model.Candidate) bool { return c.Recommended }) {
		t.Errorf("%+v", st)
	}
	for id, image := range map[string]string{
		"57e40ed0-ab71-54be-8eac-6106bb8f5704": b.pick(model.FWCode, "21.1182"),
		"eb15b8fb-c2e9-5668-99ef-7b749b4cd89a": b.pick(model.OpromCode, "23.1066"),
		"ebf06010-7c93-5ef0-b73b-6febcb7a95fe": b.pick(model.OpromData, "23.1066"),
	} {
		p := b.plan(image)
		bilingual(t, p)
		i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "same-version" })
		if i < 0 || !strings.Contains(p.Notices[i].Fix.ES, "«fwupdmgr update "+id+"»") || !strings.Contains(p.Notices[i].Fix.EN, id) || strings.Contains(p.Notices[i].Body.ES, "no aporta nada") {
			t.Errorf("%s: %+v", id, p.Notices)
		}
	}
	// The number of the golden one is taken, and no hop through another is suggested.
	b.unlock()
	if got := codes(b.plan(sha(sim.GoldenB50)), plan.Block); !slices.Equal(got, []string{"same-version"}) {
		t.Errorf("blocks %v", got)
	}
}

// TestUnknownFWData: about an image that is not in the catalogue only the VFs are
// known, because the card shows them. Its limits are not "none".
func TestUnknownFWData(t *testing.T) {
	t.Parallel()
	o := sim.B60(0x43)
	o.FWData.Minor, o.FWData.ArbSVN = 12, 4
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.unlock()
	if p := b.state().Profile; p == nil || p.Version != "203.12" || p.VFs != 7 || p.LimitsKnown || p.Exact {
		t.Fatalf("%+v", p)
	}
	p := b.plan(sha(sim.ASRockB60v7))
	bilingual(t, p)
	n := 0
	for _, r := range p.Changes {
		if strings.HasPrefix(r.Label.ES, "Rango de") {
			if n++; r.Before.ES != "desconocido" || r.Before.EN != "unknown" || r.Effect != plan.Neutral {
				t.Errorf("%+v", r)
			}
		}
	}
	if n != 2 || slices.ContainsFunc(acks(p), func(c string) bool { return strings.HasPrefix(c, "loss") }) {
		t.Errorf("%d limits, acks %v", n, acks(p))
	}
	// With that very image in the library, its limits are read from it.
	if _, err := b.m.Import(context.Background(), "x.bin", strings.NewReader(string(fwimage.Build(o.FWData)))); err != nil {
		t.Fatal(err)
	}
	if p := b.state().Profile; !p.LimitsKnown || !p.Exact || p.PowerMaxW != 240 {
		t.Errorf("%+v", p)
	}
}

// TestMergeKeepsOnlyWhatAgrees: what the candidates disagree on is unknown, and
// unknown is not zero.
func TestMergeKeepsOnlyWhatAgrees(t *testing.T) {
	t.Parallel()
	m := golden(t).m
	one := model.Profile{SHA256: "a", Version: "203.5", VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMinW: 100, PowerMaxW: 240, LimitsKnown: true, Exact: true}
	other, more := one, one
	other.SHA256, other.PowerMaxW = "b", 200
	more.SHA256, more.VFs, more.Version = "c", 24, "203.6"
	if p := m.merge([]*model.Profile{&one, &other}); p.LimitsKnown || p.Exact || p.VFs != 7 || p.Version != "203.5" {
		t.Errorf("%+v", p)
	}
	if p := m.merge([]*model.Profile{&one, &more}); !p.LimitsKnown || p.Exact || p.VFs != -1 || p.VFBarMiB != 0 || p.Version != "" || p.PowerMaxW != 240 {
		t.Errorf("%+v", p)
	}
}

// TestNoVFsAtAll: some B50 left the factory with 203.31 and no SR-IOV, although
// the published 203.31 has 12 VFs.
func TestNoVFsAtAll(t *testing.T) {
	t.Parallel()
	o := sim.B50(3)
	o.FWData = sim.Old31B50
	o.FWData.VFs = 0
	b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.unlock()
	if p := b.state().Profile; p == nil || p.VFs != 0 || p.Exact || p.Version != "203.31" {
		t.Errorf("%+v", p)
	}
	if got := codes(b.plan(sha(sim.Old31B50)), plan.Block); !slices.Equal(got, []string{"fwdata-hop"}) {
		t.Errorf("blocks %v", got)
	}
	// Whether it lets its limits be adjusted is not known, and the public one does not.
	if p := b.plan(sha(sim.Public41B50)); p.Blocked() || !slices.Equal(acks(p), []string{"flash-risk", "unknown-losses"}) {
		t.Errorf("blocks %v, acks %v", codes(p, plan.Block), acks(p))
	}
	if p := b.plan(sha(sim.GoldenB50)); p.Blocked() || slices.ContainsFunc(acks(p), func(c string) bool { return strings.HasPrefix(c, "loss") }) {
		t.Errorf("blocks %v, acks %v", codes(p, plan.Block), acks(p))
	}
}

func TestStateIsSafeInReadOnlyMode(t *testing.T) {
	t.Parallel()
	b := golden(t)
	m, err := New(host.ReadOnly(b.h), b.m.dir, b.store)
	if err != nil {
		t.Fatal(err)
	}
	b.h.Changes()
	if st := m.State(context.Background(), b.gpu(), true); !st.Available || len(st.Parts) != 4 {
		t.Errorf("%+v", st)
	}
	if l := b.h.Changes(); len(l) != 0 {
		t.Errorf("%v", l)
	}
}

func TestCardMovedToAnotherModel(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.store.Update(func(c *config.Config) error {
		c.Cards[b.gpu().BDF] = &config.Card{Device: "e211", UnlockFWData: true, FWDataSHA: "x", FWDataVersion: "203.37"}
		return nil
	})
	if st := b.state(); !st.Protected || !st.Profile.Golden {
		t.Errorf("%+v", st)
	}
}

// TestMetBeforeTheRestart: somebody replaced the FWDATA before Cefiro ever saw the card,
// and the PCI bus still shows the VFs of the old one. It is not a golden 203.41.
func TestMetBeforeTheRestart(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.h.Cards[0].Flash.Data = sim.Public41B50
	for range 2 { // looking twice changes nothing
		st := b.state()
		if p := st.Profile; p == nil || p.Golden || p.Version != "203.41" || p.VFs != 2 || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) {
			t.Errorf("%+v, pending %v", p, st.RestartPending)
		}
	}
	b.h.Reboot(false)
	if st := b.state(); st.Profile.VFs != 2 || !st.Profile.Exact || len(st.RestartPending) != 0 {
		t.Errorf("%+v, pending %v", st.Profile, st.RestartPending)
	}

	// An image that nobody knows, under a known number: after a restart it is what it is,
	// and nobody is asked to restart again.
	o := sim.B50(3)
	o.FWData = sim.Public41B50
	o.FWData.VFs, o.FWData.VFBarMiB = 24, 2048
	b = setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.state()
	b.h.Reboot(false)
	if st := b.state(); st.Profile.VFs != 24 || st.Profile.Golden || st.Profile.Exact || len(st.RestartPending) != 0 {
		t.Errorf("%+v, pending %v", st.Profile, st.RestartPending)
	}
}

// TestNewest: the page only calls the installed version the one to have when nobody has
// published a later one, whether it is in the library or not.
func TestNewest(t *testing.T) {
	t.Parallel()
	b := golden(t)
	newest := func() map[string]bool {
		out := map[string]bool{}
		for _, c := range b.state().Candidates {
			out[string(c.Image.Component)+" "+c.Image.Version] = c.Newest
		}
		return out
	}
	for image, want := range map[string]bool{"fwcode 21.1182": true, "opromcode 23.1066": true, "opromdata 23.1066": true} {
		if got := newest(); got[image] != want {
			t.Errorf("%s: %t in %v", image, got[image], got)
		}
	}
	// Only an old one is left in the library.
	for _, i := range b.m.Images() {
		if i.Component == model.FWCode {
			if err := b.m.Delete(i.SHA256); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := b.m.Seed(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1174, ArbSVN: 2, VCN: 2, HWSku: 2}); err != nil {
		t.Fatal(err)
	}
	if got := newest(); got["fwcode 21.1174"] {
		t.Errorf("%v", got)
	}
}

// TestLastReading: what a card that no longer answers is said to have is what it said the
// last time, not what it had before somebody else changed it.
func TestLastReading(t *testing.T) {
	t.Parallel()
	toVM := func(b *bench) {
		b.h.Set("/etc/driverctl.d/"+b.gpu().BDF, "vfio-pci")
		b.h.Reboot(true)
	}
	fetched := func(b *bench, ver string) (image *model.Candidate) {
		for _, c := range b.state().Candidates {
			if string(c.Image.Component)+" "+c.Image.Version == ver {
				image = &c
			}
		}
		return image
	}

	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B60(3)}}) // 21.1177 and 203.5
	b.state()
	b.h.Cards[0].Flash.Code, b.h.Cards[0].Flash.Data = [2]int{21, 1182}, sim.ASRockB60v7
	b.h.Reboot(true)
	if st := b.state(); !strings.Contains(st.Reason.ES, "21.1177 → 21.1182") {
		t.Errorf("it does not tell what has changed: %s", st.Reason.ES)
	}
	toVM(b)
	if st := b.state(); st.Available || !strings.HasPrefix(versions(st), "21.1182 ") || !strings.HasSuffix(versions(st), " 203.7") {
		t.Errorf("it shows versions that it has seen replaced: %s", versions(st))
	}
	if c := fetched(b, "fwcode 21.1182"); c.Verdict != equal || c.Recommended {
		t.Errorf("%+v", c)
	}

	// Met before the restart, with the VFs of the previous one: it is no other FWDATA. It
	// makes no difference whether it answered again after restarting.
	for _, again := range []bool{true, false} {
		b = golden(t)
		b.h.Cards[0].Flash.Data = sim.Public41B50
		b.state()
		if again {
			b.h.Reboot(false)
			b.state()
		}
		toVM(b)
		if st := b.state(); !strings.HasSuffix(versions(st), " 203.41") || strings.Contains(st.Reason.ES, "lleva otra") {
			t.Errorf("answered again %t: %s\n%s", again, versions(st), st.Reason.ES)
		}
		if c := fetched(b, "fwdata 203.41"); c.Verdict != equal {
			t.Errorf("answered again %t: %s", again, c.Verdict)
		}
	}
}

// TestUnheardFWData: an FWDATA later than the catalogue is not golden just because the bus
// still shows 24 VFs. After a restart they are its own.
func TestUnheardFWData(t *testing.T) {
	t.Parallel()
	next := sim.Public41B50
	next.Minor = 43
	b := golden(t)
	b.h.Cards[0].Flash.Data = next
	for range 2 {
		if st := b.state(); st.Profile.Golden || st.Profile.VFs != -1 || st.Profile.Version != "203.43" || !strings.Contains(st.Reason.ES, "pueden cambiar al reiniciar") || st.Reason.EN == "" {
			t.Errorf("%+v\n%s", st.Profile, st.Reason.ES)
		}
	}
	b.h.Reboot(false)
	if st := b.state(); st.Profile.Golden || st.Profile.VFs != 2 || strings.Contains(st.Reason.ES, "pueden cambiar") {
		t.Errorf("%+v\n%s", st.Profile, st.Reason.ES)
	}

	o := sim.B50(3)
	o.FWData = sim.GoldenB50
	o.FWData.Minor = 45
	b = setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	if st := b.state(); st.Profile.Golden {
		t.Errorf("%+v", st.Profile)
	}
	b.h.Reboot(false)
	if st := b.state(); !st.Profile.Golden || st.Profile.VFs != 24 || !st.Reason.Empty() {
		t.Errorf("%+v\n%s", st.Profile, st.Reason.ES)
	}
}

// TestWhatARestartTakes: whoever is about to restart is told what it costs.
func TestWhatARestartTakes(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.h.Cards[0].Flash.Data = sim.Public41B50
	st := b.state()
	if !strings.Contains(st.Reason.ES, "pasará de ofrecer 24 particiones a ofrecer 2") || !strings.Contains(st.Reason.EN, "from offering 24 partitions to offering 2") {
		t.Errorf("%+v", st.Reason)
	}
	b.unlock()
	if p := b.plan(sha(sim.GoldenB50)); p.Blocked() { // as the text says
		t.Errorf("blocks %v", codes(p, plan.Block))
	}
	b.h.Reboot(false)
	if st := b.state(); strings.Contains(st.Reason.ES, "Al reiniciar") {
		t.Errorf("%s", st.Reason.ES)
	}

	// The golden written by hand on a card without VFs only needs that restart.
	o := sim.B50(3)
	o.FWData = sim.Old31B50
	o.FWData.VFs = 0
	b = setup(t, sim.Options{Cards: []sim.CardOptions{o}})
	b.h.Cards[0].Flash.Data = sim.GoldenB50
	if st := b.state(); !slices.Equal(st.RestartPending, []model.Component{model.FWData}) || !st.Reason.Empty() {
		t.Errorf("%+v %s", st, st.Reason.ES)
	}
	b.h.Reboot(false)
	if st := b.state(); !st.Profile.Golden || len(st.RestartPending) != 0 {
		t.Errorf("%+v", st.Profile)
	}
}

// TestNoReturn: the previous FWDATA is not asked for when the card no longer takes it.
func TestNoReturn(t *testing.T) {
	t.Parallel()
	const never = "ya no se puede volver a poner"
	rare := sim.B60(3)
	rare.FWData.VFs = 24
	for name, c := range map[string]struct {
		card  sim.CardOptions
		write fwimage.Info
		tells bool // that it cannot go back, before the restart that takes partitions
	}{
		"B60":                          {sim.B60(3), sim.ASRockB60v7, false},
		"B60 with 24":                  {rare, sim.ASRockB60v7, true},
		"B60 with 24, to nobody knows": {rare, later(sim.ASRockB60v7, 9), true},
	} {
		t.Run(name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
			if st := b.state(); st.NoReturn {
				t.Error("nothing written")
			}
			b.h.Cards[0].Flash.Data = c.write
			st := b.state()
			if !st.NoReturn || strings.Contains(st.Reason.ES, never) != c.tells || strings.Contains(st.Reason.ES, "vuelve a escribir la anterior") || strings.Contains(st.Reason.ES, "ten en la biblioteca") {
				t.Errorf("%t\n%s", st.NoReturn, st.Reason.ES)
			}
			b.unlock()
			if p := b.plan(sha(sim.ASRockB60v5)); !slices.Contains(codes(p, plan.Block), "arb-svn") {
				t.Errorf("blocks %v", codes(p, plan.Block))
			}
			b.h.Reboot(false)
			if st := b.state(); !st.NoReturn {
				t.Error("after the restart")
			}
			b.give()
			if st := b.state(); !st.NoReturn {
				t.Error("in a VM")
			}
		})
	}
	b := golden(t)
	b.state()
	b.h.Cards[0].Flash.Data = sim.Public41B50
	if st := b.state(); st.NoReturn || !strings.Contains(st.Reason.ES, "vuelve a escribir la anterior") {
		t.Errorf("%s", st.Reason.ES)
	}
}

// TestNoReturnLasts: a server goes for weeks without a restart, and until then nobody has
// seen what it takes away.
func TestNoReturnLasts(t *testing.T) {
	t.Parallel()
	const never = "ya no se puede volver a poner"
	b := golden(t)
	b.state()
	b.h.Cards[0].Flash.Data = later(sim.Public41B50, 43)
	b.h.Cards[0].Flash.Data.ArbSVN = 2
	if st := b.state(); !st.NoReturn {
		t.Fatalf("%s", st.Reason.ES)
	}
	b.aWeekLater()
	if st := b.state(); !st.NoReturn || st.ImageFirst || !strings.Contains(st.Reason.ES, never) {
		t.Errorf("a week later: %+v\n%s", st.ImageFirst, st.Reason.ES)
	}
	b.h.Reboot(false)
	if st := b.state(); !st.NoReturn || !strings.Contains(st.Reason.ES, "VF 24 → 2") {
		t.Errorf("after the restart: %t\n%s", st.NoReturn, st.Reason.ES)
	}
	b.aWeekLater()
	b.state()
	if st := b.state(); st.NoReturn || !st.Reason.Empty() {
		t.Errorf("told for ever: %s", st.Reason.ES)
	}
}

// aWeekLater is a machine that is turned off every night: the program starts again too.
func (b *bench) aWeekLater() {
	b.Helper()
	_ = b.m.jot(b.gpu(), func(n *note) { n.Noticed = n.Noticed.Add(-noticeFor - time.Minute) })
	m, err := New(b.h, b.m.dir, b.store)
	if err != nil {
		b.Fatal(err)
	}
	m.pause, m.patience, m.quiet = b.m.pause, b.m.patience, b.m.quiet
	b.m = m
}

// give hands the whole card to a VM without restarting, as the hypervisors do.
func (b *bench) give() {
	b.Helper()
	bdf := b.gpu().BDF
	for _, w := range [][2]string{{"drivers/xe/unbind", bdf}, {"devices/" + bdf + "/driver_override", "vfio-pci"}, {"drivers_probe", bdf}} {
		if err := b.h.WriteAttr("/sys/bus/pci/"+w[0], w[1]); err != nil {
			b.Fatalf("%s: %v", w[0], err)
		}
	}
	if g := b.gpu(); g.Driver != "vfio-pci" {
		b.Fatalf("driver %q", g.Driver)
	}
}

// later is an FWDATA that came out after this program.
func later(i fwimage.Info, minor int) fwimage.Info {
	i.Minor = minor
	return i
}

// TestGivenBeforeTheRestart: in a VM the card says nothing, and the bus still shows the VFs
// of the FWDATA that somebody has just replaced.
func TestGivenBeforeTheRestart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		data fwimage.Info
		met  bool // with the golden still in force
		vfs  int
		due  bool
		says string
	}{
		{"known, public", sim.Public41B50, true, 2, true, "de ofrecer 24 particiones a ofrecer 2"},
		{"just met, public", sim.Public41B50, false, 2, true, "de ofrecer 24 particiones a ofrecer 2"},
		{"known, unheard of", later(sim.Public41B50, 43), true, -1, true, "pueden cambiar al reiniciar"},
		{"just met, unheard of", later(sim.Public41B50, 43), false, -1, false, "pueden cambiar al reiniciar"},
	} {
		b := golden(t)
		if c.met {
			b.state()
		}
		b.h.Cards[0].Flash.Data = c.data
		b.state()
		b.give()
		for range 2 {
			st := b.state()
			if p := st.Profile; p == nil || p.Golden || p.VFs != c.vfs || !strings.HasSuffix(versions(st), " "+p.Version) || (len(st.RestartPending) > 0) != c.due || !strings.Contains(st.Reason.ES, c.says) {
				t.Errorf("%s: %s %+v, pending %v\n%s", c.name, versions(st), p, st.RestartPending, st.Reason.ES)
			}
			if strings.Contains(st.Reason.ES, "antes de reiniciar") { // it cannot be written now
				t.Errorf("%s: %s", c.name, st.Reason.ES)
			}
		}
		b.h.Reboot(false)
		if st := b.state(); st.Profile.VFs != 2 || st.Profile.Golden || len(st.RestartPending) > 0 {
			t.Errorf("%s: %+v, pending %v", c.name, st.Profile, st.RestartPending)
		}
	}
}

// TestReplacedTwice: Cefiro knows the card with a public FWDATA. Its owner writes the golden
// and restarts, and then fwupd writes a public one again.
func TestReplacedTwice(t *testing.T) {
	t.Parallel()
	for _, looked := range []bool{true, false} {
		for _, c := range []struct {
			data fwimage.Info
			vfs  int
			says string
		}{
			{sim.Public41B50, 2, "de ofrecer 24 particiones a ofrecer 2"},
			{later(sim.Public41B50, 43), -1, "pueden cambiar al reiniciar"},
		} {
			o := sim.B50(3)
			o.FWData = sim.Public41B50
			b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
			b.state()
			b.h.Cards[0].Flash.Data = sim.GoldenB50
			if looked {
				b.state()
			}
			b.h.Reboot(false)
			b.h.Cards[0].Flash.Data = c.data
			for range 2 {
				st := b.state()
				if p := st.Profile; p.Golden || p.VFs != c.vfs || !strings.HasSuffix(versions(st), " "+p.Version) || !strings.Contains(st.Reason.ES, c.says) {
					t.Errorf("looked %t: %s %+v\n%s", looked, versions(st), p, st.Reason.ES)
				}
			}
			b.h.Reboot(false)
			if st := b.state(); st.Profile.VFs != 2 || st.Profile.Golden || len(st.RestartPending) > 0 {
				t.Errorf("looked %t: %+v, pending %v", looked, st.Profile, st.RestartPending)
			}
		}
	}
}

// TestNoticeEnds: what others changed is told for a week, also on a machine that is turned
// off every night and on a card that went to a VM and says nothing more.
func TestNoticeEnds(t *testing.T) {
	t.Parallel()
	for _, vm := range []bool{false, true} {
		b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B60(3)}}) // 21.1177 and 203.5
		b.state()
		b.h.Cards[0].Flash.Code = [2]int{21, 1182}
		b.h.Reboot(true)
		b.state()
		if vm {
			b.give()
		}
		told := func() bool { return strings.Contains(b.state().Reason.ES, "21.1177 → 21.1182") }
		if !told() || !told() {
			t.Errorf("in a VM %t: nothing is told", vm)
		}
		b.aWeekLater()
		if told() || told() {
			t.Errorf("in a VM %t: told for ever", vm)
		}
		// The diagnosis compares these two.
		if st, seen := b.state(), b.store.Card(b.gpu()).Seen; versions(st) != versions(&model.FirmwareState{Parts: seen.Parts}) || seen.TotalVFs != 7 {
			t.Errorf("in a VM %t: %s, and saved %+v", vm, versions(st), seen)
		}
	}
	// Nothing is written while nothing changes.
	b := golden(t)
	b.state()
	b.h.Cards[0].Flash.Data = sim.Public41B50
	b.h.Reboot(false)
	b.state()
	before, _ := os.Stat(b.m.notesPath())
	for range 3 {
		b.state()
	}
	if after, _ := os.Stat(b.m.notesPath()); !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Error("the notes are written on every look")
	}
}

// TestUnheardIsNotRemembered: the 24 VFs seen before the restart are not those of an FWDATA
// that nobody knows.
func TestUnheardIsNotRemembered(t *testing.T) {
	t.Parallel()
	met := func() *bench {
		b := golden(t)
		b.h.Cards[0].Flash.Data = later(sim.Public41B50, 43)
		b.state()
		return b
	}
	b := met() // straight into a VM
	b.h.Set("/etc/driverctl.d/"+b.gpu().BDF, "vfio-pci")
	b.h.Reboot(false)
	if st := b.state(); st.Available || !strings.HasSuffix(versions(st), " 203.43") || strings.Contains(st.Reason.ES, "lleva otra") || st.Profile.VFs != 2 || st.Profile.Version != "203.43" {
		t.Errorf("%s %+v\n%s", versions(st), st.Profile, st.Reason.ES)
	}

	b = met() // it does not survive the restart
	b.h.Reboot(false)
	b.h.Cards[0].Survive()
	if st := b.state(); st.Profile == nil || st.Profile.Golden || st.Profile.VFs == 24 || st.Profile.Version != "203.43" {
		t.Errorf("%+v", st.Profile)
	}

	b = met() // its file is added before restarting
	if err := b.m.Seed(later(sim.Public41B50, 43)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if st := b.state(); st.Profile.Golden || st.Profile.VFs != 2 || !slices.Equal(st.RestartPending, []model.Component{model.FWData}) || !strings.Contains(st.Reason.ES, "de ofrecer 24 particiones a ofrecer 2") {
			t.Errorf("%+v, pending %v\n%s", st.Profile, st.RestartPending, st.Reason.ES)
		}
	}
}

// TestLaterThanTheCatalogue: public versions offer the same VFs one after another, so with
// one that nobody knows there is no telling whether the machine has restarted. Nobody who
// did is told to do it again, nor kept from writing.
func TestLaterThanTheCatalogue(t *testing.T) {
	t.Parallel()
	b50 := sim.B50(3)
	b50.FWData = sim.Public41B50
	b60 := sim.B60(3)
	for _, o := range []sim.CardOptions{b50, b60} {
		b := setup(t, sim.Options{Cards: []sim.CardOptions{o}})
		b.state()
		b.h.Cards[0].Flash.Data = later(o.FWData, 49)
		b.h.Reboot(false)
		st := b.state()
		if p := st.Profile; p.VFs != o.FWData.VFs || p.Golden || p.Version != "203.49" || len(st.RestartPending) > 0 || !strings.Contains(st.Reason.ES, "Si has reiniciado desde que se escribió") {
			t.Errorf("%+v, pending %v\n%s", p, st.RestartPending, st.Reason.ES)
		}
		b.unlock()
		if p := b.plan(b.pick(model.FWData, st.Candidates[slices.IndexFunc(st.Candidates, func(c model.Candidate) bool { return c.Image.Component == model.FWData })].Image.Version)); slices.Contains(codes(p, plan.Block), "restart-first") {
			t.Errorf("blocks %v", codes(p, plan.Block))
		}
		b.h.Reboot(false)
		if st := b.state(); st.Profile.VFs != o.FWData.VFs || strings.Contains(st.Reason.ES, "Cefiro no conoce") {
			t.Errorf("%+v\n%s", st.Profile, st.Reason.ES)
		}
	}
}
