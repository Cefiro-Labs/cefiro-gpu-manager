package downloads

import (
	"slices"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/plan"
)

func TestDropAfterPublication(t *testing.T) {
	for _, between := range []bool{false, true} {
		x := open(t, vm(101, "1"))
		x.offer("MZ this is a driver")
		const id = "windows-1"
		p, err := x.w.PlanDriver(id)
		if err != nil {
			t.Fatal(err)
		}
		entered, resume := make(chan struct{}), make(chan struct{})
		publish := p.Steps[0].Run
		p.Steps[0].Run = func(e *plan.Exec) error {
			err := publish(e)
			close(entered)
			<-resume
			return err
		}
		j, err := x.e.Apply(x.e.Submit(p).ID, plan.Approval{})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("publication timed out: %+v", x.e.Job(j.ID))
		}
		if between {
			err = x.w.Drop(id)

		}
		close(resume)
		if err != nil {
			t.Fatal(err)
		}
		if err = x.e.WaitIdle(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !between {
			if err = x.w.Drop(id); err != nil {
				t.Fatal(err)
			}
		}
		if x.e.Job(j.ID).Status != plan.Done || x.item(id) != nil || x.w.has(x.w.find(id)) || !slices.Contains(x.w.memory().Dropped, id) {
			t.Fatalf("driver offered again after Drop (during job=%v): %+v", between, x.w.memory().Dropped)
		}
	}
}
