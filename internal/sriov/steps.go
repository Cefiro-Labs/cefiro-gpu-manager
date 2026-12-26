package sriov

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
)

// job is a change of the sharing, from the state it was computed on.
type job struct {
	*live
	want  model.SRIOVConfig
	d     diff
	p     *plan.Plan
	begun bool // something was changed already
	stuck bool // the kernel stopped answering: touch nothing else
}

// op is a piece of a step: what it looks like in a shell, and what it does.
type op struct {
	show []string
	run  func(*plan.Exec) error
}

func step(title i18n.Text, ops ...op) plan.Step {
	s := plan.Step{Title: title}
	for _, o := range ops {
		s.Commands = append(s.Commands, o.show...)
	}
	s.Run = func(e *plan.Exec) error {
		for i, o := range ops {
			if err := e.Ctx.Err(); err != nil {
				return err
			}
			if err := o.run(e); err != nil {
				return err
			}
			e.Progress(float64(i+1) / float64(len(ops)))
		}
		return nil
	}
	return s
}

func echo(v, path string) string { return "echo " + v + " > " + path }

// attr writes an attribute and remembers that the card is no longer as it was.
func (j *job) attr(e *plan.Exec, path, v string) error {
	j.begun = true
	err := e.Attr(path, v)
	j.stuck = j.stuck || errors.Is(err, host.ErrStuck)
	return err
}

func (j *job) bind(e *plan.Exec, vf, driver string) error {
	j.begun = true
	err := pci.Bind(e, vf, driver)
	if errors.Is(err, host.ErrStuck) {
		j.stuck = true
		return explain(e, err)
	}
	return err
}

// number sets a value that may be in place already, and reads it back: the driver
// rounds quotas up, and a quota that does not fit leaves the VF with nothing.
func (j *job) number(path string, v int64) op {
	return op{[]string{echo(strconv.FormatInt(v, 10), path)}, func(e *plan.Exec) error { return j.put(e, path, v) }}
}

func (j *job) put(e *plan.Exec, path string, v int64) error {
	if host.ReadIntOr(e.Host, path, -1) == v {
		e.Log("%s is already %d", path, v)
		return nil
	}
	if err := j.attr(e, path, strconv.FormatInt(v, 10)); err != nil {
		return explain(e, err)
	}
	got, err := host.ReadInt(e.Host, path)
	if err != nil {
		return fmt.Errorf("reading back %s: %w", path, err)
	}
	if got < v || got > v && got-v >= page || got > v && !strings.HasSuffix(path, "_quota") {
		return i18n.Err("El driver no aceptó el valor: pedí %d en %s y dejó %d.", "The driver did not take the value: %d was written to %s and it kept %d.", v, path, got)
	}
	return nil
}

// explain turns the errors of xe into something that can be acted on. The raw
// one stays in the log.
func explain(e *plan.Exec, err error) error {
	e.Warn("%v", err)
	switch {
	case errors.Is(err, host.ErrStuck):
		return i18n.Err("El kernel no responde, seguramente porque algo tiene cogida una partición. No he tocado nada más. Apaga las máquinas que usen la tarjeta; si sigue igual, hay que reiniciar el host.",
			"The kernel is not answering, most likely because something is holding a partition. Nothing else was touched. Shut down the machines that use the card; if it stays the same, the host has to be restarted.")
	case errors.Is(err, syscall.ENOMEM):
		return i18n.Err("No hay sitio: o falta VRAM libre, o la placa base no reservó bastante espacio de direcciones para las particiones. Activa «SR-IOV», «Above 4G Decoding» y «Resizable BAR» en la BIOS. Si la placa no tiene Resizable BAR, prueba la opción xe.vram_bar_size=-1 en Arranque.",
			"There is no room: either free VRAM is short, or the motherboard did not reserve enough address space for the partitions. Turn on \"SR-IOV\", \"Above 4G Decoding\" and \"Resizable BAR\" in the BIOS. If the board has no Resizable BAR, try the option xe.vram_bar_size=-1 in Boot.")
	case errors.Is(err, syscall.ENOSPC):
		return i18n.Err("No queda VRAM libre suficiente. La usa el host, o el reparto pide demasiada. Cierra lo que use la tarjeta en el host o pide menos.",
			"There is not enough free VRAM. The host is using it, or the split asks for too much. Close what uses the card on the host, or ask for less.")
	case errors.Is(err, syscall.EIO):
		return i18n.Err("El firmware de la tarjeta rechazó el cambio. Suele pasar cuando una máquina está usando la partición.",
			"The card's firmware refused the change. It usually happens while a machine is using the partition.")
	case errors.Is(err, syscall.EPERM):
		return i18n.Err("El kernel no lo permite ahora mismo. Puede ser Secure Boot, u otro programa que tiene bloqueada la creación de particiones.",
			"The kernel does not allow it right now. It may be Secure Boot, or another program that has locked the creation of partitions.")
	case errors.Is(err, syscall.ENOENT):
		return i18n.Err("El driver xe ya no maneja la tarjeta. Mira en Arranque quién se la ha llevado.",
			"The xe driver is no longer running the card. See in Boot what has taken it.")
	}
	return err
}

// address is where VF n is, or will be once it exists.
func (l *live) address(n int) string {
	if n <= len(l.g.VFs) {
		return l.g.VFs[n-1].BDF
	}
	num := func(s string) int { v, _ := strconv.ParseInt(s, 16, 32); return int(v) }
	id := num(l.bdf[5:7])<<8 | num(l.bdf[8:10])<<3 | num(l.bdf[11:])
	id += int(host.ReadIntOr(l.h, pci.Dev(l.bdf, "sriov_offset"), 1)) + (n-1)*int(host.ReadIntOr(l.h, pci.Dev(l.bdf, "sriov_stride"), 1))
	return fmt.Sprintf("%s:%02x:%02x.%d", l.bdf[:4], id>>8, id>>3&31, id&7)
}

// free checks again, right before touching some VFs, that nobody has them.
func (j *job) free(ns []int) op {
	return op{nil, func(e *plan.Exec) error {
		ids := make([]string, 0, len(ns))
		for _, n := range ns {
			if vf := pci.VF(e.Host, j.bdf, n); vf != "" {
				ids = append(ids, vf)
			}
		}
		var by []model.User
		open, err := guests.CheckedOpen(e.Host, ids...)
		if err != nil {
			return err
		}
		for _, us := range open {
			by = append(by, us...)
		}
		return held(by)
	}}
}

func held(by []model.User) error {
	if len(by) == 0 {
		return nil
	}
	who := model.Names(by)
	return &i18n.Error{Text: msg("Una de las particiones la usa ahora mismo %s. Apágalo y vuelve a intentarlo.", "One of the partitions is in use right now by %s. Shut it down and try again.", who)}
}

// autoprobe is whether new VFs get a driver by themselves. It is off only while
// they are created: xe would start on them with the wrong VRAM. Left off, a VM
// could not take a VF that has no driver_override.
func (j *job) autoprobe(v int64) op {
	return j.number(pci.Dev(j.bdf, "sriov_drivers_autoprobe"), v)
}

// clear removes every VF and gives all they had back to the driver. It looks at
// the card again, because it also runs after a failure halfway.
func (j *job) clear(e *plan.Exec) error {
	g := pci.Read(e.Host, j.bdf)
	if len(g.VFs) > 0 {
		if err := j.free(look(e.Host, g).all()).run(e); err != nil {
			return err
		}
		if err := j.attr(e, pci.Dev(j.bdf, "sriov_numvfs"), "0"); err != nil {
			return explain(e, err)
		}
	}
	if host.ReadIntOr(e.Host, pci.Dev(j.bdf, "sriov_numvfs"), -1) != 0 || len(pci.Read(e.Host, j.bdf).VFs) != 0 {
		return i18n.Err("No se ha podido confirmar que se quitaran las particiones.", "Could not confirm that the partitions were removed.")
	}
	if f := j.restore(); f != "" {
		if err := j.attr(e, f, "1"); err != nil {
			return explain(e, err)
		}
	}
	l := look(e.Host, pci.Read(e.Host, j.bdf))
	for _, o := range j.leftovers(l) {
		if err := o.run(e); err != nil {
			return err
		}
	}
	return nil
}

// leftovers is what the driver does not clean by itself: quotas of VFs beyond the
// ones it removed, and the host's turns up to 7.1.
func (j *job) leftovers(l *live) (ops []op) {
	// With "mixed" restore has just freed them, and writing here would leave
	// automatic mode again.
	if l.method != "mixed" {
		for _, n := range l.parked {
			ops = append(ops, j.number(l.quota(n), 0))
		}
	}
	for attr, v := range map[string]int{quantum: l.eq[0], timeout: l.pt[0]} {
		if l.sched && v != 0 {
			for _, f := range l.turns(0, attr) {
				ops = append(ops, j.number(f, 0))
			}
		}
	}
	slices.SortFunc(ops, func(a, b op) int { return strings.Compare(a.show[0], b.show[0]) })
	return ops
}

// clearing is clear as an op. It is not worth a step when there is nothing to do.
func (j *job) clearing() op {
	var show []string
	if len(j.g.VFs) > 0 {
		show = append(show, echo("0", pci.Dev(j.bdf, "sriov_numvfs")))
	}
	if f := j.restore(); f != "" {
		show = append(show, echo("1", f))
	}
	for _, o := range j.leftovers(j.live) {
		show = append(show, o.show...)
	}
	return op{show, j.clear}
}

// creation builds the VFs from nothing. The order depends on the kernel:
//   - sysfs: quotas go first, and the driver adds the rest when creating them.
//   - mixed, debugfs: a quota written before creating them cancels everything
//     automatic and the VFs come up useless, so they are created first. By then
//     the automatic shares have taken nearly all the VRAM: they go to 0 before
//     the real sizes are written.
func (j *job) creation() (steps []plan.Step) {
	n := len(j.want.VFs)
	if c := j.clearing(); len(c.show) > 0 {
		title := i18n.T("Empezar de cero, con el reparto automático del driver", "Start afresh, with the driver's automatic sharing")
		if k := len(j.g.VFs); k > 0 {
			title = msg("Comprobar que nadie usa las particiones actuales (%d) y quitarlas", "Check that nobody uses the current partitions (%d) and remove them", k)
		}
		steps = append(steps, step(title, c))
	}
	var quotas []op
	for i, v := range j.want.VFs {
		quotas = append(quotas, j.number(j.quota(i+1), v.VRAMMiB*mib))
	}
	create := step(msg("Crear %s", "Create %s", i18n.Partitions(n)), j.autoprobe(0),
		op{[]string{echo(strconv.Itoa(n), pci.Dev(j.bdf, "sriov_numvfs"))}, j.create})
	title := i18n.T("Dar a cada partición su VRAM", "Give each partition its VRAM")
	switch {
	case !j.quotas:
		steps = append(steps, create)
	case j.method == "sysfs":
		steps = append(steps, step(title, quotas...), create)
	default:
		var zero []op
		for i := range j.want.VFs {
			zero = append(zero, j.number(j.quota(i+1), 0))
		}
		steps = append(steps, create, step(title, append(zero, quotas...)...))
	}
	if j.sched {
		fns := make([]int, n+1)
		for i := range fns {
			fns[i] = i
		}
		steps = append(steps, j.turnStep(fns))
	}
	all := make([]int, n)
	for i := range all {
		all[i] = i + 1
	}
	return append(steps, j.bindStep(all, func(int) string { return "" }))
}

// create enables the VFs and checks that they came out right.
func (j *job) create(e *plan.Exec) error {
	n := len(j.want.VFs)
	if err := j.attr(e, pci.Dev(j.bdf, "sriov_numvfs"), strconv.Itoa(n)); err != nil {
		return explain(e, err)
	}
	l := look(e.Host, pci.Read(e.Host, j.bdf))
	if len(l.g.VFs) != n {
		return i18n.Err("Pedí %d particiones y el kernel creó %d.", "%d partitions were requested and the kernel created %d.", n, len(l.g.VFs))
	}
	if len(l.broken) > 0 {
		return i18n.Err("El driver creó las particiones sin los recursos que necesitan. Reinicia el host y vuelve a intentarlo.", "The driver created the partitions without the resources they need. Restart the host and try again.")
	}
	var shared []int
	for i, v := range l.g.VFs {
		if j.want.VFs[i].Driver == "vfio-pci" && (v.IOMMUGroup == "" || len(pci.GroupPeers(e.Host, v.BDF)) > 0) {
			shared = append(shared, v.N)
		}
		if want := j.window[n-1]; v.Bar < want {
			e.Warn("VF %d has a window of %d MiB instead of the expected %d MiB", v.N, v.Bar/mib, want/mib)
		}
	}
	if len(shared) > 0 {
		title, body, fix := notIsolated(e.Host, shared)
		return &i18n.Error{Text: msg("%s. %s %s", "%s. %s %s", title, body, fix)}
	}
	return nil
}

// turnStep sets the turns of some functions. The cutoff goes first: a turn
// without one lets a hung machine keep the GPU.
func (j *job) turnStep(fns []int) plan.Step {
	var ops []op
	for _, fn := range fns {
		eq, pt := turns(j.want, fn)
		for _, f := range j.turns(fn, timeout) {
			ops = append(ops, j.number(f, int64(pt)))
		}
		for _, f := range j.turns(fn, quantum) {
			ops = append(ops, j.number(f, int64(eq)))
		}
	}
	return step(i18n.T("Fijar los turnos de GPU de cada una y del host", "Set the GPU turns of each one and of the host"), ops...)
}

// bindStep hands VFs over to their drivers; now tells the current one.
func (j *job) bindStep(ns []int, now func(int) string) plan.Step {
	ops := []op{j.free(ns), j.autoprobe(1)}
	loaded := map[string]bool{"none": true}
	for _, n := range ns {
		driver := j.want.VFs[n-1].Driver
		o := op{pci.BindCommands(j.address(n), now(n), driver), func(e *plan.Exec) error {
			vf := pci.VF(e.Host, j.bdf, n)
			if vf == "" {
				return i18n.Err("La partición %d ha desaparecido.", "Partition %d has disappeared.", n)
			}
			return j.bind(e, vf, driver)
		}}
		if !loaded[driver] && !j.h.Exists("/sys/bus/pci/drivers/"+driver) {
			o.show = append([]string{"modprobe " + driver}, o.show...)
		}
		loaded[driver] = true
		ops = append(ops, o)
	}
	return step(i18n.T("Entregar cada partición a su destino", "Hand each partition over to its purpose"), ops...)
}

// adjustment changes only what differs, on VFs that stay.
func (j *job) adjustment() (steps []plan.Step) {
	bind := slices.Clone(j.d.driver)
	now := func(n int) string { return j.g.VFs[n-1].Driver }
	if len(j.d.vram) > 0 {
		ops := []op{j.free(j.d.vram)}
		// The driver of a VF learns its VRAM when it starts: xe has to let go first.
		released := map[int]bool{}
		for _, n := range j.d.vram {
			if vf := j.address(n); now(n) == "xe" {
				released[n] = true
				ops = append(ops, op{pci.BindCommands(vf, "xe", "none"), func(e *plan.Exec) error { return j.bind(e, vf, "none") }})
				bind = append(bind, n)
			}
		}
		// The firmware refuses to change a VF that ran since its last reset.
		for _, n := range j.d.vram {
			if f := pci.Dev(j.address(n), "reset"); j.h.Exists(f) {
				ops = append(ops, op{[]string{echo("1", f)}, func(e *plan.Exec) error { return j.attr(e, f, "1") }})
			}
		}
		// Those that shrink go first, to make room for the others.
		order := slices.Clone(j.d.vram)
		grow := func(n int) int64 { return j.want.VFs[n-1].VRAMMiB*mib - j.vram[n] }
		slices.SortStableFunc(order, func(a, b int) int { return int(grow(a)/mib - grow(b)/mib) })
		for _, n := range order {
			ops = append(ops, j.number(j.quota(n), j.want.VFs[n-1].VRAMMiB*mib))
		}
		steps = append(steps, step(msg("%s: cambiar la VRAM", "%s: change the VRAM", vfs(j.d.vram)), ops...))
		before := now
		now = func(n int) string {
			if released[n] {
				return ""
			}
			return before(n)
		}
	}
	if len(j.d.sched) > 0 {
		steps = append(steps, j.turnStep(j.d.sched))
	}
	if len(bind) > 0 {
		slices.Sort(bind)
		steps = append(steps, j.bindStep(slices.Compact(bind), now))
	}
	return steps
}

// undo leaves no half-done sharing after a failure. New VFs are removed; changes
// to existing ones are taken back, because others may be in use.
func (j *job) undo(e *plan.Exec) {
	switch {
	case !j.begun:
		return
	case j.stuck:
		e.Warn("the kernel is not answering: nothing else was touched")
		return
	case j.d.create:
		e.Log("removing the unfinished VFs")
		if err := errors.Join(j.clear(e), j.autoprobe(1).run(e)); err != nil {
			e.Warn("%v", err)
		}
		return
	}
	e.Log("going back to the previous values")
	back := &job{live: read(e.Host, j.bdf), want: j.current()}
	back.d = back.diff(back.want)
	for _, s := range back.adjustment() {
		if err := s.Run(e); err != nil {
			e.Warn("%v", err)
		}
	}
}

// current writes the state of the card as a configuration.
func (l *live) current() model.SRIOVConfig {
	var c model.SRIOVConfig
	c.HostQuantumMS, c.HostTimeoutUS, _ = l.turnsOf(0)
	for i, v := range l.g.VFs {
		eq, pt, _ := l.turnsOf(i + 1)
		c.VFs = append(c.VFs, model.VFConfig{VRAMMiB: max(0, l.vram[i+1]) / mib, QuantumMS: eq, TimeoutUS: pt, Driver: use(v.Driver)})
	}
	return c
}
