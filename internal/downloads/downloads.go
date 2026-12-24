// Package downloads looks for new firmware and drivers by itself, and brings what suits
// the cards of the machine. It only writes in the app's own data: it installs nothing and
// it touches no card.
package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/doctor"
	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// What it does by itself.
const (
	Auto   = "auto"   // looks and downloads
	Notify = "notify" // looks and tells
	Off    = "off"    // asks nobody anything
)

// Modes are all of them.
var Modes = []string{Auto, Notify, Off}

// Options of the watcher.
type Options struct {
	Dir      string // of its own, for what it remembers and the drivers it keeps
	Host     host.Host
	Firmware *firmware.Manager
	Client   *fetch.Client
	Engine   *plan.Engine // the one for the app's own data
	// Cards are the ones of the machine, and Known what is known of their firmware.
	Cards func() []*model.GPU
	Known func([]*model.GPU) map[string]*model.FirmwareState
	// Mode is what the person chose, and whether to look at what Intel publishes too.
	Mode func() (mode string, intel bool)
	// Changed tells that there is something new to show.
	Changed func()
	// Demo asks nobody anything, and shows what there would be.
	Demo bool
}

// Watcher does it.
type Watcher struct {
	o Options
	// wake is for the one that looks, work tells the one that downloads that there may be
	// something, and stir makes it see again whether what it is downloading is welcome.
	wake, work, stir chan struct{}
	done             chan struct{}
	// settle is what it waits after a start: the machine may be starting too.
	settle, every time.Duration
	// soon is when it tries again to do what somebody has asked for.
	soon time.Duration
	// How the publishers prove what is theirs, and what they have for the VMs. The tests
	// cannot sign as LVFS or Intel, nor serve 800 MB.
	verify  func(jcat, data []byte) (time.Time, error)
	sign    func(context.Context, int64, origin.Range) (*origin.Signature, error)
	list    func(context.Context, int64, origin.Range) ([]origin.Entry, error)
	offered []windows
	// flashing tells whether the firmware of a card is being written.
	flashing func(bdf string) bool

	mu      sync.Mutex
	mem     memory
	forced  bool   // somebody has asked to look now
	looking bool   // it is asking right now
	job     string // the one under way that nobody asked for
	item    string // what it brings
	system  *platform.DriversState
	asked   time.Time // when the system was
	quiet   time.Time // until then the engine is for what somebody asks for
}

// memory is what has to outlive a restart: above all when it asked for the last time,
// because a container that restarts in a loop must not ask every time.
type memory struct {
	LVFS  look              `json:"lvfs"`
	Intel look              `json:"intel"`
	Tries map[string]*tries `json:"tries"` // by what is downloaded
	// Read are the drivers of Intel whose contents have been looked at, by their address.
	Read []string `json:"read"`
	// Dropped are the drivers for VMs that somebody deleted here.
	Dropped []string         `json:"dropped"`
	Links   map[string]*Link `json:"links"` // by driver
}

// tries are the failed attempts to download something.
type tries struct {
	N       int       `json:"n"`
	At      time.Time `json:"at"`
	Error   i18n.Text `json:"error"`
	Stopped bool      `json:"stopped"` // somebody cancelled it
}

const (
	enough = 3 // tries, one a day
	// spare is what a download that nobody asked for leaves free: disk, and memory for the
	// ones that have to be unpacked.
	spareDisk   = 5 << 30
	spareMemory = 1 << 30
	heavy       = 64 << 20
)

// New reads what is remembered.
func New(o Options) (*Watcher, error) {
	w := &Watcher{o: o, wake: make(chan struct{}, 1), work: make(chan struct{}, 1), stir: make(chan struct{}, 1), done: make(chan struct{}), settle: 2 * time.Minute, every: 10 * time.Minute, soon: 5 * time.Second,
		verify: origin.VerifyCatalogue, sign: origin.ReadSignature, list: origin.List, offered: drivers, flashing: o.Firmware.Flashing}
	os.RemoveAll(w.tmp()) // what an interrupted download left behind
	if err := os.MkdirAll(w.tmp(), 0o700); err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(w.path()); err == nil {
		if err := json.Unmarshal(b, &w.mem); err != nil {
			log.Printf("%s: %v", w.path(), err)
			w.mem = memory{}
		}
	}
	if w.mem.Tries == nil {
		w.mem.Tries = map[string]*tries{}
	}
	if w.mem.Links == nil {
		w.mem.Links = map[string]*Link{}
	}
	if o.Demo {
		return w, w.pretend()
	}
	return w, nil
}

func (w *Watcher) path() string { return filepath.Join(w.o.Dir, "downloads.json") }
func (w *Watcher) tmp() string  { return filepath.Join(w.o.Dir, "tmp") }

// edit changes what is remembered, once it has been saved. What memory returned before
// stays as it was.
func (w *Watcher) edit(f func(*memory)) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var m memory
	b, err := json.Marshal(w.mem)
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		return err
	}
	f(&m)
	if b, err = json.MarshalIndent(m, "", "  "); err != nil {
		return err
	}
	if err := firmware.WriteFile(w.path(), b); err != nil {
		return err
	}
	w.mem = m
	return nil
}

func (w *Watcher) memory() memory {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mem
}

// Poke makes it look at its settings again at once.
func (w *Watcher) Poke() {
	signal(w.wake)
	signal(w.stir)
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default: // it has not seen the last one yet
	}
}

// Look asks now, whatever the settings, or as soon as nobody is writing a card. Asking
// again meanwhile changes nothing.
func (w *Watcher) Look() error {
	if w.o.Demo {
		return i18n.Err("En la demo no se pregunta a nadie.", "The demo asks nobody.")
	}
	w.mu.Lock()
	w.forced = true
	w.mu.Unlock()
	w.Poke()
	return nil
}

// Run works until the context ends.
func (w *Watcher) Run(ctx context.Context) {
	defer close(w.done)
	if w.o.Demo {
		return
	}
	var bringing sync.WaitGroup
	defer bringing.Wait()
	bringing.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.work:
				safely(func() { w.bringAll(ctx) })
			}
		}
	})
	wait := time.NewTimer(w.settle)
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-wait.C:
		}
		safely(func() { w.lookAll(ctx) })
		signal(w.work)
		w.mu.Lock()
		again := w.every
		if w.forced { // a card is being written, and somebody waits for this
			again = min(again, w.soon)
		}
		w.mu.Unlock()
		wait.Reset(again)
	}
}

// safely keeps a mistake in here from ending the program, which may be writing a card.
func safely(f func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("downloads: %v\n%s", r, debug.Stack())
		}
	}()
	f()
}

// Wait blocks until Run has written down how it left things, or the context ends.
func (w *Watcher) Wait(ctx context.Context) {
	select {
	case <-w.done:
	case <-ctx.Done():
	}
}

// Bringing tells whether it is downloading something right now.
func (w *Watcher) Bringing(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return id != "" && w.item == id
}

// Yield puts off what it is downloading, because somebody has asked for something else and
// the engine does one thing at a time. It tells whether that was what kept it busy.
func (w *Watcher) Yield() bool {
	w.mu.Lock()
	mine := w.job != ""
	if mine {
		w.quiet = time.Now().Add(time.Minute)
	}
	w.mu.Unlock()
	if !mine {
		return false
	}
	w.Poke()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return w.o.Engine.WaitIdle(ctx) == nil
}

// unwelcome tells that nothing may be downloaded by itself now.
func (w *Watcher) unwelcome() bool {
	mode, _ := w.o.Mode()
	w.mu.Lock()
	defer w.mu.Unlock()
	return mode != Auto || time.Now().Before(w.quiet)
}

// lookAll asks whoever it is time to ask.
func (w *Watcher) lookAll(ctx context.Context) {
	if w.writing() {
		return
	}
	w.mu.Lock()
	forced := w.forced
	w.forced = false
	w.mu.Unlock()
	w.look(ctx, "LVFS", forced, func(m *memory) *look { return &m.LVFS }, w.askLVFS, func() bool {
		mode, _ := w.o.Mode()
		return mode != Off || forced
	})
	w.look(ctx, "Intel", forced, func(m *memory) *look { return &m.Intel }, w.askIntel, func() bool {
		mode, intel := w.o.Mode()
		return intel && (mode != Off || forced)
	})
	if forced {
		w.o.Changed() // it no longer looks, whatever came of it
	}
}

// bringAll downloads what is missing, one after another.
func (w *Watcher) bringAll(ctx context.Context) {
	for ctx.Err() == nil && w.bringNext(ctx) {
	}
}

// writing tells that some card is being written: nothing else starts meanwhile.
func (w *Watcher) writing() bool {
	return slices.ContainsFunc(w.o.Cards(), func(g *model.GPU) bool { return w.flashing(g.BDF) })
}

// bringNext downloads the first thing that is missing and can be downloaded now. It
// returns false when there is none.
func (w *Watcher) bringNext(ctx context.Context) bool {
	if w.unwelcome() || w.writing() {
		return false
	}
	for _, i := range w.missing() {
		if i.Status == "next" {
			return w.bring(ctx, i)
		}
	}
	return false
}

// bring downloads something as a job like any other: it shows in the history, and it can
// be cancelled.
func (w *Watcher) bring(ctx context.Context, i Item) bool {
	p, err := w.plan(i)
	if err != nil {
		log.Printf("%s: %v", i.ID, err)
		return false
	}
	var failed error
	for k := range p.Steps {
		run := p.Steps[k].Run
		p.Steps[k].Run = func(e *plan.Exec) error {
			err := run(e)
			if err != nil {
				failed = err
			}
			return err
		}
	}
	p.Kind, p.Auto = i.Kind, true
	// Counted before it is known how it ends: it may take the whole process with it. If it
	// cannot be written down, it would be tried without end.
	var before *tries
	now := tries{N: 1, At: time.Now(), Error: i18n.T("La descarga se cortó", "The download was cut")}
	err = w.edit(func(m *memory) {
		if before = m.Tries[i.ID]; before != nil {
			now.N += before.N
		}
		m.Tries[i.ID] = &now
	})
	if err != nil {
		log.Printf("%s: %v", w.path(), err)
		return false
	}
	restore := func(m *memory) {
		delete(m.Tries, i.ID)
		if before != nil {
			m.Tries[i.ID] = before
		}
	}
	id := w.o.Engine.Submit(p).ID
	w.mu.Lock() // so that nobody finds the engine busy without knowing with what
	j, err := w.o.Engine.Apply(id, plan.Approval{})
	if err == nil {
		w.job, w.item = j.ID, i.ID
	}
	w.mu.Unlock()
	if err != nil {
		if err := w.edit(restore); err != nil {
			log.Printf("%s: %v", w.path(), err)
		}
		if !errors.Is(err, plan.ErrBusy) { // busy: somebody is downloading something by hand
			log.Printf("%s: %v", i.ID, err)
		}
		return false
	}
	w.o.Changed()
	defer func() {
		w.mu.Lock()
		w.job, w.item = "", ""
		w.mu.Unlock()
		w.o.Changed()
	}()
	ours := w.follow(ctx, j.ID)
	err = w.edit(func(m *memory) {
		t := now
		m.Tries[i.ID] = &t
		switch end := w.o.Engine.Job(j.ID); {
		case end != nil && end.Status == plan.Done:
			delete(m.Tries, i.ID)
		case ours: // it was not its fault
			restore(m)
		case errors.Is(failed, context.Canceled) || failed == nil:
			t.Stopped = true
		default:
			t.Error = i18n.FromError(failed)
			if errors.Is(failed, fetch.ErrGone) {
				t.N = enough
			}
		}
	})
	if err != nil {
		log.Printf("%s: %v", w.path(), err)
		return false
	}
	return true
}

// follow waits for a job, and stops it if this program ends, the person no longer wants
// anything downloaded or a card is going to be written. It tells whether it did.
func (w *Watcher) follow(ctx context.Context, job string) (stopped bool) {
	idle := make(chan struct{})
	go func() { w.o.Engine.WaitIdle(context.Background()); close(idle) }()
	often := time.NewTicker(2 * time.Second)
	defer often.Stop()
	for end := ctx.Done(); ; {
		select {
		case <-idle:
			return stopped
		case <-end:
			end, stopped = nil, true
		case <-w.stir:
			stopped = stopped || w.unwelcome()
		case <-often.C:
			stopped = stopped || w.writing()
		}
		if stopped {
			w.o.Engine.Cancel(job)
		}
	}
}

func (w *Watcher) plan(i Item) (*plan.Plan, error) {
	if i.Kind == DriverFetch {
		return w.PlanDriver(i.ID)
	}
	return w.o.Firmware.PlanBring(i.ID)
}

// Item is something that suits the machine and is not at hand yet.
type Item struct {
	// Kind and ID are what to ask a plan for to download it by hand.
	Kind   string    `json:"kind"`
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Bytes  int64     `json:"bytes"`
	Golden bool      `json:"golden"`
	Why    i18n.Text `json:"why"`
	Notes  i18n.Text `json:"notes"`
	// Status: "next" (it will come by itself), "running", "waiting" (it cannot be now: Say
	// tells why), "failed", "stopped" (somebody cancelled it), "ask" (it is for the person).
	Status string    `json:"status"`
	Say    i18n.Text `json:"say"`
	// Again: a failed one will be tried again by itself.
	Again bool   `json:"again"`
	Job   string `json:"job,omitempty"`
}

// missing lists what suits the machine and is not at hand, in the order it will be
// downloaded.
func (w *Watcher) missing() []Item {
	out := []Item{}
	if w.o.Demo {
		return out // the images of the demo are made up, and stand for all of them
	}
	cards := w.o.Cards()
	for _, x := range w.o.Firmware.Wanted(cards, w.o.Known(cards), time.Now()) {
		out = append(out, Item{Kind: "firmware.fetch", ID: x.Source.ID, Name: x.Source.Name, Bytes: x.Source.Bytes, Golden: x.Source.Golden, Why: x.Why, Notes: x.Source.Notes})
	}
	for _, d := range w.wantedDrivers(doctor.WindowsVMs(w.o.Host, cards)) {
		out = append(out, d.item())
	}
	mode, _ := w.o.Mode()
	free, memory := fetch.Free(w.o.Dir), available(w.o.Host)
	w.mu.Lock()
	defer w.mu.Unlock()
	for n := range out {
		i := &out[n]
		t := w.mem.Tries[i.ID]
		var since time.Duration // negative if the clock has gone back: then it does not wait
		if t != nil {
			since = time.Since(t.At)
		}
		switch {
		case w.item == i.ID:
			i.Status, i.Job = "running", w.job
		case t != nil && t.Stopped:
			i.Status = "stopped"
		case t != nil && t.N > 0 && (mode != Auto || t.N >= enough || since >= 0 && since < 24*time.Hour):
			i.Status, i.Say, i.Again = "failed", t.Error, mode == Auto && t.N < enough
		case mode != Auto:
			i.Status = "ask"
		case w.mem.LVFS.Status == unreachable:
			i.Status, i.Say = "waiting", i18n.T("Parece que ahora no hay conexión con internet", "There seems to be no connection to the internet now")
		case free < i.Bytes+spareDisk:
			i.Status, i.Say = "waiting", i18n.F("Para bajarlo por su cuenta, Cefiro quiere que queden %[1]d GB libres en el disco, y hay %[2]d", "To download it by itself, Cefiro wants %[1]d GB to be left on the disk, and there are %[2]d", (i.Bytes+spareDisk)>>30, free>>30)
		case i.Kind != DriverFetch && i.Bytes > heavy && memory >= 0 && memory < spareMemory:
			i.Status, i.Say = "waiting", i18n.F("Desempaquetarlo necesita memoria, y ahora solo quedan %d MB", "Unpacking it takes memory, and there are only %d MB left now", memory>>20)
		default:
			i.Status = "next"
		}
	}
	return out
}

// available is the memory of the host that can still be used, -1 when it does not say.
func available(h host.Host) int64 {
	b, _ := h.ReadFile("/proc/meminfo")
	for l := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(l, "MemAvailable:"); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 10, 64); err == nil {
				return n << 10
			}
		}
	}
	return -1
}

// State is all there is to show.
type State struct {
	Mode    string `json:"mode"`
	Looking bool   `json:"looking"`
	Looks   []Look `json:"looks"`
	// Missing suits the machine and is not at hand.
	Missing []Item   `json:"missing"`
	Drivers []Driver `json:"drivers"`
	// VMs are the Windows ones with a card or a partition.
	VMs []doctor.WindowsVM `json:"vms"`
	// System is what comes with the system, and Cefiro does not download.
	System *platform.DriversState `json:"system"`
}

// State reads it.
func (w *Watcher) State(ctx context.Context) State {
	mode, intel := w.o.Mode()
	vms := doctor.WindowsVMs(w.o.Host, w.o.Cards())
	s := State{Mode: mode, Missing: w.missing(), Drivers: w.drivers(vms), VMs: vms, System: w.ask(ctx)}
	m := w.memory()
	s.Looks = []Look{m.LVFS.show("lvfs", mode != Off), m.Intel.show("intel", mode != Off && intel)}
	w.mu.Lock()
	s.Looking = w.looking || w.forced
	w.mu.Unlock()
	return s
}

// ask asks the system for its packages, which takes a while, now and then.
func (w *Watcher) ask(ctx context.Context) *platform.DriversState {
	w.mu.Lock()
	last, at := w.system, w.asked
	w.mu.Unlock()
	if last != nil && time.Since(at) < time.Minute {
		return last
	}
	// It is for whoever asks next too: whoever asked may be gone.
	now := platform.Drivers(context.WithoutCancel(ctx), w.o.Host)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.system, w.asked = now, time.Now()
	return now
}

// silence is how long it may go without being able to look before it says so.
const silence = 14 * 24 * time.Hour

// Check is for the diagnosis: it stops looking without anybody noticing otherwise.
func (w *Watcher) Check() *model.Check {
	mode, intel := w.o.Mode()
	if mode == Off {
		return nil
	}
	c := &model.Check{ID: "app.downloads", Area: "app", Page: "downloads"}
	m := w.memory()
	for _, l := range []struct {
		look
		name string
		on   bool
	}{{m.LVFS, "LVFS", true}, {m.Intel, "Intel", intel}} {
		last := l.Good
		if last.IsZero() {
			last = l.Since
		}
		if !l.on || last.IsZero() || time.Since(last) < silence {
			continue
		}
		c.Status = "warn"
		c.Title = i18n.F("Cefiro lleva %[1]d días sin poder mirar si hay firmware nuevo en %[2]s", "Cefiro has not been able to look for new firmware on %[2]s for %[1]d days", int(time.Since(last).Hours()/24), l.name)
		c.Detail, c.Evidence = l.Error, fmt.Sprintf("%s: %s", l.name, l.Error.EN)
		c.Fix = i18n.T("Comprueba que el equipo sale a internet. Si es así, puede que haga falta una versión más nueva de Cefiro. Lo que ya tienes sigue sirviendo.",
			"Check that the machine reaches the internet. If it does, a newer version of Cefiro may be needed. What you already have is still good.")
		return c
	}
	var failed []string
	for _, i := range w.missing() {
		switch i.Status {
		case "failed":
			if !i.Again {
				failed = append(failed, i.Name)
			}
		case "ask":
			c.Status = "info"
			c.Title = i18n.T("Hay cosas para tus tarjetas sin descargar", "There are things for your cards not downloaded yet")
			c.Detail = i18n.T("Elegiste que Cefiro avise y no descargue nada por su cuenta.", "You chose that Cefiro tells and downloads nothing by itself.")
			c.Fix = i18n.T("Míralo en la página Descargas.", "See the Downloads page.")
			return c
		}
	}
	if len(failed) > 0 {
		c.Status = "info"
		c.Title = i18n.T("No se ha podido descargar "+i18n.And(failed, " ni "), "Could not download "+i18n.And(failed, " or "))
		c.Detail = i18n.F("Cefiro lo ha intentado %d veces en días distintos y no lo va a repetir por su cuenta.", "Cefiro has tried %d times on different days and will not do it again by itself.", enough)
		c.Fix = i18n.T("En la página Descargas está el motivo y puedes repetirlo a mano.", "The Downloads page has the reason, and you can do it again by hand.")
		return c
	}
	if m.LVFS.Good.IsZero() {
		return nil // it has just started
	}
	c.Status, c.Page = "ok", ""
	c.Title = i18n.T("Cefiro puede mirar si sale firmware nuevo", "Cefiro can look for new firmware")
	return c
}

// jitter spreads the questions of all the Cefiros over some hours.
func jitter(most time.Duration) time.Duration { return rand.N(most) }
