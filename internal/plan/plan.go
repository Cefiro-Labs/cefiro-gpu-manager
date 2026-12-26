// Package plan turns every change into something that can be read before it
// happens: what changes, what is lost, the exact commands, and how to go back.
// The steps that are shown are the steps that run.
package plan

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
)

// Risk is the worst plausible outcome of applying a plan.
type Risk string

// Risks, from harmless to potentially irreversible.
const (
	RiskSafe     Risk = "safe"     // reversible at once
	RiskCaution  Risk = "caution"  // may interrupt VMs or need a reboot to undo
	RiskDanger   Risk = "danger"   // may leave the host without display or hang it
	RiskCritical Risk = "critical" // writes the card's firmware
)

// Level of a notice.
type Level string

// Levels of a notice.
const (
	Info   Level = "info"
	Warn   Level = "warn"
	Danger Level = "danger"
	Block  Level = "block" // the plan cannot be applied while it stands
)

// Notice is something the person should know before deciding.
type Notice struct {
	Code  string    `json:"code"`
	Level Level     `json:"level"`
	Title i18n.Text `json:"title"`
	Body  i18n.Text `json:"body"`
	Fix   i18n.Text `json:"fix"`
	// Ack asks the person to tick this notice explicitly before applying.
	Ack bool `json:"ack,omitempty"`
	// Step ties a notice of AfterDo to one of the steps, 1 being the first: when the
	// job fails, it stays only if that step was done.
	Step int `json:"-"`
}

// Effect says whether a change is good or bad news.
type Effect string

// Effects of a change.
const (
	Gain    Effect = "gain"
	Loss    Effect = "loss"
	Neutral Effect = "neutral"
	Keep    Effect = "keep"
)

// Change is one before/after row.
type Change struct {
	Label  i18n.Text `json:"label"`
	Before i18n.Text `json:"before"`
	After  i18n.Text `json:"after"`
	Effect Effect    `json:"effect"`
	Note   i18n.Text `json:"note"`
}

// PowerCycle says what makes the change effective.
type PowerCycle string

// What is needed after applying.
const (
	NoReboot PowerCycle = "none"
	NextBoot PowerCycle = "next" // nothing to wait for: it shows whenever the next boot is
	Reboot   PowerCycle = "reboot"
	ColdBoot PowerCycle = "coldboot" // power removed for 30 seconds
)

// Step is one action, with the shell equivalent shown to the person.
type Step struct {
	Title    i18n.Text `json:"title"`
	Commands []string  `json:"commands,omitempty"`
	// File and Content describe a file written by the step.
	File    string `json:"file,omitempty"`
	Content string `json:"content,omitempty"`
	// NoCancel marks a step that must never be interrupted (flashing).
	NoCancel bool `json:"noCancel,omitempty"`

	Run func(*Exec) error `json:"-"`
}

// Plan is a change ready to be reviewed and applied.
type Plan struct {
	ID       string     `json:"id"`
	Kind     string     `json:"kind"`
	GPU      string     `json:"gpu,omitempty"`
	Title    i18n.Text  `json:"title"`
	Summary  i18n.Text  `json:"summary"`
	Risk     Risk       `json:"risk"`
	Notices  []Notice   `json:"notices"`
	Changes  []Change   `json:"changes"`
	Steps    []Step     `json:"steps"`
	After    PowerCycle `json:"after"`
	AfterDo  []Notice   `json:"afterDo"`
	Rollback i18n.Text  `json:"rollback"`
	// Local plans only touch the app's own data (downloads): they are allowed in
	// read-only mode.
	Local bool `json:"local,omitempty"`
	// Auto: nobody asked for it, Cefiro does it by itself. Only for Local ones.
	Auto bool `json:"auto,omitempty"`
	// Phrase must be typed to apply the plan ("" when not needed).
	Phrase  string    `json:"phrase,omitempty"`
	Created time.Time `json:"created"`
	Expires time.Time `json:"expires"`

	// Fingerprint returns a digest of the state the plan was computed from.
	// It is taken again right before applying: a different value cancels it.
	Fingerprint func() string `json:"-"`
	fingerprint *string
	checks      []func() bool
	// OnFailure runs when a step fails, to leave nothing half configured.
	OnFailure func(*Exec) `json:"-"`
	// Finally always runs at the end.
	Finally func(*Exec) `json:"-"`
	// OnSuccess runs once every step has finished (for example saving config).
	OnSuccess func() error `json:"-"`
}

// Expect records the fingerprint of the snapshot used to build the steps.
func (p *Plan) Expect(value string) { p.fingerprint = &value }

// Require adds a condition based on the inputs actually used by the planner.
func (p *Plan) Require(check func() bool) { p.checks = append(p.checks, check) }

func (p *Plan) current() bool {
	if p.Fingerprint != nil && (p.fingerprint == nil || p.Fingerprint() != *p.fingerprint) {
		return false
	}
	for _, ok := range p.checks {
		if !ok() {
			return false
		}
	}
	return true
}

// Blocked reports whether some notice forbids applying the plan.
func (p *Plan) Blocked() bool {
	for _, n := range p.Notices {
		if n.Level == Block {
			return true
		}
	}
	return false
}

// Notice adds a notice.
func (p *Plan) Notice(n Notice) { p.Notices = append(p.Notices, n) }

// Block adds a notice that forbids applying the plan.
func (p *Plan) Block(code string, title, body, fix i18n.Text) {
	p.Notice(Notice{Code: code, Level: Block, Title: title, Body: body, Fix: fix})
}

// Add appends steps.
func (p *Plan) Add(s ...Step) { p.Steps = append(p.Steps, s...) }

// Raise lifts the risk to at least r.
func (p *Plan) Raise(r Risk) {
	order := map[Risk]int{"": 0, RiskSafe: 1, RiskCaution: 2, RiskDanger: 3, RiskCritical: 4}
	if order[r] > order[p.Risk] {
		p.Risk = r
	}
}

// Exec is what a running step has at hand.
type Exec struct {
	Ctx      context.Context
	Host     host.Host
	log      func(kind, line string)
	progress func(float64)
}

// NewExec builds an Exec outside the engine (boot service, tests).
func NewExec(ctx context.Context, h host.Host, log func(kind, line string)) *Exec {
	if log == nil {
		log = func(string, string) {}
	}
	return &Exec{Ctx: ctx, Host: h, log: log, progress: func(float64) {}}
}

// Log adds a line to the job's log.
func (e *Exec) Log(format string, a ...any) { e.log("info", fmt.Sprintf(format, a...)) }

// Warn adds a warning to the job's log.
func (e *Exec) Warn(format string, a ...any) { e.log("warn", fmt.Sprintf(format, a...)) }

// Progress reports a fraction from 0 to 1 of the current step.
func (e *Exec) Progress(f float64) { e.progress(f) }

// Attr writes a kernel attribute and logs it.
func (e *Exec) Attr(p, v string) error {
	e.log("cmd", echo(p, v))
	if err := e.Host.WriteAttr(p, v); err != nil {
		return fmt.Errorf("writing %q to %s: %w", strings.TrimSpace(v), p, err)
	}
	return nil
}

// echo shows an attribute write as a shell command.
func echo(p, v string) string {
	if v = strings.TrimSpace(v); v == "" {
		return "echo > " + p
	}
	return "echo " + host.Quote(v) + " > " + p
}

// Command runs a command, logs it with its output, and fails on a non-zero exit.
func (e *Exec) Command(c host.Cmd) (host.Result, error) {
	e.log("cmd", c.String())
	user := c.OnLine
	c.OnLine = func(l string) {
		e.log("out", l)
		if user != nil {
			user(l)
		}
	}
	r, err := e.Host.Run(e.Ctx, c)
	if err != nil {
		return r, fmt.Errorf("%s: %w", c.Name, err)
	}
	if r.Code != 0 {
		msg := strings.TrimSpace(r.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(r.Stdout)
		}
		if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
			msg = msg[i+1:]
		}
		return r, fmt.Errorf("%s: exit status %d: %s", c.Name, r.Code, msg)
	}
	if r.Incomplete {
		e.Warn("%s finished, but a child kept its output open. Some output may be missing.", c.Name)
	}
	return r, nil
}

// Wait polls until ok or the time runs out.
func (e *Exec) Wait(max time.Duration, what string, ok func() bool) error {
	end := time.Now().Add(max)
	for {
		if ok() {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("timed out after %s waiting for %s", max, what)
		}
		select {
		case <-e.Ctx.Done():
			return e.Ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// AttrStep writes one or more kernel attributes: pairs of path and value.
func AttrStep(title i18n.Text, pairs ...string) Step {
	s := Step{Title: title}
	for i := 0; i+1 < len(pairs); i += 2 {
		s.Commands = append(s.Commands, echo(pairs[i], pairs[i+1]))
	}
	s.Run = func(e *Exec) error {
		for i := 0; i+1 < len(pairs); i += 2 {
			if err := e.Attr(pairs[i], pairs[i+1]); err != nil {
				return err
			}
		}
		return nil
	}
	return s
}

// CmdStep runs commands in order.
func CmdStep(title i18n.Text, cmds ...host.Cmd) Step {
	s := Step{Title: title}
	for _, c := range cmds {
		s.Commands = append(s.Commands, c.String())
	}
	s.Run = func(e *Exec) error {
		for _, c := range cmds {
			if _, err := e.Command(c); err != nil {
				return err
			}
		}
		return nil
	}
	return s
}

// FileStep writes a file on the host, keeping the previous one aside the first
// time it touches a file that the app did not create.
func FileStep(title i18n.Text, p, content string, perm fs.FileMode) Step {
	return Step{Title: title, File: p, Content: content, Run: func(e *Exec) error {
		if old, err := e.Host.ReadFile(p); err == nil {
			if string(old) == content {
				e.Log("%s already has this content", p)
				return nil
			}
			if !strings.Contains(string(old), "cefiro-gpu-manager") {
				bak := path.Join(BackupDir, strings.ReplaceAll(strings.Trim(p, "/"), "/", "__")+"."+time.Now().Format("20060102-150405"))
				e.log("cmd", "cp "+host.Quote(p)+" "+host.Quote(bak))
				if err := e.Host.WriteFile(bak, old, 0o600); err != nil {
					return fmt.Errorf("backing up %s: %w", p, err)
				}
			}
		}
		e.log("cmd", "write "+host.Quote(p))
		return e.Host.WriteFile(p, []byte(content), perm)
	}}
}

// BackupDir keeps the host files replaced by the app.
const BackupDir = "/etc/cefiro-gpu-manager/backup"

// RemoveStep deletes files created by the app.
func RemoveStep(title i18n.Text, paths ...string) Step {
	s := Step{Title: title}
	for _, p := range paths {
		s.Commands = append(s.Commands, "rm -f "+host.Quote(p))
	}
	s.Run = func(e *Exec) error {
		for _, p := range paths {
			e.log("cmd", "rm -f "+host.Quote(p))
			if err := e.Host.Remove(p); err != nil {
				return err
			}
		}
		return nil
	}
	return s
}
