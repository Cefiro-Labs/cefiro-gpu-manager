package boot

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// change collects what has to be different on the host, turns it into the steps
// of a plan, and knows how to put everything back if one of them fails.
type change struct {
	p *plan.Plan
	m *machine

	files   []file   // final content of files
	gone    []string // files to delete
	edits   []edit   // kernel parameters
	units   []string // services to disable
	service []func() // steps of the boot service, once its files are there

	// How three things will be at the next boot. They start as they are.
	held     []entry  // devices reserved in the initramfs
	isolated []string // cards that TrueNAS reserves
	svc      service

	image  bool // the initramfs must be rebuilt
	marked bool // our script must be inside
	vfio   bool // and vfio-pci too

	undo []func(*plan.Exec) // last done, first undone
	redo []func(*plan.Exec) // generated files, built again once the sources are back
	left bool               // a command took too long and goes on by itself
}

func newChange(m *machine, p *plan.Plan) *change {
	c := &change{p: p, m: m, held: m.held, isolated: m.nas.Isolated, svc: m.svc}
	if m.image != nil {
		c.marked, c.vfio = len(m.held) > 0, anyVFIO(m.held)
	}
	p.OnFailure = c.rollback
	return c
}

func (c *change) rollback(e *plan.Exec) {
	if len(c.undo)+len(c.redo) == 0 {
		return
	}
	e.Log("putting everything back as it was")
	for _, f := range slices.Backward(c.undo) {
		f(e)
	}
	if c.left {
		e.Warn("a command is still running on the host, so the boot files were not built again. Do not restart until it ends, and then make a plan again")
		return
	}
	for _, f := range c.redo {
		f(e)
	}
}

// put sets the final content of a file.
func (c *change) put(f file) {
	for i := range c.files {
		if c.files[i].path == f.path {
			c.files[i] = f
			return
		}
	}
	c.files = append(c.files, f)
}

// patch changes a text file on top of the changes already collected.
func (c *change) patch(title i18n.Text, p string, f func(string) string) {
	now := text(c.m.h, p)
	for _, o := range c.files {
		if o.path == p {
			now = o.content
		}
	}
	c.put(file{title, p, f(now)})
}

// planned is the host with the files as the plan will leave them.
type planned struct {
	host.Host
	files map[string]string
}

func (p planned) ReadFile(f string) ([]byte, error) {
	if t, ok := p.files[f]; ok {
		return []byte(t), nil
	}
	return p.Host.ReadFile(f)
}

// after is how the host will start once the plan is done.
func (c *change) after() *machine {
	m := *c.m
	files := map[string]string{}
	for _, p := range c.gone {
		files[p] = ""
	}
	for _, f := range c.files {
		files[f.path] = f.content
	}
	m.h, m.held, m.nas.Isolated, m.svc = planned{m.h, files}, c.held, c.isolated, c.svc
	if line, err := apply(m.line, c.edits); err == nil {
		m.line = line
	}
	m.rivals = slices.DeleteFunc(slices.Clone(m.rivals), func(r rival) bool { return slices.Contains(c.units, r.name) })
	return &m
}

// perm says how a file is written: scripts and programs can be executed.
func perm(content string) fs.FileMode {
	if strings.HasPrefix(content, "#!") || strings.HasPrefix(content, "\x7fELF") {
		return 0o755
	}
	return 0o644
}

// ours reports whether a file is one that only Cefiro writes.
func ours(p string) bool {
	return strings.Contains(p, "cefiro-gpu-manager") || path.Base(p) == configName || path.Base(p) == sumName
}

// access is who may use a file: its mode, and its owner as "uid:gid".
type access struct {
	mode  fs.FileMode
	owner string
}

func accessOf(e *plan.Exec, p string) (access, error) {
	s, err := ask(e.Ctx, e.Host, "stat", "-L", "-c", "%a %u:%g", p)
	mode, owner, _ := strings.Cut(s, " ")
	n, bad := strconv.ParseUint(mode, 8, 32)
	return access{fs.FileMode(n) & fs.ModePerm, owner}, errors.Join(err, bad)
}

// replace writes a file of the person and leaves it with the access it had: cron
// ignores a crontab that others can read, and a script that could not run was
// turned off on purpose.
func (a access) replace(e *plan.Exec, p string, write func(fs.FileMode) error) error {
	if err := write(a.mode); err != nil {
		return err
	}
	if now, err := accessOf(e, p); err != nil || now.owner == a.owner {
		return err
	}
	_, err := e.Command(onHost("chown", a.owner, p))
	if err != nil {
		var st syscall.Statfs_t
		if rp := e.Host.RealPath(p); rp != "" && syscall.Statfs(path.Dir(rp), &st) == nil && st.Type == 0x4d44 {
			return nil // vfat ESPs do not support POSIX ownership
		}
	}
	return err
}

// remember keeps a file as it is, to put it back if something fails. was is its
// access when it belongs to the person.
func (c *change) remember(e *plan.Exec, p string) (was *access, err error) {
	old, missing := e.Host.ReadFile(p)
	if missing != nil && !errors.Is(missing, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading %s before changing it: %w", p, missing)
	}
	if missing != nil {
		if _, err := e.Host.Readlink(p); err == nil {
			return nil, fmt.Errorf("cannot back up dangling link %s", p)
		}
	}
	if missing == nil && !ours(p) {
		a, err := accessOf(e, p)
		if err != nil {
			return nil, err
		}
		was = &a
	}
	c.undo = append(c.undo, func(e *plan.Exec) {
		var failed error
		write := func(m fs.FileMode) error { return e.Host.WriteFile(p, old, m) }
		switch {
		case missing != nil:
			failed = e.Host.Remove(p)
		case was != nil:
			failed = was.replace(e, p, write)
		default:
			failed = write(perm(string(old)))
		}
		if failed != nil {
			e.Warn("%s could not be put back: %v", p, failed)
		}
	})
	return was, nil
}

// write adds the step that leaves a file with a content, if it does not have it.
func (c *change) write(f file) {
	if b, err := c.m.h.ReadFile(f.path); err == nil && string(b) == f.content {
		return
	}
	s := plan.FileStep(f.title, f.path, f.content, perm(f.content))
	s.Run = func(e *plan.Exec) error {
		was, err := c.remember(e, f.path)
		if err != nil {
			return err
		}
		if c.m.info.Platform == model.Unraid { // where /etc lives in memory
			if err := backup(e, unraidDir+"/backup", f.path); err != nil {
				return err
			}
		}
		write := func(m fs.FileMode) error { return plan.FileStep(f.title, f.path, f.content, m).Run(e) }
		if n := path.Base(f.path); n == configName || n == sumName {
			// Written again and again: keeping every copy would only pile up.
			write = func(m fs.FileMode) error {
				e.Log("writing %s", f.path)
				return e.Host.WriteFile(f.path, []byte(f.content), m)
			}
		}
		if was != nil {
			err = was.replace(e, f.path, write)
		} else {
			err = write(perm(f.content))
		}
		if err != nil {
			return err
		}
		return same(e.Host, f.path, f.content)
	}
	c.p.Add(s)
}

// backup keeps a file that somebody else wrote, before it is changed or deleted.
func backup(e *plan.Exec, dir, p string) error {
	old := text(e.Host, p)
	if old == "" || strings.Contains(p, "cefiro-gpu-manager") || strings.Contains(old, "cefiro-gpu-manager") {
		return nil
	}
	bak := dir + "/" + strings.ReplaceAll(strings.Trim(p, "/"), "/", "__") + "." + time.Now().Format("20060102-150405")
	e.Log("keeping a copy of %s in %s", p, bak)
	return e.Host.WriteFile(bak, []byte(old), 0o600)
}

func same(h host.Host, p, content string) error {
	if b, err := h.ReadFile(p); err != nil {
		return err
	} else if string(b) != content {
		return i18n.Err("%s no ha quedado como debía.", "%s did not end up as it should.", p)
	}
	return nil
}

// remove adds the step that deletes files. Directories go last and only if empty.
func (c *change) remove(title i18n.Text, paths ...string) {
	paths = slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return !c.m.h.Exists(p) })
	if len(paths) == 0 {
		return
	}
	s := plan.Step{Title: title}
	for _, p := range paths {
		if _, err := c.m.h.ReadDir(p); err == nil {
			s.Commands = append(s.Commands, "rmdir "+host.Quote(p))
		} else {
			s.Commands = append(s.Commands, "rm -f "+host.Quote(p))
		}
	}
	s.Run = func(e *plan.Exec) error {
		for _, p := range paths {
			if in, err := e.Host.ReadDir(p); err == nil {
				if len(in) > 0 {
					e.Log("%s is not empty: left there", p)
					continue
				}
			} else {
				if _, err := c.remember(e, p); err != nil {
					return err
				}
				dir := plan.BackupDir
				if c.m.info.Platform == model.Unraid {
					dir = unraidDir + "/backup"
				}
				if err := backup(e, dir, p); err != nil {
					return err
				}
			}
			e.Log("removing %s", p)
			if err := e.Host.Remove(p); err != nil {
				return err
			}
		}
		return nil
	}
	c.p.Add(s)
}

// run adds a step with commands of the host that must not be cut short. check
// looks at the result.
func (c *change) run(title i18n.Text, check func(*plan.Exec) error, before func(), cmds ...host.Cmd) {
	s := plan.CmdStep(title, cmds...)
	s.NoCancel = true
	run := s.Run
	s.Run = func(e *plan.Exec) error {
		before()
		if err := run(e); err != nil {
			c.left = errors.Is(err, host.ErrLeftRunning)
			return err
		}
		if check != nil {
			return check(e)
		}
		return nil
	}
	c.p.Add(s)
}

// command adds a step whose effect other commands undo.
func (c *change) command(title i18n.Text, check func(*plan.Exec) error, back []host.Cmd, cmds ...host.Cmd) {
	c.run(title, check, func() { c.undo = append(c.undo, repeat(back)) }, cmds...)
}

// generate adds a step that builds something from files changed before: going back
// is running it again when the files are back.
func (c *change) generate(title i18n.Text, cmds ...host.Cmd) {
	for i := range cmds {
		cmds[i].MustFinish = true // half an image does not boot
	}
	c.run(title, nil, func() { c.redo = append(c.redo, repeat(cmds)) }, cmds...)
}

func repeat(cmds []host.Cmd) func(*plan.Exec) {
	return func(e *plan.Exec) {
		for _, cmd := range cmds {
			if _, err := e.Command(cmd); err != nil {
				e.Warn("%s failed while going back: %v. If the host does not start as expected, add cefiro-gpu-manager.off=1 to the kernel command line from the boot menu", cmd, err)
			}
		}
	}
}

// finish turns what has been collected into steps: first the files, then what is
// generated from them, and last the checks.
func (c *change) finish() error {
	if err := c.kernelLine(); err != nil {
		return err
	}
	for _, f := range c.files {
		if f.content == "" {
			c.gone = append(c.gone, f.path)
			continue
		}
		c.write(f)
	}
	c.remove(i18n.T("Quita los archivos que ya no hacen falta", "Removes the files that are no longer needed"), c.gone...)
	c.restorecon()
	for _, u := range c.units {
		c.command(i18n.F("Desactiva %s, que también reparte la tarjeta al arrancar", "Disables %s, which also splits the card at boot", u), nil,
			[]host.Cmd{c.m.rival(u).start}, c.m.rival(u).stop)
	}
	for _, f := range c.service {
		f()
	}
	c.generated()
	return nil
}

// restorecon gives new files the label that SELinux expects for their place.
func (c *change) restorecon() {
	if !c.m.h.Exists("/sys/fs/selinux/enforce") || !host.HasCommand(c.m.h, "restorecon") {
		return
	}
	var paths []string
	for _, s := range c.p.Steps {
		if s.File != "" {
			paths = append(paths, s.File)
		}
	}
	if len(paths) > 0 {
		c.run(i18n.T("Pone a los archivos la etiqueta de seguridad que espera SELinux", "Gives the files the security label SELinux expects"), nil, func() {},
			onHost("restorecon", append([]string{"-v"}, paths...)...))
	}
}

// generated adds the steps that rebuild GRUB's menu and the initramfs.
func (c *change) generated() {
	m := c.m
	if len(c.edits) > 0 && m.loader == "grub" && !m.usesGrubby() {
		cmd := onHost("update-grub")
		if !host.HasCommand(m.h, "update-grub") {
			cfg := grubConfig(m.h)
			name := "grub-mkconfig"
			if !host.HasCommand(m.h, name) {
				name = "grub2-mkconfig"
			}
			cmd = onHost(name, "-o", cfg)
		}
		c.generate(i18n.T("Regenera el menú de arranque", "Rebuilds the boot menu"), cmd)
	}
	// A unified kernel image carries the command line inside.
	uki := len(c.edits) > 0 && m.loader == "systemd-boot" && m.image != nil && (m.image.name == "mkinitcpio" || m.image.name == "dracut") && len(entryFiles(m.h)) == 0
	if c.image || uki {
		c.generate(i18n.T("Rehace la imagen de arranque de todos los kernels (puede tardar unos minutos)", "Rebuilds the boot image of every kernel (it may take a few minutes)"), m.image.rebuild)
	}
	if c.image {
		s := plan.Step{Title: i18n.T("Comprueba que la imagen lleva el cambio dentro", "Checks that the change is inside the image"), Run: c.checkImages}
		for _, p := range m.image.images(m.h) {
			not := ""
			if !c.marked {
				not = "-c "
			}
			s.Commands = append(s.Commands, fmt.Sprintf("%s %s | grep %s%s", m.image.lister, host.Quote(p), not, m.image.marker))
		}
		c.p.Add(s)
	}
	if (c.image || len(c.edits) > 0) && m.h.Exists("/etc/kernel/proxmox-boot-uuids") {
		c.generate(i18n.T("Copia el arranque a las particiones EFI", "Copies the boot files to the EFI partitions"), onHost("proxmox-boot-tool", "refresh"))
	}
	if len(c.edits) > 0 {
		c.p.Add(plan.Step{Title: i18n.T("Comprueba la línea de arranque", "Checks the boot command line"), Run: c.checkLine})
	}
}

// checkLine reads the boot configuration again and looks for every change.
func (c *change) checkLine(e *plan.Exec) error {
	m := *c.m
	m.h, m.ctx = e.Host, e.Ctx
	if m.info.Platform == model.TrueNAS {
		if m.readNAS(); m.nas.err != nil {
			return m.nas.err
		}
	}
	line := m.nextLine()
	e.Log("next boot: %s", line)
	for _, d := range c.edits {
		if has(line, d.param) == d.on {
			continue
		}
		if d.on {
			return i18n.Err("«%s» no ha llegado a la configuración de arranque: otro archivo la está sustituyendo.",
				"\"%s\" did not make it to the boot configuration: another file overrides it.", d.String())
		}
		return i18n.Err("«%s» sigue en la configuración de arranque: lo añade otro archivo que no conozco.",
			"\"%s\" is still in the boot configuration: another file that I do not know adds it.", d.String())
	}
	return nil
}

// kernelLine plans the changes in the kernel parameters, each host in its way.
func (c *change) kernelLine() error {
	m := c.m
	c.edits = slices.DeleteFunc(c.edits, func(e edit) bool { return has(m.line, e.param) == e.on })
	if len(c.edits) == 0 {
		return nil
	}
	title := i18n.T("Cambia los parámetros del kernel sin tocar el resto de la línea", "Changes the kernel parameters and leaves the rest of the line alone")
	damaged := func(p string, err error) error {
		return i18n.Err("No entiendo del todo %s (%v) y prefiero no tocarlo. Revísalo a mano.", "I do not fully understand %s (%v) and I would rather not touch it. Check it by hand.", p, err)
	}
	switch {
	case m.loader == "truenas":
		now, err := apply(m.nas.Options, c.edits)
		if err != nil {
			return damaged("kernel_extra_options", err)
		}
		set := func(v string) host.Cmd {
			return onHost("midclt", "call", "system.advanced.update", jsonText(map[string]string{"kernel_extra_options": strings.TrimSpace(v)}))
		}
		c.command(title, nil, []host.Cmd{set(m.nas.Options)}, set(now))
	case m.loader == "unraid":
		for _, f := range []struct {
			path string
			pick func(string) int
		}{{syslinuxCfg, syslinuxLine}, {unraidGrub, unraidGrubLine}} {
			old := text(m.h, f.path)
			if old == "" {
				continue
			}
			now, err := editLines(old, c.edits, f.pick)
			if err != nil {
				return damaged(f.path, err)
			}
			c.put(file{title, f.path, now})
		}
	case m.usesGrubby():
		now, err := apply(m.line, c.edits)
		if err != nil {
			return damaged("/boot/loader/entries", err)
		}
		c.command(title, nil, []host.Cmd{grubby(now, m.line, c.edits)}, grubby(m.line, now, c.edits))
	case m.loader == "grub":
		old := m.grubFiles()
		now, err := editGrub(old, c.edits)
		if err != nil {
			return damaged("/etc/default/grub", err)
		}
		for i, f := range now {
			if f.text != old[i].text {
				c.put(file{title, f.path, f.text})
			}
		}
	default:
		if files := m.lineFiles(); len(files) > 0 {
			contents := make([]string, len(files))
			for i, p := range files {
				contents[i] = text(m.h, p)
			}
			var removes, adds []edit
			for _, e := range c.edits {
				if e.on {
					adds = append(adds, e)
				} else {
					removes = append(removes, e)
				}
			}
			if len(removes) > 0 {
				for i, p := range files {
					if plainLine(contents[i]) == "" {
						continue
					}
					now, err := editPlain(contents[i], removes)
					if err != nil {
						return damaged(p, err)
					}
					contents[i] = now
				}
			}
			for _, e := range adds {
				target := -1
				for i := range files {
					if values(plainLine(contents[i]), e.key) != nil {
						target = i
					}
				}
				if target < 0 {
					for i := len(files) - 1; i >= 0; i-- {
						if plainLine(contents[i]) != "" {
							target = i
							break
						}
					}
				}
				if target < 0 {
					target = len(files) - 1
				}
				now, err := editPlain(contents[target], []edit{e})
				if err != nil {
					return damaged(files[target], err)
				}
				contents[target] = now
			}
			for i, p := range files {
				if contents[i] != text(m.h, p) {
					c.put(file{title, p, contents[i]})
				}
			}
		}
		if m.h.Exists("/etc/kernel/proxmox-boot-uuids") {
			break // its entries are generated
		}
		for _, p := range entryFiles(m.h) {
			now, err := editLines(text(m.h, p), c.edits, entryLine)
			if err != nil {
				return damaged(p, err)
			}
			c.put(file{title, p, now})
		}
	}
	return nil
}

// editPlain changes a file that holds just the command line, on its last line
// that is not a comment.
func editPlain(t string, edits []edit) (string, error) {
	lines := strings.SplitAfter(t, "\n")
	last := -1
	for i, l := range lines {
		if s := strings.TrimSpace(l); s != "" && s[0] != '#' {
			last = i
		}
	}
	for _, e := range edits {
		for i, l := range lines {
			if s := strings.TrimSpace(l); s == "" || s[0] == '#' || e.on && (i != last || has(plainLine(t), e.param)) {
				continue
			}
			now, err := apply(l, []edit{e})
			if err != nil {
				return "", err
			}
			lines[i] = now
		}
	}
	return strings.Join(lines, ""), nil
}

// grubby takes the kernels from one command line to another. Adding a parameter
// replaces every other value of the same name, so the merged one is given whole.
func grubby(from, to string, edits []edit) host.Cmd {
	var add, remove []string
	pick := func(line, key string) []string {
		var out []string
		ts, _ := tokens(line)
		for _, t := range ts {
			if k, _ := token(line[t[0]:t[1]]); norm(k) == norm(key) {
				out = append(out, line[t[0]:t[1]])
			}
		}
		return out
	}
	for _, e := range edits {
		was, is := pick(from, e.key), pick(to, e.key)
		for _, t := range is {
			if !slices.Contains(add, t) {
				add = append(add, t)
			}
		}
		if len(is) == 0 {
			remove = append(remove, was...)
		}
	}
	args := []string{"--update-kernel=ALL"}
	if len(remove) > 0 {
		args = append(args, "--remove-args="+strings.Join(remove, " "))
	}
	if len(add) > 0 {
		args = append(args, "--args="+strings.Join(add, " "))
	}
	return onHost("grubby", args...)
}
