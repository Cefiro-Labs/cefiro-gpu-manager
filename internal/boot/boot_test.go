package boot

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

const program = "\x7fELF this is Cefiro"

func TestMain(m *testing.M) {
	running = func() string { return sum([]byte(program)) }
	os.Exit(m.Run())
}

// rig is a simulated host with the app on top.
type rig struct {
	*testing.T
	h     *sim.Host
	store *config.Store
	self  Self
	eng   *plan.Engine
}

func newRig(t *testing.T, o sim.Options, prepare ...func(*sim.Host)) *rig {
	t.Helper()
	if o.Cards == nil {
		o.Cards = []sim.CardOptions{sim.B50(3)}
	}
	h := sim.New(o)
	for _, f := range prepare {
		f(h)
	}
	for _, sh := range []string{"sh", "bash"} { // a real one, for scripts to be checked for real
		h.Handle(sh, func(_ context.Context, c host.Cmd) (host.Result, error) {
			cmd := exec.Command("sh", c.Args...)
			cmd.Stdin = c.Stdin
			if out, err := cmd.CombinedOutput(); err != nil {
				return host.Result{Code: 2, Stderr: string(out)}, nil
			}
			return sim.OK("")
		})
	}
	h.Changes()
	bin := filepath.Join(t.TempDir(), "cefiro-gpu-manager")
	if err := os.WriteFile(bin, []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := config.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self := Self{Binary: bin, DataDir: "/mnt/tank/cefiro-gpu-manager"}
	store.Host = Copy(h, self)
	return &rig{t, h, store, self, plan.NewEngine(h, "", nil)}
}

// follow is what the server does before every plan.
func (r *rig) follow() {
	r.Helper()
	if _, err := r.store.Follow(); err != nil {
		r.Fatal(err)
	}
}

func (r *rig) info() model.HostInfo { return Host(context.Background(), r.h) }

func (r *rig) gpu(bus ...int) *model.GPU {
	r.Helper()
	gpus := pci.Discover(r.h)
	guests.Fill(r.h, gpus)
	if len(bus) == 0 {
		return gpus[0]
	}
	i := slices.IndexFunc(gpus, func(g *model.GPU) bool { return g.BDF == bdf(bus[0]) })
	return gpus[i]
}

func bdf(bus int) string {
	return "0000:" + string("0123456789abcdef"[bus>>4]) + string("0123456789abcdef"[bus&15]) + ":00.0"
}

func (r *rig) state() model.BootState {
	return State(context.Background(), r.h, r.info(), pci.Discover(r.h), r.store.Get(), Seen{})
}

func (r *rig) mode(m model.Mode, bus ...int) *plan.Plan {
	r.Helper()
	r.follow()
	p, err := PlanMode(context.Background(), r.h, r.info(), r.gpu(bus...), Choice{Mode: m}, r.self, r.store)
	if err != nil {
		r.Fatal(err)
	}
	r.checkText(p)
	return p
}

// checkText looks for what a person would find missing in a plan.
func (r *rig) checkText(p *plan.Plan) {
	r.Helper()
	if p.Title.Empty() || p.Fingerprint == nil {
		r.Errorf("incomplete plan: %+v", p)
	}
	for _, n := range slices.Concat(p.Notices, p.AfterDo) {
		if n.Code == "" || n.Level == "" || n.Title.ES == "" || n.Title.EN == "" || n.Body.ES == "" || n.Body.EN == "" {
			r.Errorf("incomplete notice: %+v", n)
		}
		if strings.Contains(n.Body.ES+n.Body.EN+n.Fix.ES+n.Fix.EN+n.Title.ES+n.Title.EN, "%!") {
			r.Errorf("badly formatted: %+v", n)
		}
	}
	for _, s := range p.Steps {
		if s.Title.ES == "" || s.Title.EN == "" || len(s.Commands) == 0 && s.File == "" && !strings.Contains(s.Title.EN, "Checks") {
			r.Errorf("a step that does not say what it does: %+v", s)
		}
		for _, c := range s.Commands {
			if strings.Contains(c, "/sys/") {
				r.Errorf("a step touches the card while the host is running: %s", c)
			}
		}
	}
}

// apply runs a plan as the UI would, and returns the finished job.
func (r *rig) apply(p *plan.Plan) *plan.Job {
	r.Helper()
	r.h.Changes()
	p = r.eng.Submit(p)
	var acks []string
	for _, n := range p.Notices {
		if n.Ack {
			acks = append(acks, n.Code)
		}
	}
	j, err := r.eng.Apply(p.ID, plan.Approval{Acks: acks})
	if err != nil {
		r.Fatalf("%v: %+v", err, p.Notices)
	}
	if err := r.eng.WaitIdle(context.Background()); err != nil {
		r.Fatal(err)
	}
	for _, c := range r.h.Changes() {
		if strings.HasPrefix(c, "attr ") {
			r.Errorf("the card was touched while the host was running: %s", c)
		}
	}
	return r.eng.Job(j.ID)
}

func (r *rig) must(p *plan.Plan) {
	r.Helper()
	if j := r.apply(p); j.Status != plan.Done {
		r.Fatalf("%s: %+v\n%s", j.Status, j.Error, log(j))
	}
}

func log(j *plan.Job) string {
	var b strings.Builder
	for _, l := range j.Log {
		b.WriteString(l.Kind + ": " + l.Text + "\n")
	}
	return b.String()
}

// disk is every file that survives a restart, except our copies of what we replace.
func (r *rig) disk() map[string]string {
	out := map[string]string{}
	var walk func(string)
	walk = func(p string) {
		if t, err := r.h.Readlink(p); err == nil {
			out[p] = "-> " + t
			return
		}
		if in, err := r.h.ReadDir(p); err == nil {
			for _, n := range in {
				walk(p + "/" + n)
			}
			return
		}
		out[p] = text(r.h, p)
	}
	for _, d := range []string{"/etc", "/boot", "/usr", "/data", "/lib", "/mnt", "/.esp"} {
		walk(d)
	}
	maps.DeleteFunc(out, func(p, _ string) bool {
		return strings.HasPrefix(p, plan.BackupDir) || strings.HasPrefix(p, unraidDir+"/backup")
	})
	for p, t := range out { // TrueNAS's database counts the scripts it has ever had
		if strings.HasSuffix(p, "freenas-v1.db") {
			out[p] = counter.ReplaceAllString(strings.ReplaceAll(t, "null", "[]"), "")
		}
	}
	return out
}

var counter = regexp.MustCompile(`,"last":\d+`)

func (r *rig) sameDisk(was map[string]string) {
	r.Helper()
	now := r.disk()
	for p := range now {
		if _, ok := was[p]; !ok {
			r.Errorf("left behind: %s", p)
		}
	}
	for p, t := range was {
		if now[p] != t {
			r.Errorf("%s:\n%s\nwas:\n%s", p, now[p], t)
		}
	}
}

func notice(p *plan.Plan, code string) *plan.Notice {
	for i, n := range p.Notices {
		if n.Code == code {
			return &p.Notices[i]
		}
	}
	return nil
}

func codes(p *plan.Plan) []string {
	var out []string
	for _, n := range p.Notices {
		out = append(out, n.Code)
	}
	return out
}

var drivers = map[model.Mode]string{model.ModeXe: "xe", model.ModeSRIOV: "xe", model.ModeVFIO: "vfio-pci", model.ModeNone: ""}

type system struct {
	name    string
	opt     sim.Options
	prepare []func(*sim.Host)
	loader  string
	image   string
}

var systems = []system{
	{"proxmox grub", sim.Options{}, nil, "grub", "initramfs-tools"},
	{"proxmox zfs", sim.Options{}, []func(*sim.Host){(*sim.Host).SystemdBoot}, "systemd-boot", "initramfs-tools"},
	{"debian", sim.Options{Platform: model.Debian, Intel: true}, nil, "grub", "initramfs-tools"},
	{"ubuntu dracut", sim.Options{Platform: model.Debian}, []func(*sim.Host){(*sim.Host).Dracut}, "grub", "dracut"},
	{"fedora", sim.Options{Platform: model.Fedora}, nil, "grub", "dracut"},
	{"suse", sim.Options{Platform: model.SUSE}, nil, "grub", "dracut"},
	{"arch", sim.Options{Platform: model.Arch}, nil, "systemd-boot", "mkinitcpio"},
	{"truenas", sim.Options{Platform: model.TrueNAS}, nil, "truenas", "initramfs-tools"},
	{"unraid", sim.Options{Platform: model.Unraid}, nil, "unraid", ""},
}

func TestEveryModeEverywhere(t *testing.T) {
	for _, s := range systems {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, s.opt, s.prepare...)
			st := r.state()
			if !st.Supported || st.Bootloader != s.loader || st.Initramfs != s.image {
				t.Fatalf("%+v", st)
			}
			if c := st.Cards[0]; c.Now != model.ModeXe || c.Next != model.ModeXe || len(c.Conflicts) != 0 {
				t.Fatalf("a clean host: %+v", c)
			}
			clean := r.disk()
			for _, m := range []model.Mode{model.ModeVFIO, model.ModeXe, model.ModeNone, model.ModeSRIOV, model.ModeVFIO, model.ModeNone, model.ModeVFIO, model.ModeSRIOV, model.ModeXe} {
				p := r.mode(m)
				if p.Blocked() {
					t.Fatalf("%s: %+v", m, p.Notices)
				}
				driver := r.gpu().Driver
				r.must(p)
				if now := r.gpu().Driver; now != driver {
					t.Fatalf("%s: the card went from %q to %q before the restart", m, driver, now)
				}
				if got := r.store.Get().Cards[bdf(3)].Mode; got != m {
					t.Fatalf("%s: saved %q", m, got)
				}
				c := r.state().Cards[0]
				if c.Next != m || len(c.Conflicts) != 0 {
					t.Fatalf("%s: before the restart: %+v", m, c)
				}
				if again := r.mode(m); len(again.Steps) != 0 || !slices.Contains(codes(again), "nothing") {
					t.Fatalf("%s: doing it twice is not free: %+v", m, again.Steps)
				}
				if m == model.ModeVFIO && s.name != "truenas" {
					if o := r.h.BootOverride(bdf(4)); o != "vfio-pci" {
						t.Errorf("the sound device gets %q", o)
					}
				} else if o := r.h.BootOverride(bdf(4)); o != "" {
					t.Errorf("%s: the sound device gets %q", m, o)
				}
				r.h.Reboot(false)
				if d := r.gpu().Driver; d != drivers[m] {
					t.Fatalf("%s: started with %q", m, d)
				}
				if st := r.state(); st.Cards[0].Now != m && !(m == model.ModeSRIOV && st.Cards[0].Now == model.ModeXe) || st.Cards[0].Next != m {
					t.Fatalf("%s: after the restart: %+v", m, st.Cards[0])
				}
			}
			// The last one was xe: only the boot service is left.
			p, err := PlanService(context.Background(), r.h, r.info(), false, r.self, r.store)
			if err != nil {
				t.Fatal(err)
			}
			r.must(p)
			if r.sameDisk(clean); t.Failed() {
				t.Log(p.Steps)
			}
		})
	}
}

// With the host unreachable, one word in the boot menu brings the card back.
func TestWayOut(t *testing.T) {
	for _, s := range systems {
		if s.name == "truenas" || s.name == "unraid" {
			continue // they reserve the card in their own way
		}
		t.Run(s.name, func(t *testing.T) {
			s.opt.Cards = []sim.CardOptions{sim.B50(3)}
			s.opt.Cards[0].BootVGA = true
			r := newRig(t, s.opt, s.prepare...)
			p := r.mode(model.ModeVFIO)
			if p.Risk != plan.RiskDanger || !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "display" && n.Ack }) {
				t.Errorf("no warning about the screen: %+v", p)
			}
			if !strings.Contains(p.Rollback.ES, "cefiro-gpu-manager.off=1") || !strings.Contains(p.Rollback.EN, "cefiro-gpu-manager.off=1") {
				t.Errorf("%+v", p.Rollback)
			}
			r.must(p)
			m := read(context.Background(), r.h, r.info(), nil)
			c := newChange(m, &plan.Plan{})
			c.edits = []edit{{off, true}}
			if err := c.finish(); err != nil {
				t.Fatal(err)
			}
			c.p.Title = script
			r.must(c.p)
			if n := r.state().Cards[0]; n.Next != model.ModeXe || len(n.Conflicts) != 1 || n.Conflicts[0].Line != "cefiro-gpu-manager.off=1" {
				t.Errorf("%+v", n)
			}
			r.h.Reboot(false)
			if d := r.gpu().Driver; d != "xe" {
				t.Errorf("started with %q", d)
			}
			// Choosing the mode again takes the brake off.
			r.must(r.mode(model.ModeVFIO))
			r.h.Reboot(false)
			if d := r.gpu().Driver; d != "vfio-pci" {
				t.Errorf("started with %q", d)
			}
		})
	}
}

func TestTwins(t *testing.T) {
	for _, s := range systems {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			s.opt.Cards = []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
			r := newRig(t, s.opt, s.prepare...)
			p := r.mode(model.ModeVFIO, 0x43)
			if !slices.Contains(codes(p), "twins") {
				t.Errorf("%v", codes(p))
			}
			r.must(p)
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "xe" || b != "vfio-pci" {
				t.Fatalf("%q %q", a, b)
			}
			none := r.mode(model.ModeNone, 3)
			if s.loader == "truenas" || s.loader == "unraid" {
				if !none.Blocked() {
					t.Error("both cards would lose their driver")
				}
				return
			}
			r.must(none)
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "" || b != "vfio-pci" {
				t.Fatalf("%q %q", a, b)
			}
			r.must(r.mode(model.ModeXe, 0x43))
			r.h.Reboot(false)
			if a, b := r.gpu(3).Driver, r.gpu(0x43).Driver; a != "" || b != "xe" {
				t.Fatalf("%q %q", a, b)
			}
		})
	}
}

// The addresses move when the hardware changes: the script must not reserve
// whatever has taken the place of the card.
func TestAnotherDeviceAtTheAddress(t *testing.T) {
	r := newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
	r.must(r.mode(model.ModeVFIO, 3))
	a, b := r.h.Cards[0], r.h.Cards[1]
	a.Opt.Device, a.Opt.SubVendor, a.Opt.SubDevice, b.Opt.Device, b.Opt.SubVendor, b.Opt.SubDevice = b.Opt.Device, b.Opt.SubVendor, b.Opt.SubDevice, a.Opt.Device, a.Opt.SubVendor, a.Opt.SubDevice
	r.h.Reboot(true)
	if d := r.gpu(3).Driver; d != "xe" {
		t.Errorf("the B60 was reserved instead: %q", d)
	}
	if c := r.state().Cards[0]; c.Next != model.ModeXe {
		t.Errorf("%+v", c)
	}
}

// The card moves to another slot, or leaves the machine, and its reservation stays.
func TestReservationLeftBehind(t *testing.T) {
	const old, stale = "0000:03:00.0", "8086:e212/8086:1114"
	for _, s := range systems {
		if s.image == "" || s.name == "truenas" {
			continue // there the reservation is a list of the system
		}
		for _, how := range []string{"cleanup", "removed", "xe", "vfio"} {
			t.Run(s.name+" "+how, func(t *testing.T) {
				s.opt.Cards = []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
				r := newRig(t, s.opt, s.prepare...)
				clean := r.disk()
				r.must(r.mode(model.ModeVFIO, 3))
				if st := r.state(); st.Stale == nil || len(st.Stale) != 0 {
					t.Fatalf("%#v", st.Stale)
				}
				r.h.Cards[0].Opt.Bus, r.h.Cards[0].BDF = 0x23, bdf(0x23)
				if how == "removed" {
					r.h.Cards = r.h.Cards[1:]
				}
				r.h.Reboot(true)
				if st := r.state().Stale; len(st) != 1 || st[0] != (model.StaleEntry{BDF: old, IDs: stale, Mode: model.ModeVFIO}) {
					t.Fatalf("%+v", st)
				}
				var p *plan.Plan
				switch how {
				case "xe", "vfio":
					p = r.mode(model.Mode(how), 0x23)
				default:
					var err error
					if p, err = PlanCleanup(context.Background(), r.h, r.info(), r.self, r.store); err != nil {
						t.Fatal(err)
					}
					if r.checkText(p); p.After != plan.NoReboot || len(p.Changes) != 1 || !strings.Contains(p.Changes[0].Label.ES, old) {
						t.Errorf("%+v", p)
					}
				}
				if n := notice(p, "stale"); n == nil || !strings.Contains(n.Body.ES, old) || !strings.Contains(n.Body.EN, stale) {
					t.Errorf("%+v", p.Notices)
				}
				r.must(p)
				if st := r.state().Stale; len(st) != 0 {
					t.Errorf("%+v", st)
				}
				m := read(context.Background(), r.h, r.info(), pci.Discover(r.h))
				if how == "vfio" {
					if len(m.held) != 2 || m.held[0].bdf != bdf(0x23) || m.held[1].owner != bdf(0x23) {
						t.Errorf("%+v", m.held)
					}
					return
				}
				r.sameDisk(clean) // so that uninstalling is possible again
				if _, err := PlanCleanup(context.Background(), r.h, r.info(), r.self, r.store); err == nil {
					t.Error("there was nothing to remove")
				}
			})
		}
	}
	// The one of a card that is still there does not go with it.
	r := newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
	r.must(r.mode(model.ModeVFIO, 3))
	r.must(r.mode(model.ModeVFIO, 0x43))
	r.h.Cards = r.h.Cards[1:]
	r.h.Reboot(true)
	p, err := PlanCleanup(context.Background(), r.h, r.info(), r.self, r.store)
	if err != nil {
		t.Fatal(err)
	}
	r.must(p)
	r.h.Reboot(false)
	if d, a := r.gpu(0x43).Driver, r.h.BootOverride(bdf(0x44)); d != "vfio-pci" || a != "vfio-pci" {
		t.Errorf("%q %q", d, a)
	}
}

// Files of the person come out with the mode and the owner they had. Cron ignores
// a crontab that others can read, and a start-up script only runs with the execute
// permission.
func TestAccessIsKept(t *testing.T) {
	const cron, rc, driverctl = "/var/spool/cron/crontabs/root", "/etc/rc.local", "/etc/driverctl.d/0000:03:00.0"
	prepare := func(h *sim.Host) {
		h.Set(cron, "0 3 * * * /root/backup.sh\n@reboot echo 4 > /sys/bus/pci/devices/0000:03:00.0/sriov_numvfs\n")
		h.Own(cron, 0o600, "0:105")
		h.Set(rc, "#!/bin/sh\necho 4 > /sys/bus/pci/devices/0000:03:00.0/sriov_numvfs\n")
		h.Own(rc, 0o711, "0:0")
		h.Set(driverctl, "vfio-pci\n")
		h.Own(driverctl, 0o640, "0:4")
	}
	check := func(r *rig, there bool) {
		r.Helper()
		for p, want := range map[string]string{cron: "600 0:105", rc: "711 0:0", driverctl: "640 0:4"} {
			if got := r.h.Access(p); got != want && (there || p != driverctl) {
				r.Errorf("%s: %q, want %q", p, got, want)
			}
		}
	}
	r := newRig(t, sim.Options{}, prepare)
	was := r.disk()
	crontab := text(r.h, cron)
	p := r.mode(model.ModeSRIOV)
	p.Add(plan.Step{Title: script, Run: func(e *plan.Exec) error {
		if text(e.Host, cron) == crontab || e.Host.Exists(driverctl) {
			t.Error("nothing was set aside")
		}
		return errors.New("later failure")
	}})
	if j := r.apply(p); j.Status != plan.Failed {
		t.Fatal(j.Status)
	}
	r.sameDisk(was)
	if text(r.h, cron) != crontab {
		t.Error("the crontab is not the one it was")
	}
	check(r, true)
	r.must(r.mode(model.ModeSRIOV))
	check(r, false)
	if a := r.h.Access("/usr/local/sbin/cefiro-gpu-manager"); a != "755 0:0" {
		t.Errorf("our program: %q", a)
	}
	r.must(r.mode(model.ModeVFIO))
	r.h.Own(tools[0].script, 0o644, "0:0") // ours has to run whatever was there
	r.must(r.mode(model.ModeNone))
	if a := r.h.Access(tools[0].script); a != "755 0:0" {
		t.Errorf("our script: %q", a)
	}
}

// The emergency brake does not reach what TrueNAS and Unraid do by themselves,
// and what the app says about it has to be true.
func TestBrakeText(t *testing.T) {
	for platform, way := range map[model.Platform]string{model.Proxmox: "", model.TrueNAS: "Dispositivos GPU aislados", model.Unraid: "config/vfio-pci.cfg"} {
		r := newRig(t, sim.Options{Platform: platform, Cmdline: "cefiro-gpu-manager.off=1"})
		st := r.state()
		texts := []string{r.param("cefiro-gpu-manager.off=1").Body.ES}
		for _, c := range st.Cards[0].Conflicts {
			texts = append(texts, c.Explain.ES)
		}
		if len(texts) != 2 {
			t.Fatalf("%s: %+v", platform, st.Cards[0])
		}
		for _, s := range texts {
			if strings.Contains(s, "ni reservar tarjetas") != (way == "") || !strings.Contains(s, way) {
				t.Errorf("%s: %s", platform, s)
			}
		}
		// Reserving works all the same with it there.
		if n := notice(r.mode(model.ModeVFIO), "conflicts"); (n != nil) != (way == "") {
			t.Errorf("%s: %+v", platform, n)
		}
	}
}

func TestFailuresPutEverythingBack(t *testing.T) {
	broken := func(context.Context, host.Cmd) (host.Result, error) {
		return host.Result{Code: 1, Stderr: "No space left on device\n"}, nil
	}
	for _, c := range []struct {
		system  string
		command string
	}{
		{"proxmox grub", "update-initramfs"}, {"proxmox zfs", "proxmox-boot-tool"}, {"ubuntu dracut", "dracut"}, {"fedora", "dracut"}, {"arch", "mkinitcpio"},
	} {
		t.Run(c.system+" "+c.command, func(t *testing.T) {
			i := slices.IndexFunc(systems, func(s system) bool { return s.name == c.system })
			r := newRig(t, systems[i].opt, systems[i].prepare...)
			was := r.disk()
			p := r.mode(model.ModeVFIO)
			r.h.Handle(c.command, broken)
			j := r.apply(p)
			if j.Status != plan.Failed || !strings.Contains(log(j), "No space left") {
				t.Fatalf("%s\n%s", j.Status, log(j))
			}
			if r.sameDisk(was); r.store.Get().Cards[bdf(3)] != nil {
				t.Error("the mode was saved")
			}
		})
	}

	t.Run("image without the script", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		was := r.disk()
		p := r.mode(model.ModeVFIO)
		r.h.Handle("update-initramfs", func(context.Context, host.Cmd) (host.Result, error) { return sim.OK("") })
		if j := r.apply(p); j.Status != plan.Failed || !strings.Contains(j.Error.EN, "without Cefiro's script") {
			t.Fatalf("%s %+v", j.Status, j.Error)
		}
		r.sameDisk(was)
	})

	t.Run("the service cannot be enabled", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		was := r.disk()
		p := r.mode(model.ModeSRIOV)
		r.h.Handle("systemctl", broken)
		if j := r.apply(p); j.Status != plan.Failed {
			t.Fatal(j.Status)
		}
		r.sameDisk(was)
	})

	t.Run("a command that never ends", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		p := r.mode(model.ModeVFIO)
		times := 0
		r.h.Handle("update-initramfs", func(context.Context, host.Cmd) (host.Result, error) {
			times++
			return host.Result{}, host.ErrLeftRunning
		})
		j := r.apply(p)
		if j.Status != plan.Failed || times != 1 || !strings.Contains(log(j), "Do not restart until it ends") {
			t.Errorf("%s, run %d times\n%s", j.Status, times, log(j))
		}
		if r.h.Exists("/etc/initramfs-tools/scripts/init-top/00-cefiro-gpu-manager") {
			t.Error("the script was left behind")
		}
	})

	t.Run("truenas: a later step fails", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		was := r.disk()
		p := r.mode(model.ModeVFIO)
		p.Add(plan.Step{Title: script, Run: func(*plan.Exec) error { return errors.New("later failure") }})
		if j := r.apply(p); j.Status != plan.Failed {
			t.Fatal(j.Status)
		}
		r.sameDisk(was)
	})
}

func TestModeWarnings(t *testing.T) {
	noVFs, public := sim.B50(3), sim.B50(3)
	noVFs.FWData.VFs = 0
	public.FWData = sim.Public41B50
	shared := sim.B50(3)
	shared.SharedGroup = true
	screen := sim.B50(3)
	screen.BootVGA = true
	noOffer := func(h *sim.Host) {
		_ = h.WriteFile("/sys/bus/pci/devices/0000:03:00.0/sriov_totalvfs", []byte("0\n"), 0o644)
	}
	for _, c := range []struct {
		name    string
		opt     sim.Options
		prepare func(*sim.Host)
		mode    model.Mode
		want    []string
		not     []string
		blocked bool
	}{
		{"golden B50 to a VM", sim.Options{}, nil, model.ModeVFIO, []string{"staged", "firmware-from-vm", "ats"}, []string{"display", "group", "conflicts"}, false},
		{"public firmware", sim.Options{Cards: []sim.CardOptions{public}}, nil, model.ModeVFIO, []string{"staged", "ats"}, []string{"firmware-from-vm"}, false},
		{"ats already off", sim.Options{Cmdline: "pci=realloc,noats"}, nil, model.ModeVFIO, []string{"staged"}, []string{"ats"}, false},
		{"no iommu", sim.Options{}, func(h *sim.Host) { h.Drop("/sys/kernel/iommu_groups") }, model.ModeVFIO, []string{"iommu"}, nil, true},
		{"no iommu matters only for VMs", sim.Options{}, func(h *sim.Host) { h.Drop("/sys/kernel/iommu_groups") }, model.ModeNone, nil, []string{"iommu"}, false},
		{"no screen", sim.Options{Cards: []sim.CardOptions{screen}}, nil, model.ModeNone, []string{"display"}, []string{"disk-password"}, false},
		{"encrypted disk", sim.Options{Cards: []sim.CardOptions{screen}}, func(h *sim.Host) { h.Set("/etc/crypttab", "# name device key\ncryptroot UUID=1 none luks\n") }, model.ModeVFIO, []string{"display", "disk-password"}, nil, false},
		{"disk with a key file", sim.Options{Cards: []sim.CardOptions{screen}}, func(h *sim.Host) { h.Set("/etc/crypttab", "data UUID=1 /root/key luks\n") }, model.ModeVFIO, []string{"display"}, []string{"disk-password"}, false},
		{"firmware without partitions", sim.Options{Cards: []sim.CardOptions{noVFs}}, nil, model.ModeSRIOV, []string{"no-sriov"}, nil, true},
		{"kernel without partitions", sim.Options{}, noOffer, model.ModeSRIOV, []string{"no-sriov"}, nil, true},
		{"partitions turned off by an option", sim.Options{}, func(h *sim.Host) { noOffer(h); h.Set("/etc/modprobe.d/xe.conf", "options xe max_vfs=0\n") }, model.ModeSRIOV, []string{"conflicts"}, []string{"no-sriov"}, false},
		{"nothing saved yet", sim.Options{}, nil, model.ModeSRIOV, []string{"no-partition"}, []string{"staged"}, false},
		{"last graphics card of truenas", sim.Options{Platform: model.TrueNAS, Cards: []sim.CardOptions{screen}}, nil, model.ModeVFIO, []string{"last-gpu"}, nil, true},
		{"sound of truenas", sim.Options{Platform: model.TrueNAS}, nil, model.ModeVFIO, []string{"audio"}, nil, false},
		{"unknown system", sim.Options{Platform: model.OtherOS}, nil, model.ModeVFIO, []string{"unsupported"}, nil, true},
		{"suse, replaced whole", sim.Options{Platform: model.SUSE}, func(h *sim.Host) { h.Set("/usr/sbin/transactional-update", "") }, model.ModeVFIO, []string{"unsupported"}, nil, true},
		{"suse, with sdbootutil", sim.Options{Platform: model.SUSE}, func(h *sim.Host) { h.Set("/boot/efi/loader/entries/a-7.3.10.conf", "options quiet\n") }, model.ModeVFIO, []string{"unsupported"}, nil, true},
		{"immutable", sim.Options{Platform: model.Fedora}, func(h *sim.Host) { h.Set("/run/ostree-booted", "") }, model.ModeVFIO, []string{"unsupported"}, nil, true},
		{"inside a container", sim.Options{Platform: model.Debian}, func(h *sim.Host) { h.Set("/run/systemd/container", "lxc\n") }, model.ModeVFIO, []string{"unsupported"}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var f []func(*sim.Host)
			if c.prepare != nil {
				f = append(f, c.prepare)
			}
			r := newRig(t, c.opt, f...)
			p := r.mode(c.mode)
			got := codes(p)
			for _, w := range c.want {
				if !slices.Contains(got, w) {
					t.Errorf("%s is missing from %v", w, got)
				}
			}
			for _, w := range c.not {
				if slices.Contains(got, w) {
					t.Errorf("%s should not be in %v", w, got)
				}
			}
			if p.Blocked() != c.blocked || c.blocked && len(p.Steps) > 0 {
				t.Errorf("blocked: %v, %d steps", p.Blocked(), len(p.Steps))
			}
		})
	}

	t.Run("a saved split that does not fit", func(t *testing.T) {
		one := public
		one.FWData.VFs = 1
		r := newRig(t, sim.Options{Cards: []sim.CardOptions{one}})
		r.split()
		if p := r.mode(model.ModeSRIOV); !p.Blocked() || len(p.Steps) > 0 || !slices.Contains(codes(p), "too-many") {
			t.Errorf("%+v", p.Notices)
		}
		if p := r.mode(model.ModeVFIO); p.Blocked() {
			t.Errorf("another mode does not mind: %+v", p.Notices)
		}
	})

	t.Run("peers of the group", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		g := r.gpu()
		r.h.Link("/sys/kernel/iommu_groups/"+g.IOMMUGroup+"/devices/0000:05:00.0", "/sys/devices/pci0000:00/0000:05:00.0")
		r.h.Set("/sys/devices/pci0000:00/0000:05:00.0/class", "0x010802\n")
		r.h.Link("/sys/bus/pci/devices/0000:05:00.0", "../../../devices/pci0000:00/0000:05:00.0")
		p := r.mode(model.ModeVFIO)
		i := slices.IndexFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "group" })
		if i < 0 || !p.Notices[i].Ack || !strings.Contains(p.Notices[i].Body.ES, "0000:05:00.0") || p.Risk != plan.RiskDanger {
			t.Errorf("%+v", p.Notices)
		}
	})

	t.Run("guests that lose their partition", func(t *testing.T) {
		h := sim.Demo(model.Proxmox)
		r := newRig(t, sim.Options{})
		r.h, r.eng = h, plan.NewEngine(h, "", nil)
		p := r.mode(model.ModeVFIO, 3)
		if !slices.ContainsFunc(p.Changes, func(c plan.Change) bool {
			return c.Effect == plan.Loss && c.Note.ES == "Quién las usa: la VM win11-desktop, la VM jellyfin y la VM ollama. No arrancarán hasta que les quites ese dispositivo."
		}) {
			t.Errorf("%+v", p.Changes)
		}
	})

	t.Run("a kernel older than the card", func(t *testing.T) {
		card := sim.B60(3)
		card.Driver = "vfio-pci"
		r := newRig(t, sim.Options{Cards: []sim.CardOptions{card}})
		r.h.Set("/proc/sys/kernel/osrelease", "6.12.41+deb13-amd64\n")
		for mode, warned := range map[model.Mode]bool{model.ModeXe: true, model.ModeSRIOV: true, model.ModeVFIO: false, model.ModeNone: false} {
			if got := slices.ContainsFunc(r.mode(mode).Notices, func(n plan.Notice) bool { return n.Code == "old-kernel" && n.Ack }); got != warned {
				t.Errorf("%s: %t", mode, got)
			}
		}
	})

	t.Run("containers that use it", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		g := r.gpu()
		g.Users = []model.User{{Kind: "container", ID: "105", Name: "plex"}, {Kind: "process", ID: "77", Name: "Xorg"}}
		p, err := PlanMode(context.Background(), r.h, r.info(), g, Choice{Mode: model.ModeVFIO}, r.self, r.store)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(p.Changes, func(c plan.Change) bool {
			return c.Effect == plan.Loss && c.Note.ES == "Quién la usa: el contenedor plex."
		}) {
			t.Errorf("%+v", p.Changes)
		}
	})

	r := newRig(t, sim.Options{})
	if _, err := PlanMode(context.Background(), r.h, r.info(), r.gpu(), Choice{Mode: "hot"}, r.self, r.store); err == nil {
		t.Error("an unknown mode was accepted")
	}
	if _, err := PlanMode(context.Background(), r.h, r.info(), &model.GPU{BDF: "0000:03:00.0; reboot"}, Choice{Mode: model.ModeVFIO}, r.self, r.store); err == nil {
		t.Error("an address that is not one was accepted")
	}
	g := r.gpu()
	g.SubDevice = "1234"
	if _, err := PlanMode(context.Background(), r.h, r.info(), g, Choice{Mode: model.ModeVFIO}, r.self, r.store); err == nil {
		t.Error("a card that is not there was accepted")
	}
}
