package sriov

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const bdf = "0000:03:00.0"

var kernels = []string{"6.17", "6.18", "6.19", "7.0", "7.1", "7.2", "7.5"}

func vf(gib float64, eq, pt int, driver string) model.VFConfig {
	return model.VFConfig{VRAMMiB: int64(gib * 1024), QuantumMS: eq, TimeoutUS: pt, Driver: driver}
}

func split(vfs ...model.VFConfig) model.SRIOVConfig {
	return model.SRIOVConfig{VFs: vfs, HostQuantumMS: 4, HostTimeoutUS: 16000}
}

// mixed is a desktop, a service in a VM and another one in a container.
var mixed = split(vf(8, 12, 16000, "vfio-pci"), vf(4, 4, 500000, "vfio-pci"), vf(2, 4, 20000, "xe"))

// saver keeps the configuration of the only card.
type saver struct{ card config.Card }

func (s *saver) save(f func(*config.Card)) error { f(&s.card); return nil }

func machine(o sim.Options) *sim.Host {
	if o.Cards == nil {
		o.Cards = []sim.CardOptions{sim.B50(3)}
	}
	return sim.New(o)
}

func gpu(h host.Host) *model.GPU { return pci.Read(h, bdf) }

func filled(h host.Host, saved *config.Card) *model.GPU {
	g := gpu(h)
	guests.Fill(h, []*model.GPU{g})
	Fill(h, g, saved)
	return g
}

func planned(t *testing.T, h host.Host, c model.SRIOVConfig, s *saver) *plan.Plan {
	t.Helper()
	p, err := PlanApply(h, gpu(h), c, s.save)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// run applies a plan the way the app does, accepting every warning.
func run(t *testing.T, h host.Host, p *plan.Plan) *plan.Job {
	t.Helper()
	g := plan.NewEngine(h, "", nil)
	g.Submit(p)
	var a plan.Approval
	for _, n := range p.Notices {
		a.Acks = append(a.Acks, n.Code)
	}
	j, err := g.Apply(p.ID, a)
	if err != nil {
		t.Fatalf("%v: %v", err, codes(p))
	}
	if err := g.WaitIdle(t.Context()); err != nil {
		t.Fatal(err)
	}
	return g.Job(j.ID)
}

func apply(t *testing.T, h host.Host, c model.SRIOVConfig, s *saver) {
	t.Helper()
	if j := run(t, h, planned(t, h, c, s)); j.Status != plan.Done {
		t.Fatalf("%+v\n%s", j.Error, logs(j))
	}
}

func logs(j *plan.Job) string {
	var b strings.Builder
	for _, l := range j.Log {
		fmt.Fprintf(&b, "%s %s\n", l.Kind, l.Text)
	}
	return b.String()
}

func codes(p *plan.Plan) []string {
	var out []string
	for _, n := range p.Notices {
		out = append(out, string(n.Level)+" "+n.Code)
	}
	return out
}

func notice(p *plan.Plan, code string) *plan.Notice {
	for i := range p.Notices {
		if p.Notices[i].Code == code {
			return &p.Notices[i]
		}
	}
	return nil
}

// verify checks the truth inside the simulated card.
func verify(t *testing.T, h *sim.Host, c model.SRIOVConfig) {
	t.Helper()
	sr := &h.Cards[0].SR
	if sr.NumVFs != len(c.VFs) || sr.NoResources {
		t.Fatalf("%d VFs, useless: %v", sr.NumVFs, sr.NoResources)
	}
	for fn := 0; fn <= len(c.VFs); fn++ {
		eq, pt := turns(c, fn)
		if got := [4]int64{sr.EQ[fn], sr.MediaEQ[fn], sr.PT[fn], sr.MediaPT[fn]}; got != [4]int64{int64(eq), int64(eq), int64(pt), int64(pt)} {
			t.Errorf("%s has turns %v, want %d and %d", name(fn), got, eq, pt)
		}
		if fn == 0 {
			continue
		}
		v := c.VFs[fn-1]
		if sr.VRAM[fn] != v.VRAMMiB*mib {
			t.Errorf("VF %d has %d MiB, want %d", fn, sr.VRAM[fn]/mib, v.VRAMMiB)
		}
		if d := use(pci.Driver(h, pci.VF(h, bdf, fn))); d != v.Driver {
			t.Errorf("VF %d is on %q, want %q", fn, d, v.Driver)
		}
	}
}

// clean checks that the card is as the driver starts it.
func clean(t *testing.T, h *sim.Host) {
	t.Helper()
	sr := h.Cards[0].SR
	if sr.NumVFs != 0 || sr.Custom {
		t.Errorf("%d VFs left, automatic sharing off: %v", sr.NumVFs, sr.Custom)
	}
	for k := range sr.VRAM {
		if sr.VRAM[k] != 0 || sr.EQ[k] != 0 || sr.PT[k] != 0 || sr.MediaEQ[k] != 0 || sr.MediaPT[k] != 0 {
			t.Errorf("%s kept %d MiB and turns %d, %d", name(k), sr.VRAM[k]/mib, sr.EQ[k], sr.PT[k])
		}
	}
	if !h.ReadAutoprobe(h.Cards[0]) {
		t.Error("drivers are still kept away from new VFs")
	}
}

func TestApply(t *testing.T) {
	five := split(slices.Repeat([]model.VFConfig{vf(1.5, 4, 16000, "vfio-pci")}, 5)...)
	for _, k := range kernels {
		t.Run(k, func(t *testing.T) {
			h, s := machine(sim.Options{Kernel: k}), &saver{}
			apply(t, h, mixed, s)
			verify(t, h, mixed)
			if s.card.SRIOV == nil || len(s.card.SRIOV.VFs) != 3 {
				t.Fatalf("not saved: %+v", s.card.SRIOV)
			}
			g := filled(h, &s.card)
			method := map[string]string{"6.17": "debugfs", "6.18": "debugfs", "6.19": "mixed", "7.0": "mixed"}[k]
			if method == "" {
				method = "sysfs"
			}
			st := g.SRIOV
			if !st.Supported || st.Method != method || !st.CanVRAM || !st.CanSched || !st.Reason.Empty() || len(st.Drift) != 0 || st.UsableVRAM != 16304*mib || st.Estimated {
				t.Errorf("%+v", st)
			}
			if v := g.VFs[1]; v.VRAM != 4<<30 || v.QuantumMS != 4 || v.TimeoutUS != 500000 || st.PFQuantumMS != 4 {
				t.Errorf("%+v", v)
			}

			h.Changes()
			p := planned(t, h, mixed, s)
			// Saving sounds final: the plan says that the partitions still end with the power.
			if c := codes(p); len(p.Steps) != 0 || !slices.Equal(c, []string{"info persist"}) || p.Summary.Empty() {
				t.Errorf("%d steps, %v", len(p.Steps), codes(p))
			}
			run(t, h, p)
			if c := h.Changes(); len(c) != 0 {
				t.Errorf("the same split again wrote %v", c)
			}

			apply(t, h, five, s)
			verify(t, h, five)

			p, err := PlanDisable(h, gpu(h), s.save)
			if err != nil {
				t.Fatal(err)
			}
			if j := run(t, h, p); j.Status != plan.Done {
				t.Fatal(logs(j))
			}
			clean(t, h)
			if s.card.SRIOV != nil {
				t.Error("the split was not forgotten")
			}
			h.Changes()
			if p, _ = PlanDisable(h, gpu(h), s.save); len(p.Steps) != 0 {
				t.Errorf("%+v", p.Steps)
			}
		})
	}
}

// What is shown is what runs: every write appears among the commands, in order.
func TestCommands(t *testing.T) {
	for _, k := range kernels {
		h, s := machine(sim.Options{Kernel: k}), &saver{}
		for _, c := range []model.SRIOVConfig{split(vf(4, 4, 16000, "vfio-pci")), mixed, split(vf(4, 8, 16000, "vfio-pci"), vf(8, 4, 500000, "vfio-pci"), vf(3, 4, 20000, "xe"))} {
			p := planned(t, h, c, s)
			var shown []string
			for _, st := range p.Steps {
				if len(st.Commands) == 0 {
					t.Errorf("%s: %q shows nothing", k, st.Title.EN)
				}
				for _, l := range st.Commands {
					v, path, _ := strings.Cut(strings.TrimPrefix(l, "echo"), " > ")
					shown = append(shown, "attr "+strings.TrimSpace(path)+"="+strings.TrimSpace(v))
				}
			}
			h.Changes()
			if j := run(t, h, p); j.Status != plan.Done {
				t.Fatalf("%s: %s", k, logs(j))
			}
			verify(t, h, c)
			rest := shown
			for _, w := range h.Changes() {
				i := slices.Index(rest, w)
				if i < 0 {
					t.Fatalf("%s: %q was not shown, or not in this order:\n%s", k, w, strings.Join(shown, "\n"))
				}
				rest = rest[i+1:]
			}
		}
	}
}

// Whatever write fails, nothing is left half done.
func TestFailureAnywhere(t *testing.T) {
	card := sim.B50(3)
	card.FWData = sim.Old31B50
	for _, k := range []string{"6.17", "6.19", "7.1", "7.5"} {
		t.Run(k, func(t *testing.T) {
			t.Parallel()
			for bad := 1; ; bad++ {
				h, s := machine(sim.Options{Kernel: k, Cards: []sim.CardOptions{card}}), &saver{}
				apply(t, h, split(vf(4, 8, 16000, "vfio-pci"), vf(4, 8, 16000, "vfio-pci")), s)
				before := *s.card.SRIOV
				p := planned(t, h, mixed, s)
				writes := 0
				h.OnWrite = func(string, string) error {
					if writes++; writes == bad {
						return syscall.EIO
					}
					return nil
				}
				j := run(t, h, p)
				if j.Status == plan.Done {
					if writes >= bad && !strings.Contains(logs(j), "input/output error") {
						t.Fatal("a failure went unnoticed")
					}
					if writes < bad {
						if bad < 10 {
							t.Errorf("only %d writes", writes)
						}
						return
					}
					verify(t, h, mixed)
					continue
				}
				clean(t, h)
				if j.Error == nil || len(s.card.SRIOV.VFs) != len(before.VFs) {
					t.Errorf("write %d: %+v, saved %+v", bad, j.Error, s.card.SRIOV)
				}
				if t.Failed() {
					t.Fatalf("write %d:\n%s", bad, logs(j))
				}
			}
		})
	}
}

// A quota that the driver accepts and does not honour is caught by reading back.
func TestSilentRefusal(t *testing.T) {
	h, s := machine(sim.Options{Kernel: "7.2"}), &saver{}
	p := planned(t, h, mixed, s)
	real := h.Cards[0]
	h.OnWrite = func(path, _ string) error {
		if strings.HasSuffix(path, "vf2/profile/exec_quantum_ms") {
			real.SR.EQ[2], real.SR.MediaEQ[2] = 1, 1
			h.OnWrite = nil
			f := pci.Dev(bdf, "sriov_admin/vf2/profile/exec_quantum_ms")
			h.Hook(resolved(h, f), func() string { return "1\n" }, func(string) error { return nil })
		}
		return nil
	}
	if j := run(t, h, p); j.Status != plan.Failed || !strings.Contains(j.Error.EN, "kept 1") {
		t.Errorf("%s", logs(j))
	}
	if real.SR.NumVFs != 0 {
		t.Error("the VFs are still there")
	}
}

// resolved turns a path under /sys/bus/pci/devices into the real one.
func resolved(h host.Host, p string) string {
	rest := strings.TrimPrefix(p, pci.Dev(bdf))
	link, _ := h.Readlink(pci.Dev(bdf))
	return "/sys/devices/" + strings.TrimPrefix(link, "../../../devices/") + rest
}

func TestStuckKernel(t *testing.T) {
	h, s := machine(sim.Options{}), &saver{}
	apply(t, h, mixed, s)
	p := planned(t, h, split(vf(4, 4, 16000, "none")), s)
	h.Changes()
	h.OnWrite = func(path, v string) error {
		if strings.HasSuffix(path, "sriov_numvfs") {
			return host.ErrStuck
		}
		return nil
	}
	j := run(t, h, p)
	if c := h.Changes(); j.Status != plan.Failed || len(c) != 1 {
		t.Errorf("wrote %v", c)
	}
}

// The kernel links the driver before starting it. A bind that never comes back
// has the link in place and is still a kernel that does not answer.
func TestStuckBind(t *testing.T) {
	h, s := machine(sim.Options{}), &saver{}
	apply(t, h, split(vf(4, 4, 16000, "none"), vf(4, 4, 16000, "none")), s)
	p := planned(t, h, split(vf(4, 4, 16000, "vfio-pci"), vf(4, 4, 16000, "vfio-pci")), s)
	h.Changes()
	const bind = "/sys/bus/pci/drivers/vfio-pci/bind"
	h.OnWrite = func(path, v string) error {
		if path != bind {
			return nil
		}
		h.OnWrite = nil
		h.WriteAttr(path, v)
		return host.ErrStuck
	}
	j := run(t, h, p)
	if j.Status != plan.Failed || j.Error == nil || !strings.Contains(j.Error.ES, "El kernel no responde") {
		t.Fatalf("%s %+v\n%s", j.Status, j.Error, logs(j))
	}
	c := h.Changes()
	if i := slices.IndexFunc(c, func(l string) bool { return strings.Contains(l, bind) }); i < 0 || slices.ContainsFunc(c[i:], func(l string) bool { return !strings.Contains(l, bind) || strings.Contains(l, "03:00.2") }) {
		t.Errorf("went on writing: %v", c)
	}
}

func TestLockdown(t *testing.T) {
	for k, want := range map[string]struct{ vram, sched bool }{"6.17": {false, false}, "7.0": {false, true}, "7.2": {true, true}} {
		t.Run(k, func(t *testing.T) {
			h, s := machine(sim.Options{Kernel: k, Lockdown: true}), &saver{}
			c := split(vf(6, 8, 16000, "vfio-pci"), vf(4, 4, 16000, "xe"))
			g := filled(h, &s.card)
			if g.SRIOV.CanVRAM != want.vram || g.SRIOV.CanSched != want.sched || g.SRIOV.Reason.Empty() != want.vram || g.SRIOV.UsableVRAM != 16304*mib {
				t.Errorf("%+v", g.SRIOV)
			}
			p := planned(t, h, c, s)
			if (notice(p, "vram-automatic") == nil) != want.vram || (notice(p, "turns-automatic") == nil) != want.sched {
				t.Errorf("%v", codes(p))
			}
			if j := run(t, h, p); j.Status != plan.Done {
				t.Fatal(logs(j))
			}
			sr := h.Cards[0].SR
			if sr.NumVFs != 2 || sr.NoResources {
				t.Errorf("%+v", sr)
			}
			if got := sr.VRAM[1] == 6<<30; got != want.vram {
				t.Errorf("VRAM %d", sr.VRAM[1])
			}
			if sr.VRAM[1] == 0 || pci.Driver(h, "0000:03:00.1") != "vfio-pci" || pci.Driver(h, "0000:03:00.2") != "xe" {
				t.Error("the VFs are not usable")
			}
			if g := filled(h, &s.card); len(g.SRIOV.Drift) != 0 {
				t.Errorf("%v", g.SRIOV.Drift)
			}
			if p := planned(t, h, c, s); len(p.Steps) != 0 {
				t.Error("applying it again does something")
			}
			p, _ = PlanDisable(h, gpu(h), s.save)
			if j := run(t, h, p); j.Status != plan.Done {
				t.Fatal(logs(j))
			}
			clean(t, h)
		})
	}
}

// guestsOn is a host with the mixed split and a VM on each of the first two VFs.
func guestsOn(t *testing.T, kernel string) (*sim.Host, *saver) {
	h, s := machine(sim.Options{Kernel: kernel, VMs: []sim.VM{
		{ID: 101, Name: "win11", Devices: []string{"0000:03:00.1"}},
		{ID: 102, Name: "jellyfin", Devices: []string{"0000:03:00.2"}},
	}}), &saver{}
	apply(t, h, mixed, s)
	h.Start(101)
	return h, s
}

func edit(c model.SRIOVConfig, f func(*model.SRIOVConfig)) model.SRIOVConfig {
	c.VFs = slices.Clone(c.VFs)
	f(&c)
	return c
}

func TestGuestsRunning(t *testing.T) {
	for _, k := range kernels {
		t.Run(k, func(t *testing.T) {
			h, s := guestsOn(t, k)
			for _, c := range []struct {
				name    string
				want    model.SRIOVConfig
				blocked bool
				steps   int
			}{
				{"names", edit(mixed, func(c *model.SRIOVConfig) { c.VFs[0].Label = "Desk\ttop" }), false, 0},
				{"turns", edit(mixed, func(c *model.SRIOVConfig) { c.VFs[0].QuantumMS = 20; c.HostTimeoutUS = 9000 }), false, 1},
				{"vram of an idle one", edit(mixed, func(c *model.SRIOVConfig) { c.VFs[1].VRAMMiB = 3072 }), false, 1},
				{"vram of the busy one", edit(mixed, func(c *model.SRIOVConfig) { c.VFs[0].VRAMMiB = 3072 }), true, 0},
				{"purpose of the busy one", edit(mixed, func(c *model.SRIOVConfig) { c.VFs[0].Driver = "xe" }), true, 0},
				{"one more", edit(mixed, func(c *model.SRIOVConfig) { c.VFs = append(c.VFs, vf(1, 4, 16000, "none")) }), true, 0},
			} {
				p := planned(t, h, c.want, s)
				if p.Blocked() != c.blocked {
					t.Fatalf("%s: %v", c.name, codes(p))
				}
				if c.blocked {
					if n := notice(p, "in-use"); n == nil || !strings.Contains(n.Fix.ES, "la VM win11 ") || strings.Contains(n.Body.EN, "jellyfin") {
						t.Errorf("%s: %+v", c.name, n)
					}
					continue
				}
				if len(p.Steps) != c.steps {
					t.Errorf("%s: %d steps", c.name, len(p.Steps))
				}
				if j := run(t, h, p); j.Status != plan.Done {
					t.Fatalf("%s: %s", c.name, logs(j))
				}
				verify(t, h, c.want)
				apply(t, h, mixed, s)
			}
			if p, _ := PlanDisable(h, gpu(h), s.save); !p.Blocked() {
				t.Error("removing the VFs of a running VM is allowed")
			}
			if got := s.card.SRIOV.VFs[0].Label; got != "" {
				t.Errorf("label %q", got)
			}
		})
	}
}

// Changing VRAM in place works in any order, for idle VFs on either driver.
func TestLiveVRAM(t *testing.T) {
	for _, k := range kernels {
		h, s := guestsOn(t, k)
		h.Stop(101)
		h.Start(102)
		want := edit(mixed, func(c *model.SRIOVConfig) { c.VFs[0].VRAMMiB, c.VFs[2].VRAMMiB = 1024, 10240 })
		apply(t, h, want, s)
		verify(t, h, want)

		// The last write fails, and everything goes back.
		p := planned(t, h, mixed, s)
		h.OnWrite = func(path, v string) error {
			if strings.Contains(path, "vf1/") && v == fmt.Sprint(int64(8<<30)) {
				h.OnWrite = nil
				h.Cards[0].SR.VRAM[1] = 0 // as the driver does when it cannot allocate
				return syscall.ENOSPC
			}
			return nil
		}
		if j := run(t, h, p); j.Status != plan.Failed || !strings.Contains(j.Error.ES, "VRAM libre") {
			t.Errorf("%s: %s", k, logs(j))
		}
		verify(t, h, want)
	}
}

func TestGuestStartsMeanwhile(t *testing.T) {
	h, s := guestsOn(t, "7.2")
	h.Stop(101)
	p := planned(t, h, split(vf(4, 4, 16000, "xe")), s)
	g := plan.NewEngine(h, "", nil)
	g.Submit(p)
	h.Start(102)
	if _, err := g.Apply(p.ID, plan.Approval{Acks: []string{"orphans"}}); !errors.Is(err, plan.ErrStale) {
		t.Errorf("%v", err)
	}
	// Even without the engine, the first step looks again before touching anything.
	h.Changes()
	e := plan.NewExec(t.Context(), h, nil)
	err := p.Steps[0].Run(e)
	p.OnFailure(e)
	if c := h.Changes(); err == nil || !strings.Contains(i18n.FromError(err).EN, "VM jellyfin") || len(c) != 0 {
		t.Errorf("%v, wrote %v", err, c)
	}
}

func TestManyVFs(t *testing.T) {
	for _, k := range []string{"6.17", "7.0", "7.2"} {
		h, s := machine(sim.Options{Kernel: k}), &saver{}
		c := split(slices.Repeat([]model.VFConfig{vf(0.625, 4, 16000, "vfio-pci")}, 24)...)
		p := planned(t, h, c, s)
		if len(p.Notices) != 0 {
			t.Errorf("%v", codes(p))
		}
		if last := p.Steps[len(p.Steps)-1].Commands; last[len(last)-1] != "echo 0000:03:03.0 > /sys/bus/pci/drivers/vfio-pci/bind" {
			t.Errorf("%q", last[len(last)-1])
		}
		if j := run(t, h, p); j.Status != plan.Done {
			t.Fatal(logs(j))
		}
		verify(t, h, c)
		g := filled(h, &s.card)
		if g.VFs[23].BDF != "0000:03:03.0" || g.VFs[23].Bar != g.SRIOV.BarFor[23] || g.SRIOV.BarFor[23] != 2<<30 {
			t.Errorf("%+v", g.VFs[23])
		}
	}
	h := machine(sim.Options{})
	if p := planned(t, h, split(slices.Repeat([]model.VFConfig{vf(0.5, 4, 16000, "none")}, 25)...), &saver{}); notice(p, "too-many") == nil || !p.Blocked() {
		t.Errorf("%v", codes(p))
	}
}

func TestSharedGroup(t *testing.T) {
	card := sim.B50(3)
	card.SharedGroup = true
	vm, ct := split(vf(4, 4, 16000, "vfio-pci")), split(vf(4, 4, 16000, "xe"))

	// Nothing gives it away before creating them: the job finds out and backs off.
	h, s := machine(sim.Options{Cards: []sim.CardOptions{card}}), &saver{}
	j := run(t, h, planned(t, h, vm, s))
	if j.Status != plan.Failed || !strings.Contains(j.Error.ES, "ACS") {
		t.Fatalf("%+v", j.Error)
	}
	clean(t, h)
	// For the host they are fine, and then the problem shows.
	apply(t, h, ct, s)
	p := planned(t, h, vm, s)
	if n := notice(p, "iommu-group"); n == nil || n.Level != plan.Block {
		t.Errorf("%v", codes(p))
	}
	// The bridge above the card in the same group announces it.
	h = machine(sim.Options{Cards: []sim.CardOptions{card}})
	up := pci.Ancestors(h, bdf)
	link, _ := h.Readlink(pci.Dev(up[len(up)-1]))
	h.Link("/sys/devices/"+strings.TrimPrefix(link, "../../../devices/")+"/iommu_group", "/sys/kernel/iommu_groups/30")
	if p := planned(t, h, vm, s); notice(p, "iommu-group") == nil {
		t.Errorf("%v", codes(p))
	}
	if p := planned(t, h, ct, s); p.Blocked() {
		t.Errorf("%v", codes(p))
	}
}

func TestNotices(t *testing.T) {
	two := func(gib float64) model.SRIOVConfig {
		return split(vf(gib, 4, 16000, "vfio-pci"), vf(4, 4, 16000, "vfio-pci"))
	}
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	screen := sim.B50(3)
	screen.BootVGA = true
	for _, c := range []struct {
		name string
		opt  sim.Options
		want model.SRIOVConfig
		tune func(*sim.Host)
		code string // level and code expected, "" for none
	}{
		{"nothing to say", sim.Options{}, two(8), nil, ""},
		{"too much", sim.Options{}, two(12), nil, "block vram-total"},
		{"exactly all but the reserve", sim.Options{}, split(vf(16176.0/1024, 4, 16000, "vfio-pci")), nil, ""},
		{"no memory", sim.Options{}, two(0), nil, "block vram-zero"},
		{"larger than the window", sim.Options{Cards: []sim.CardOptions{public}}, two(9), nil, "warn window"},
		{"screen on the host", sim.Options{Cards: []sim.CardOptions{screen}}, two(11.5), nil, "warn host-vram"},
		{"room for the screen", sim.Options{Cards: []sim.CardOptions{screen}}, two(8), nil, ""},
		{"10 s cutoffs", sim.Options{}, split(vf(8, 4, 10_000_000, "vfio-pci"), vf(4, 4, 10_000_000, "vfio-pci")), nil, "warn wait"},
		{"endless turn", sim.Options{}, split(vf(8, 0, 16000, "vfio-pci")), nil, "danger endless"},
		{"no cutoff", sim.Options{}, split(vf(8, 4, 0, "vfio-pci")), nil, "danger endless"},
		{"long turns", sim.Options{}, split(vf(8, 4, 16000, "vfio-pci"), vf(4, 200, 16000, "vfio-pci")), nil, "info choppy"},
		{"intel with ats", sim.Options{Intel: true}, two(8), nil, "warn ats-intel"},
		{"intel, containers only", sim.Options{Intel: true}, split(vf(8, 4, 16000, "xe")), nil, ""},
		{"whole card in a VM", sim.Options{VMs: []sim.VM{{ID: 110, Name: "games", Devices: []string{bdf}}}}, two(8), nil, "warn card-in-vm"},
		{"no iommu", sim.Options{}, two(8), func(h *sim.Host) { h.Drop(resolved(h, pci.Dev(bdf, "iommu_group"))) }, "block iommu-off"},
		{"no rebar", sim.Options{}, two(8), func(h *sim.Host) {
			s, _ := host.ReadString(h, pci.Dev(bdf, "resource"))
			l := strings.Split(s, "\n")
			l[2] = "0x0000030001000000 0x0000030010ffffff 0x14220c"
			h.Set(resolved(h, pci.Dev(bdf, "resource")), strings.Join(l, "\n"))
		}, "danger no-rebar"},
		{"unreadable total", sim.Options{}, two(8), func(h *sim.Host) {
			h.Drop("/sys/kernel/debug")
			h.Drop(resolved(h, pci.Dev(bdf, "drm")))
		}, "info vram-estimate"},
		{"reserved for a VM", sim.Options{Cards: []sim.CardOptions{func() sim.CardOptions { c := sim.B50(3); c.Driver = "vfio-pci"; return c }()}}, two(8), nil, "block unsupported"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := machine(c.opt)
			if c.tune != nil {
				c.tune(h)
			}
			p := planned(t, h, c.want, &saver{})
			var want []string
			if c.code != "" {
				want = []string{c.code}
			}
			if got := codes(p); !slices.Equal(got, want) {
				t.Errorf("%v, want %v", got, want)
			}
			for _, n := range p.Notices {
				if n.Title.ES == "" || n.Title.EN == "" || n.Body.ES == "" || n.Body.EN == "" || strings.Contains(n.Body.ES+n.Body.EN+n.Title.ES+n.Fix.EN, "%!") {
					t.Errorf("%+v", n)
				}
			}
			// With this estimate the change works all the same.
			if c.code == "info vram-estimate" {
				if j := run(t, h, p); j.Status != plan.Done {
					t.Error(logs(j))
				}
			}
		})
	}
}

func TestOrphans(t *testing.T) {
	h, s := guestsOn(t, "7.2")
	h.Stop(101)
	p := planned(t, h, split(mixed.VFs[0]), s)
	if n := notice(p, "orphans"); n == nil || !strings.Contains(n.Body.EN, "VM jellyfin") || strings.Contains(n.Body.EN, "win11") {
		t.Errorf("%+v", n)
	}
	p, _ = PlanDisable(h, gpu(h), s.save)
	if n := notice(p, "orphans"); n == nil || !strings.Contains(n.Body.EN, "VM win11 and VM jellyfin") {
		t.Errorf("%+v", n)
	}
}

func TestInvalid(t *testing.T) {
	h := machine(sim.Options{})
	for name, c := range map[string]model.SRIOVConfig{
		"empty": split(), "driver": split(vf(4, 4, 16000, "../xe")), "negative": split(vf(-4, 4, 16000, "xe")),
		"turn": split(vf(4, 100_001, 16000, "xe")), "cutoff": split(vf(4, 4, 100_000_001, "xe")), "huge": split(vf(1e9, 4, 1, "xe")),
	} {
		if _, err := PlanApply(h, gpu(h), c, nil); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := PlanApply(h, &model.GPU{BDF: "../../etc"}, mixed, nil); err == nil {
		t.Error("the address was accepted")
	}
	c, err := normalize(split(model.VFConfig{VRAMMiB: 4095, QuantumMS: 1, TimeoutUS: 1, Label: " a\nb "}))
	if err != nil || c.VFs[0].VRAMMiB != 4096 || c.VFs[0].Driver != "vfio-pci" || c.VFs[0].Label != "ab" {
		t.Errorf("%+v %v", c, err)
	}
}

// Quotas written by hand before creating the VFs, a common recipe, make them
// useless up to 7.0. It is noticed, and applying repairs it.
func TestUselessVFs(t *testing.T) {
	for _, k := range []string{"6.18", "7.0"} {
		h, s := machine(sim.Options{Kernel: k}), &saver{}
		for n := 1; n <= 3; n++ {
			h.WriteAttr(fmt.Sprintf("/sys/kernel/debug/dri/%s/gt0/vf%d/lmem_quota", bdf, n), fmt.Sprint(mixed.VFs[n-1].VRAMMiB*mib))
		}
		h.WriteAttr(pci.Dev(bdf, "sriov_numvfs"), "3")
		if !h.Cards[0].SR.NoResources {
			t.Fatal("the simulated VFs should not work")
		}
		s.card.SRIOV = &mixed
		if !filled(h, &s.card).SRIOV.Broken {
			t.Error("nobody noticed")
		}
		apply(t, h, mixed, s)
		verify(t, h, mixed)
	}
}

func TestDrift(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(*sim.Host)
		want string
	}{
		{"same", func(*sim.Host) {}, ""},
		{"gone", func(h *sim.Host) { h.WriteAttr(pci.Dev(bdf, "sriov_numvfs"), "0") }, "Guardaste un reparto en 3 particiones y ahora mismo hay 0."},
		{"vram", func(h *sim.Host) { h.Cards[0].SR.VRAM[1] = 512 * mib }, "La partición 1 tiene 512 MiB de VRAM y guardaste 8 GiB."},
		{"turn", func(h *sim.Host) { h.Cards[0].SR.EQ[0], h.Cards[0].SR.MediaEQ[0] = 0, 0 }, "El host tiene turno sin límite y tope de 16 ms y guardaste turno de 4 ms y tope de 16 ms."},
		{"driver", func(h *sim.Host) { h.WriteAttr(pci.Dev("0000:03:00.2", "driver/unbind"), "0000:03:00.2") }, "La partición 2 está sin asignar y la guardaste reservada para una VM."},
		{"taken by a VM", func(h *sim.Host) {
			e := plan.NewExec(context.Background(), h, nil)
			pci.Bind(e, "0000:03:00.3", "vfio-pci")
			h.Start(103)
		}, ""},
	} {
		h, s := machine(sim.Options{VMs: []sim.VM{{ID: 103, Name: "x", Devices: []string{"0000:03:00.3"}}}}), &saver{}
		apply(t, h, mixed, s)
		c.do(h)
		var got []string
		for _, d := range filled(h, &s.card).SRIOV.Drift {
			got = append(got, d.ES)
		}
		if strings.Join(got, "|") != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
		s.card.Staged, s.card.Mode = host.BootID(h), model.ModeSRIOV
		if g := filled(h, &s.card); !g.SRIOV.Staged || len(g.SRIOV.Drift) > 0 {
			t.Errorf("%s: complains about a split that waits for the restart: %v", c.name, g.SRIOV.Drift)
		}
		s.card.Mode = model.ModeVFIO
		if g := filled(h, &s.card); g.SRIOV.Staged || len(g.SRIOV.Drift) > 0 {
			t.Errorf("%s: with another mode it is not created, and it was never in force: %v", c.name, g.SRIOV.Drift)
		}
		s.card.Staged = "another boot"
		s.card.Mode = model.ModeXe
		if d := filled(h, &s.card).SRIOV.Drift; c.name == "gone" && len(d) != 0 {
			t.Errorf("complains about a card that is whole by choice: %v", d)
		}
	}
}

// What has to be known before a split is created with nobody watching.
func TestForesee(t *testing.T) {
	small := func(h *sim.Host) {
		s, _ := host.ReadString(h, pci.Dev(bdf, "resource"))
		l := strings.Split(s, "\n")
		l[2] = "0x0000030001000000 0x0000030010ffffff 0x14220c"
		h.Set(resolved(h, pci.Dev(bdf, "resource")), strings.Join(l, "\n"))
	}
	say := func(ns []plan.Notice) string {
		var out []string
		for _, n := range ns {
			out = append(out, string(n.Level)+" "+n.Code)
		}
		return strings.Join(out, ", ")
	}
	h := machine(sim.Options{VMs: []sim.VM{{ID: 103, Name: "x", Devices: []string{"0000:03:00.3"}}}})
	if got := say(Foresee(h, bdf, mixed)); got != "" {
		t.Errorf("%s", got)
	}
	apply(t, h, mixed, &saver{})
	h.Start(103) // it will be off by then, and it is told elsewhere
	fewer := mixed
	fewer.VFs = fewer.VFs[:1]
	if got := say(Foresee(h, bdf, fewer)); got != "" {
		t.Errorf("%s", got)
	}
	h = machine(sim.Options{})
	small(h)
	if got := say(Foresee(h, bdf, mixed)); got != "danger no-rebar" {
		t.Errorf("%s", got)
	}
	h.Drop(pci.Dev(bdf, "iommu_group"))
	if got := say(Foresee(h, bdf, mixed)); got != "block iommu-off, danger no-rebar" {
		t.Errorf("%s", got)
	}
}

func TestSizes(t *testing.T) {
	for want, vram := range map[string][]int64{"0": {}, "1 de 8 GiB": {8192}, "24 de 640 MiB": slices.Repeat([]int64{640}, 24), "3: 8 GiB, 2 GiB y 1,5 GiB": {8192, 2048, 1536}, "3: 8,75 GiB, 11,8 GiB y 15,2 GiB": {8960, 12032, 15616}, "2": {0, 0}} {
		var c model.SRIOVConfig
		for _, v := range vram {
			c.VFs = append(c.VFs, model.VFConfig{VRAMMiB: v})
		}
		if got := Sizes(c); got.ES != want || got.EN == "" {
			t.Errorf("%+v, want %q", got, want)
		}
	}
}

// A split that Cefiro noted down says nothing about the drivers until it is applied, or
// until Cefiro makes the VFs itself.
func TestNoted(t *testing.T) {
	h, s := machine(sim.Options{}), &saver{}
	apply(t, h, mixed, s)
	s.card.SRIOV = Noted(mixed)
	if err := pci.Bind(plan.NewExec(context.Background(), h, nil), "0000:03:00.2", "none"); err != nil {
		t.Fatal(err)
	}
	drift := func() int { return len(filled(h, &s.card).SRIOV.Drift) }
	if n := drift(); n != 0 {
		t.Errorf("%d differences", n)
	}
	h.Cards[0].SR.VRAM[1] = 512 * mib
	if n := drift(); n != 1 {
		t.Errorf("%d differences and one is the VRAM", n)
	}
	s.card.Mode = model.ModeSRIOV
	if n := drift(); n != 2 {
		t.Errorf("%d differences: Cefiro makes these VFs", n)
	}
	s.card.Mode = ""

	// Nobody else sees the mark, and the boot service does not mind it.
	want := filled(h, &s.card).SRIOV.Desired
	if !slices.Equal(want.VFs, mixed.VFs) || !Same(*s.card.SRIOV, mixed) {
		t.Errorf("%+v", want)
	}
	if err := Provision(plan.NewExec(context.Background(), h, nil), gpu(h), *s.card.SRIOV); err != nil {
		t.Fatal(err)
	}
	verify(t, h, mixed)

	// The person applies it.
	apply(t, h, *want, s)
	if err := pci.Bind(plan.NewExec(context.Background(), h, nil), "0000:03:00.2", "none"); err != nil {
		t.Fatal(err)
	}
	if n := drift(); n != 1 {
		t.Errorf("%d differences after applying it", n)
	}
}

// Scripts often set the turns of one GT only. What cannot be told apart must not
// pass for "no limit", and applying anything leaves both GTs the same.
func TestTurnsDiffer(t *testing.T) {
	for _, c := range []struct {
		kernel string
		both   bool // the script wrote both GTs
		locked bool // Secure Boot: not even the first one can be read
	}{{"6.18", false, false}, {"7.0", false, false}, {"7.0", true, false}, {"7.0", false, true}} {
		h, s := machine(sim.Options{Kernel: c.kernel}), &saver{}
		apply(t, h, split(vf(4, 4, 16000, "vfio-pci"), vf(4, 4, 16000, "vfio-pci")), s)
		sr := &h.Cards[0].SR
		for fn := range 3 {
			sr.EQ[fn], sr.PT[fn] = 20, 40000
			if c.both {
				sr.MediaEQ[fn], sr.MediaPT[fn] = 20, 40000
			}
		}
		if c.locked {
			h.Set("/sys/kernel/security/lockdown", "none [integrity] confidentiality\n")
			h.Drop("/sys/kernel/debug")
		}
		g := filled(h, nil)
		eq, pt := 20, 40000
		if c.locked {
			eq, pt = 16, 16000
		}
		if g.SRIOV.TurnsDiffer == c.both || g.SRIOV.PFQuantumMS != eq || g.SRIOV.PFTimeoutUS != pt || g.VFs[0].QuantumMS != eq || g.VFs[1].TimeoutUS != pt {
			t.Errorf("%+v: %+v %+v", c, g.SRIOV, g.VFs[0])
		}
		if c.locked {
			continue // and then the VRAM cannot be read either
		}
		now := Current(g)
		if now == nil {
			t.Fatalf("%+v: no split", c)
		}
		if n := TurnsText(*now); n.ES != "El host: turno de 20 ms y tope de 40 ms. Particiones 1 y 2: turno de 20 ms y tope de 40 ms." || !strings.Contains(n.EN, "Partitions 1 and 2: 20 ms turn and 40 ms cutoff.") {
			t.Errorf("%+v", n)
		}
		p := planned(t, h, *now, s)
		if (notice(p, "turns-differ") == nil) != c.both {
			t.Errorf("%+v: %v", c, codes(p))
		}
		if j := run(t, h, p); j.Status != plan.Done {
			t.Fatal(logs(j))
		}
		verify(t, h, *now)
	}
}

func TestProvision(t *testing.T) {
	for _, k := range kernels {
		h := machine(sim.Options{Kernel: k, VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.1"}}}})
		var log []string
		e := plan.NewExec(t.Context(), h, func(_, l string) { log = append(log, l) })
		if err := Provision(e, gpu(h), mixed); err != nil {
			t.Fatalf("%s: %v\n%s", k, err, strings.Join(log, "\n"))
		}
		verify(t, h, mixed)
		h.Changes()
		h.Start(101)
		if err := Provision(e, gpu(h), mixed); err != nil || len(h.Changes()) != 0 {
			t.Errorf("%s: %v", k, err)
		}
		if err := Provision(e, gpu(h), split(vf(1, 4, 16000, "xe"))); err == nil || len(h.Changes()) != 0 || !strings.Contains(err.Error(), "win11") {
			t.Errorf("%s: %v", k, err)
		}
		h.Stop(101)
		h.OnWrite = func(p, v string) error {
			if strings.HasSuffix(p, "sriov_numvfs") && v == "1" {
				return syscall.ENOMEM
			}
			return nil
		}
		if err := Provision(e, gpu(h), split(vf(1, 4, 16000, "xe"))); err == nil || !strings.Contains(i18n.FromError(err).ES, "BIOS") {
			t.Errorf("%s: %v", k, err)
		}
		clean(t, h)
	}
}

// The host may shut down, or the person cancel, at any moment.
func TestCancelled(t *testing.T) {
	h := machine(sim.Options{})
	ctx, cancel := context.WithCancel(t.Context())
	h.OnWrite = func(p, v string) error {
		if strings.HasSuffix(p, "sriov_numvfs") && v == "3" {
			cancel()
		}
		return nil
	}
	if err := Provision(plan.NewExec(ctx, h, nil), gpu(h), mixed); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	clean(t, h)

	h, s := guestsOn(t, "7.2")
	want := edit(mixed, func(c *model.SRIOVConfig) { c.VFs[2].VRAMMiB, c.VFs[1].QuantumMS = 1024, 9 })
	ctx, cancel = context.WithCancel(t.Context())
	h.OnWrite = func(p, v string) error {
		if strings.HasSuffix(p, "vf3/profile/vram_quota") {
			cancel()
		}
		return nil
	}
	if err := Provision(plan.NewExec(ctx, h, nil), gpu(h), want); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	verify(t, h, *s.card.SRIOV)
}

func TestProvisionWaitsForDriver(t *testing.T) {
	h := machine(sim.Options{})
	g := gpu(h)
	h.WriteAttr(pci.Dev(bdf, "driver/unbind"), bdf)
	go func() {
		time.Sleep(50 * time.Millisecond)
		h.WriteAttr("/sys/bus/pci/drivers/xe/bind", bdf)
	}()
	if err := Provision(plan.NewExec(t.Context(), h, nil), g, mixed); err != nil {
		t.Fatal(err)
	}
	verify(t, h, mixed)

	defer func(d time.Duration) { readyWait = d }(readyWait)
	readyWait = 0
	h = machine(sim.Options{})
	h.WriteAttr(pci.Dev(bdf, "driver/unbind"), bdf)
	if err := Provision(plan.NewExec(t.Context(), h, nil), g, mixed); err == nil || !strings.Contains(err.Error(), "No driver") {
		t.Errorf("%v", err)
	}
}

func TestFillUnsupported(t *testing.T) {
	card := func(f func(*sim.CardOptions)) sim.Options {
		c := sim.B50(3)
		f(&c)
		return sim.Options{Cards: []sim.CardOptions{c}}
	}
	for _, c := range []struct {
		opt  sim.Options
		do   func(*sim.Host)
		want string
	}{
		{card(func(c *sim.CardOptions) { c.Driver = "vfio-pci" }), nil, "reserved for one VM"},
		{card(func(c *sim.CardOptions) { c.Driver = "none" }), nil, "No driver"},
		{card(func(c *sim.CardOptions) { c.FWData.VFs = 0 }), nil, "FWDATA"},
		{sim.Options{}, func(h *sim.Host) { h.Set(resolved(h, pci.Dev(bdf, "sriov_totalvfs")), "0\n") }, "max_vfs"},
		{sim.Options{}, func(h *sim.Host) { h.Set(resolved(h, pci.Dev(bdf, "survivability_mode")), "Boot\n") }, "recovery"},
		{sim.Options{}, func(h *sim.Host) {
			h.Set(resolved(h, pci.Dev(bdf, "resource")), strings.Repeat("0x0 0x0 0x0\n", 17))
		}, "address space"},
	} {
		h := machine(c.opt)
		if c.do != nil {
			c.do(h)
		}
		g := filled(h, &config.Card{SRIOV: &mixed})
		if g.SRIOV.Supported || !strings.Contains(g.SRIOV.Reason.EN, c.want) || g.SRIOV.UsableVRAM == 0 || len(g.SRIOV.Drift) != 0 {
			t.Errorf("%s: %+v", c.want, g.SRIOV)
		}
		b, _ := json.Marshal(g)
		if strings.Contains(string(b), ":null") {
			t.Errorf("%s", strings.ReplaceAll(string(b), `"desired":null`, ""))
		}
	}
	h := machine(sim.Options{})
	if g := filled(h, nil); g.SRIOV.Desired != nil || g.SRIOV.Drift == nil || g.SRIOV.BarFor == nil {
		t.Errorf("%+v", g.SRIOV)
	}
}

func TestWindows(t *testing.T) {
	const gib = 1024
	for _, c := range []struct {
		name  string
		info  sim.CardOptions
		want  map[int]int64 // MiB by number of VFs
		total int
	}{
		{"golden", sim.B50(3), map[int]int64{1: 16 * gib, 3: 16 * gib, 4: 8 * gib, 6: 8 * gib, 7: 4 * gib, 12: 4 * gib, 13: 2 * gib, 24: 2 * gib}, 24},
		{"public", func() sim.CardOptions { c := sim.B50(3); c.FWData = sim.Public41B50; return c }(), map[int]int64{1: 16 * gib, 2: 8 * gib}, 2},
		{"203.31", func() sim.CardOptions { c := sim.B50(3); c.FWData = sim.Old31B50; return c }(), map[int]int64{2: 8 * gib, 3: 8 * gib, 4: 4 * gib, 6: 4 * gib, 7: 2 * gib, 12: 2 * gib}, 12},
		{"b65", sim.B65(3), map[int]int64{1: 32 * gib, 2: 16 * gib, 3: 16 * gib, 4: 8 * gib, 7: 8 * gib}, 7},
		{"b65-super", sim.B65Super(3), map[int]int64{1: 32 * gib, 2: 16 * gib, 3: 16 * gib, 4: 8 * gib, 7: 8 * gib}, 7},
	} {
		g := filled(machine(sim.Options{Cards: []sim.CardOptions{c.info}}), nil)
		if len(g.SRIOV.BarFor) != c.total {
			t.Errorf("%s: %v", c.name, g.SRIOV.BarFor)
			continue
		}
		for n, w := range c.want {
			if got := g.SRIOV.BarFor[n-1] / mib; got != w {
				t.Errorf("%s with %d VFs: %d MiB, want %d", c.name, n, got, w)
			}
		}
	}
	// The capability, when there is one, has the last word.
	b := make(pci.Config, 4096)
	binary.LittleEndian.PutUint32(b[0x100:], 0x24|1<<16)
	binary.LittleEndian.PutUint32(b[0x104:], 1<<4)
	binary.LittleEndian.PutUint32(b[0x108:], 0|2<<5)
	binary.LittleEndian.PutUint32(b[0x10c:], 0x7f00<<4) // 256 MiB to 16 GiB
	binary.LittleEndian.PutUint32(b[0x110:], 2|2<<5)
	if got := vfBarSizes(b); got != 0x7f00 {
		t.Errorf("%#x", got)
	}
}

func TestPresets(t *testing.T) {
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	noIOMMU := func(h *sim.Host) { h.Drop(resolved(h, pci.Dev(bdf, "iommu_group"))) }
	for _, c := range []struct {
		name   string
		card   sim.CardOptions
		do     func(*sim.Host)
		ids    string
		driver string
	}{
		{"golden", sim.B50(3), nil, "whole desktop-service shared-1 shared-2 large-small equal-2 equal-3 equal-4 office many", "vfio-pci"},
		{"public", public, nil, "whole desktop-service shared-1 shared-2 equal-2", "vfio-pci"},
		// With three, its windows would leave the large one like the small ones.
		{"gunnir", sim.GunnirB50(3), nil, "whole desktop-service shared-1 shared-2 equal-2 equal-3 equal-4", "vfio-pci"},
		{"b60", sim.B60(3), nil, "whole desktop-service shared-1 shared-2 large-small equal-2 equal-3 equal-4 office", "vfio-pci"},
		{"b65", sim.B65(3), nil, "whole desktop-service shared-1 shared-2 large-small equal-2 equal-3 equal-4 office", "vfio-pci"},
		{"b65-super", sim.B65Super(3), nil, "whole desktop-service shared-1 shared-2 large-small equal-2 equal-3 equal-4 office", "vfio-pci"},
		{"no iommu", public, noIOMMU, "whole desktop-service shared-1 shared-2 equal-2", "xe"},
	} {
		h := machine(sim.Options{Cards: []sim.CardOptions{c.card}})
		if c.do != nil {
			c.do(h)
		}
		var ids []string
		for _, p := range Presets(h, filled(h, nil)) {
			ids = append(ids, p.ID)
			if p.Title.EN == "" || p.Body.ES == "" || p.Config.VFs[0].Driver != c.driver {
				t.Errorf("%+v", p)
			}
			// A preset must not raise a single warning, and must work.
			pl := planned(t, h, p.Config, &saver{})
			if len(pl.Notices) != 0 {
				t.Errorf("%s, %s: %v %+v", c.name, p.ID, codes(pl), p.Config)
				continue
			}
			if j := run(t, h, pl); j.Status != plan.Done {
				t.Errorf("%s, %s: %s", c.name, p.ID, logs(j))
			}
			verify(t, h, p.Config)
		}
		if got := strings.Join(ids, " "); got != c.ids {
			t.Errorf("%s: %s", c.name, got)
		}
	}
	if p := Presets(machine(sim.Options{Cards: []sim.CardOptions{sim.B50(1)}}), &model.GPU{}); p == nil || len(p) != 0 {
		t.Errorf("%#v", p)
	}
}

// When the windows keep the parts small, the memory left with the host is explained.
func TestPresetsSayWhatTheWindowsLeaveOut(t *testing.T) {
	const why = "Con 3 particiones, esta tarjeta solo deja ver 4 GiB de cada una a la vez, así que no se les da más y el resto se queda en el host."
	said := func(p Preset) bool { return strings.Contains(p.Body.ES, "esta tarjeta solo deja ver") }
	h := machine(sim.Options{Cards: []sim.CardOptions{sim.GunnirB50(3)}})
	for _, p := range Presets(h, filled(h, nil)) {
		if said(p) != (p.ID == "equal-3") || said(p) && (!strings.HasSuffix(p.Body.ES, "es fija. "+why) || !strings.Contains(p.Body.EN, "only lets 4 GiB")) {
			t.Errorf("%s: %+v", p.ID, p.Body)
		}
	}
	// Also in the split that the VMs wait for.
	h = machine(sim.Options{Cards: []sim.CardOptions{sim.GunnirB50(3)}, VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{"0000:03:00.3"}}}})
	if p := Presets(h, filled(h, nil))[0]; p.ID != "expected" || !said(p) {
		t.Errorf("%+v", p)
	}
	for _, c := range []sim.CardOptions{sim.B50(3), sim.B60(3)} {
		h := machine(sim.Options{Cards: []sim.CardOptions{c}})
		for _, p := range Presets(h, filled(h, nil)) {
			if said(p) {
				t.Errorf("%s: %+v", p.ID, p.Body)
			}
		}
	}
	g := &model.GPU{SRIOV: model.SRIOVState{UsableVRAM: 24 * 1024 * mib, BarFor: []int64{16 * 1024 * mib}}}
	if b := capped(&model.GPU{SRIOV: model.SRIOVState{UsableVRAM: 24 * 1024 * mib, BarFor: []int64{0}}}, i18n.Same("x"), []int64{8192}); b.ES != "x" {
		t.Errorf("a window that is not known: %+v", b)
	}
	if b := capped(g, i18n.T("Para una", "For one"), []int64{16 * 1024}); b.ES != "Para una. Con una sola partición, esta tarjeta solo deja ver 16 GiB a la vez, así que no se le da más y el resto se queda en el host." {
		t.Errorf("%+v", b)
	}
}

// Nor do they speak then of halves, nor of nearly all the memory.
func TestPresetsWithSmallWindows(t *testing.T) {
	shares := []string{"casi toda", "la mitad", "Un tercio", "mayor parte", "lo que queda", "nearly all", "half of", "A third", "most of", "what is left"}
	for _, bar := range []int64{1024, 16384} {
		card := sim.B60(3)
		card.FWData = fwimage.Info{Component: model.FWData, Major: 203, Minor: 1, Format: 2, ArbSVN: 1, VFs: 7, VFBarMiB: bar, Devices: card.FWData.Devices}
		h := machine(sim.Options{Cards: []sim.CardOptions{card}})
		g := filled(h, nil)
		less := bar == 1024
		told := 0
		for _, p := range Presets(h, g) {
			for _, s := range shares {
				if strings.Contains(p.Body.ES+p.Body.EN, s) {
					told++
					if less {
						t.Errorf("%s: %+v", p.ID, p.Body)
					}
				}
			}
		}
		if !less && told == 0 {
			t.Error("with room, the examples say how much each one gets")
		}
	}
}

func TestTurns(t *testing.T) {
	c := split(vf(1, 12, 16000, "vfio-pci"), vf(1, 4, 10_000_000, "vfio-pci"))
	if n, w := Waits(c, 1); n != 8*time.Millisecond || w != 10*time.Second+24*time.Millisecond {
		t.Errorf("%s %s", n, w)
	}
	if s := Share(c, 1); s != 0.6 {
		t.Errorf("%f", s)
	}
	c.VFs[1].TimeoutUS = 0
	if n, w := Waits(c, 1); n != 8*time.Millisecond || w != -1 {
		t.Errorf("%s %s", n, w)
	}
	c.VFs[1].QuantumMS = 0
	if n, w := Waits(c, 1); n != -1 || w != -1 || Share(c, 1) != 0 {
		t.Errorf("%s %s", n, w)
	}
}

// The split that the VMs are set up for comes first, with each partition in its place.
func TestAwaited(t *testing.T) {
	vm := func(id int, name string, devices ...string) sim.VM {
		return sim.VM{ID: id, Name: name, Devices: devices}
	}
	for _, c := range []struct {
		name  string
		vms   []sim.VM
		saved *model.SRIOVConfig
		want  string // names, "-" for no such preset
	}{
		{"nobody", nil, nil, "-"},
		{"one", []sim.VM{vm(101, "win11", "0000:03:00.1")}, nil, "win11"},
		{"out of order, with a gap", []sim.VM{vm(101, "win11", "0000:03:00.3"), vm(102, "jellyfin", "0000:03:00.1")}, nil, "jellyfin,,win11"},
		{"the whole card", []sim.VM{vm(101, "win11", "0000:03:00.0")}, nil, "-"},
		{"beyond the firmware", []sim.VM{vm(101, "win11", "0000:03:04.7")}, nil, "-"},
		{"the saved one", []sim.VM{vm(101, "win11", "0000:03:00.1")}, &mixed, "saved"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := machine(sim.Options{VMs: c.vms})
			g := filled(h, &config.Card{SRIOV: c.saved})
			p := Presets(h, g)[0]
			got := "-"
			if p.ID == "expected" {
				var names []string
				for _, v := range p.Config.VFs {
					names = append(names, v.Label)
				}
				got = strings.Join(names, ",")
			}
			if c.want == "saved" {
				if p.ID != "expected" || len(p.Config.VFs) != len(c.saved.VFs) || p.Config.VFs[0].VRAMMiB != c.saved.VFs[0].VRAMMiB {
					t.Errorf("%+v", p)
				}
			} else if got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
			if pl := planned(t, h, p.Config, &saver{}); pl.Blocked() {
				t.Errorf("%v", codes(pl))
			}
		})
	}
	// Once they are there, there is nothing to wait for.
	h, _ := guestsOn(t, "")
	if p := Presets(h, filled(h, nil))[0]; p.ID == "expected" {
		t.Errorf("%+v", p)
	}
}
