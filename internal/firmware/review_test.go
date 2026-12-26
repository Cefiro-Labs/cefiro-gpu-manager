package firmware

import (
	"testing"

	"cefiro-gpu-manager/internal/plan"
)

func TestReviewPreserveRuntimeMask(t *testing.T) {
	b := golden(t)
	d := withFwupd(b, false)
	d.masked = true
	b.h.Link("/run/systemd/system/fwupd.service", "/dev/null")
	p := b.plan(b.safeImages()[0])
	if j := b.accept(p); j.Status != plan.Done {
		t.Fatal(j.Error)
	}
	if !d.masked {
		t.Fatal("a previously masked fwupd was unmasked by cleanup")
	}
}

func TestReviewBackupCollision(t *testing.T) {
	b := golden(t)
	g := b.gpu()
	makePlan := func() *plan.Plan {
		p, err := b.m.PlanBackup(t.Context(), g)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first, second := makePlan(), makePlan()
	if first.Changes[0].After == second.Changes[0].After {
		t.Fatal("plans chose the same filename")
	}
	for _, p := range []*plan.Plan{first, second} {
		j := b.run(p, plan.Approval{})
		if j.Status != plan.Done {
			t.Fatal(j.Error)
		}
	}
	if files := b.m.Backups(g.BDF); len(files) != 2 {
		t.Fatalf("two completed plans, files=%v", files)
	}
}
