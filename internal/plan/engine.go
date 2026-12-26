package plan

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
)

// TTL is how long a reviewed plan can still be applied.
const TTL = 15 * time.Minute

// Status of a job or a step.
type Status string

// Statuses.
const (
	Pending Status = "pending"
	Running Status = "running"
	Done    Status = "done"
	Failed  Status = "failed"
	Skipped Status = "skipped"
)

// Line is one entry of a job's log.
type Line struct {
	Time time.Time `json:"time"`
	Step int       `json:"step"`
	Kind string    `json:"kind"` // info, warn, cmd, out, error
	Text string    `json:"text"`
}

// JobStep is the live state of a step.
type JobStep struct {
	Title    i18n.Text `json:"title"`
	Status   Status    `json:"status"`
	Progress float64   `json:"progress"`
}

// Job is a plan being applied, or already applied.
type Job struct {
	ID       string     `json:"id"`
	Kind     string     `json:"kind"`
	GPU      string     `json:"gpu,omitempty"`
	Auto     bool       `json:"auto,omitempty"` // nobody asked for it
	Title    i18n.Text  `json:"title"`
	Status   Status     `json:"status"`
	NoCancel bool       `json:"noCancel"`
	Steps    []JobStep  `json:"steps"`
	Log      []Line     `json:"log"`
	Error    *i18n.Text `json:"error,omitempty"`
	After    PowerCycle `json:"after"`
	AfterDo  []Notice   `json:"afterDo"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
}

// Engine keeps the plans under review and runs one job at a time.
type Engine struct {
	host     host.Host
	auditLog string

	mu       sync.Mutex
	stopping bool
	checking bool
	plans    map[string]*Plan
	jobs     []*Job
	running  *Job
	idle     chan struct{} // closed while no job runs
	cancel   context.CancelFunc
	notify   func()
}

// NewEngine builds an engine. auditLog may be empty. notify is called after
// every change in a job.
func NewEngine(h host.Host, auditLog string, notify func()) *Engine {
	if notify == nil {
		notify = func() {}
	}
	idle := make(chan struct{})
	close(idle)
	return &Engine{host: h, auditLog: auditLog, plans: map[string]*Plan{}, idle: idle, notify: notify}
}

func newID() string { return rand.Text()[:16] }

// Submit registers a plan for review.
func (g *Engine) Submit(p *Plan) *Plan {
	p.ID, p.Created = newID(), time.Now()
	p.Expires = p.Created.Add(TTL)
	if p.Risk == "" {
		p.Risk = RiskSafe
	}
	if p.After == "" {
		p.After = NoReboot
	}
	// JSON consumers expect lists, never null.
	p.Notices, p.Changes = append([]Notice{}, p.Notices...), append([]Change{}, p.Changes...)
	p.Steps, p.AfterDo = append([]Step{}, p.Steps...), append([]Notice{}, p.AfterDo...)
	if p.Fingerprint != nil && p.fingerprint == nil {
		p.Expect(p.Fingerprint())
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, o := range g.plans {
		if time.Now().After(o.Expires) {
			delete(g.plans, id)
		}
	}
	g.plans[p.ID] = p
	return p
}

// Approval is what the person confirmed.
type Approval struct {
	Acks   []string `json:"acks"`
	Phrase string   `json:"phrase"`
}

// Errors of Apply.
var (
	ErrUnknown  = i18n.Err("Este plan ya no existe o ha caducado. Vuelve a generarlo.", "This plan no longer exists or has expired. Create it again.")
	ErrBlocked  = i18n.Err("Hay requisitos sin cumplir, así que no se puede aplicar.", "Some requirements are not met, so it cannot be applied.")
	ErrBusy     = i18n.Err("Ya hay otro cambio en marcha. Espera a que termine.", "Another change is already running. Wait for it to finish.")
	ErrStale    = i18n.Err("El estado de la tarjeta ha cambiado desde que se calculó el plan. Vuelve a generarlo.", "The state of the card has changed since the plan was made. Create it again.")
	ErrAck      = i18n.Err("Falta confirmar alguna de las advertencias.", "Some warnings have not been confirmed yet.")
	ErrPhrase   = i18n.Err("La frase de confirmación no coincide.", "The confirmation phrase does not match.")
	ErrLocked   = i18n.Err("Cefiro está en modo de solo lectura.", "Cefiro is in read-only mode.")
	ErrStopping = i18n.Err("Cefiro se está deteniendo.", "Cefiro is stopping.")
)

// Stop refuses new jobs while the app is shutting down.
func (g *Engine) Stop() {
	g.mu.Lock()
	g.stopping = true
	g.mu.Unlock()
}

// Apply validates the approval and starts the job.
func (g *Engine) Apply(id string, a Approval) (*Job, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopping {
		return nil, ErrStopping
	}
	p := g.plans[id]
	if p == nil || time.Now().After(p.Expires) {
		return nil, ErrUnknown
	}
	if (g.host.Info().ReadOnly || g.host.Info().Problem != "") && !p.Local {
		return nil, ErrLocked
	}
	if p.Blocked() {
		return nil, ErrBlocked
	}
	if g.running != nil || g.checking {
		return nil, ErrBusy
	}
	acked := map[string]bool{}
	for _, c := range a.Acks {
		acked[c] = true
	}
	for _, n := range p.Notices {
		if n.Ack && !acked[n.Code] {
			return nil, ErrAck
		}
	}
	if p.Phrase != "" && a.Phrase != p.Phrase {
		return nil, ErrPhrase
	}
	// Hardware reads may block. Serialize approvals without blocking job readers.
	g.checking = true
	valid := func() bool {
		g.mu.Unlock()
		defer func() { g.mu.Lock(); g.checking = false }()
		return p.current()
	}()
	if g.stopping {
		return nil, ErrStopping
	}
	if g.plans[id] != p || time.Now().After(p.Expires) {
		return nil, ErrUnknown
	}
	if !valid {
		delete(g.plans, id)
		return nil, ErrStale
	}
	delete(g.plans, id) // a plan is applied once
	j := &Job{ID: newID(), Kind: p.Kind, GPU: p.GPU, Auto: p.Auto, Title: p.Title, Status: Running, After: p.After, AfterDo: p.AfterDo, Started: time.Now(), Steps: []JobStep{}, Log: []Line{}}
	for _, s := range p.Steps {
		j.Steps = append(j.Steps, JobStep{Title: s.Title, Status: Pending})
	}
	g.jobs = append(g.jobs, j)
	if len(g.jobs) > 50 {
		g.jobs = g.jobs[1:]
	}
	g.running, g.idle = j, make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	go g.run(ctx, p, j)
	return g.copy(j), nil
}

func (g *Engine) run(ctx context.Context, p *Plan, j *Job) {
	step := -1
	e := &Exec{Host: g.host, Ctx: ctx}
	e.log = func(kind, text string) {
		g.edit(func() {
			if len(j.Log) < 5000 {
				j.Log = append(j.Log, Line{time.Now(), step, kind, text})
			}
		})
	}
	e.progress = func(f float64) {
		g.edit(func() {
			if step >= 0 && step < len(j.Steps) {
				j.Steps[step].Progress = min(max(f, 0), 1)
			}
		})
	}
	var err error
	for i, s := range p.Steps {
		if err = ctx.Err(); err != nil {
			break
		}
		step = i
		// A step that cannot be interrupted does not even see the cancellation.
		e.Ctx = ctx
		if s.NoCancel {
			e.Ctx = context.WithoutCancel(ctx)
		}
		g.edit(func() { j.Steps[i].Status, j.NoCancel = Running, s.NoCancel })
		err = safely(func() error { return s.Run(e) })
		g.edit(func() {
			j.NoCancel = false
			if err != nil {
				j.Steps[i].Status = Failed
			} else {
				j.Steps[i].Status, j.Steps[i].Progress = Done, 1
			}
		})
		if err != nil {
			e.log("error", err.Error())
			break
		}
	}
	// Cleanup must run even if the job was cancelled.
	e.Ctx = context.WithoutCancel(ctx)
	if err != nil && p.OnFailure != nil {
		_ = safely(func() error { p.OnFailure(e); return nil })
	}
	if p.Finally != nil {
		_ = safely(func() error { p.Finally(e); return nil })
	}
	if err == nil && p.OnSuccess != nil {
		if err = safely(p.OnSuccess); err != nil {
			e.log("error", err.Error())
		}
	}
	g.edit(func() {
		now := time.Now()
		j.Finished, j.Status = &now, Done
		if err != nil {
			t := i18n.FromError(err)
			j.Status, j.Error = Failed, &t
			started := p.started(j)
			if !started {
				j.After = NoReboot
			}
			j.AfterDo = []Notice{}
			for _, n := range p.AfterDo {
				if n.Step == 0 && started || n.Step > 0 && j.Steps[n.Step-1].Status == Done {
					j.AfterDo = append(j.AfterDo, n)
				}
			}
			for i := range j.Steps {
				if j.Steps[i].Status == Pending {
					j.Steps[i].Status = Skipped
				}
			}
		}
		g.audit(j)
		g.running = nil
		g.cancel()
		close(g.idle)
	})
}

// started reports whether a job that failed got far enough for what comes after
// it (a reboot, a power cut) to be needed. When a plan writes firmware, only
// those steps count.
func (p *Plan) started(j *Job) bool {
	some, done := false, false
	for i, s := range p.Steps {
		some = some || s.NoCancel
		done = done || s.NoCancel && j.Steps[i].Status == Done
	}
	return done || !some
}

// safely turns a panic into an error: a bug must not leave the engine locked,
// nor skip the cleanup.
func safely(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return f()
}

func (g *Engine) edit(f func()) {
	func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		f()
	}()
	g.notify()
}

const (
	auditMaxBytes = 4 << 20
	auditKeep     = 100
)

var auditMu sync.Mutex

func (g *Engine) audit(j *Job) {
	if g.auditLog == "" {
		return
	}
	auditMu.Lock()
	defer auditMu.Unlock()
	f, err := os.OpenFile(g.auditLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_ = json.NewEncoder(f).Encode(j)
	info, statErr := f.Stat()
	_ = f.Close()
	if statErr == nil && info.Size() > auditMaxBytes {
		compactAudit(g.auditLog, auditKeep)
	}
}

// compactAudit rewrites path atomically with only the newest keep valid entries.
func compactAudit(path string, keep int) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	var lines [][]byte
	r := bufio.NewReader(f)
	for {
		l, err := r.ReadBytes('\n')
		if len(l) > 1 && json.Valid(l) {
			if l[len(l)-1] != '\n' {
				l = append(l, '\n')
			}
			lines = append(lines, l)
		}
		if err != nil {
			break
		}
	}
	_ = f.Close()
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	for _, l := range lines {
		if _, err := tmp.Write(l); err != nil {
			_ = tmp.Close()
			return
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(name, path); err != nil {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// Cancel stops the running job after its current step, unless that step cannot
// be interrupted.
func (g *Engine) Cancel(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running == nil || g.running.ID != id {
		return errors.New("this job is not running")
	}
	g.cancel()
	return nil
}

// Busy reports whether a job is running.
func (g *Engine) Busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running != nil
}

// WaitIdle blocks until no job runs. The process must not exit while the card's
// firmware is being written.
func (g *Engine) WaitIdle(ctx context.Context) error {
	g.mu.Lock()
	idle := g.idle
	g.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *Engine) copy(j *Job) *Job {
	c := *j
	c.Steps, c.Log = append([]JobStep{}, j.Steps...), append([]Line{}, j.Log...)
	return &c
}

// Job returns a snapshot of a job.
func (g *Engine) Job(id string) *Job {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, j := range g.jobs {
		if j.ID == id {
			return g.copy(j)
		}
	}
	return nil
}

// Jobs returns the jobs of this session, newest first, without their logs.
func (g *Engine) Jobs() []*Job {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := []*Job{}
	for i := len(g.jobs) - 1; i >= 0; i-- {
		v := *g.jobs[i]
		v.Steps = append([]JobStep{}, v.Steps...)
		c := &v
		c.Log = []Line{}
		out = append(out, c)
	}
	return out
}
