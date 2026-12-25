package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/boot"
	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

const (
	b50 = "0000:03:00.0"
	b60 = "0000:43:00.0"
	vf1 = "0000:03:00.1"
	vf2 = "0000:03:00.2"
)

const bootLog = `[    0.000000] Linux version 7.2.5-1-pve (build@proxmox) (gcc) #1 SMP PREEMPT_DYNAMIC
[    0.812345] AMD-Vi: Interrupt remapping enabled
[    4.100000] xe 0000:03:00.0: [drm] GT0: Using GuC firmware from xe/bmg_guc_70.bin version 70.65.0
[    4.900000] [drm] Initialized xe 1.1.0 for 0000:03:00.0 on minor 1
[    5.100000] xe 0000:43:00.0: [drm] GT0: Using GuC firmware from xe/bmg_guc_70.bin version 70.65.0
[    5.900000] [drm] Initialized xe 1.1.0 for 0000:43:00.0 on minor 2
`

// setup is a machine and what the rest of the app knows about it.
type setup struct {
	h        *sim.Host
	st       *model.State
	in       Input
	log, was string // kernel log of this boot and of the previous one
}

func (s *setup) gpu(bdf string) *model.GPU {
	for _, g := range s.st.GPUs {
		if g.BDF == bdf {
			return g
		}
	}
	return nil
}

func (s *setup) g() *model.GPU { return s.gpu(b50) }

// next is what the settings of the host will make of the B50.
func (s *setup) next(m model.Mode) { s.st.Boot.Cards[0].Next = m }

// merged leaves the B50 without its VFs, as a restart does.
func (s *setup) merged() { s.g().VFs, s.g().NumVFs, s.st.Boot.Cards[0].Now = nil, 0, model.ModeXe }

// offers leaves the B50 with another FWDATA, which allows this many VFs.
func (s *setup) offers(n int) { s.g().HWTotalVFs, s.g().TotalVFs = n, n }

// splits is a line of the host that creates VFs at boot.
func (s *setup) splits(file string) {
	s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: file, Line: "echo 3 > sriov_numvfs", Splits: true}}
}

// ours is the split that Cefiro makes at boot: its service is there and the mode is saved.
func ours() *setup {
	s := healthy()
	s.chose(model.ModeSRIOV)
	return s
}

// chose is the mode saved for the B50.
func (s *setup) chose(m model.Mode) { s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = m }) }

func (s *setup) conf(id, text string) { s.h.Set("/etc/pve/qemu-server/"+id+".conf", text) }

// file is where an attribute really is: the simulator creates files in the path
// it is given, without following links.
func (s *setup) file(bdf, name string) string {
	l, _ := s.h.Readlink(pci.Dev(bdf))
	return "/sys" + strings.TrimPrefix(l, "../../..") + "/" + name
}

func (s *setup) attr(bdf, name, v string) { s.h.Set(s.file(bdf, name), v) }

// lost keeps the size of a region and drops its address, as the kernel does with
// one that did not fit.
func (s *setup) lost(bdf string, i int) {
	r, _ := host.ReadString(s.h, pci.Dev(bdf, "resource"))
	l := strings.Split(r, "\n")
	size := pci.Regions(s.h, bdf)[i].Size
	l[i] = "0x0000000000000000 0x" + strings.ToLower(hex(size-1)) + " 0x000000000014220c"
	s.attr(bdf, "resource", strings.Join(l, "\n")+"\n")
}

func hex(n int64) string {
	const d = "0123456789abcdef"
	b := []byte(strings.Repeat("0", 16))
	for i := 15; n > 0; i, n = i-1, n>>4 {
		b[i] = d[n&15]
	}
	return string(b)
}

// from reads the machine as the server does.
func from(h *sim.Host) *setup {
	if h.Exists("/sys/module/xe") {
		h.Dir("/sys/module/xe/parameters")
	}
	line, _ := host.ReadString(h, "/proc/cmdline")
	st := &model.State{Version: "1.0.0", GPUs: pci.Discover(h), Host: model.HostInfo{Hostname: "homelab", Kernel: h.Release(),
		Platform: h.Opt.Platform, OSName: "Proxmox VE", CPUVendor: "amd", Container: true, IOMMU: true, Lockdown: "none", Cmdline: line}}
	st.Boot = model.BootState{Supported: true, Service: model.ServiceState{Installed: true, Enabled: true}}
	s := &setup{h: h, st: st, log: bootLog}
	s.in = Input{State: st, Firmware: map[string]*model.FirmwareState{}, Tuning: map[string]*model.TuningState{}}
	for _, g := range st.GPUs {
		mode := model.ModeXe
		if g.NumVFs > 0 {
			mode = model.ModeSRIOV
		}
		st.Boot.Cards = append(st.Boot.Cards, model.BootCard{BDF: g.BDF, Now: mode, Next: mode})
		g.SRIOV = model.SRIOVState{Supported: true, Method: "sysfs", CanVRAM: true, CanSched: true, UsableVRAM: g.VRAMBytes - 1<<30, PFQuantumMS: 8, PFTimeoutUS: 40000}
		for i, v := range g.VFs {
			v.VRAM, v.QuantumMS, v.TimeoutUS = []int64{4, 2, 6}[i%3]<<30, 8, 40000
		}
		s.in.Firmware[g.BDF] = &model.FirmwareState{BDF: g.BDF, Available: true, IGSC: "1.0.1.0",
			Parts: []model.FWPart{{Component: model.FWCode, Version: "21.1182"}, {Component: model.FWData, Version: "203.37"}},
			Fwupd: model.FwupdState{Installed: true, Version: "2.0.16", Blocked: true}}
		watts := 18.0
		s.in.Samples = append(s.in.Samples, &model.Sample{T: 1000, BDF: g.BDF, Mode: "live", Temps: []model.Temp{{Key: "pkg", C: 45, CritC: 100}},
			GTs: []model.GT{{N: 0}, {N: 1}}, Power: model.Power{Card: &watts}})
	}
	return s
}

// healthy is a well configured host: a B50 split among guests and a B60 that
// nobody has touched.
func healthy() *setup {
	h := sim.New(sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B60(0x43)}, VMs: []sim.VM{
		{ID: 101, Name: "win11-desk", Devices: []string{vf1}}, {ID: 102, Name: "media", Devices: []string{vf2}}}})
	h.WriteAttr(pci.Dev(b50, "sriov_drivers_autoprobe"), "0")
	h.WriteAttr(pci.Dev(b50, "sriov_numvfs"), "3")
	for _, v := range []string{vf1, vf2, "0000:03:00.3"} {
		h.WriteAttr(pci.Dev(v, "driver_override"), "vfio-pci")
		h.WriteAttr("/sys/bus/pci/drivers_probe", v)
	}
	s := from(h)
	s.conf("101", "name: win11-desk\nmachine: pc-q35-10.0\ncpu: host\nostype: win11\nonboot: 1\nhostpci0: 0000:03:00.1,pcie=1\n")
	s.conf("102", "name: media\nmachine: q35\ncpu: x86-64-v3\nostype: l26\nhostpci0: 03:00.2,pcie=1\n")
	s.g().SRIOV.Desired = &model.SRIOVConfig{VFs: make([]model.VFConfig, 3)}
	h.Changes()
	return s
}

// whole is a host with a single card and nothing done to it.
func whole() *setup { return from(sim.New(sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})) }

func (s *setup) logs() {
	s.h.Handle("dmesg", func(context.Context, host.Cmd) (host.Result, error) { return sim.OK(s.log) })
	s.h.Handle("journalctl", func(_ context.Context, c host.Cmd) (host.Result, error) {
		if slices.Contains(c.Args, "-1") {
			return sim.OK(s.was)
		}
		return sim.OK(s.log)
	})
}

func (s *setup) run(t *testing.T) []model.Check {
	t.Helper()
	s.logs()
	cs := Run(t.Context(), s.h, s.in)
	inspect(t, cs)
	if c := s.h.Changes(); len(c) > 0 {
		t.Errorf("the doctor changed the machine: %v", c)
	}
	return cs
}

func find(cs []model.Check, id, bdf string) *model.Check {
	for i, c := range cs {
		if c.ID == id && c.GPU == bdf {
			return &cs[i]
		}
	}
	return nil
}

func both(t i18n.Text) string { return t.ES + "\n" + t.EN }

// inspect is what every check must be, whatever it says.
func inspect(t *testing.T, cs []model.Check) {
	t.Helper()
	areas := []string{"platform", "pci", "firmware", "driver", "sriov", "thermal", "guests", "app"}
	pages := []string{"", "sriov", "firmware", "boot", "tuning", "logs"}
	seen := map[string]bool{}
	for i, c := range cs {
		if k := c.ID + c.GPU; seen[k] {
			t.Errorf("%s: repeated for %q", c.ID, c.GPU)
		} else {
			seen[k] = true
		}
		if _, valid := order[c.Status]; !valid || !slices.Contains(areas, c.Area) || !slices.Contains(pages, c.Page) {
			t.Errorf("%s: status %q, area %q, page %q", c.ID, c.Status, c.Area, c.Page)
		}
		if i > 0 && order[cs[i-1].Status] > order[c.Status] {
			t.Errorf("%s (%s) comes after %s", c.ID, c.Status, cs[i-1].Status)
		}
		texts := []i18n.Text{c.Title}
		if c.Status != ok {
			texts = append(texts, c.Detail, c.Fix)
		}
		for _, x := range texts {
			switch {
			case x.ES == "" || x.EN == "":
				t.Errorf("%s: text missing: %q", c.ID, x)
			case x.ES == x.EN:
				t.Errorf("%s: not translated: %q", c.ID, x.ES)
			case strings.ContainsAny(both(x), "!¡%") && !strings.Contains(both(x), "xe.force_probe=!") || strings.Contains(both(x), "  "):
				t.Errorf("%s: badly written: %q", c.ID, x)
			}
		}
		if strings.Count(c.Evidence, "\n") > 24 {
			t.Errorf("%s: %d lines of evidence", c.ID, strings.Count(c.Evidence, "\n"))
		}
	}
}

func TestHealthyHost(t *testing.T) {
	s := healthy()
	cs := s.run(t)
	for _, c := range cs {
		if c.Status == fail || c.Status == warn {
			t.Errorf("false alarm: %s %s %s: %s\n%s", c.Status, c.ID, c.GPU, c.Title.EN, c.Evidence)
		}
	}
	if len(cs) < 30 {
		t.Errorf("only %d checks", len(cs))
	}
	for _, id := range []string{"driver.bound", "driver.wedged", "driver.hangs", "driver.firmware", "pci.window", "pci.group", "sriov.kernel", "sriov.drift",
		"sriov.memory", "sriov.shares", "sriov.vfs", "guests.missing", "firmware.fwupd", "thermal.temp", "thermal.idle"} {
		if c := find(cs, id, b50); c == nil || c.Status != ok {
			t.Errorf("%s: %+v", id, c)
		}
	}
}

// TestSplitThatDoesNotFit: with fewer VFs in the new FWDATA the saved split cannot be
// applied, so nothing may tell to apply it, nor to have it applied at boot.
func TestSplitThatDoesNotFit(t *testing.T) {
	for name, do := range map[string]func(*setup){
		"no mode chosen":     func(s *setup) { s.next(model.ModeXe) },
		"mode chosen":        func(s *setup) { s.chose(model.ModeSRIOV) },
		"the service failed": func(s *setup) { s.chose(model.ModeSRIOV); s.st.Boot.Service.Failed = true },
		"no service":         func(s *setup) { s.next(model.ModeXe); s.st.Boot.Service = model.ServiceState{} },
	} {
		s := healthy()
		s.merged()
		s.offers(2)
		do(s)
		for _, c := range s.run(t) {
			for _, bad := range []string{"Aplica otra vez", "aplica otra vez", "elige «Repartida para varias VM»", "Reinicia el host cuando", "Instala el servicio"} {
				if strings.Contains(c.Fix.ES, bad) {
					t.Errorf("%s: %s: %s", name, c.ID, c.Fix.ES)
				}
			}
		}
	}
}

// Every platform gets the same answers about its guests, and only Proxmox hears of
// Proxmox.
func TestDemo(t *testing.T) {
	for _, p := range sim.Platforms {
		s := from(sim.Demo(p))
		s.log = ""
		got := map[string]string{}
		for _, c := range s.run(t) {
			// The demo's B60 is assigned whole to a VM and nothing prevents it from working.
			if c.Status == fail {
				t.Errorf("%s: %s %s: %s\n%s", p, c.ID, c.GPU, c.Title.EN, c.Evidence)
			}
			if c.Area == "guests" {
				got[strings.TrimSpace(c.ID+" "+c.GPU)] = c.Status + " " + c.Detail.EN + c.Title.EN
			}
			for _, x := range []i18n.Text{c.Title, c.Detail, c.Fix} {
				for _, w := range []string{"Proxmox", "Todas las funciones", "All Functions", "Primary GPU"} {
					if p != model.Proxmox && strings.Contains(x.ES+x.EN, w) {
						t.Errorf("%s: %s speaks of %s: %s", p, c.ID, w, x.EN)
					}
				}
			}
			if strings.ContainsAny(c.Evidence, "\x00") || regexp.MustCompile(`VM (10[123]|5f0c1c1e)`).MatchString(c.Title.EN+c.Detail.EN+c.Fix.EN+c.Evidence) {
				t.Errorf("%s: %s calls a VM by its number: %s %s", p, c.ID, c.Detail.EN, c.Evidence)
			}
		}
		if !strings.HasPrefix(got["guests.missing "+b50], ok) || !strings.HasPrefix(got["guests.card 0000:43:00.0"], warn) || !strings.Contains(got["guests.card 0000:43:00.0"], "VM win11-games") {
			t.Errorf("%s: %q", p, got)
		}
	}
}

// The same problems are found in the machines of libvirt.
func TestLibvirtGuests(t *testing.T) {
	const xml = `<domain type='kvm'><name>%s</name><metadata><libosinfo:libosinfo xmlns:libosinfo="http://libosinfo.org/xmlns/libvirt/domain/1.0"><libosinfo:os id="%s"/></libosinfo:libosinfo></metadata>
<os><type arch='x86_64' machine='%s'>hvm</type></os><features>%s</features>%s<devices>
<hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0x0000' bus='0x03' slot='%s' function='%s'/></source></hostdev></devices></domain>`
	const win = "http://microsoft.com/win/11"
	machine := func(auto bool, args ...any) func(*sim.Host) {
		return func(h *sim.Host) {
			h.Set("/etc/libvirt/qemu/games.xml", fmt.Sprintf(xml, append([]any{"games"}, args...)...))
			if auto {
				h.Link("/etc/libvirt/qemu/autostart/games.xml", "/etc/libvirt/qemu/games.xml")
			}
		}
	}
	good := "<cpu mode='host-passthrough'/>"
	for _, c := range []struct {
		name   string
		do     func(*sim.Host)
		id     string
		status string
		says   string
	}{
		{"a partition", machine(true, win, "pc-q35-10.0", "", good, "0x00", "0x1"), "guests.missing", ok, ""},
		{"a partition, as PCIe", machine(true, win, "pc-q35-10.0", "", good, "0x00", "0x1"), "guests.pcie", ok, ""},
		{"a partition, nothing suspicious", machine(true, win, "pc-q35-10.0", "", good, "0x00", "0x1"), "guests.windows", "", ""},
		{"a partition that is not there", machine(false, win, "pc-q35-10.0", "", good, "0x01", "0x0"), "guests.missing", warn, "VM games: 03:01.0"},
		{"the whole card", machine(false, win, "pc-q35-10.0", "", good, "0x00", "0x0"), "guests.card", fail, "VM games: hostdev 03:00.0"},
		{"the whole card, Windows", machine(false, win, "pc-q35-10.0", "", good, "0x00", "0x0"), "guests.reflash", warn, "VM games"},
		{"the whole card, Linux", machine(false, "http://debian.org/debian/13", "pc-q35-10.0", "", good, "0x00", "0x0"), "guests.reflash", "", ""},
		{"i440fx", machine(false, win, "pc-i440fx-10.0", "", good, "0x00", "0x1"), "guests.pcie", info, "VM games: machine pc-i440fx-10.0"},
		{"another processor", machine(false, win, "pc-q35-10.0", "", "<cpu mode='host-model'/>", "0x00", "0x1"), "guests.windows", info, "host-model"},
		{"hidden", machine(false, win, "pc-q35-10.0", "<kvm><hidden state='on'/></kvm>", good, "0x00", "0x1"), "guests.windows", info, "hypervisor hidden"},
		{"hidden, by feature", machine(false, "", "pc-q35-10.0", "<hyperv/>", "<cpu mode='host-passthrough'><feature policy='disable' name='hypervisor'/></cpu>", "0x00", "0x1"), "guests.windows", info, "hypervisor hidden"},
		{"it starts too early", machine(true, win, "pc-q35-10.0", "", good, "0x00", "0x1"), "guests.order", warn, "VM games"},
		{"it does not start by itself", machine(false, win, "pc-q35-10.0", "", good, "0x00", "0x1"), "guests.order", "", ""},
	} {
		h := sim.New(sim.Options{Platform: model.Debian, Cards: []sim.CardOptions{sim.B50(3)}})
		h.WriteAttr(pci.Dev(b50, "sriov_numvfs"), "3")
		c.do(h)
		s := from(h)
		s.st.Boot.Service = model.ServiceState{}
		s.st.Boot.Cards[0].Next = model.ModeXe
		s.in.Firmware[b50].Profile = &model.Profile{VFs: 24, Golden: true, Version: "203.37"}
		h.Changes()
		var got *model.Check
		for _, k := range s.run(t) {
			if k.ID == c.id {
				got = &k
			}
		}
		switch {
		case got == nil && c.status != "", got != nil && got.Status != c.status, got != nil && !strings.Contains(got.Evidence, c.says):
			t.Errorf("%s: %+v", c.name, got)
		case got != nil && strings.Contains(fmt.Sprint(got), "Proxmox"):
			t.Errorf("%s speaks of Proxmox: %+v", c.name, got)
		}
	}
}

func TestSerializesWithoutNulls(t *testing.T) {
	cs := Run(t.Context(), sim.New(sim.Options{}), Input{})
	b, _ := json.Marshal(cs)
	if !strings.HasPrefix(string(b), "[") {
		t.Errorf("%s", b)
	}
	b, _ = json.Marshal(run(t.Context(), sim.New(sim.Options{}), Input{}, nil, time.Second))
	if string(b) != "[]" {
		t.Errorf("%s", b)
	}
}

func TestSurvivesEmptyInput(t *testing.T) {
	h := sim.New(sim.Options{Cards: []sim.CardOptions{sim.B50(3)}})
	for name, in := range map[string]Input{
		"nothing":    {},
		"nil card":   {State: &model.State{GPUs: []*model.GPU{nil, {}, {BDF: "../../etc"}}}, Samples: []*model.Sample{nil}},
		"bare card":  {State: &model.State{GPUs: []*model.GPU{{BDF: b50}}}, Firmware: map[string]*model.FirmwareState{b50: nil}, Tuning: map[string]*model.TuningState{b50: nil}},
		"empty info": {State: &model.State{GPUs: []*model.GPU{{BDF: b50, Driver: "xe", VFs: []*model.VF{{}}}}}, Firmware: map[string]*model.FirmwareState{b50: {}}, Tuning: map[string]*model.TuningState{b50: {Available: true}}, Samples: []*model.Sample{{BDF: b50}}},
	} {
		cs := Run(t.Context(), h, in)
		inspect(t, cs)
		for _, c := range cs {
			if strings.HasPrefix(c.ID, "app.internal") {
				t.Errorf("%s: %s", name, c.Evidence)
			}
		}
	}
}

func TestBrokenRules(t *testing.T) {
	s := whole()
	s.logs()
	release := make(chan struct{})
	defer close(release)
	fine := func(id string) rule {
		return rule{id: id, host: func(*env) []model.Check { return passed(id, "app", T("bien", "fine")) }}
	}
	rs := []rule{fine("a"), {id: "bad", host: func(*env) []model.Check { panic("boom") }},
		{id: "bad.card", card: func(_ *env, g *model.GPU) []model.Check { return passed(g.VFs[99].BDF, "app", T("", "")) }}, fine("b")}
	for range workers + 1 { // more than the workers: they must not starve what already finished
		rs = append(rs, rule{id: "stuck", card: func(*env, *model.GPU) []model.Check { <-release; return nil }})
	}
	start := time.Now()
	cs := run(t.Context(), s.h, s.in, rs, 300*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
	inspect(t, cs)
	if c := find(cs, "app.unfinished", ""); c == nil || c.Status != warn || !strings.Contains(c.Evidence, "stuck") {
		t.Errorf("%+v", c)
	}
	late := find(cs, "app.unfinished", "").Evidence // the stuck ones may have taken every worker first
	for id, bdf := range map[string]string{"app.internal.bad": "", "app.internal.bad.card": b50} {
		if find(cs, id, bdf) == nil && !strings.Contains(late, "bad") {
			t.Errorf("%s is missing: %+v", id, cs)
		}
	}
}

func TestWorkersAreBounded(t *testing.T) {
	s := whole()
	s.logs()
	now, most := make(chan int, 1), 0
	now <- 0
	var rs []rule
	for range 40 {
		rs = append(rs, rule{id: "x", host: func(*env) []model.Check {
			n := <-now
			most = max(most, n+1)
			now <- n + 1
			time.Sleep(2 * time.Millisecond)
			now <- <-now - 1
			return nil
		}})
	}
	run(t.Context(), s.h, s.in, rs, 5*time.Second)
	<-now
	if most > workers || most < 2 {
		t.Errorf("%d at once", most)
	}
}

func TestStuckKernelLog(t *testing.T) {
	s := whole()
	release := make(chan struct{})
	defer close(release)
	stuck := func(context.Context, host.Cmd) (host.Result, error) { <-release; return host.Result{}, nil }
	s.h.Handle("dmesg", stuck)
	s.h.Handle("journalctl", stuck)
	start := time.Now()
	cs := run(t.Context(), s.h, s.in, rules, 400*time.Millisecond)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
	inspect(t, cs)
	if c := find(cs, "app.log", ""); c == nil || c.Status != info {
		t.Errorf("app.log: %+v", c)
	}
	if c := find(cs, "pci.ats", b50); c == nil {
		t.Error("the rules that need no log were lost")
	}
	if c := find(cs, "driver.wedged", b50); c != nil {
		t.Errorf("claims to know: %+v", c)
	}
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := healthy()
	s.logs()
	start := time.Now()
	inspect(t, Run(ctx, s.h, s.in))
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s", d)
	}
}

func TestLogSources(t *testing.T) {
	const old = "[ 9.0] xe 0000:03:00.0: rotated\n"
	for _, c := range []struct {
		name                 string
		dmesg, journal, ours string
		read, whole          bool
		lines                int
	}{
		{"nothing", "", "", "", false, false, 0},
		{"dmesg", bootLog, "", "", true, true, 5},
		{"rotated dmesg, whole journal", old, bootLog, "", true, true, 5},
		{"rotated dmesg only", old, "", "", true, false, 1},
		{"no dmesg on the host", "", "", bootLog, true, true, 5},
	} {
		h := sim.New(sim.Options{})
		h.Handle("dmesg", func(_ context.Context, k host.Cmd) (host.Result, error) {
			if k.OnHost {
				return sim.OK(c.dmesg)
			}
			return sim.OK(c.ours)
		})
		h.Handle("journalctl", func(_ context.Context, k host.Cmd) (host.Result, error) {
			if slices.Contains(k.Args, "-1") {
				return host.Result{Code: 1}, nil
			}
			return sim.OK(c.journal)
		})
		if k := readLog(t.Context(), h); k.read != c.read || k.whole != c.whole || len(k.lines) != c.lines {
			t.Errorf("%s: %+v", c.name, k)
		}
	}
}

func TestEvidenceIsShort(t *testing.T) {
	var l []string
	for i := range 50 {
		l = append(l, "[   "+string(rune('0'+i%10))+".5] xe 0000:03:00.0: the same line")
	}
	if got := evidence(l); strings.Contains(got, "\n") {
		t.Errorf("%q", got)
	}
	l = append(l, "a", "b", "c", strings.Repeat("ñ", 400))
	got := strings.Split(evidence(l), "\n")
	if len(got) != 4 || len(got[3]) > 230 || got[0] != "a" {
		t.Errorf("%q", got)
	}
}

func TestParseGuests(t *testing.T) {
	h := sim.New(sim.Options{})
	h.Set("/etc/pve/mapping/pci.cfg", `arc-vf
	map id=8086:e212,iommugroup=36,node=homelab,path=0000:03:00.4
	map id=8086:e212,iommugroup=37,node=homelab,path=0000:03:00.5
	map id=8086:e212,iommugroup=37,node=other,path=0000:81:00.1
	mdev 1

nas
	map id=1234:5678,node=homelab,path=0000:09:00.0;0000:09:00.1
`)
	conf := func(id, s string) { h.Set("/etc/pve/qemu-server/"+id+".conf", s) }
	conf("200", "#comment with name: no\nname: a\nhostpci0: mapping=arc-vf,pcie=1,x-vga=1\n")
	conf("90", "name: b\nonboot: 1\nhostpci0: 03:00,pcie=1\nhostpci1: host=0000:09:00.0;0000:09:00.1\n\n[snap]\nhostpci2: 0000:03:00.7\nname: old\n")
	conf("300", "name: nothing\n")
	conf("bad", "hostpci0: 03:00.0\n")
	conf("400", "name: c\nhostpci0: ../../x,pcie=1\nhostpci1: 0000:03:00.G\n")
	gs := readGuests(h)
	if len(gs) != 3 || gs[0].id != "90" || gs[1].id != "200" || gs[2].id != "400" {
		t.Fatalf("%+v", gs)
	}
	b, a, c := gs[0], gs[1], gs[2]
	if b.name != "b" || !b.auto || len(b.pci) != 2 || !b.pci[0].whole || !slices.Equal(b.pci[0].addrs, []string{b50}) || len(b.pci[1].addrs) != 2 {
		t.Errorf("%+v", b)
	}
	if p := a.pci[0]; !p.mapped || !slices.Equal(p.addrs, []string{"0000:03:00.4", "0000:03:00.5"}) || !slices.Contains(a.suspects, "x-vga=1") || a.auto {
		t.Errorf("%+v", a)
	}
	if len(c.pci[0].addrs) != 0 || len(c.pci[1].addrs) != 0 {
		t.Errorf("%+v", c)
	}
	g := &model.GPU{BDF: b50}
	if card, _ := b.pci[0].uses(g); !card {
		t.Error("a slot without function is the whole card")
	}
	if card, vfs := a.pci[0].uses(g); card || len(vfs) != 2 {
		t.Error("mapped VFs")
	}
	conf("91", "name: b\nhostpci0: 03:00.1\n")
	if gs := readGuests(h); gs[0].String() != "VM b (90)" || gs[1].String() != "VM b (91)" || gs[2].String() != "VM a" {
		t.Errorf("two with the same name: %v", gs)
	}
}

func TestWindowsVMs(t *testing.T) {
	gpus := []*model.GPU{{BDF: b50}, nil, {BDF: "03"}, {BDF: b60}}
	pve := sim.New(sim.Options{})
	pve.Set("/etc/pve/mapping/pci.cfg", "arc\n\tmap node=homelab,path=0000:03:00.4\n\tmap node=homelab,path=0000:43:00.1\n\tmap node=other,path=0000:03:00.0\nb60\n\tmap node=homelab,path=0000:43:00.0\n")
	for id, s := range map[string]string{
		"100": "name: linux\nostype: l26\nhostpci0: 03:00.0\n",
		"101": "name: office\nostype: win11\nhostpci0: 0000:03:00.1,pcie=1\n",
		"102": "name: games\nostype: win11\nhostpci0: 03:00,pcie=1\n", // the slot is the card and its VFs
		"103": "name: farm\nostype: win10\nhostpci0: mapping=arc,pcie=1\n",
		"104": "name: render\nostype: win11\nhostpci0: mapping=b60\n",
		"105": "ostype: win11\nhostpci0: 43:00.2\n",
		"106": "name: office\nostype: win11\nhostpci0: 43:00.0;43:00.3\n",
		"107": "name: usb\nostype: win11\nhostpci0: 05:00.0\n",
		"108": "name: past\nostype: win11\n\n[snap]\nhostpci0: 03:00.0\n",
	} {
		pve.Set("/etc/pve/qemu-server/"+id+".conf", s)
	}
	other := sim.New(sim.Options{Platform: model.TrueNAS})
	const xml = "<domain type='kvm'><name>%s</name><title>%s</title><os><type machine='pc-q35-10.0'>hvm</type></os><features>%s</features><devices><hostdev mode='subsystem' type='pci'><source><address domain='0x0000' bus='0x%s' slot='0x00' function='0x%d'/></source></hostdev></devices></domain>"
	other.Set("/etc/libvirt/qemu/1.xml", fmt.Sprintf(xml, "0a1b", "win-desk", "<hyperv/>", "03", 0))
	other.Set("/etc/libvirt/qemu/2.xml", fmt.Sprintf(xml, "0a1c", "win-lab", "<hyperv/>", "43", 1))
	other.Set("/etc/libvirt/qemu/3.xml", fmt.Sprintf(xml, "0a1d", "media", "", "03", 1))
	for _, c := range []struct {
		name string
		h    host.Host
		gpus []*model.GPU
		want []WindowsVM
	}{
		{"Proxmox", pve, gpus, []WindowsVM{{"office (101)", b50, false}, {"games", b50, true}, {"farm", b50, false}, {"farm", b60, false},
			{"render", b60, true}, {"105", b60, false}, {"office (106)", b60, true}}},
		{"libvirt", other, gpus, []WindowsVM{{"win-desk", b50, true}, {"win-lab", b60, false}}},
		{"no cards", pve, nil, []WindowsVM{}},
		{"no VMs", sim.New(sim.Options{}), gpus, []WindowsVM{}},
	} {
		if got := WindowsVMs(c.h, c.gpus); got == nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// Every system is told what works on it: its own logs, its own menus and its own updates.
func TestEachSystemItsOwn(t *testing.T) {
	nomodeset := func(s *setup) { s.g().Driver, s.st.Host.Cmdline = "", "quiet nomodeset" }
	manual := func(loader string) func(*setup) {
		return func(s *setup) { nomodeset(s); s.st.Boot.Supported, s.st.Boot.Bootloader = false, loader }
	}
	old := func(s *setup) { s.g().TotalVFs = 0 }
	dead := func(fwupd bool) func(*setup) {
		return func(s *setup) {
			s.g().Survivability, s.g().Driver, s.in.Firmware[b50].Fwupd.Installed = "Boot", "", fwupd
		}
	}
	for _, c := range []struct {
		p    model.Platform
		do   func(*setup)
		id   string
		says string // what the way out must say
		not  string // and what it must not
	}{
		{model.Debian, (*setup).merged, "sriov.drift", "journalctl -b -u 'cefiro-gpu-manager*'", "syslog"},
		{model.Unraid, (*setup).merged, "sriov.drift", "grep cefiro-gpu-manager /var/log/syslog", "journalctl"},
		{model.TrueNAS, (*setup).merged, "sriov.drift", "/var/log/middlewared.log", "journalctl"},
		{model.Unraid, old, "sriov.kernel", "Unraid 7.3", "6.17"},
		{model.Debian, old, "sriov.kernel", "6.17", "Unraid"},
		{model.Unraid, nomodeset, "driver.bound", "en la página Arranque", "grub"},
		{model.Debian, manual("grub"), "driver.bound", "/etc/default/grub", "página Arranque"},
		{model.Arch, manual(""), "driver.bound", "gestor de arranque", "grub"},
		{model.Fedora, func(s *setup) { manual("grub")(s); s.h.Set("/run/ostree-booted", "") }, "driver.bound", "rpm-ostree kargs --delete=nomodeset", "grub"},
		{model.SUSE, func(s *setup) { manual("grub")(s); s.h.Set("/usr/sbin/transactional-update", "") }, "driver.bound", "transactional-update grub.cfg", "grub2-mkconfig"},
		{model.SUSE, func(s *setup) { manual("systemd-boot")(s); s.h.Set("/usr/bin/sdbootutil", "") }, "driver.bound", "sdbootutil update-all-entries", "gestor"},
		{model.SUSE, func(s *setup) {
			manual("systemd-boot")(s)
			s.h.Set("/usr/bin/sdbootutil", "")
			s.h.Set("/usr/sbin/transactional-update", "")
		}, "driver.bound", "sdbootutil update-all-entries", "transactional"},
		{model.SUSE, func(s *setup) {
			manual("grub")(s)
			s.h.Set("/usr/bin/sdbootutil", "")
			s.h.Set("/usr/sbin/transactional-update", "")
			s.h.Set("/boot/efi/loader/entries/opensuse-1.conf", "options quiet\n")
		}, "driver.bound", "sdbootutil update-all-entries", "transactional"},
		{model.SUSE, func(s *setup) {
			manual("grub")(s)
			s.h.Set("/usr/bin/sdbootutil", "")
			s.h.Set("/usr/sbin/transactional-update", "")
		}, "driver.bound", "transactional-update grub.cfg", "sdbootutil"},
		{model.TrueNAS, dead(false), "driver.survivability", "otro Linux desde un USB", "instálalo"},
		{model.Debian, dead(false), "driver.survivability", "instálalo antes", "USB"},
		{model.Debian, dead(true), "driver.survivability", "fwupdmgr update", "instálalo"},
	} {
		s := healthy()
		s.st.Host.Platform = c.p
		c.do(s)
		k := s.check(t, c.id, b50)
		if k == nil || !strings.Contains(k.Fix.ES, c.says) || strings.Contains(k.Fix.ES, c.not) || k.Fix.EN == "" {
			t.Errorf("%s: %s: %+v", c.p, c.id, k)
		}
	}
	// Nor is anybody sent to a page where nothing can be ticked.
	for _, c := range []struct {
		do        func(*setup)
		says, not string
	}{
		{func(*setup) {}, "Añade «%s» en la página Arranque", "grub"},
		{func(s *setup) { manual("grub")(s); s.h.Set("/run/ostree-booted", "") }, "rpm-ostree kargs --append=%s", "página Arranque"},
		{manual("grub"), "/etc/default/grub", "página Arranque"},
		{manual(""), "gestor de arranque", "página Arranque"},
	} {
		s := healthy()
		c.do(s)
		s.g().Driver, s.g().ATS = "xe", "on"
		s.st.Host.CPUVendor, s.st.Host.IOMMU, s.st.Host.Cmdline = "intel", false, "quiet"
		s.log += "[  900.0] iommu ivhd0: AMD-Vi: Event logged [IOTLB_INV_TIMEOUT device=0000:03:00.0 address=0x1]\n"
		for id, p := range map[string]string{"platform.iommu": "intel_iommu=on", "pci.ats": "pci=noats", "pci.hang": "pci=noats"} {
			gpu := ""
			if id == "pci.ats" {
				gpu = b50
			}
			if k := s.check(t, id, gpu); k == nil || !strings.Contains(k.Fix.ES, strings.ReplaceAll(c.says, "%s", p)) || !strings.Contains(k.Fix.ES, p) || strings.Contains(k.Fix.ES, c.not) || !strings.Contains(k.Fix.EN, p) {
				t.Errorf("%s: %+v", id, k)
			}
		}
	}
	// Nobody is told to set a parameter that is there.
	for line, want := range map[string]bool{"intel_iommu=on iommu=pt": false, "quiet": true} {
		s := healthy()
		s.st.Host.CPUVendor, s.st.Host.IOMMU, s.st.Host.Cmdline = "intel", false, line
		if k := s.check(t, "platform.iommu", ""); k == nil || !strings.Contains(k.Fix.ES, "VT-d") || strings.Contains(k.Fix.ES, "intel_iommu=on") != want {
			t.Errorf("%s: %+v", line, k)
		}
	}
	// TrueNAS sets this one by itself and does not let anybody remove it.
	for p, want := range map[model.Platform]string{model.TrueNAS: ok, model.Debian: info} {
		s := healthy()
		s.st.Host.Platform, s.st.Host.Cmdline = p, "amd_iommu=on iommu=pt"
		if k := s.check(t, "platform.params", ""); k == nil || k.Status != want {
			t.Errorf("%s: %+v", p, k)
		}
	}
}

// TestKeptFromStarting: a card without a driver because of a setting of the system is not
// a choice of its owner, whatever the next boot does with it.
func TestKeptFromStarting(t *testing.T) {
	t.Parallel()
	for _, p := range []model.Platform{model.Proxmox, model.Debian, model.Fedora, model.Arch, model.TrueNAS, model.Unraid, model.OtherOS} {
		for _, c := range []struct {
			name string
			line string
			do   func(*sim.Host)
			mode model.Mode // the one saved
			want string
			says string
		}{
			{"nomodeset", "nomodeset", nil, "", fail, "nomodeset"},
			{"nomodeset, meant for the host", "nomodeset", nil, model.ModeXe, fail, "nomodeset"},
			{"blacklisted", "", func(h *sim.Host) { h.Set("/etc/modprobe.d/old.conf", "blacklist xe\n") }, "", fail, "/etc/modprobe.d/old.conf: blacklist xe"},
			{"on purpose", "", func(h *sim.Host) { h.Set("/etc/modprobe.d/old.conf", "blacklist xe\n") }, model.ModeNone, ok, ""},
			{"nobody knows why", "", nil, "", fail, ""},
		} {
			o := sim.B50(3)
			o.Driver = "none"
			h := sim.New(sim.Options{Platform: p, Cards: []sim.CardOptions{o}, Cmdline: c.line})
			if c.line != "" && p == model.OtherOS { // the simulator has no bootloader there
				h.Set("/proc/cmdline", "root=/dev/sda1 ro "+c.line+"\n")
			}
			if c.do != nil {
				c.do(h)
			}
			s := from(h)
			s.g().Override = "" // nobody has reserved it
			if c.mode != "" {
				s.chose(c.mode)
			}
			cfg := s.in.Config
			if cfg == nil {
				cfg = &config.Config{}
			}
			s.st.Boot = boot.State(t.Context(), h, s.st.Host, s.st.GPUs, cfg, boot.Seen{})
			k := s.check(t, "driver.bound", b50)
			if k == nil || k.Status != c.want || !strings.Contains(k.Evidence+k.Fix.ES, c.says) {
				t.Errorf("%s, %s: %+v", p, c.name, k)
			}
			if k != nil && c.want == fail && !s.st.Boot.Supported && strings.Contains(k.Fix.ES, "página Arranque") {
				t.Errorf("%s, %s: it cannot be done there: %s", p, c.name, k.Fix.ES)
			}
		}
	}
}

// check runs the diagnosis and returns one of its answers.
func (s *setup) check(t *testing.T, id, gpu string) *model.Check {
	t.Helper()
	for _, k := range s.run(t) {
		if k.ID == id && k.GPU == gpu {
			return &k
		}
	}
	return nil
}
