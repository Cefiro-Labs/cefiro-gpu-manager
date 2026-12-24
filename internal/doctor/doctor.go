// Package doctor checks the host for known problems and explains how to solve
// them.
package doctor

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
)

// Input is what is already known when the checks run.
type Input struct {
	State    *model.State
	Firmware map[string]*model.FirmwareState // by PCI address
	Tuning   map[string]*model.TuningState
	Samples  []*model.Sample
	// Config is optional. Without it, the checks that compare the machine with
	// what was saved (moved cards, firmware changed by others) are left out.
	Config *config.Config
}

const (
	budget  = 10 * time.Second
	workers = 6
)

// Status of a check, from worst to best.
const (
	fail = "fail"
	warn = "warn"
	info = "info"
	ok   = "ok"
)

var order = map[string]int{fail: 0, warn: 1, info: 2, ok: 3}

var (
	T = i18n.T
	F = i18n.F
)

// rule is one independent check. It has either a host part, run once, or a card
// part, run for every card. A rule only reads what does not wake the card: the
// sysfs files of the PCI core, plain files and the kernel log. The live readings
// come from the telemetry, which knows when the card can be touched.
type rule struct {
	id   string
	host func(*env) []model.Check
	card func(*env, *model.GPU) []model.Check
}

// Run evaluates every rule. Failures come first.
func Run(ctx context.Context, h host.Host, in Input) []model.Check {
	return run(ctx, h, in, rules, budget)
}

func run(ctx context.Context, h host.Host, in Input, rs []rule, limit time.Duration) []model.Check {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	e := newEnv(ctx, h, in, limit/2)

	type task struct {
		id, gpu string
		do      func() []model.Check
	}
	var tasks []task
	for _, r := range rs {
		if r.host != nil {
			tasks = append(tasks, task{r.id, "", func() []model.Check { return r.host(e) }})
			continue
		}
		for _, g := range e.gpus {
			tasks = append(tasks, task{r.id, g.BDF, func() []model.Check { return r.card(e, g) }})
		}
	}

	type result struct {
		n  int
		cs []model.Check
	}
	// Both channels have room for everything: a rule stuck in the kernel is
	// abandoned, and must be able to finish later without anybody listening.
	slots, done := make(chan struct{}, workers), make(chan result, len(tasks))
	for i, t := range tasks {
		go func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				done <- result{i, safely(t.id, t.do)}
			case <-ctx.Done():
			}
		}()
	}
	got, finished := make([][]model.Check, len(tasks)), make([]bool, len(tasks))
wait:
	for range tasks {
		select {
		case r := <-done:
			got[r.n], finished[r.n] = r.cs, true
		case <-ctx.Done():
			break wait
		}
	}

	out := []model.Check{}
	var late []string
	for i, cs := range got {
		for _, c := range cs {
			c.GPU = tasks[i].gpu
			out = append(out, c)
		}
		if !finished[i] && !slices.Contains(late, tasks[i].id) {
			late = append(late, tasks[i].id)
		}
	}
	if len(late) > 0 {
		out = append(out, model.Check{ID: "app.unfinished", Area: "app", Status: warn,
			Title:    T("Algunas comprobaciones no han terminado a tiempo", "Some checks did not finish in time"),
			Detail:   T("El sistema ha tardado demasiado en contestar. Suele ocurrir cuando algo está cambiando la tarjeta en ese momento o cuando el kernel se ha quedado esperando a un dispositivo.", "The system took too long to answer. It usually happens while something is changing the card, or when the kernel is stuck waiting for a device."),
			Fix:      T("Repite el diagnóstico en un minuto. Si vuelve a pasar, apaga las VM que usan la tarjeta y reinicia el host.", "Run the diagnosis again in a minute. If it happens again, shut down the VMs that use the card and restart the host."),
			Evidence: strings.Join(late, ", ")})
	}
	slices.SortStableFunc(out, func(a, b model.Check) int { return order[a.Status] - order[b.Status] })
	return out
}

// safely keeps a bug in one rule from taking the others with it.
func safely(id string, do func() []model.Check) (cs []model.Check) {
	defer func() {
		if r := recover(); r != nil {
			cs = []model.Check{{ID: "app.internal." + id, Area: "app", Status: info,
				Title:    T("Una comprobación ha fallado", "One check failed"),
				Detail:   T("Es un error de Cefiro, no de tu sistema. El resto del diagnóstico es válido.", "This is a bug in Cefiro, not in your system. The rest of the diagnosis is valid."),
				Fix:      T("Descarga el informe de diagnóstico y adjúntalo al avisar del error.", "Download the diagnostic report and attach it when you report the bug."),
				Evidence: fmt.Sprintf("%s: %v", id, r)}}
		}
	}()
	return do()
}

// env is what the rules share.
type env struct {
	h      host.Host
	in     Input
	st     *model.State
	gpus   []*model.GPU
	params []string                        // the kernel command line, split
	files  func() (platform.Package, bool) // what the system knows of the files that xe loads

	ready  chan struct{} // closed once the logs and the guests are read
	limit  <-chan struct{}
	logs   klog
	guests []guest
}

func newEnv(ctx context.Context, h host.Host, in Input, wait time.Duration) *env {
	e := &env{h: h, in: in, st: in.State, ready: make(chan struct{})}
	if e.st == nil {
		e.st = &model.State{}
	}
	for _, g := range e.st.GPUs {
		if g != nil && pci.IsBDF(g.BDF) {
			e.gpus = append(e.gpus, g)
		}
	}
	line := e.st.Host.Cmdline
	if line == "" {
		line, _ = host.ReadString(h, "/proc/cmdline")
	}
	e.params = strings.Fields(line)
	// Some tools take long to answer: what is found wrong is told without them.
	e.files = sync.OnceValues(func() (platform.Package, bool) {
		ctx, cancel := context.WithTimeout(ctx, wait*3/4)
		defer cancel()
		return platform.Drivers(ctx, h).Files()
	})
	reading, cancel := context.WithTimeout(ctx, wait)
	e.limit = reading.Done()
	go func() {
		defer cancel()
		defer close(e.ready)
		// A panic here would take the whole app down: it is not inside a rule.
		defer func() { _ = recover() }()
		e.guests = readGuests(h)
		e.logs = readLog(reading, h)
	}()
	return e
}

// log waits for the kernel log. When it does not arrive in time the rules go on
// without it, and app.log says so.
func (e *env) log() klog {
	if e.arrived() {
		return e.logs
	}
	return klog{}
}

// vms are the guests configured in the host.
func (e *env) vms() []guest {
	if e.arrived() {
		return e.guests
	}
	return nil
}

func (e *env) arrived() bool {
	select {
	case <-e.ready:
	case <-e.limit:
	}
	// The limit also ends when the reading does, right after closing ready.
	select {
	case <-e.ready:
		return true
	default:
		return false
	}
}

// param finds a kernel parameter: its last value wins.
func (e *env) param(name string) (value string, found bool) {
	for _, p := range e.params {
		if k, v, _ := strings.Cut(p, "="); k == name {
			value, found = v, true
		}
	}
	return
}

// noATS reports whether the running kernel was told not to use ATS.
func (e *env) noATS() bool {
	for _, p := range e.params {
		if v, is := strings.CutPrefix(p, "pci="); is && slices.Contains(strings.Split(v, ","), "noats") {
			return true
		}
	}
	return false
}

func (e *env) bootCard(g *model.GPU) *model.BootCard {
	for i := range e.st.Boot.Cards {
		if e.st.Boot.Cards[i].BDF == g.BDF {
			return &e.st.Boot.Cards[i]
		}
	}
	return nil
}

// saved is the configuration of the card, nil when there is none.
func (e *env) saved(g *model.GPU) *config.Card {
	if e.in.Config == nil {
		return nil
	}
	if c := e.in.Config.Cards[g.BDF]; c != nil && c.Matches(g) {
		return c
	}
	return nil
}

// mode is what the person chose for the card, or else what the next boot will do.
func (e *env) mode(g *model.GPU) model.Mode {
	if c := e.saved(g); c != nil && c.Mode != "" {
		return c.Mode
	}
	if b := e.bootCard(g); b != nil {
		return b.Next
	}
	return ""
}

// splits reports whether the card is, or should be, divided into VFs. Problems
// with SR-IOV only matter to those who use it.
//
// Whoever chose to have it whole keeps the split saved for another day.
func (e *env) splits(g *model.GPU) bool {
	if k := e.saved(g); g.NumVFs == 0 && k != nil && k.Mode != "" {
		return k.Mode == model.ModeSRIOV
	}
	return g.NumVFs > 0 || desired(g) > 0 || e.mode(g) == model.ModeSRIOV
}

// returns reports whether the next boot creates the card's VFs, be it Cefiro or
// another service. Having the boot service installed is not enough: it only
// splits the cards that are in that mode.
func (e *env) returns(g *model.GPU) bool {
	b := e.bootCard(g)
	return b != nil && b.Next == model.ModeSRIOV
}

// inTime reports whether the next boot creates the card's VFs before the guests
// start, as the service of Cefiro does. Of anything else that splits the card nobody
// knows when it does.
func (e *env) inTime(g *model.GPU) bool {
	if !e.returns(g) || !fits(g) {
		return false
	}
	s, c := e.st.Boot.Service, e.saved(g)
	return s.Installed && s.Enabled && !s.Failed && c != nil && c.Mode == model.ModeSRIOV && desired(g) > 0
}

// forgets reports whether the card has VFs, now or saved, that nobody will create
// at the next boot. Reserving it is a choice, and so is keeping it whole once it
// is whole. Of a saved split that does not fit, sriov.drift tells.
func (e *env) forgets(g *model.GPU) bool {
	if e.returns(g) || g.NumVFs == 0 && (desired(g) == 0 || !fits(g)) {
		return false
	}
	k := e.saved(g)
	if k == nil {
		return true
	}
	return k.Mode == "" || k.Mode == model.ModeSRIOV || k.Mode == model.ModeXe && g.NumVFs > 0
}

// unsplits reports that the next restart leaves a card that is split now whole on the
// host: boot.pending tells about it.
func (e *env) unsplits(g *model.GPU) bool {
	b := e.bootCard(g)
	return b != nil && b.Now == model.ModeSRIOV && b.Next == model.ModeXe
}

// splitAtBoot says how to have the VFs created at every boot.
func (e *env) splitAtBoot() i18n.Text {
	if !e.st.Boot.Supported {
		return T("En este sistema Cefiro no puede dejarlo preparado; el motivo está en la página Arranque. Después de cada reinicio, aplica el reparto en la página Particiones antes de encender las VM.", "On this system Cefiro cannot set this up; the Boot page says why. After every restart, apply the split on the Partitions page before starting the VMs.")
	}
	return T("Para que se creen en cada arranque, elige «Repartida para varias VM» en la página Arranque. Instalar el servicio sin elegir ese modo no basta.", "To have them created at every boot, choose \"Split for several VMs\" on the Boot page. Installing the service without choosing that mode is not enough.")
}

// sdboot reports whether sdbootutil writes the entries of the bootloader: then neither
// /etc/default/grub nor its tools count, also where the system is replaced whole.
func (e *env) sdboot() bool {
	if e.st.Host.Platform != model.SUSE || !host.HasCommand(e.h, "sdbootutil") {
		return false
	}
	return e.st.Boot.Bootloader == "systemd-boot" || slices.ContainsFunc([]string{"/boot/efi", "/efi", "/boot"}, func(d string) bool {
		return len(host.Glob(e.h, d+"/loader/entries", "*.conf")) > 0
	})
}

// without tells how to take a parameter off the kernel's command line.
func (e *env) without(p string) i18n.Text {
	switch b := e.st.Boot; {
	case b.Supported:
		return F("Quita «%s» en la página Arranque y reinicia.", "Remove \"%s\" on the Boot page and restart.", p)
	case e.h.Exists("/run/ostree-booted"):
		return F("Ejecuta «rpm-ostree kargs --delete=%s» y reinicia.", "Run \"rpm-ostree kargs --delete=%s\" and restart.", p)
	case e.sdboot():
		return F("Quita «%s» de /etc/kernel/cmdline, ejecuta «sdbootutil update-all-entries» y reinicia.", "Remove \"%s\" from /etc/kernel/cmdline, run \"sdbootutil update-all-entries\" and restart.", p)
	case e.st.Host.Platform == model.SUSE && host.HasCommand(e.h, "transactional-update"):
		return F("Quita «%s» de /etc/default/grub, ejecuta «transactional-update grub.cfg» y reinicia.", "Remove \"%s\" from /etc/default/grub, run \"transactional-update grub.cfg\" and restart.", p)
	case b.Bootloader == "grub":
		return F("Quita «%s» de /etc/default/grub o de /etc/default/grub.d/, ejecuta «update-grub» o «grub2-mkconfig», el que tenga tu sistema, y reinicia.",
			"Remove \"%s\" from /etc/default/grub or /etc/default/grub.d/, run \"update-grub\" or \"grub2-mkconfig\", whichever your system has, and restart.", p)
	}
	return F("Quita «%s» de la configuración de tu gestor de arranque y reinicia.", "Remove \"%s\" from your bootloader's configuration and restart.", p)
}

// with tells how to add a parameter to the kernel's command line.
func (e *env) with(p string) i18n.Text {
	switch b := e.st.Boot; {
	case b.Supported:
		return F("Añade «%s» en la página Arranque y reinicia.", "Add \"%s\" on the Boot page and restart.", p)
	case e.h.Exists("/run/ostree-booted"):
		return F("Ejecuta «rpm-ostree kargs --append=%s» y reinicia.", "Run \"rpm-ostree kargs --append=%s\" and restart.", p)
	case e.sdboot():
		return F("Añade «%s» a la línea de /etc/kernel/cmdline, ejecuta «sdbootutil update-all-entries» y reinicia.", "Add \"%s\" to the line in /etc/kernel/cmdline, run \"sdbootutil update-all-entries\" and restart.", p)
	case e.st.Host.Platform == model.SUSE && host.HasCommand(e.h, "transactional-update"):
		return F("Añade «%s» a la línea de /etc/default/grub, ejecuta «transactional-update grub.cfg» y reinicia.", "Add \"%s\" to the line in /etc/default/grub, run \"transactional-update grub.cfg\" and restart.", p)
	case b.Bootloader == "grub":
		return F("Añade «%s» a GRUB_CMDLINE_LINUX en /etc/default/grub, ejecuta «update-grub» o «grub2-mkconfig», el que tenga tu sistema, y reinicia.",
			"Add \"%s\" to GRUB_CMDLINE_LINUX in /etc/default/grub, run \"update-grub\" or \"grub2-mkconfig\", whichever your system has, and restart.", p)
	}
	return F("Añade «%s» a la línea del kernel en la configuración de tu gestor de arranque y reinicia.", "Add \"%s\" to the kernel line in your bootloader's configuration and restart.", p)
}

// bootLog is the command that shows what our program said at boot.
func (e *env) bootLog() string {
	switch e.st.Host.Platform {
	case model.Unraid:
		return "grep cefiro-gpu-manager /var/log/syslog"
	case model.TrueNAS: // it only notes down the scripts that fail
		return "sudo grep cefiro-gpu-manager /var/log/middlewared.log"
	}
	return "journalctl -b -u 'cefiro-gpu-manager*'"
}

// desired is the number of VFs saved for the card.
func desired(g *model.GPU) int {
	if g.SRIOV.Desired == nil {
		return 0
	}
	return len(g.SRIOV.Desired.VFs)
}

// fits reports whether the card has room for the saved split. It stops having it when
// its new FWDATA allows fewer VFs. With none at all it is the kernel: sriov.kernel tells.
func fits(g *model.GPU) bool { return g.TotalVFs == 0 || desired(g) <= g.Room() }

func (e *env) sample(g *model.GPU) *model.Sample {
	var last *model.Sample
	for _, s := range e.in.Samples {
		if s != nil && s.BDF == g.BDF && (last == nil || s.T >= last.T) {
			last = s
		}
	}
	return last
}

// hasSRIOV reports whether the card declares the SR-IOV capability: the kernel
// creates the file from the card's configuration space, whatever the driver.
func (e *env) hasSRIOV(g *model.GPU) bool {
	return e.h.Exists(pci.Dev(g.BDF, "sriov_totalvfs"))
}

// worse gives one status or the other.
func worse(cond bool, yes, no string) string {
	if cond {
		return yes
	}
	return no
}

func one(c model.Check) []model.Check { return []model.Check{c} }

// passed is a check with nothing to say but that it was made.
func passed(id, area string, title i18n.Text) []model.Check {
	return one(model.Check{ID: id, Area: area, Status: ok, Title: title})
}

// size writes bytes for people.
func size(b int64) string {
	switch {
	case b >= 1<<30 && b%(1<<30) == 0:
		return fmt.Sprintf("%d GiB", b>>30)
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", b>>20)
}

// join puts several sentences together.
func join(ts []i18n.Text, sep string) i18n.Text {
	var es, en []string
	for _, t := range ts {
		es, en = append(es, t.ES), append(en, t.EN)
	}
	return T(strings.Join(es, sep), strings.Join(en, sep))
}

// short drops the PCI domain, as people and lspci write addresses.
func short(bdf string) string { return strings.TrimPrefix(bdf, "0000:") }

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
