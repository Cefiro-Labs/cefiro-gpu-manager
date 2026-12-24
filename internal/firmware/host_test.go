package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func TestGUIDs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ device, subVendor, subDevice, byModel, byBoard string }{
		{"e212", "8086", "1114", "6c6b2679-4577-5dae-9fda-0bb71c733214", "4c90bcf4-af0c-53cc-b459-ca0c3158cb00"},
		{"e211", "8086", "1115", "2637d3a7-b483-53eb-ba12-581e7862477e", "0c1d1f60-9458-5fb7-a3d2-9703135e1a78"},
		{"e222", "1849", "6027", "1c8a43e4-6358-5039-aacf-a8befb918e47", "01e346f2-2a19-52a7-bcc1-1808a40f67a1"},
		{"e223", "8086", "1701", "52d72461-8b94-5f80-9da2-82afa2ddcc87", "b9ea3ae0-8038-5766-9445-cf821ccfc05a"},
	} {
		a, b := guids(&model.GPU{Vendor: "8086", Device: c.device, SubVendor: c.subVendor, SubDevice: c.subDevice})
		if a != c.byModel || b != c.byBoard {
			t.Errorf("%s: %s %s", c.device, a, b)
		}
	}
}

func TestMergeFwupdConf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, conf, add, remove, want string }{
		{"no file", "", "a", "", "[fwupd]\nDisabledDevices=a\n"},
		{"stock", "[fwupd]\n# use `man 5 fwupd.conf`\n", "a", "", "[fwupd]\nDisabledDevices=a\n# use `man 5 fwupd.conf`\n"},
		{"keeps the others", "# mine\n[fwupd]\nDisabledPlugins=x\nDisabledDevices = b; c\n\n[redfish]\nDisabledDevices=z\n", "a", "", "# mine\n[fwupd]\nDisabledPlugins=x\nDisabledDevices=b;c;a\n\n[redfish]\nDisabledDevices=z\n"},
		{"already there", "[fwupd]\nDisabledDevices=a\n", "a", "", "[fwupd]\nDisabledDevices=a\n"},
		{"a comment is not a value", "[fwupd]\n#DisabledDevices=b\n", "a", "", "[fwupd]\nDisabledDevices=a\n#DisabledDevices=b\n"},
		{"only other sections", "[remote]\nX=1", "a", "", "[remote]\nX=1\n\n[fwupd]\nDisabledDevices=a\n"},
		{"removes ours", "[fwupd]\nDisabledDevices=b;A;c\n", "", "a", "[fwupd]\nDisabledDevices=b;c\n"},
		{"removes the last", "[fwupd]\nDisabledDevices=a\nX=1\n", "", "a", "[fwupd]\nX=1\n"},
		{"nothing to remove", "[fwupd]\nX=1\n", "", "a", "[fwupd]\nX=1\n"},
	} {
		var add, remove []string
		if c.add != "" {
			add = []string{c.add}
		}
		if c.remove != "" {
			remove = []string{c.remove}
		}
		if got := merged(c.conf, add, remove); got != c.want {
			t.Errorf("%s:\n%s", c.name, got)
		}
	}
}

// daemon is the simulated fwupd. It only has a card open while it works on it.
type daemon struct {
	b        *bench
	active   bool
	masked   bool
	stubborn bool         // systemctl fails, and it goes on running
	held     atomic.Bool  // it has a card open
	closed   atomic.Int64 // when it closed one, in Unix nanoseconds
	asked    func()       // happens when somebody asks whether it is running
}

func (d *daemon) run(on bool) {
	if d.active = on && !d.masked; d.active {
		d.b.h.Set("/proc/500/comm", "fwupd\n")
		return
	}
	if d.held.Load() || time.Since(time.Unix(0, d.closed.Load())) < d.b.m.quiet {
		d.b.Error("fwupd was stopped while it had a card open, or right after")
	}
	d.b.h.Drop("/proc/500")
}

func (d *daemon) open(mei string) {
	d.held.Store(true)
	d.b.h.Link("/proc/500/fd/9", mei)
}

func (d *daemon) letGo() {
	d.closed.Store(time.Now().UnixNano())
	d.held.Store(false)
	d.b.h.Drop("/proc/500/fd/9")
}

// withFwupd installs fwupd in the simulated host.
func withFwupd(b *bench, active bool) *daemon {
	d := &daemon{b: b}
	d.run(active)
	b.h.Set("/usr/bin/fwupdmgr", "")
	b.h.Set("/usr/bin/dpkg-query", "")
	b.h.Set(fwupdConf, "[fwupd]\n# mine\n")
	b.h.Handle("dpkg-query", func(context.Context, host.Cmd) (host.Result, error) { return sim.OK("2.0.20-1~deb13u1+pmx1") })
	b.h.Handle("systemctl", func(_ context.Context, c host.Cmd) (host.Result, error) {
		if !c.OnHost {
			b.Errorf("%s: not run on the host", c)
		}
		if d.stubborn {
			return host.Result{Code: 1, Stderr: "Failed to mask unit: File exists\n"}, nil
		}
		switch strings.Join(c.Args, " ") {
		case "is-active fwupd.service":
			if d.asked != nil {
				d.asked()
			}
			if !d.active {
				return host.Result{Code: 3, Stdout: "inactive\n"}, nil
			}
			return sim.OK("active\n")
		case "mask --runtime fwupd.service":
			d.masked = true
		case "stop fwupd.service", "try-restart fwupd.service":
			again := d.active && c.Args[0] != "stop"
			d.run(false)
			d.run(again)
		case "unmask --runtime fwupd.service":
			d.masked = false
		case "start fwupd.service":
			d.run(true)
		}
		return sim.OK("")
	})
	return d
}

func TestGuard(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
	d := withFwupd(b, true)
	st := b.state().Fwupd
	if !st.Installed || st.Blocked || st.Version != "2.0.20-1~deb13u1+pmx1" {
		t.Errorf("%+v", st)
	}
	guard := func(block bool) *plan.Plan {
		p, err := b.m.PlanGuard(context.Background(), []*model.GPU{b.gpu()}, block)
		if err != nil {
			t.Fatal(err)
		}
		bilingual(t, p)
		return p
	}
	if p := guard(false); !p.Blocked() {
		t.Error("offers to undo what was not done")
	}
	b.h.Changes()
	if j := b.run(guard(true), plan.Approval{}); j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}
	if got := b.h.Changes(); got[len(got)-1] != "run systemctl try-restart fwupd.service" {
		t.Errorf("%v", got)
	}
	conf, _ := host.ReadString(b.h, fwupdConf)
	if !b.state().Fwupd.Blocked || conf != "[fwupd]\nDisabledDevices=6c6b2679-4577-5dae-9fda-0bb71c733214\n# mine" {
		t.Errorf("%s", conf)
	}
	if p := guard(true); !p.Blocked() {
		t.Error("offers to do what is done")
	}
	if j := b.run(guard(false), plan.Approval{}); j.Status != plan.Done || b.state().Fwupd.Blocked {
		t.Errorf("%v", j.Error)
	}
	// It is not restarted while it may be updating a card, whichever, not even if it opens it
	// after the list is written. It reads the list when it starts, and that is said.
	p := guard(true)
	b.h.Changes()
	var warned []string
	e := plan.NewExec(context.Background(), b.h, func(kind, l string) {
		if kind == "warn" {
			warned = append(warned, l)
		}
	})
	err := p.Steps[0].Run(e)
	d.open("/dev/mei1")
	if err = errors.Join(err, p.Steps[1].Run(e)); err != nil || strings.Contains(strings.Join(b.h.Changes(), "\n"), "restart") || !b.state().Fwupd.Blocked || len(warned) != 2 || !strings.Contains(warned[0], "0000:43:00.0") || !strings.Contains(warned[0], "La leerá la próxima vez que arranque") || !strings.Contains(warned[1], "the next time it starts") {
		t.Errorf("%v, %q", err, warned)
	}
	// If it finishes, it is restarted, but not in the gap between two parts of an update.
	b.m.patience, b.m.quiet = 20*time.Second, time.Second // well above the gap, even on a busy machine
	if text(p.Notices, "fwupd-busy")+text(p.AfterDo, "fwupd-restart") != "" {
		t.Error("it was not using any card")
	}
	if p = guard(false); !strings.Contains(text(p.Notices, "fwupd-busy"), "0000:43:00.0") || !strings.Contains(text(p.AfterDo, "fwupd-restart"), "«systemctl restart fwupd»") {
		t.Errorf("%+v, %+v", p.Notices, p.AfterDo)
	}
	b.h.Changes()
	time.AfterFunc(100*time.Millisecond, d.letGo)
	time.AfterFunc(350*time.Millisecond, func() { d.open("/dev/mei1") })
	time.AfterFunc(700*time.Millisecond, d.letGo)
	if j := b.run(p, plan.Approval{}); j.Status != plan.Done || !strings.HasSuffix(strings.Join(b.h.Changes(), "\n"), "try-restart fwupd.service") {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
	// The same when the gap is what there is as the plan is applied.
	d.open("/dev/mei1")
	p = guard(true)
	d.letGo()
	if at, j := time.Now(), b.run(p, plan.Approval{}); j.Status != plan.Done || time.Since(at) < b.m.quiet {
		t.Errorf("%s after %s: %+v", j.Status, time.Since(at), j.Error)
	}
	if j := b.run(guard(false), plan.Approval{}); j.Status != plan.Done {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
	// A value in fwupd's own file wins over the one in /etc.
	b.h.Set(fwupdLocal, "[fwupd]\nDisabledDevices=4c90bcf4-af0c-53cc-b459-ca0c3158cb00\n")
	if !b.state().Fwupd.Blocked || guard(false).Steps[0].File != fwupdLocal {
		t.Error("did not look at /var/etc")
	}
}

// TestFwupdWarnsOfWhatIsThere: only a FWDATA that the public updates would replace has
// something to lose.
func TestFwupdWarnsOfWhatIsThere(t *testing.T) {
	t.Parallel()
	public := sim.B50(3)
	public.FWData = sim.Public41B50
	for name, c := range map[string]struct {
		card  sim.CardOptions
		write fwimage.Info // nothing: the FW code
		want  bool
	}{
		"golden, FW code": {sim.B50(3), fwimage.Info{}, true},
		"public, FW code": {public, fwimage.Info{}, false},
		"B60, FW code":    {sim.B60(3), fwimage.Info{}, false},
		"to the golden":   {public, sim.GoldenB50, true},
		"to the public":   {sim.B50(3), sim.Public41B50, false},
	} {
		b := setup(t, sim.Options{Cards: []sim.CardOptions{c.card}})
		withFwupd(b, false)
		b.unlock()
		image := b.pick(model.FWCode, "21.1182")
		if c.write.Component != "" {
			image = sha(c.write)
		}
		if got := text(b.plan(image).AfterDo, "fwupd") != ""; got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestFwupdRestsDuringAFlash(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		before bool                // it runs when the plan is made
		apply  func(*daemon)       // happens before the plan is applied
		write  func(*daemon, bool) // happens around each write; the flag tells that it is over
		says   string              // of the error
		ran    []string
	}{
		{"it was running", true, nil, nil, "", []string{"systemctl mask", "systemctl stop", "igsc fw", "igsc oprom-code", "systemctl unmask", "systemctl start"}},
		{"it was not", false, nil, nil, "", []string{"systemctl mask", "systemctl stop", "igsc fw", "igsc oprom-code", "systemctl unmask"}},
		{"it starts after the plan", false, func(d *daemon) { d.run(true) }, nil, "", []string{"systemctl mask", "systemctl stop", "igsc fw", "igsc oprom-code", "systemctl unmask", "systemctl start"}},
		{"somebody calls it during a write", false, nil, func(d *daemon, over bool) { d.run(true) }, "", []string{"systemctl mask", "systemctl stop", "igsc fw", "igsc oprom-code", "systemctl unmask"}},
		{"systemctl fails", true, func(d *daemon) { d.stubborn = true; d.open("/dev/mei0") }, nil, "puede estar actualizándola", []string{"systemctl mask", "systemctl unmask"}},
		{"it comes back in spite of all", false, nil, func(d *daemon, over bool) {
			if d.masked = false; over {
				d.run(true)
				d.open("/dev/mei0")
			}
		}, "el proceso fwupd (PID 500)", []string{"systemctl mask", "systemctl stop", "igsc fw", "systemctl unmask"}},
		{"without systemd", false, func(d *daemon) { d.b.h.Drop("/usr/bin/systemctl") }, nil, "", []string{"systemctl mask", "systemctl stop", "igsc fw", "igsc oprom-code", "systemctl unmask"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := golden(t)
			d := withFwupd(b, c.before)
			if c.name == "without systemd" {
				c.apply(d)
				c.apply, c.ran = nil, c.ran[2:4]
			}
			p := b.plan(b.pick(model.FWCode, "21.1182"), b.pick(model.OpromCode, "23.1066"))
			bilingual(t, p)
			if p.Blocked() {
				t.Fatalf("fwupd blocks the plan: %v", codes(p, plan.Block))
			}
			b.h.Handle("igsc", func(ctx context.Context, cmd host.Cmd) (host.Result, error) {
				if len(cmd.Args) > 1 && cmd.Args[1] == "update" {
					if d.active {
						t.Errorf("%s with fwupd running", cmd)
					}
					if c.write != nil {
						c.write(d, false)
						defer c.write(d, true)
					}
				}
				return b.h.IGSC(ctx, cmd)
			})
			if c.apply != nil {
				c.apply(d)
			}
			b.h.Changes()
			j := b.accept(p)
			if c.says == "" && j.Status != plan.Done || c.says != "" && (j.Status != plan.Failed || !strings.Contains(j.Error.ES, c.says)) {
				t.Errorf("%s: %+v", j.Status, j.Error)
			}
			var ran []string
			for _, l := range b.h.Changes() {
				if f := strings.Fields(l); f[0] == "run" {
					ran = append(ran, f[1]+" "+f[2])
				}
			}
			if !slices.Equal(ran, c.ran) {
				t.Errorf("%v", ran)
			}
		})
	}
}

// TestFwupdIsNotCutOff: fwupd may be writing to a card, this one or another, and then
// nothing stops it. The VFs stay too, because the job gives up before touching anything.
func TestFwupdIsNotCutOff(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, mei string
		ends      string // how the wait ends
	}{
		{"it finishes", "/dev/mei0", "done"},
		{"it closes the card between two parts", "/dev/mei0", "gap"},
		{"it does not", "/dev/mei0", "late"},
		{"it works on another card", "/dev/mei1", "late"},
		{"the person cancels", "/dev/mei0", "cancelled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
			d := withFwupd(b, true)
			d.open(c.mei)
			if err := b.h.WriteAttr(pci.Dev(b.gpu().BDF, "sriov_numvfs"), "3"); err != nil {
				t.Fatal(err)
			}
			p := b.plan(b.pick(model.FWCode, "21.1182"))
			bilingual(t, p)
			if told := slices.Contains(codes(p, plan.Warn), "fwupd-busy"); p.Blocked() || told != (c.mei == "/dev/mei0") {
				t.Errorf("blocks %v, warnings %v", codes(p, plan.Block), codes(p, plan.Warn))
			}
			systemctl := make(chan bool, 9)
			if c.ends != "late" {
				b.m.patience = 10 * time.Second
				if c.ends == "gap" {
					b.m.quiet = 2 * time.Second // well above the gap, even on a busy machine
				}
				go func() {
					<-systemctl
					if c.ends == "gap" {
						d.letGo()
						time.Sleep(250 * time.Millisecond)
						d.open(c.mei)
						time.Sleep(250 * time.Millisecond)
					}
					if c.ends != "cancelled" {
						d.letGo()
					} else if err := b.e.Cancel(b.e.Jobs()[0].ID); err != nil {
						t.Error(err)
					}
				}()
			}
			b.h.Hook("/proc/500/comm", func() string { // it is looked at while it is waited for
				if d.masked && len(systemctl) == 0 {
					systemctl <- true
				}
				return "fwupd\n"
			}, nil)
			b.h.Changes()
			j := b.accept(p)
			log := strings.Join(b.h.Changes(), "\n")
			if d.masked || !d.active {
				t.Errorf("masked %v, running %v", d.masked, d.active)
			}
			if c.ends == "done" || c.ends == "gap" {
				if j.Status != plan.Done || !strings.Contains(log, " update ") {
					t.Errorf("%s: %+v\n%s", j.Status, j.Error, log)
				}
				return
			}
			if j.Status != plan.Failed || strings.Contains(log, " update ") || strings.Contains(log, "systemctl stop") || b.gpu().NumVFs != 3 || b.m.Flashing(b.gpu().BDF) || !strings.HasSuffix(log, "unmask --runtime fwupd.service") {
				t.Errorf("%s: %+v\n%s", j.Status, j.Error, log)
			}
			if c.ends == "late" && !strings.Contains(j.Error.ES, "puede estar actualizándola") {
				t.Errorf("%+v", j.Error)
			}
		})
	}
}

// TestFwupdUpdatedTheCard: what fwupd did while it was waited for makes the plan out of
// date, whether it is the part that was going to be written or another one.
func TestFwupdUpdatedTheCard(t *testing.T) {
	t.Parallel()
	for says, does := range map[string]func(*sim.Firmware){
		"FW code 21.1177 → 21.1180": func(f *sim.Firmware) { f.Code = [2]int{21, 1180} },
		"FWDATA 203.37 → 203.41":    func(f *sim.Firmware) { f.Data = sim.Public41B50 },
	} {
		b := golden(t)
		b.m.patience = 10 * time.Second
		d := withFwupd(b, true)
		d.open("/dev/mei0")
		b.split(3)
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		bilingual(t, p)
		if got := text(p.Notices, "fwupd-busy"); !strings.Contains(got, "si ha cambiado alguna versión, se detiene sin escribir nada ni quitar las particiones") {
			t.Errorf("%q", got)
		}
		time.AfterFunc(100*time.Millisecond, func() { does(&b.h.Cards[0].Flash); d.letGo() })
		b.h.Changes()
		j := b.accept(p)
		if j.Status != plan.Failed || !strings.Contains(j.Error.ES, says) || !strings.Contains(j.Error.ES, "ni se ha quitado ninguna partición") || strings.Contains(strings.Join(b.h.Changes(), "\n"), " update ") || b.gpu().NumVFs != 3 || d.masked || !d.active {
			t.Errorf("%s: %s, %+v, %d VFs left", says, j.Status, j.Error, b.gpu().NumVFs)
		}
	}
}

// TestFwupdOpensItAgain: fwupd does not have the card when the job starts, but it may be in
// a pause of an update. Stopping it then is an error of the test, see daemon.run.
func TestFwupdOpensItAgain(t *testing.T) {
	t.Parallel()
	for _, before := range []string{"/dev/mei0", "/dev/mei1", ""} { // what it had when the plan was made
		b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
		b.m.patience = 10 * time.Second
		d := withFwupd(b, true)
		if before != "" {
			d.open(before)
		} else {
			d.asked = func() { d.open("/dev/mei0"); time.AfterFunc(100*time.Millisecond, d.letGo) }
		}
		p := b.plan(b.pick(model.FWCode, "21.1182"))
		if before != "" {
			d.letGo()
		}
		if j := b.accept(p); j.Status != plan.Done {
			t.Errorf("%q: %s: %+v", before, j.Status, j.Error)
		}
	}
}

func TestBackup(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
	g := b.gpu()
	make := func() *plan.Plan {
		p, err := b.m.PlanBackup(context.Background(), g)
		if err != nil {
			t.Fatal(err)
		}
		bilingual(t, p)
		return p
	}
	if !slices.Contains(codes(b.plan(b.pick(model.FWCode, "21.1182")), plan.Warn), "no-backup") {
		t.Error("a backup is not suggested")
	}
	b.h.Changes()
	p := make()
	if !p.Local {
		t.Error("not local")
	}
	if j := b.run(p, plan.Approval{}); j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}
	if l := b.h.Changes(); len(l) != 0 {
		t.Errorf("the copy changed the machine: %v", l)
	}
	files := b.m.Backups(g.BDF)
	if len(files) != 1 || !b.state().HasBackup || len(b.m.Backups("0000:43:00.0")) != 0 {
		t.Fatalf("%v", files)
	}
	z, err := zip.OpenReader(filepath.Join(b.m.dir, "backups", files[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	got := map[string]string{}
	for _, f := range z.File {
		r, _ := f.Open()
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		got[f.Name] = string(data)
	}
	if len(got["GSC.bin"]) != 0x54d000 || !strings.HasPrefix(got["OptionROM.bin"], "OptionROM") || !strings.Contains(got["SHA256SUMS"], sum256([]byte(got["DAM.bin"]))+"  DAM.bin\n") || !strings.Contains(got["card.json"], "8086:e212/8086:1114") {
		t.Errorf("%s\n%s", got["SHA256SUMS"], got["card.json"])
	}

	b.h.Hook("/dev/mtd1ro", func() string { return "short" }, nil)
	if j := b.run(make(), plan.Approval{}); j.Status != plan.Failed || len(b.m.Backups(g.BDF)) != 1 {
		t.Errorf("kept an incomplete copy: %v", j.Error)
	}
	b.h.Set("/proc/mtd", "dev:    size   erasesize  name\nmtd0: 00020000 00001000 \"spi0.0\"\n")
	if got := codes(make(), plan.Block); !slices.Equal(got, []string{"no-mtd"}) {
		t.Errorf("blocks %v", got)
	}
}

// TestBackupOfAnotherCard: the one that was in the slot before is not this one.
func TestBackupOfAnotherCard(t *testing.T) {
	t.Parallel()
	b := golden(t)
	copied := func(b *bench) *plan.Plan {
		p, err := b.m.PlanBackup(context.Background(), b.gpu())
		if err != nil {
			t.Fatal(err)
		}
		if j := b.run(p, plan.Approval{}); j.Status != plan.Done {
			t.Fatal(j.Error)
		}
		return p
	}
	copied(b)
	if !b.state().HasBackup {
		t.Error("the copy does not count")
	}

	n := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B60(3)}})
	if err := os.CopyFS(filepath.Join(n.m.dir, "backups"), os.DirFS(filepath.Join(b.m.dir, "backups"))); err != nil {
		t.Fatal(err)
	}
	if files := n.m.Backups(n.gpu().BDF); len(files) != 1 || !strings.HasSuffix(files[0], "b50.zip") { // it can still be had
		t.Errorf("%v", files)
	}
	if n.state().HasBackup {
		t.Error("the copy of the B50 counts as one of the B60")
	}
	if !slices.Contains(codes(n.plan(n.pick(model.FWCode, "21.1182")), plan.Warn), "no-backup") {
		t.Error("a backup is not suggested")
	}
	if p := copied(n); p.Changes[0].Before.ES != "0 guardadas" {
		t.Errorf("%+v", p.Changes[0].Before)
	}
	if !n.state().HasBackup || len(n.m.Backups(n.gpu().BDF)) != 2 {
		t.Error("its own copy does not count")
	}
}

// TestBackupAndWriteDoNotMix: the memory of a card that is being written is a
// mixture of the old and the new.
func TestBackupAndWriteDoNotMix(t *testing.T) {
	t.Parallel()
	b := golden(t)
	g := b.gpu()
	backup, err := b.m.PlanBackup(context.Background(), g)
	if err != nil {
		t.Fatal(err)
	}
	flash := b.plan(b.pick(model.FWCode, "21.1182"))
	e := plan.NewExec(context.Background(), b.h, nil)

	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if len(c.Args) > 1 && c.Args[1] == "update" {
			if err := backup.Steps[0].Run(e); err == nil || len(b.m.Backups(g.BDF)) != 0 {
				t.Errorf("copied during a write: %v", err)
			}
		}
		return b.h.IGSC(ctx, c)
	})
	if j := b.accept(flash); j.Status != plan.Done {
		t.Fatalf("%v", j.Error)
	}

	// The other way round, a copy that is being made is waited for, but not for ever.
	b.h.Handle("igsc", b.h.IGSC)
	reading, end := make(chan bool), make(chan bool)
	b.h.Hook("/dev/mtd0ro", func() string { close(reading); <-end; return strings.Repeat("x", 0x1000) }, nil)
	done := make(chan error)
	go func() { done <- backup.Steps[0].Run(e) }()
	<-reading
	flash = b.plan(b.pick(model.OpromCode, "23.1066"))
	b.h.Changes()
	if j := b.accept(flash); j.Status != plan.Failed || !strings.Contains(j.Error.ES, "No se ha escrito nada") || b.m.Flashing(g.BDF) || len(b.h.Changes()) != 0 {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
	b.m.patience = 10 * time.Second
	time.AfterFunc(50*time.Millisecond, func() { close(end) })
	if j := b.accept(b.plan(b.pick(model.OpromCode, "23.1066"))); j.Status != plan.Done {
		t.Errorf("%s: %+v", j.Status, j.Error)
	}
	if err := <-done; err != nil || len(b.m.Backups(g.BDF)) != 1 {
		t.Errorf("the copy: %v", err)
	}
}

// TestBackupDuringAForeignWrite: an igsc that Cefiro did not start is looked for at each
// copy, before and after reading, and not only the first time.
func TestBackupDuringAForeignWrite(t *testing.T) {
	t.Parallel()
	b := golden(t)
	g := b.gpu()
	begin := func() {
		b.h.Set("/proc/900/cmdline", "igsc\x00fw\x00update\x00--device\x00/dev/mei0\x00--image\x00x.bin\x00")
	}
	end := func() { b.h.Drop("/proc/900") }
	nothing := func() {}
	for _, c := range []struct {
		name           string
		before, during func()
		status         plan.Status
	}{
		{"all along", begin, nothing, plan.Failed},
		{"it begins during the copy", nothing, begin, plan.Failed},
		{"it ends during the copy", begin, end, plan.Failed},
		{"it has ended", nothing, nothing, plan.Done},
	} {
		if end(); b.m.Flashing(g.BDF) { // from here on it counts as nobody
			t.Fatalf("%s: somebody writes already", c.name)
		}
		b.h.Hook("/dev/mtd0ro", func() string { c.during(); return strings.Repeat("x", 0x1000) }, nil)
		c.before()
		p, err := b.m.PlanBackup(context.Background(), g)
		if err != nil {
			t.Fatal(err)
		}
		j := b.run(p, plan.Approval{})
		if j.Status != c.status || (len(b.m.Backups(g.BDF)) > 0) != (c.status == plan.Done) || j.Error != nil && !strings.Contains(j.Error.ES, "saldría a medias") {
			t.Errorf("%s: %s, %+v", c.name, j.Status, j.Error)
		}
	}
}

// TestBackupWhileFwupdHasTheCard: it may be writing it, and the copy would be a mixture.
func TestBackupWhileFwupdHasTheCard(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}})
	d := withFwupd(b, true)
	for _, c := range []struct {
		name           string
		before, during string // the card it has open
		status         plan.Status
	}{
		{"all along", "/dev/mei0", "/dev/mei0", plan.Failed},
		{"it opens it during the copy", "", "/dev/mei0", plan.Failed},
		{"it works on another card", "/dev/mei1", "/dev/mei1", plan.Done},
	} {
		have := func(mei string) {
			if d.letGo(); mei != "" {
				d.open(mei)
			}
		}
		b.h.Hook("/dev/mtd0ro", func() string { have(c.during); return strings.Repeat("x", 0x1000) }, nil)
		have(c.before)
		p, err := b.m.PlanBackup(context.Background(), b.gpu())
		if err != nil {
			t.Fatal(err)
		}
		j := b.run(p, plan.Approval{})
		if j.Status != c.status || b.state().HasBackup != (c.status == plan.Done) {
			t.Errorf("%s: %s, %+v", c.name, j.Status, j.Error)
		}
		if j.Error != nil && (!strings.Contains(j.Error.ES, "fwupd está usando la tarjeta 0000:03:00.0") || !strings.Contains(j.Error.ES, "«systemctl stop fwupd»") || !strings.Contains(j.Error.EN, "\"systemctl stop fwupd\"")) {
			t.Errorf("%s: %+v", c.name, j.Error)
		}
	}
}

// A write that does not end is waited for, for as long as it takes: the job goes on,
// so Cefiro does not agree to stop, and the card is not asked anything.
func TestStuckWrite(t *testing.T) {
	t.Parallel()
	b := golden(t)
	p := b.plan(b.pick(model.FWCode, "21.1182"))
	late, end := make(chan bool), make(chan bool)
	var writing atomic.Bool
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if len(c.Args) > 1 && c.Args[1] == "update" {
			writing.Store(true)
			c.OnLate()
			close(late)
			<-end
			writing.Store(false)
		} else if writing.Load() {
			t.Errorf("ran %s", c)
		}
		return b.h.IGSC(ctx, c)
	})
	b.e.Submit(p)
	j, err := b.e.Apply(p.ID, plan.Approval{Acks: acks(p)})
	if err != nil {
		t.Fatal(err)
	}
	<-late
	st := b.state()
	if !b.e.Busy() || !b.m.Flashing(b.gpu().BDF) || !st.Writing || st.Available || !strings.Contains(st.Reason.ES, "ahora mismo") {
		t.Errorf("%+v", st)
	}
	close(end)
	if err := b.e.WaitIdle(context.Background()); err != nil {
		t.Fatal(err)
	}
	j = b.e.Job(j.ID)
	var warned []string
	for _, l := range j.Log {
		if l.Kind == "warn" {
			warned = append(warned, l.Text)
		}
	}
	if j.Status != plan.Done || b.m.Flashing(b.gpu().BDF) || b.state().Writing || versions(b.state()) != "21.1182 23.1065 23.1065 203.37" {
		t.Errorf("%s: %v", j.Status, j.Error)
	}
	if len(warned) != 2 || !strings.Contains(warned[0], "ni pares o reinicies Cefiro o su contenedor") || !strings.Contains(warned[1], "nor stop or restart Cefiro or its container") {
		t.Errorf("%q", warned)
	}
}

// TestWriteOfAnotherRun: an igsc left behind by a Cefiro that died goes on
// writing, and nobody may ask the card anything until it ends.
func TestWriteOfAnotherRun(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, cmdline, fd string
		busy              bool
	}{
		{"it names the card", "/usr/local/bin/igsc\x00fw\x00update\x00--device\x00/dev/mei0\x00--image\x00x.bin\x00", "", true},
		{"it has the card open", "igsc\x00fw\x00update\x00--image\x00x.bin\x00", "/dev/mei0", true},
		{"it writes on another card", "igsc\x00fw\x00update\x00--device\x00/dev/mei1\x00--image\x00x.bin\x00", "/dev/mei1", false},
		{"it only reads", "igsc\x00fw\x00version\x00--device\x00/dev/mei0\x00", "/dev/mei0", false},
		{"it is not igsc", "cat\x00update\x00/dev/mei0\x00", "", false},
	} {
		b := golden(t)
		b.state() // from now on the versions are known, and still the page has to be told
		b.h.Set("/proc/600/cmdline", c.cmdline)
		if c.fd != "" {
			b.h.Link("/proc/600/fd/3", c.fd)
		}
		asked := false
		b.h.Handle("igsc", func(ctx context.Context, cmd host.Cmd) (host.Result, error) {
			asked = true
			return b.h.IGSC(ctx, cmd)
		})
		bdf := b.gpu().BDF
		if st := b.m.State(context.Background(), b.gpu(), false); st.Writing != c.busy || st.Available == c.busy {
			t.Errorf("%s: writing %v, available %v", c.name, st.Writing, st.Available)
		}
		if st := b.state(); st.Writing != c.busy || b.m.Flashing(bdf) != c.busy || asked == c.busy || st.Available == c.busy {
			t.Errorf("%s: flashing %v, asked %v, %+v", c.name, b.m.Flashing(bdf), asked, st)
		}
		if !c.busy {
			continue
		}
		if got := codes(b.plan(b.pick(model.FWCode, "21.1182")), plan.Block); !slices.Contains(got, "unavailable") {
			t.Errorf("%s: blocks %v", c.name, got)
		}
		b.h.Drop("/proc/600")
		if st := b.state(); b.m.Flashing(bdf) || st.Writing || !st.Available {
			t.Errorf("%s: still busy when it has ended: %+v", c.name, st)
		}
	}
}

// TestWhatAnotherRunWrote: the page asks until the write ends, and nobody else tells it.
// The versions from before are no use then, and a card that restarts is not a dead one.
func TestWhatAnotherRunWrote(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.m.patience = 10 * time.Second // this machine may be busy too
	page := func() *model.FirmwareState { return b.m.State(context.Background(), b.gpu(), false) }
	page()
	b.h.Set("/proc/600/cmdline", "igsc\x00fw\x00update\x00--device\x00/dev/mei0\x00")
	if st := page(); !st.Writing || st.Parts[0].Version != "21.1177" {
		t.Errorf("%+v", st)
	}
	b.h.Drop("/proc/600")
	b.h.Cards[0].Flash.Code, b.h.Cards[0].Flash.Data = [2]int{21, 1182}, sim.Public41B50
	deaf := true
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		if deaf && c.Args[0] != "-V" {
			return host.Result{Code: 1, Stderr: "Reset in progress"}, nil
		}
		return b.h.IGSC(ctx, c)
	})
	if st := page(); !st.Writing || st.Available || !strings.Contains(st.Reason.ES, "se está reiniciando por dentro") {
		t.Errorf("restarting: %+v", st)
	}
	deaf = false
	if st := page(); st.Writing || !st.Available || st.Parts[0].Version != "21.1182" || st.Parts[3].Version != "203.41" {
		t.Errorf("it is back: %+v", st)
	}
	// Silent for good: after a while that is what is said.
	b.h.Set("/proc/600/cmdline", "igsc\x00fw\x00update\x00--device\x00/dev/mei0\x00")
	page()
	b.h.Drop("/proc/600")
	deaf, b.m.patience = true, 0
	if st := page(); st.Writing || st.Available || !strings.Contains(st.Reason.ES, "no contesta sobre") {
		t.Errorf("silent for good: %+v", st)
	}
}

// TestNothingForbidden: these words must never reach igsc.
func TestNothingForbidden(t *testing.T) {
	t.Parallel()
	b := golden(t)
	b.h.Handle("igsc", func(ctx context.Context, c host.Cmd) (host.Result, error) {
		for _, a := range c.Args {
			if slices.Contains([]string{"-a", "--allow-downgrade", "-f", "--force", "commit"}, a) {
				t.Errorf("ran %s", c)
			}
		}
		if c.OnHost || c.Args[0] != "-V" && !slices.Contains(c.Args, "--device") {
			t.Errorf("ran %s", c)
		}
		if update := len(c.Args) > 1 && c.Args[1] == "update"; update == c.Safe || update && (c.Timeout.Minutes() < 20 || !c.MustFinish || c.OnLate == nil || ctx.Done() != nil) {
			t.Errorf("%s: safe %v, timeout %s, can be killed %v, can be left %v, can be cancelled %v", c, c.Safe, c.Timeout, !c.MustFinish, c.OnLate == nil, ctx.Done() != nil)
		}
		return b.h.IGSC(ctx, c)
	})
	for _, i := range []fwimage.Info{sim.Public41B50, sim.GoldenB50} {
		b.unlock()
		if j := b.accept(b.plan(append(b.safe(), sha(i))...)); j.Status != plan.Done {
			t.Fatalf("%v", j.Error)
		}
	}
}

// TestRefusals: the simulated igsc says no wherever the real one does, and Cefiro
// never offers what it would refuse.
func TestRefusals(t *testing.T) {
	t.Parallel()
	data := func(f func(*fwimage.Info)) fwimage.Info {
		i := sim.Public41B50
		f(&i)
		return i
	}
	for _, c := range []struct {
		name  string
		image fwimage.Info
		says  string
		block string // "" when it cannot be told before trying
	}{
		{"FWDATA of another format", data(func(i *fwimage.Info) { i.Format = 1 }), "version format", "other-series"},
		{"FWDATA of another series", data(func(i *fwimage.Info) { i.Major = 204 }), "project version", "other-series"},
		{"FWDATA with a newer VCN", data(func(i *fwimage.Info) { i.VCN = 1 }), "VCN version", "other-series"},
		{"FWDATA with the same number", data(func(i *fwimage.Info) { i.Minor = 37 }), "OEM version", "fwdata-hop"},
		{"FWDATA with a lower ARB SVN", data(func(i *fwimage.Info) { i.ArbSVN = 0 }), "SVN version is smaller", "arb-svn"},
		{"FWDATA of another board", sim.ASRockB60v7, "not compatible with the device", "other-board"},
		{"FW code of another chip", fwimage.Info{Component: model.FWCode, Major: 31, Minor: 1062, HWSku: 8}, "incompatible with the device", "other-chip"},
		{"old FW code", fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1170, HWSku: 2}, "allow-downgrade", "older-version"},
		{"OPROM of another series", fwimage.Info{Component: model.OpromCode, Major: 24, Minor: 1, Date: "2026-02-11"}, "not compatible with the installed one", "other-major"},
		{"old OPROM", fwimage.Info{Component: model.OpromCode, Major: 23, Minor: 1000, Date: "2026-02-11"}, "newer or equal", "older-version"},
		{"OPROM code with a list of boards", fwimage.Info{Component: model.OpromCode, Major: 23, Minor: 1070, Date: "2026-02-11", Devices: sim.Public41B50.Devices}, "check vid/did", ""},
	} {
		b := golden(t)
		b.unlock()
		got, err := b.m.Import(context.Background(), "x.bin", bytes.NewReader(fwimage.Build(c.image)))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if blocks := codes(b.plan(got[0].SHA256), plan.Block); c.block != "" && !slices.Equal(blocks, []string{c.block}) {
			t.Errorf("%s: blocks %v", c.name, blocks)
		}
		before := b.h.Cards[0].Flash
		r, err := b.h.Run(context.Background(), updateCmd("/dev/mei0", got[0].Component, b.m.imagePath(got[0].SHA256)))
		if err != nil || !strings.Contains(r.Stdout+r.Stderr, c.says) || !reflect.DeepEqual(b.h.Cards[0].Flash, before) {
			t.Errorf("%s: %+v, %v", c.name, r, err)
		}
	}
}

// safe lists what is recommended now.
func (b *bench) safe() []string {
	var out []string
	for _, c := range b.state().Candidates {
		if c.Recommended {
			out = append(out, c.Image.SHA256)
		}
	}
	return out
}
