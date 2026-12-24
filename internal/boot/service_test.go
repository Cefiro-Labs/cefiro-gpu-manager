package boot

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/sriov"
)

func (r *rig) service(install bool) *plan.Plan {
	r.Helper()
	r.follow()
	p, err := PlanService(context.Background(), r.h, r.info(), install, r.self, r.store)
	if err != nil {
		r.Fatal(err)
	}
	r.checkText(p)
	return p
}

// split saves a partitioning for a card.
func (r *rig) split(bus ...int) {
	r.Helper()
	if err := r.store.UpdateCard(r.gpu(bus...), func(c *config.Card) {
		c.Mode = model.ModeSRIOV
		c.SRIOV = &model.SRIOVConfig{VFs: []model.VFConfig{{VRAMMiB: 4096, Driver: "vfio-pci"}, {VRAMMiB: 4096, Driver: "vfio-pci"}}}
	}); err != nil {
		r.Fatal(err)
	}
}

// installed says where each system keeps the program and its configuration.
func installed(s system) (bin, cfg string) {
	switch s.loader {
	case "truenas":
		return "/mnt/tank/cefiro-gpu-manager/boot/cefiro-gpu-manager", "/mnt/tank/cefiro-gpu-manager/boot/config.json"
	case "unraid":
		return "/boot/config/cefiro-gpu-manager/cefiro-gpu-manager", "/boot/config/cefiro-gpu-manager/config.json"
	}
	return "/usr/local/sbin/cefiro-gpu-manager", "/etc/cefiro-gpu-manager/config.json"
}

func TestServiceEverywhere(t *testing.T) {
	for _, s := range systems {
		t.Run(s.name, func(t *testing.T) {
			r := newRig(t, s.opt, s.prepare...)
			clean := r.disk()
			r.split()
			if st := r.state().Service; st != (model.ServiceState{}) {
				t.Fatalf("%+v", st)
			}
			p := r.service(true)
			if p.After != plan.NoReboot || p.Blocked() {
				t.Errorf("%+v", p)
			}
			if c, err := r.store.Host.Load(true); c != nil || err != nil {
				t.Errorf("before installing it: %+v %v", c, err)
			}
			r.must(p)
			if c, err := r.store.Host.Load(true); err != nil || c == nil || string(c.JSON()) != string(r.store.Get().JSON()) {
				t.Errorf("%+v %v", c, err)
			}
			bin, cfg := installed(s)
			if text(r.h, bin) != program || text(r.h, cfg) != string(r.store.Get().JSON()) {
				t.Errorf("%q %q", text(r.h, bin), text(r.h, cfg))
			}
			if st := r.state(); st.Service != (model.ServiceState{Installed: true, Enabled: true}) || st.Cards[0].Next != model.ModeSRIOV {
				t.Errorf("%+v", st)
			}
			if again := r.service(true); len(again.Steps) != 0 {
				t.Errorf("%+v", again.Steps)
			}
			r.h.Reboot(false)
			if st := r.state().Service; !st.Installed || !st.Enabled {
				t.Errorf("after the restart: %+v", st)
			}

			// Whatever is saved in the app reaches the host at once.
			if err := r.store.UpdateCard(r.gpu(), func(c *config.Card) { c.SRIOV.VFs[0].Label = "win11" }); err != nil {
				t.Fatal(err)
			}
			if c, err := config.Parse([]byte(text(r.h, cfg))); err != nil || c.Cards[bdf(3)].SRIOV.VFs[0].Label != "win11" {
				t.Errorf("%v %s", err, text(r.h, cfg))
			}
			r.h.Changes()
			if r.follow(); len(r.h.Changes()) != 0 {
				t.Error("it writes the same again")
			}

			// A newer app offers to replace the copy.
			newer := program + ", version 2"
			if err := os.WriteFile(r.self.Binary, []byte(newer), 0o755); err != nil {
				t.Fatal(err)
			}
			was := running
			defer func() { running = was }()
			running = func() string { return sum([]byte(newer)) }
			if st := r.state().Service; !st.Outdated {
				t.Errorf("%+v", st)
			}
			r.must(r.service(true))
			if st := r.state().Service; st.Outdated || text(r.h, bin) != newer {
				t.Errorf("%+v", st)
			}

			p = r.service(false)
			if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "no-split" && n.Ack }) {
				t.Errorf("%+v", p.Notices)
			}
			r.must(p)
			r.sameDisk(clean)
			if err := r.store.UpdateCard(r.gpu(), func(c *config.Card) { c.SRIOV = nil }); err != nil {
				t.Fatal(err)
			}
			r.sameDisk(clean) // nobody writes to a host without the service
			if again := r.service(false); len(again.Steps) != 0 {
				t.Errorf("%+v", again.Steps)
			}
		})
	}
}

func TestServiceDetails(t *testing.T) {
	t.Run("truenas without a dataset", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		for _, d := range []string{"", "/mnt/tank/my data", "/mnt/tank/$(reboot)", "/etc", "/mnt/../etc"} {
			r.self.DataDir = d
			if p := r.service(true); !p.Blocked() || !strings.Contains(p.Notices[len(p.Notices)-1].Fix.ES, "CEFIRO_GPU_MANAGER_HOST_DATA") {
				t.Errorf("%q: %+v", d, p.Notices)
			}
		}
	})
	t.Run("truenas after moving the dataset", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		r.must(r.service(true))
		r.self.DataDir = "/mnt/fast/cefiro-gpu-manager/"
		r.store.Host = Copy(r.h, r.self)
		if c, err := r.store.Host.Load(true); err != nil || c == nil || string(c.JSON()) != string(r.store.Get().JSON()) {
			t.Errorf("the copy is where the service is, not where it would go now: %+v %v", c, err)
		}
		p := r.service(true)
		p.Add(plan.Step{Title: script, Run: func(*plan.Exec) error { return errors.New("later failure") }})
		was := r.disk()
		if j := r.apply(p); j.Status != plan.Failed {
			t.Fatal(j.Status)
		}
		r.sameDisk(was)
		r.must(r.service(true))
		if m := read(context.Background(), r.h, r.info(), nil); m.nas.script == nil || m.nas.script.Command != "/mnt/fast/cefiro-gpu-manager/boot/cefiro-gpu-manager provision --config /mnt/fast/cefiro-gpu-manager/boot/config.json" {
			t.Errorf("%+v", m.nas.script)
		}
	})
	t.Run("truenas, saving after moving the dataset", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		r.must(r.service(true))
		r.self.DataDir = "/mnt/fast/cefiro-gpu-manager"
		r.store.Host = Copy(r.h, r.self)
		r.must(r.service(true))
		r.split()
		for dir, want := range map[string]bool{"/mnt/tank": false, "/mnt/fast": true} {
			if got := strings.Contains(text(r.h, dir+"/cefiro-gpu-manager/boot/config.json"), "sriov"); got != want {
				t.Errorf("%s: written %v", dir, got)
			}
		}
	})
	t.Run("truenas, with files left in another dataset", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		old := Copy(r.h, r.self)
		r.must(r.service(true))
		r.self.DataDir = "/mnt/fast/cefiro-gpu-manager"
		r.store.Host = Copy(r.h, r.self)
		r.must(r.service(true))
		r.split()
		for range 2 { // the second time it already knows the folder
			if c, err := old.Load(false); err != nil || !strings.Contains(string(c.JSON()), "sriov") {
				t.Errorf("not the copy that the service reads: %+v %v", c, err)
			}
		}
		id := strconv.Itoa(read(t.Context(), r.h, r.info(), nil).nas.script.ID)
		if _, err := r.h.Run(t.Context(), host.Cmd{Name: "midclt", Args: []string{"call", "initshutdownscript.delete", id}}); err != nil {
			t.Fatal(err)
		}
		if c, err := r.store.Host.Load(true); c != nil || err != nil {
			t.Errorf("somebody has removed the service: %+v %v", c, err)
		}
	})
	t.Run("a store that has not followed the host", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		r.split()
		r.must(r.service(true))
		behind, err := config.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if p, err := PlanMode(t.Context(), r.h, r.info(), r.gpu(), Choice{Mode: model.ModeVFIO}, r.self, behind); err == nil {
			t.Errorf("%+v", p.Steps)
		}
		if p, err := PlanService(t.Context(), r.h, r.info(), false, r.self, behind); err == nil {
			t.Errorf("%+v", p.Steps)
		}
	})
	t.Run("somebody else writes at the same time", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		r.must(r.service(true))
		c := Copy(r.h, r.self)
		if _, err := c.Load(false); err != nil {
			t.Fatal(err)
		}
		r.split()
		was := text(r.h, "/etc/cefiro-gpu-manager/config.json")
		if err := c.Save(config.Defaults()); err == nil || text(r.h, "/etc/cefiro-gpu-manager/config.json") != was {
			t.Errorf("%v\n%s", err, text(r.h, "/etc/cefiro-gpu-manager/config.json"))
		}
	})
	t.Run("the files without the service", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		r.split()
		r.must(r.service(true))
		r.h.Drop(unitPath)
		if c, err := Copy(r.h, r.self).Load(true); c != nil || err != nil {
			t.Errorf("nobody applies it: %+v %v", c, err)
		}
	})
	t.Run("selinux", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.Fedora}, func(h *sim.Host) { h.Set("/sys/fs/selinux/enforce", "1\n") })
		p := r.service(true)
		if !slices.ContainsFunc(p.Steps, func(s plan.Step) bool {
			return len(s.Commands) > 0 && strings.HasPrefix(s.Commands[0], "restorecon ") && strings.Contains(s.Commands[0], "/usr/local/sbin/cefiro-gpu-manager ")
		}) {
			t.Errorf("%+v", p.Steps)
		}
		r.must(p)
	})
	t.Run("a dataset where programs cannot run", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.TrueNAS})
		was := r.disk()
		p := r.service(true)
		r.h.Handle("cefiro-gpu-manager", func(context.Context, host.Cmd) (host.Result, error) {
			return host.Result{Code: 126, Stderr: "Permission denied\n"}, nil
		})
		if j := r.apply(p); j.Status != plan.Failed {
			t.Error(j.Status)
		}
		r.sameDisk(was)
	})
	t.Run("old provisioner", func(t *testing.T) {
		r := newRig(t, sim.Options{}, (*sim.Host).ArcService)
		p := r.service(true)
		if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "legacy" && n.Ack }) {
			t.Errorf("%+v", p.Notices)
		}
		was := r.disk()
		r.must(p)
		if r.h.Exists("/etc/systemd/system/multi-user.target.wants/arc-sriov.service") {
			t.Error("still enabled")
		}
		p = r.service(false)
		if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool {
			return n.Code == "legacy" && strings.Contains(n.Fix.EN, "systemctl enable arc-sriov.service")
		}) {
			t.Errorf("%+v", p.Notices)
		}
		r.must(p)
		r.h.Link("/etc/systemd/system/multi-user.target.wants/arc-sriov.service", "/etc/systemd/system/arc-sriov.service")
		r.sameDisk(was)
	})
	t.Run("failed at boot", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		r.must(r.service(true))
		r.h.Set("/run/units/"+Unit, "failed\n")
		if st := r.state().Service; !st.Failed {
			t.Errorf("%+v", st)
		}
	})
	t.Run("the program changes under our feet", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		was := r.disk()
		p := r.service(true)
		run := p.Steps[0].Run
		p.Steps[0].Run = func(e *plan.Exec) error {
			_ = os.WriteFile(r.self.Binary, []byte("something else"), 0o755)
			return run(e)
		}
		if j := r.apply(p); j.Status != plan.Failed {
			t.Error(j.Status)
		}
		r.sameDisk(was)
	})
	t.Run("stale plan", func(t *testing.T) {
		r := newRig(t, sim.Options{})
		p := r.eng.Submit(r.service(true))
		r.split()
		if _, err := r.eng.Apply(p.ID, plan.Approval{}); !errors.Is(err, plan.ErrStale) {
			t.Errorf("%v", err)
		}
	})
	t.Run("without systemd", func(t *testing.T) {
		r := newRig(t, sim.Options{Platform: model.OtherOS})
		if p := r.service(true); !p.Blocked() {
			t.Error("not blocked")
		}
	})
	t.Run("order of the unit", func(t *testing.T) {
		for _, w := range []string{"Before=pve-guests.service pve-ha-lrm.service", "ConditionKernelCommandLine=!cefiro-gpu-manager.off=1", "ExecStart=/usr/local/sbin/cefiro-gpu-manager provision --config /etc/cefiro-gpu-manager/config.json", "Type=oneshot"} {
			if !strings.Contains(unit, w+"\n") {
				t.Errorf("the unit lacks %q", w)
			}
		}
	})
	t.Run("unraid's go file", func(t *testing.T) {
		for _, old := range []string{"#!/bin/bash\n/usr/local/sbin/emhttp\n", "/usr/local/sbin/emhttp\n", "#!/bin/bash\n", ""} {
			now := withBlock(old)
			if withoutBlock(now) != old || withBlock(now) != now {
				t.Errorf("%q became %q and then %q", old, now, withoutBlock(now))
			}
			if a, b := strings.Index(now, "cefiro-gpu-manager provision"), strings.Index(now, "emhttp"); b >= 0 && a > b {
				t.Errorf("after the array: %q", now)
			}
		}
	})
}

// Installing the service does not bring partitions back by itself: it does what
// the mode of each card says.
func TestServiceWithoutTheMode(t *testing.T) {
	live := func(h *sim.Host) { h.WriteAttr(pci.Dev(bdf(3), "sriov_numvfs"), "2") }
	saved := func(m model.Mode) func(*config.Card) {
		return func(c *config.Card) {
			c.Mode, c.SRIOV = m, &model.SRIOVConfig{VFs: []model.VFConfig{{VRAMMiB: 4096, Driver: "vfio-pci"}}}
		}
	}
	for _, c := range []struct {
		name string
		do   func(*sim.Host)
		save func(*config.Card)
		fix  string // "" when there is nothing to say
	}{
		{"split now", live, nil, "Elige «Repartida para varias VM»"},
		{"split saved", nil, saved(""), "Elige «Repartida para varias VM»"},
		{"split by another service", func(h *sim.Host) { h.ArcService(); live(h) }, nil, "Elige «Repartida para varias VM»"},
		{"on a system where it cannot be chosen", func(h *sim.Host) { live(h); h.Set("/run/ostree-booted", "") }, nil, "vuelve a aplicar el reparto en la página Particiones"},
		{"whole", nil, nil, ""},
		{"the mode is that one", live, saved(model.ModeSRIOV), ""},
		{"whole on purpose", nil, saved(model.ModeXe), ""},
		{"split after choosing it whole", live, saved(model.ModeXe), "Elige «Repartida para varias VM»"},
		{"reserved for a VM from the next boot on", live, saved(model.ModeVFIO), ""},
		{"a rule splits it", func(h *sim.Host) {
			live(h)
			h.Set("/etc/udev/rules.d/99-arc.rules", "KERNEL==\"0000:03:00.0\", ATTR{sriov_numvfs}=\"2\"\n")
		}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, sim.Options{})
			if c.do != nil {
				c.do(r.h)
			}
			if c.save != nil {
				if err := r.store.UpdateCard(r.gpu(), c.save); err != nil {
					t.Fatal(err)
				}
			}
			p := r.service(true)
			if n := notice(p, "mode-needed"); (n != nil) != (c.fix != "") || n != nil && (!n.Ack || !strings.Contains(n.Fix.ES, c.fix)) {
				t.Errorf("%+v", p.Notices)
			}
			if p.Blocked() {
				t.Error("people also install it only for the tuning")
			}
		})
	}
}

// On TrueNAS root runs a program from a dataset, so who can write there matters.
func TestDatasetOfRoot(t *testing.T) {
	const data = "/mnt/tank/cefiro-gpu-manager"
	for _, c := range []struct {
		name string
		do   func(*sim.Host)
		open string // the folder that is named; "" when they are fine
	}{
		{"new", nil, ""},
		{"of root", func(h *sim.Host) { h.Dir(data); h.Own(data, 0o750, "0:568") }, ""},
		{"of the apps", func(h *sim.Host) { h.Dir(data); h.Own(data, 0o755, "568:568") }, data},
		{"shared", func(h *sim.Host) { h.Dir(data); h.Own(data, 0o775, "0:3000") }, data},
		{"the pool", func(h *sim.Host) { h.Own("/mnt/tank", 0o777, "0:0") }, "/mnt/tank"},
		{"our folder", func(h *sim.Host) { h.Dir(data + "/boot"); h.Own(data+"/boot", 0o755, "568:568") }, data + "/boot"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, sim.Options{Platform: model.TrueNAS})
			if c.do != nil {
				c.do(r.h)
			}
			p := r.service(true)
			n := notice(p, "dataset")
			if n == nil || n.Ack != (c.open != "") || c.open != "" && !strings.Contains(n.Body.ES, ": "+c.open+".") {
				t.Fatalf("%+v", p.Notices)
			}
			r.must(p)
			if n := notice(r.service(true), "dataset"); (n != nil) != (c.open != "") {
				t.Errorf("once installed: %+v", n)
			}
		})
	}
}

func TestProvision(t *testing.T) {
	split, tune, wait := provisionSRIOV, provisionTuning, readyTimeout
	defer func() { provisionSRIOV, provisionTuning, readyTimeout = split, tune, wait }()
	readyTimeout = 0
	var calls []string
	var failing string
	provisionSRIOV = func(_ *plan.Exec, g *model.GPU, c model.SRIOVConfig) error {
		calls = append(calls, "split "+g.BDF)
		if g.BDF == failing {
			return errors.New("not enough MMIO resources")
		}
		return nil
	}
	provisionTuning = func(_ *plan.Exec, g *model.GPU, _ model.TuningConfig) error {
		calls = append(calls, "tune "+g.BDF)
		return nil
	}
	card := func(o sim.CardOptions, m model.Mode, s, u bool) *config.Card {
		c := &config.Card{Device: o.Device, SubVendor: o.SubVendor, SubDevice: o.SubDevice, Mode: m}
		if s {
			c.SRIOV = &model.SRIOVConfig{VFs: []model.VFConfig{{VRAMMiB: 1024}}}
		}
		if u {
			c.Tuning = &model.TuningConfig{PowerProfile: "power_saving"}
		}
		return c
	}
	a, b := sim.B50(3), sim.B60(0x43)
	taken := b
	taken.Driver = "vfio-pci"
	for _, c := range []struct {
		name    string
		cards   []sim.CardOptions
		cmdline string
		cfg     map[string]*config.Card
		failing string
		calls   []string
		errs    []string
	}{
		{"both", []sim.CardOptions{a, b}, "", map[string]*config.Card{bdf(3): card(a, model.ModeSRIOV, true, true), bdf(0x43): card(b, model.ModeSRIOV, true, false)}, "", []string{"split " + bdf(3), "tune " + bdf(3), "split " + bdf(0x43)}, nil},
		{"one fails, the rest goes on", []sim.CardOptions{a, b}, "", map[string]*config.Card{bdf(3): card(a, model.ModeSRIOV, true, true), bdf(0x43): card(b, model.ModeSRIOV, true, false)}, bdf(3), []string{"split " + bdf(3), "tune " + bdf(3), "split " + bdf(0x43)}, []string{bdf(3) + ": splitting it: not enough MMIO"}},
		{"way out", []sim.CardOptions{a}, "cefiro-gpu-manager.off=1", map[string]*config.Card{bdf(3): card(a, model.ModeSRIOV, true, true)}, "", nil, nil},
		{"whole on the host", []sim.CardOptions{a}, "", map[string]*config.Card{bdf(3): card(a, model.ModeXe, true, true)}, "", []string{"tune " + bdf(3)}, nil},
		{"mode never chosen", []sim.CardOptions{a}, "", map[string]*config.Card{bdf(3): card(a, "", true, false)}, "", nil, nil},
		{"reserved", []sim.CardOptions{a}, "", map[string]*config.Card{bdf(3): card(a, model.ModeVFIO, true, true)}, "", nil, nil},
		{"moved", []sim.CardOptions{a}, "", map[string]*config.Card{bdf(5): card(a, model.ModeSRIOV, true, true)}, "", nil, []string{bdf(5) + ": there is no device"}},
		{"another card there", []sim.CardOptions{b}, "", map[string]*config.Card{bdf(0x43): card(a, model.ModeSRIOV, true, true)}, "", nil, []string{"the device is 8086:e211"}},
		{"not an address", []sim.CardOptions{a}, "", map[string]*config.Card{"../../etc": card(a, model.ModeSRIOV, true, true)}, "", nil, []string{"there is no device"}},
		{"taken by vfio-pci", []sim.CardOptions{taken, a}, "", map[string]*config.Card{bdf(3): card(a, model.ModeSRIOV, true, false), bdf(0x43): card(b, model.ModeSRIOV, true, false)}, "", []string{"split " + bdf(3)}, []string{"vfio-pci has the card"}},
		{"nothing to do", []sim.CardOptions{a}, "", nil, "", nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls, failing = nil, c.failing
			h := sim.New(sim.Options{Cards: c.cards, Cmdline: c.cmdline})
			cfg := config.Defaults()
			if c.cfg != nil {
				cfg.Cards = c.cfg
			}
			err := Provision(context.Background(), h, cfg, nil)
			if !slices.Equal(calls, c.calls) {
				t.Errorf("%v, want %v", calls, c.calls)
			}
			if (err != nil) != (c.errs != nil) {
				t.Fatalf("%v", err)
			}
			for _, w := range c.errs {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%v lacks %q", err, w)
				}
			}
			ch := slices.DeleteFunc(h.Changes(), func(s string) bool { return strings.HasSuffix(s, failedMark) })
			if len(ch) != 0 {
				t.Errorf("touched by itself: %v", ch)
			}
			if h.Exists(failedMark) != (c.errs != nil) {
				t.Errorf("the next start of the app does not know how it went: %v", h.Exists(failedMark))
			}
		})
	}

	t.Run("xe takes a while", func(t *testing.T) {
		calls, failing, readyTimeout = nil, "", 5*time.Second
		o := a
		o.Driver = "none"
		h := sim.New(sim.Options{Cards: []sim.CardOptions{o}})
		_ = h.WriteAttr("/sys/bus/pci/devices/"+bdf(3)+"/driver_override", "")
		time.AfterFunc(50*time.Millisecond, func() { _ = h.WriteAttr("/sys/bus/pci/drivers_probe", bdf(3)) })
		cfg := config.Defaults()
		cfg.Cards[bdf(3)] = card(a, model.ModeSRIOV, true, false)
		if err := Provision(context.Background(), h, cfg, nil); err != nil || len(calls) != 1 {
			t.Errorf("%v %v", err, calls)
		}
	})
}

// The whole path with the real partitioning: choose, restart, provision.
func TestSplitAfterARestart(t *testing.T) {
	r := newRig(t, sim.Options{})
	r.split()
	r.must(r.mode(model.ModeSRIOV))
	r.h.Reboot(false)
	cfg, err := config.Parse([]byte(text(r.h, "/etc/cefiro-gpu-manager/config.json")))
	if err != nil {
		t.Fatal(err)
	}
	if err := Provision(context.Background(), r.h, cfg, func(l string) { t.Log(l) }); err != nil {
		t.Fatal(err)
	}
	if g := r.gpu(); g.NumVFs != 2 || r.state().Cards[0].Now != model.ModeSRIOV {
		t.Errorf("%d VFs", g.NumVFs)
	}
}

// A split made by hand, before Cefiro knew about it, is kept.
func TestTheCurrentSplitIsAdopted(t *testing.T) {
	r := newRig(t, sim.Options{})
	r.h = sim.Demo(model.Proxmox)
	r.eng = plan.NewEngine(r.h, "", nil)
	gpus := pci.Discover(r.h)
	guests.Fill(r.h, gpus)
	g := gpus[0]
	sriov.Fill(r.h, g, r.store.Card(g))
	p, err := PlanMode(context.Background(), r.h, Host(context.Background(), r.h), g, Choice{Mode: model.ModeSRIOV}, r.self, r.store)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "adopted" }) || slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Code == "no-partition" }) {
		t.Errorf("%+v", p.Notices)
	}
	if r.store.Card(g).SRIOV != nil {
		t.Error("saved before applying")
	}
	r.must(p)
	r.h.PowerVMs(false)
	r.h.Reboot(false)
	cfg, err := config.Parse([]byte(text(r.h, "/etc/cefiro-gpu-manager/config.json")))
	if err != nil {
		t.Fatal(err)
	}
	if err := Provision(context.Background(), r.h, cfg, func(l string) { t.Log(l) }); err != nil {
		t.Fatal(err)
	}
	now := pci.Discover(r.h)[0]
	saved := r.store.Card(g)
	sriov.Fill(r.h, now, saved)
	if len(now.VFs) != 3 || now.VFs[2].VRAM != 8<<30 || now.VFs[0].Driver != "vfio-pci" || len(now.SRIOV.Drift) != 0 || saved.Mode != model.ModeSRIOV {
		t.Errorf("%d VFs, drift %v", len(now.VFs), now.SRIOV.Drift)
	}
}

// A script that sets the turns of one GT only: they are kept, for both, and the
// plan says which ones.
func TestUnevenTurnsAreAdopted(t *testing.T) {
	r := newRig(t, sim.Options{Kernel: "6.18"})
	r.h.WriteAttr(pci.Dev(bdf(3), "sriov_numvfs"), "2")
	for _, fn := range []string{"pf", "vf1", "vf2"} {
		for attr, v := range map[string]string{"exec_quantum_ms": "20", "preempt_timeout_us": "40000"} {
			if err := r.h.WriteAttr("/sys/kernel/debug/dri/"+bdf(3)+"/gt0/"+fn+"/"+attr, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	g := r.gpu()
	sriov.Fill(r.h, g, r.store.Card(g))
	p, err := PlanMode(context.Background(), r.h, r.info(), g, Choice{Mode: model.ModeSRIOV}, r.self, r.store)
	if err != nil {
		t.Fatal(err)
	}
	if n := notice(p, "adopted"); n == nil || !strings.Contains(n.Body.ES, "Particiones 1 y 2: turno de 20 ms y tope de 40 ms") || strings.Contains(n.Body.ES, "los mismos turnos") {
		t.Errorf("%+v", n)
	}
	r.must(p)
	c := r.store.Card(g).SRIOV
	if c.HostQuantumMS != 20 || c.HostTimeoutUS != 40000 || c.VFs[1].QuantumMS != 20 || c.VFs[1].TimeoutUS != 40000 {
		t.Errorf("%+v", c)
	}
}

// The script runs for real here, in a copy of the few files it reads and writes.
func TestScript(t *testing.T) {
	es := []entry{
		{bdf: "0000:03:00.0", ids: "0x8086:0xe212:0x8086:0x1114", driver: "vfio-pci"},
		{bdf: "0000:04:00.0", ids: "0x8086:0xe2f7", driver: "vfio-pci", owner: "0000:03:00.0"},
		{bdf: "0000:43:00.0", ids: "0x8086:0xe211:0x1849:0x6023", driver: "none"},
		{bdf: "0000:55:00.0", ids: "0x8086:0xe212:0x8086:0x1114", driver: "vfio-pci"},
	}
	if got := parseEntries(reserve(es)); !slices.Equal(got, es) {
		t.Fatalf("%+v", got)
	}
	for _, tool := range tools {
		script := tool.files(es)[0].content
		for _, c := range []struct {
			name, cmdline string
			iommu         bool
			other         bool // another device sits at 03:00.0
			want          map[string]string
			probe         string
		}{
			{"normal", "quiet", true, false, map[string]string{"0000:03:00.0": "vfio-pci", "0000:04:00.0": "vfio-pci", "0000:43:00.0": "none"}, "0000:04:00.0"},
			{"way out", "quiet cefiro-gpu-manager.off=1 ro", true, false, map[string]string{"0000:03:00.0": "(null)", "0000:04:00.0": "(null)", "0000:43:00.0": "(null)"}, ""},
			{"way out, with underscores", "quiet cefiro_gpu_manager.off=1", true, false, map[string]string{"0000:03:00.0": "(null)", "0000:04:00.0": "(null)", "0000:43:00.0": "(null)"}, ""},
			{"not the way out", "quiet cefiro-gpu-manager.off=10", true, false, map[string]string{"0000:03:00.0": "vfio-pci", "0000:04:00.0": "vfio-pci", "0000:43:00.0": "none"}, "0000:04:00.0"},
			{"no iommu", "quiet", false, false, map[string]string{"0000:03:00.0": "(null)", "0000:04:00.0": "(null)", "0000:43:00.0": "none"}, ""},
			{"moved", "quiet", true, true, map[string]string{"0000:03:00.0": "(null)", "0000:04:00.0": "vfio-pci", "0000:43:00.0": "none"}, "0000:04:00.0"},
		} {
			t.Run(tool.name+" "+c.name, func(t *testing.T) {
				root := t.TempDir()
				put := func(p, s string) {
					p = filepath.Join(root, p)
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(p, []byte(s+"\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				first := []string{"e212", "8086", "1114"}
				if c.other {
					first = []string{"e211", "1849", "6023"}
				}
				for b, id := range map[string][]string{"0000:03:00.0": first, "0000:04:00.0": {"e2f7", "8086", "0000"}, "0000:43:00.0": {"e211", "1849", "6023"}} {
					d := "/sys/bus/pci/devices/" + b
					put(d+"/vendor", "0x8086")
					put(d+"/device", "0x"+id[0])
					put(d+"/subsystem_vendor", "0x"+id[1])
					put(d+"/subsystem_device", "0x"+id[2])
					put(d+"/driver_override", "(null)")
				}
				put("/sys/bus/pci/drivers_probe", "")
				put("/proc/cmdline", c.cmdline)
				put("/dev/kmsg", "")
				put("/bin/modprobe", "#!/bin/sh\necho \"$@\" >> "+root+"/modprobe.log")
				if c.iommu {
					put("/sys/class/iommu/ivhd0/x", "")
				}
				s := strings.NewReplacer("/sys/", root+"/sys/", "/proc/", root+"/proc/", "/dev/kmsg", root+"/dev/kmsg").Replace(script)
				put("/script", s+"\necho finished")
				run := func(args ...string) string {
					cmd := exec.Command("sh", args...)
					cmd.Env = append(os.Environ(), "PATH="+root+"/bin:"+os.Getenv("PATH"))
					b, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%v: %s", err, b)
					}
					return string(b)
				}
				if tool.name == "initramfs-tools" {
					if o := run(root+"/script", "prereqs"); o != "\n" {
						t.Errorf("prereqs: %q", o)
					}
					if b, _ := os.ReadFile(root + "/sys/bus/pci/devices/0000:43:00.0/driver_override"); string(b) != "(null)\n" {
						t.Error("asking for its order made it run")
					}
				}
				o := run(root + "/script")
				// dracut sources it: the boot has to go on after it.
				if tool.name == "dracut" && o != "finished\n" || tool.name != "dracut" && o != "" {
					t.Errorf("%q", o)
				}
				for b, want := range c.want {
					got, _ := os.ReadFile(root + "/sys/bus/pci/devices/" + b + "/driver_override")
					if strings.TrimSpace(string(got)) != want {
						t.Errorf("%s: %q, want %q", b, got, want)
					}
				}
				if got, _ := os.ReadFile(root + "/sys/bus/pci/drivers_probe"); strings.TrimSpace(string(got)) != c.probe {
					t.Errorf("probed %q", got)
				}
				if got, _ := os.ReadFile(root + "/modprobe.log"); (len(got) > 0) != (c.probe != "") {
					t.Errorf("modprobe: %q", got)
				}
			})
		}
	}
}

func TestHost(t *testing.T) {
	for _, c := range []struct {
		name    string
		opt     sim.Options
		prepare func(*sim.Host)
		want    model.HostInfo
	}{
		{"proxmox", sim.Options{}, nil, model.HostInfo{Platform: model.Proxmox, OSName: "Proxmox VE 9.3.2", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"debian", sim.Options{Platform: model.Debian, Intel: true, Lockdown: true}, nil, model.HostInfo{Platform: model.Debian, OSName: "Debian GNU/Linux 13 (trixie)", CPUVendor: "intel", IOMMU: true, Lockdown: "integrity"}},
		{"ubuntu", sim.Options{Platform: model.Debian}, (*sim.Host).Dracut, model.HostInfo{Platform: model.Debian, OSName: "Ubuntu 26.04.1 LTS", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"fedora", sim.Options{Platform: model.Fedora}, nil, model.HostInfo{Platform: model.Fedora, OSName: "Fedora Linux 44 (Server Edition)", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"arch", sim.Options{Platform: model.Arch}, nil, model.HostInfo{Platform: model.Arch, OSName: "Arch Linux", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"truenas", sim.Options{Platform: model.TrueNAS}, nil, model.HostInfo{Platform: model.TrueNAS, OSName: "TrueNAS 27.0.1", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"unraid", sim.Options{Platform: model.Unraid}, nil, model.HostInfo{Platform: model.Unraid, OSName: "Unraid 7.3.3", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"other", sim.Options{Platform: model.OtherOS}, nil, model.HostInfo{Platform: model.OtherOS, OSName: "Void Linux", CPUVendor: "amd", IOMMU: true, Lockdown: "none"}},
		{"no iommu", sim.Options{}, func(h *sim.Host) { h.Drop("/sys/kernel/iommu_groups") }, model.HostInfo{Platform: model.Proxmox, OSName: "Proxmox VE 9.3.2", CPUVendor: "amd", Lockdown: "none"}},
		{"lxc", sim.Options{Platform: model.Debian}, func(h *sim.Host) { h.Set("/proc/1/environ", "TERM=linux\x00container=lxc\x00") }, model.HostInfo{Platform: model.Debian, OSName: "Debian GNU/Linux 13 (trixie)", CPUVendor: "amd", IOMMU: true, Lockdown: "none", Virtual: "lxc"}},
		{"vm", sim.Options{Platform: model.Debian}, func(h *sim.Host) {
			h.Set("/proc/cpuinfo", "vendor_id\t: GenuineIntel\nflags\t\t: fpu hypervisor lahf_lm\n")
			h.Set("/sys/class/dmi/id/sys_vendor", "QEMU\n")
		}, model.HostInfo{Platform: model.Debian, OSName: "Debian GNU/Linux 13 (trixie)", CPUVendor: "intel", IOMMU: true, Lockdown: "none", Virtual: "kvm"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.opt.Cards = []sim.CardOptions{sim.B50(3)}
			h := sim.New(c.opt)
			if c.prepare != nil {
				c.prepare(h)
			}
			got := Host(context.Background(), h)
			if got.Kernel != h.Release() || got.Hostname != "homelab" || got.Cmdline == "" || !got.Container || !got.Simulated {
				t.Errorf("%+v", got)
			}
			c.want.Kernel, c.want.Hostname, c.want.Cmdline, c.want.Container, c.want.Simulated = got.Kernel, got.Hostname, got.Cmdline, true, true
			if got != c.want {
				t.Errorf("%+v\nwant\n%+v", got, c.want)
			}
		})
	}
}

// misplaced is a container without access to the host.
type misplaced struct{ *sim.Host }

func (m misplaced) Info() host.Info {
	return host.Info{Container: true, Root: "/", Problem: "pid-host"}
}

func TestContainerWithoutTheHost(t *testing.T) {
	r := newRig(t, sim.Options{})
	h := misplaced{r.h}
	info := Host(context.Background(), h)
	if info.Problem != "pid-host" {
		t.Fatalf("%+v", info)
	}
	st := State(context.Background(), h, info, []*model.GPU{r.gpu()}, r.store.Get(), Seen{})
	if st.Supported || !strings.Contains(st.Reason.ES, "pid: host") || st.Params == nil || len(st.Cards) != 1 || st.Cards[0].Now != model.ModeXe || st.Cards[0].Conflicts == nil {
		t.Errorf("%+v", st)
	}
	for _, f := range []func() (*plan.Plan, error){
		func() (*plan.Plan, error) {
			return PlanMode(context.Background(), h, info, r.gpu(), Choice{Mode: model.ModeVFIO}, r.self, r.store)
		},
		func() (*plan.Plan, error) {
			return PlanParams(context.Background(), h, info, map[string]bool{"pci=noats": true})
		},
		func() (*plan.Plan, error) {
			return PlanService(context.Background(), h, info, true, r.self, r.store)
		},
	} {
		if p, err := f(); err != nil || !p.Blocked() || len(p.Steps) != 0 {
			t.Errorf("%+v %v", p, err)
		}
	}
	c := Copy(h, r.self)
	if there, err := c.Load(true); there != nil || err == nil || c.Save(r.store.Get()) == nil || len(r.h.Changes()) != 0 {
		t.Errorf("%+v %v", there, err)
	}
}
