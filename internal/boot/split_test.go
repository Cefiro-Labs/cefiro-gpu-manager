package boot

import (
	"context"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/sriov"
)

// demo is the machine with a card split in three and in use.
func demo(t *testing.T) *rig {
	r := newRig(t, sim.Options{})
	r.h = sim.Demo(model.Proxmox)
	r.eng = plan.NewEngine(r.h, "", nil)
	r.store.Host = Copy(r.h, r.self)
	return r
}

// split1 is the first card with everything that the server knows about it.
func (r *rig) split1() *model.GPU {
	gpus := pci.Discover(r.h)
	guests.Fill(r.h, gpus)
	sriov.Fill(r.h, gpus[0], r.store.Card(gpus[0]))
	return gpus[0]
}

func (r *rig) splitting(c Choice) *plan.Plan {
	r.Helper()
	r.follow()
	c.Mode = model.ModeSRIOV
	p, err := PlanMode(context.Background(), r.h, r.info(), r.split1(), c, r.self, r.store)
	if err != nil {
		r.Fatal(err)
	}
	r.checkText(p)
	return p
}

func row(p *plan.Plan, label string) *plan.Change {
	for i, c := range p.Changes {
		if c.Label.ES == label {
			return &p.Changes[i]
		}
	}
	return nil
}

func one() *model.SRIOVConfig {
	return &model.SRIOVConfig{VFs: []model.VFConfig{{VRAMMiB: 15616, QuantumMS: 16, TimeoutUS: 16000, Driver: "vfio-pci"}}, HostQuantumMS: 16, HostTimeoutUS: 16000}
}

const atBoot = "Particiones al arrancar"

// Another split instead of the one there is: what goes away, and who misses it.
func TestAnotherSplit(t *testing.T) {
	r := demo(t)
	p := r.splitting(Choice{Split: one()})
	if c := row(p, atBoot); c == nil || c.Before.ES != "Ninguna" || c.After.ES != "1 de 15,2 GiB" || c.Effect != plan.Gain || !strings.Contains(c.Note.ES, "has elegido") {
		t.Errorf("%+v", c)
	}
	if c := row(p, "Particiones"); c == nil || c.Effect != plan.Loss || c.After.ES != "1" || !strings.Contains(c.Note.ES, "la VM jellyfin y la VM ollama") || strings.Contains(c.Note.ES, "win11") {
		t.Errorf("%+v", c)
	}
	if n := notice(p, "replaces"); n == nil || !n.Ack || !strings.Contains(n.Title.ES, "tienes ahora") || !strings.Contains(n.Body.ES, "4 GiB") {
		t.Errorf("%+v", n)
	}

	// The three are repeated at every boot by now, with their names.
	r.must(r.splitting(Choice{}))
	if err := r.store.UpdateCard(r.split1(), func(k *config.Card) { k.SRIOV.VFs[0].Label, k.SRIOV.VFs[1].Label = "escritorio", "vídeo" }); err != nil {
		t.Fatal(err)
	}
	p = r.splitting(Choice{Split: one()})
	if c := row(p, atBoot); c.Before.ES != "3: 4 GiB, 2 GiB y 8 GiB" || c.After.ES != "1 de 15,2 GiB" || c.Effect != plan.Loss {
		t.Errorf("%+v", c)
	}
	if c := row(p, "Particiones"); c == nil || !strings.Contains(c.Note.EN, "VM jellyfin and VM ollama") {
		t.Errorf("%+v", c)
	}
	if n := notice(p, "replaces"); n == nil || !strings.Contains(n.Title.ES, "guardado") {
		t.Errorf("%+v", n)
	}
	if len(p.AfterDo) != 1 || p.After != plan.NextBoot || !strings.Contains(p.AfterDo[0].Body.ES, "Hasta entonces sigue el de ahora") {
		t.Errorf("%s %+v", p.After, p.AfterDo)
	}
	r.must(p)

	// Until the restart nobody expects to see it.
	if k := r.store.Card(r.split1()); len(k.SRIOV.VFs) != 1 || k.SRIOV.VFs[0].Label != "escritorio" {
		t.Errorf("%+v", k.SRIOV)
	}
	if g := r.split1(); !g.SRIOV.Staged || len(g.SRIOV.Drift) > 0 {
		t.Errorf("staged %t, %v", g.SRIOV.Staged, g.SRIOV.Drift)
	}
	if again := r.splitting(Choice{Split: one()}); len(again.Steps) > 0 || notice(again, "replaces") != nil || row(again, atBoot).Effect != plan.Keep {
		t.Errorf("%+v", again)
	}
	r.h.PowerVMs(false)
	r.h.Reboot(false) // and the simulated service does not run by itself
	if g := r.split1(); g.SRIOV.Staged || len(g.SRIOV.Drift) == 0 {
		t.Errorf("after the restart: staged %t, %v", g.SRIOV.Staged, g.SRIOV.Drift)
	}
}

// The same split again is no change, and does not ask for a restart.
func TestSameSplitAgain(t *testing.T) {
	r := demo(t)
	r.must(r.splitting(Choice{}))
	saved := r.store.Card(r.split1())
	if saved.Staged != "" {
		t.Error("it is already like this")
	}
	p := r.splitting(Choice{Split: saved.SRIOV})
	if c := row(p, atBoot); c.Effect != plan.Keep || len(p.AfterDo) > 0 || len(p.Steps) > 0 || notice(p, "replaces") != nil {
		t.Errorf("%+v", p)
	}
}

// What the Partitions page would say about a split is said here too, because at boot
// there is nobody to read it.
func TestSplitForeseen(t *testing.T) {
	codesOf := func(p *plan.Plan) string { return strings.Join(codes(p), " ") }
	shared := sim.B50(3)
	shared.SharedGroup = true
	t.Run("the board isolates nothing", func(t *testing.T) {
		r := newRig(t, sim.Options{Cards: []sim.CardOptions{shared}}, func(h *sim.Host) {
			up := pci.Ancestors(h, bdf(3)) // the bridge above goes with the card
			h.Link("/sys/bus/pci/devices/"+up[len(up)-1]+"/iommu_group", "/sys/kernel/iommu_groups/30")
		})
		if p := r.splitting(Choice{Split: two()}); !p.Blocked() || notice(p, "iommu-group") == nil {
			t.Error(codesOf(p))
		}
	})
	t.Run("more memory than window", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		c := two()
		c.VFs[0].VRAMMiB, c.VFs[0].TimeoutUS = 12288, 0
		c.VFs[1].VRAMMiB = 2048
		p := r.splitting(Choice{Split: c})
		if n := notice(p, "endless"); n == nil || !n.Ack || p.Blocked() {
			t.Error(codesOf(p))
		}
		r.must(p)
	})
	t.Run("too much memory", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		c := two()
		c.VFs[0].VRAMMiB = 12288
		if p := r.splitting(Choice{Split: c}); !p.Blocked() || notice(p, "vram-total") == nil {
			t.Error(codesOf(p))
		}
	})
	t.Run("nothing to say", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		if p := r.splitting(Choice{Split: two()}); len(p.Notices) > 0 {
			t.Error(codesOf(p))
		}
	})
	t.Run("what is there already", func(t *testing.T) {
		r := demo(t)
		if p := r.splitting(Choice{}); !slices.Equal(codes(p), []string{"adopted"}) {
			t.Error(codesOf(p))
		}
	})
}

// With the IOMMU off the partitions can only be for the host, unless the same plan
// turns it on.
func TestSplitWithoutIOMMU(t *testing.T) {
	off := func(h *sim.Host) {
		h.Drop("/sys/kernel/iommu_groups")
		h.Drop(pci.Dev(bdf(3), "iommu_group"))
	}
	forHost := two()
	forHost.VFs[0].Driver, forHost.VFs[1].Driver = "xe", "xe"
	for _, x := range []struct {
		name   string
		intel  bool
		params map[string]bool
		code   string
		driver string
		fix    string
	}{
		{"AMD", false, nil, "iommu-host", "xe", "SVM"},
		{"Intel, and the plan turns it on", true, map[string]bool{"intel_iommu=on": true}, "iommu-bios", "vfio-pci", "BIOS"},
		{"Intel, left off", true, map[string]bool{"intel_iommu=on": false}, "iommu-host", "xe", "intel_iommu=on"},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newRig(t, sim.Options{Intel: x.intel}, off)
			if p := r.profile(model.ModeSRIOV, Seen{}); !p.NeedsSplit || !strings.Contains(p.Why.ES, "ninguna VM puede recibir una partición") || p.Fix.Empty() || p.Blocked {
				t.Errorf("%+v", p)
			}
			p := r.splitting(Choice{Split: forHost, Params: x.params})
			if n := notice(p, x.code); n == nil || !n.Ack || !strings.Contains(n.Fix.ES, x.fix) || p.Blocked() || notice(p, "iommu-off") != nil {
				t.Fatalf("%+v", p.Notices)
			}
			r.must(p)
			for _, v := range r.store.Card(r.split1()).SRIOV.VFs {
				if v.Driver != x.driver {
					t.Errorf("saved for %s", v.Driver)
				}
			}
			if forHost.VFs[0].Driver != "xe" {
				t.Error("the split of the caller was changed")
			}
		})
	}
	// One meant for VMs, saved while the IOMMU was on, would fail at every boot.
	r := newRig(t, sim.Options{}, off)
	if err := r.store.UpdateCard(r.split1(), func(k *config.Card) { k.SRIOV = two() }); err != nil {
		t.Fatal(err)
	}
	if p := r.splitting(Choice{}); !p.Blocked() || notice(p, "iommu-off") == nil {
		t.Errorf("%+v", p.Notices)
	}
}

func TestNoteOfTheSplit(t *testing.T) {
	r := newRig(t, sim.Options{})
	r.must(r.splitting(Choice{Split: two()}))
	if k := r.store.Card(r.split1()); k.Staged == "" || !r.split1().SRIOV.Staged {
		t.Fatalf("%+v", k)
	}
	g := r.split1()
	p, err := sriov.PlanApply(r.h, g, *two(), r.store.Saver(g))
	if err != nil {
		t.Fatal(err)
	}
	if j := r.eng.Job(submit(r, p)); j.Status != plan.Done || r.store.Card(g).Staged != "" {
		t.Errorf("once applied there is nothing to wait for: %s %+v", j.Status, r.store.Card(g))
	}
	r.must(r.splitting(Choice{Split: one()}))
	r.must(r.mode(model.ModeXe)) // changing one's mind before the restart
	if g := r.split1(); g.SRIOV.Staged || !g.SRIOV.Unused || len(g.SRIOV.Drift) > 0 {
		t.Errorf("%+v", g.SRIOV)
	}
	r.must(r.splitting(Choice{}))
	if g := r.split1(); !g.SRIOV.Staged {
		t.Errorf("and back: %+v", g.SRIOV)
	}
}

// Two plans in a row before the restart: what the first one asked for still counts.
func TestIOMMUAlreadyAskedFor(t *testing.T) {
	r := newRig(t, sim.Options{Intel: true}, func(h *sim.Host) {
		h.Drop("/sys/kernel/iommu_groups")
		h.Drop(pci.Dev(bdf(3), "iommu_group"))
	})
	forHost := func(c *model.SRIOVConfig) *model.SRIOVConfig {
		for i := range c.VFs {
			c.VFs[i].Driver = "xe" // as the ready-made ones come without an IOMMU
		}
		return c
	}
	r.must(r.splitting(Choice{Split: forHost(two()), Params: map[string]bool{"intel_iommu=on": true}}))
	p := r.splitting(Choice{Split: forHost(one())})
	if notice(p, "iommu-host") != nil || notice(p, "iommu-bios") == nil || p.Blocked() {
		t.Errorf("%v", codes(p))
	}
	r.must(p)
	if d := r.store.Card(r.split1()).SRIOV.VFs[0].Driver; d != "vfio-pci" {
		t.Errorf("saved for %s", d)
	}
	if p := r.splitting(Choice{}); p.Blocked() {
		t.Errorf("the same again: %v", codes(p))
	}
	if p := r.mode(model.ModeVFIO); p.Blocked() || notice(p, "iommu-bios") == nil {
		t.Errorf("whole: %v", codes(p))
	}
	if p := r.choice(Choice{Mode: model.ModeVFIO, Params: map[string]bool{"intel_iommu=on": false}}); !p.Blocked() {
		t.Errorf("taken out again: %v", codes(p))
	}
}

// A VM takes the partition that was for the host: the split is still the one there is.
func TestPartitionTakenByAVM(t *testing.T) {
	r := newRig(t, sim.Options{VMs: []sim.VM{{ID: 103, Name: "x", Devices: []string{"0000:03:00.1"}}}})
	c := two()
	c.VFs[0].Driver, c.VFs[1].Driver = "xe", "xe"
	g := r.split1()
	p, err := sriov.PlanApply(r.h, g, *c, r.store.Saver(g))
	if err != nil {
		t.Fatal(err)
	}
	if j := r.eng.Job(submit(r, p)); j.Status != plan.Done {
		t.Fatal(log(j))
	}
	r.must(r.splitting(Choice{}))
	pci.Bind(plan.NewExec(context.Background(), r.h, nil), "0000:03:00.1", "vfio-pci")
	r.h.Start(103)
	if p := r.splitting(Choice{}); len(p.Steps) > 0 || len(p.AfterDo) > 0 {
		t.Errorf("%v %+v", codes(p), p.AfterDo)
	}
}

// submit carries out a plan that does touch the card.
func submit(r *rig, p *plan.Plan) string {
	r.Helper()
	p = r.eng.Submit(p)
	var acks []string
	for _, n := range p.Notices {
		if n.Ack {
			acks = append(acks, n.Code)
		}
	}
	j, err := r.eng.Apply(p.ID, plan.Approval{Acks: acks})
	if err != nil {
		r.Fatal(err)
	}
	if err := r.eng.WaitIdle(context.Background()); err != nil {
		r.Fatal(err)
	}
	return j.ID
}
