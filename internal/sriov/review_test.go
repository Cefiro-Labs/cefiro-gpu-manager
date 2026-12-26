package sriov

import (
	"errors"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// SRIOV: VRAM left by a script in CUSTOM mode should be released by removing the split.
func TestReviewParkedMixed(t *testing.T) {
	for _, k := range []string{"6.18", "6.19", "7.0", "7.2"} {
		h, s := machine(sim.Options{Kernel: k}), &saver{}
		// What a script leaves: VFs made, quotas through debugfs, VFs removed, nothing restored.
		w := func(p, v string) {
			if err := h.WriteAttr(p, v); err != nil {
				t.Fatalf("%s: %s: %v", k, p, err)
			}
		}
		w(pci.Dev(bdf, "sriov_drivers_autoprobe"), "0")
		w(pci.Dev(bdf, "sriov_numvfs"), "2")
		for _, n := range []string{"1", "2"} {
			w("/sys/kernel/debug/dri/"+bdf+"/gt0/vf"+n+"/lmem_quota", "0")
		}
		for _, n := range []string{"1", "2"} {
			w("/sys/kernel/debug/dri/"+bdf+"/gt0/vf"+n+"/lmem_quota", "4294967296")
		}
		w(pci.Dev(bdf, "sriov_numvfs"), "0")
		w(pci.Dev(bdf, "sriov_drivers_autoprobe"), "1")
		sr := &h.Cards[0].SR
		t.Logf("%s: before: custom=%v vram1=%d MiB vram2=%d MiB", k, sr.Custom, sr.VRAM[1]/mib, sr.VRAM[2]/mib)
		p, err := PlanDisable(h, gpu(h), s.save)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: steps=%d summary=%q", k, len(p.Steps), p.Summary.EN)
		if j := run(t, h, p); j.Status != plan.Done {
			t.Fatal(logs(j))
		}
		if sr.VRAM[1] != 0 || sr.VRAM[2] != 0 {
			t.Fatalf("%s: quotas left: %v", k, sr.VRAM)
		}
	}
}

// A rolled back split must not suggest handing partitions to VMs.
func TestReviewAfterDoOnFailure(t *testing.T) {
	h, s := guestsOn(t, "7.2")
	h.Stop(101)
	p := planned(t, h, split(vf(4, 4, 16000, "vfio-pci"), vf(4, 4, 16000, "xe")), s)
	g := plan.NewEngine(h, "", nil)
	g.Submit(p)
	var a plan.Approval
	for _, n := range p.Notices {
		a.Acks = append(a.Acks, n.Code)
	}
	// Creation fails and everything is removed.
	h.OnWrite = func(path, v string) error {
		if strings.HasSuffix(path, "sriov_numvfs") && v == "2" {
			return errors.New("boom")
		}
		return nil
	}
	j, err := g.Apply(p.ID, a)
	if err != nil {
		t.Fatal(err)
	}
	_ = g.WaitIdle(t.Context())
	j = g.Job(j.ID)
	if j.Status != plan.Failed || len(j.AfterDo) != 0 || h.Cards[0].SR.NumVFs != 0 {
		t.Fatalf("failed split: %+v", j)
	}
}
