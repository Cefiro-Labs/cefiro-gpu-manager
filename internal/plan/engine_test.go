package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
)

func testEngine(t *testing.T) *Engine {
	t.Helper()
	return NewEngine(host.NewReal("/nonexistent"), t.TempDir()+"/audit.jsonl", nil)
}

func wait(t *testing.T, g *Engine, id string) *Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := g.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}
	return g.Job(id)
}

func ok(*Exec) error { return nil }

func TestApprovalIsEnforced(t *testing.T) {
	g := testEngine(t)
	p := g.Submit(&Plan{Phrase: "yes", Notices: []Notice{{Code: "w", Level: Danger, Ack: true}}, Steps: []Step{{Run: ok}}})
	if _, err := g.Apply(p.ID, Approval{Phrase: "yes"}); !errors.Is(err, ErrAck) {
		t.Fatalf("missing ack: %v", err)
	}
	if _, err := g.Apply(p.ID, Approval{Acks: []string{"w"}, Phrase: "no"}); !errors.Is(err, ErrPhrase) {
		t.Fatalf("wrong phrase: %v", err)
	}
	j, err := g.Apply(p.ID, Approval{Acks: []string{"w"}, Phrase: "yes"})
	if err != nil {
		t.Fatal(err)
	}
	if got := wait(t, g, j.ID); got.Status != Done {
		t.Fatalf("status %s", got.Status)
	}
	if _, err := g.Apply(p.ID, Approval{Acks: []string{"w"}, Phrase: "yes"}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("a plan must be applied only once: %v", err)
	}
}

func TestBlockedAndStale(t *testing.T) {
	g := testEngine(t)
	p := &Plan{}
	p.Block("x", i18n.Same("x"), i18n.Text{}, i18n.Text{})
	g.Submit(p)
	if _, err := g.Apply(p.ID, Approval{}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blocked: %v", err)
	}
	state := "a"
	p = g.Submit(&Plan{Fingerprint: func() string { return state }, Steps: []Step{{Run: ok}}})
	state = "b"
	if _, err := g.Apply(p.ID, Approval{}); !errors.Is(err, ErrStale) {
		t.Fatalf("stale: %v", err)
	}
}

func TestReadOnlyRefusesToApply(t *testing.T) {
	g := NewEngine(host.ReadOnly(host.NewReal("/nonexistent")), "", nil)
	p := g.Submit(&Plan{Steps: []Step{{Run: ok}}})
	if _, err := g.Apply(p.ID, Approval{}); !errors.Is(err, ErrLocked) {
		t.Fatalf("read-only: %v", err)
	}
}

func TestFailureCleansUpAndSkipsTheRest(t *testing.T) {
	for name, bad := range map[string]func(*Exec) error{
		"error": func(*Exec) error { return errors.New("boom") },
		"panic": func(*Exec) error { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			g := testEngine(t)
			var failed, finally, success bool
			p := g.Submit(&Plan{
				Steps:     []Step{{Run: ok}, {Run: bad}, {Run: ok}},
				OnFailure: func(*Exec) { failed = true },
				Finally:   func(*Exec) { finally = true },
				OnSuccess: func() error { success = true; return nil },
			})
			j, err := g.Apply(p.ID, Approval{})
			if err != nil {
				t.Fatal(err)
			}
			j = wait(t, g, j.ID)
			if j.Status != Failed || j.Error == nil || !failed || !finally || success {
				t.Fatalf("job %+v failed=%v finally=%v success=%v", j, failed, finally, success)
			}
			if j.Steps[0].Status != Done || j.Steps[1].Status != Failed || j.Steps[2].Status != Skipped {
				t.Fatalf("steps %+v", j.Steps)
			}
			if g.Busy() {
				t.Fatal("the engine stayed locked")
			}
		})
	}
}

func TestOneJobAtATimeAndNoCancel(t *testing.T) {
	g := testEngine(t)
	started, release := make(chan struct{}), make(chan struct{})
	p := g.Submit(&Plan{Steps: []Step{
		{NoCancel: true, Run: func(e *Exec) error { close(started); <-release; return e.Ctx.Err() }},
		{Run: ok},
	}})
	j, err := g.Apply(p.ID, Approval{})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	q := g.Submit(&Plan{Steps: []Step{{Run: ok}}})
	if _, err := g.Apply(q.ID, Approval{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("second job: %v", err)
	}
	if err := g.Cancel(j.ID); err != nil {
		t.Fatal(err)
	}
	close(release)
	j = wait(t, g, j.ID)
	if j.Steps[0].Status != Done {
		t.Fatalf("a flashing step saw the cancellation: %+v", j.Steps)
	}
	if j.Steps[1].Status != Skipped || j.Status != Failed {
		t.Fatalf("the job went on after being cancelled: %+v", j)
	}
}

// What to do after a flash is only said when something was flashed.
func TestAfterNeedsAStart(t *testing.T) {
	g := testEngine(t)
	bad := func(*Exec) error { return errors.New("no") }
	after := []Notice{{Code: "cold-boot"}}
	for name, c := range map[string]struct {
		steps []Step
		want  int
	}{
		"nothing written":  {[]Step{{Run: ok}, {Run: bad, NoCancel: true}}, 0},
		"one part written": {[]Step{{Run: ok, NoCancel: true}, {Run: bad, NoCancel: true}}, 1},
		"not firmware":     {[]Step{{Run: ok}, {Run: bad}}, 1},
		"all well":         {[]Step{{Run: ok, NoCancel: true}}, 1},
	} {
		p := g.Submit(&Plan{After: ColdBoot, AfterDo: after, Steps: c.steps})
		j, err := g.Apply(p.ID, Approval{})
		if err != nil {
			t.Fatal(err)
		}
		if got := wait(t, g, j.ID); len(got.AfterDo) != c.want || (got.After == ColdBoot) != (c.want == 1) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A notice that depends on a step follows that step, not the rest of the job.
func TestAfterDoFollowsItsStep(t *testing.T) {
	g := testEngine(t)
	bad := func(*Exec) error { return errors.New("no") }
	after := []Notice{{Code: "cold-boot"}, {Code: "vfs-again", Step: 1}}
	for name, c := range map[string]struct {
		steps []Step
		want  []string
	}{
		"its step failed":           {[]Step{{Run: bad}, {Run: ok, NoCancel: true}}, nil},
		"its step was done":         {[]Step{{Run: ok}, {Run: bad, NoCancel: true}}, []string{"vfs-again"}},
		"and something was written": {[]Step{{Run: ok}, {Run: ok, NoCancel: true}, {Run: bad, NoCancel: true}}, []string{"cold-boot", "vfs-again"}},
		"all well":                  {[]Step{{Run: ok}, {Run: ok, NoCancel: true}}, []string{"cold-boot", "vfs-again"}},
	} {
		p := g.Submit(&Plan{After: ColdBoot, AfterDo: after, Steps: c.steps})
		j, err := g.Apply(p.ID, Approval{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range wait(t, g, j.ID).AfterDo {
			got = append(got, n.Code)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestStopRefusesNewJobs(t *testing.T) {
	g := testEngine(t)
	started, release := make(chan struct{}), make(chan struct{})
	first := g.Submit(&Plan{Steps: []Step{{Run: func(*Exec) error { close(started); <-release; return nil }}}})
	j, err := g.Apply(first.ID, Approval{})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	g.Stop()
	second := g.Submit(&Plan{Steps: []Step{{Run: ok}}})
	if _, err := g.Apply(second.ID, Approval{}); !errors.Is(err, ErrStopping) {
		t.Fatalf("after Stop(): got %v, want ErrStopping", err)
	}
	close(release)
	if got := wait(t, g, j.ID); got.Status != Done {
		t.Fatalf("in-flight job did not finish: %+v", got)
	}
	if _, err := g.Apply(second.ID, Approval{}); !errors.Is(err, ErrStopping) {
		t.Fatalf("after Stop() and idle: got %v, want ErrStopping", err)
	}
}

func TestAuditCompaction(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	pad := strings.Repeat("x", 35*1024)
	var buf bytes.Buffer
	for i := range 140 {
		raw, err := json.Marshal(&Job{ID: string(rune('a'+(i%26))) + pad[:8], Kind: pad, Status: Done})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if buf.Len() <= auditMaxBytes {
		t.Fatalf("fixture too small: %d", buf.Len())
	}
	if err := os.WriteFile(auditPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	g := NewEngine(host.NewReal("/nonexistent"), auditPath, nil)
	p := g.Submit(&Plan{Steps: []Step{{Run: ok}}})
	j, err := g.Apply(p.ID, Approval{})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, g, j.ID)

	b, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	if len(lines) != auditKeep {
		t.Fatalf("compacted lines = %d, want %d", len(lines), auditKeep)
	}
	var last Job
	if err := json.Unmarshal(lines[len(lines)-1], &last); err != nil || last.ID != j.ID {
		t.Fatalf("last entry = %+v (%v), want %s", last, err, j.ID)
	}
	if info, err := os.Stat(auditPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v (%v), want 0600", info.Mode().Perm(), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("leftover files in dir: %v (%v)", entries, err)
	}
}
