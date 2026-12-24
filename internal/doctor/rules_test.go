package doctor

import (
	"context"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
	"cefiro-gpu-manager/internal/telemetry"
)

func cardOf(g *model.GPU, f func(*config.Card)) *config.Config {
	c := config.Defaults()
	k := config.ForGPU(g)
	f(k)
	c.Cards[g.BDF] = k
	return c
}

// A line of the kernel log about the B50.
func xe(s string) string { return "[  900.000001] xe 0000:03:00.0: [drm] " + s + "\n" }

type ruleCase struct {
	name string
	base func() *setup
	do   func(*setup)
	id   string
	gpu  string // "" when the check is about the host
	want string // "" when there must be no check
	has  string // text expected somewhere in the check
}

var hangLine = "[  500.0] iommu ivhd0: AMD-Vi: Event logged [IOTLB_INV_TIMEOUT device=0000:03:00.0 address=0x100]\n"

// holding is a card kept under 70 °C, at a temperature and a power limit.
func holding(temp, watts float64) func(*setup) {
	return func(s *setup) {
		x := s.in.Samples[0]
		x.Mode, x.Temps[0].C, x.Temps[0].Stale, x.Power.Cap = telemetry.ModeLive, temp, false, &watts
		seventy := 70
		s.in.Tuning[b50] = &model.TuningState{Available: true, Desired: &model.TuningConfig{HoldTemp: &seventy}, PowerCap: model.Range{Supported: true, Value: 70, Min: 35, Max: 70}, Hold: model.Hold{Supported: true, Value: 70}}
	}
}

var ruleCases = []ruleCase{
	{"no pid: host", whole, func(s *setup) { s.st.Host.Problem = "pid-host" }, "app.access", "", fail, "pid: host"},
	{"rootless", whole, func(s *setup) { s.st.Host.Problem = "rootless" }, "app.access", "", fail, "userns_mode"},
	{"no privileges", whole, func(s *setup) { s.st.Host.Problem = "privileged" }, "app.access", "", fail, "privileged: true"},
	{"unknown problem", whole, func(s *setup) { s.st.Host.Problem = "sys-ro" }, "app.access", "", fail, "sys-ro"},
	{"container", whole, nil, "app.access", "", ok, "contenedor"},
	{"LXC", whole, func(s *setup) { s.st.Host.Virtual = "lxc" }, "app.virtual", "", fail, "LXC"},
	{"VM", whole, func(s *setup) { s.st.Host.Virtual = "kvm" }, "app.virtual", "", warn, "kvm"},
	{"bare metal", whole, nil, "app.virtual", "", "", ""},
	{"no debugfs", whole, func(s *setup) { s.h.Drop("/sys/kernel/debug") }, "app.debugfs", "", info, "rslave"},
	{"no debugfs, needed", whole, func(s *setup) { s.h.Drop("/sys/kernel/debug"); s.g().SRIOV.Method = "debugfs" }, "app.debugfs", "", warn, "VRAM"},
	{"no log", whole, func(s *setup) { s.log = "" }, "app.log", "", info, ""},
	{"rotated log", whole, func(s *setup) { s.log = xe("hello") }, "app.log", "", info, ""},

	{"dead at boot", whole, func(s *setup) { s.g().Survivability, s.g().Driver = "Boot", "" }, "driver.survivability", b50, fail, "30 segundos"},
	{"recovery mode asked for", whole, func(s *setup) {
		s.g().Survivability, s.g().Driver = "Boot", ""
		s.h.Set("/sys/kernel/config/xe/"+b50+"/survivability_mode", "1\n")
	}, "driver.survivability", b50, warn, "No hace falta escribir"},
	{"runtime survivability", whole, func(s *setup) { s.g().Survivability = "Runtime" }, "driver.survivability", b50, fail, "la misma no se puede volver a escribir"},
	{"dead at boot tells it once", whole, func(s *setup) { s.g().Survivability, s.g().Driver = "Boot", "" }, "driver.bound", b50, "", ""},
	{"host drives it", whole, nil, "driver.bound", b50, ok, "xe"},
	{"nomodeset", whole, func(s *setup) { s.g().Driver = ""; s.st.Host.Cmdline = "quiet nomodeset" }, "driver.bound", b50, fail, "nomodeset"},
	{"no module", whole, func(s *setup) { s.g().Driver = ""; s.h.Drop("/sys/module/xe") }, "driver.bound", b50, fail, "modprobe xe"},
	{"probe failed", whole, func(s *setup) {
		s.g().Driver = ""
		s.log += "[ 4.2] xe 0000:03:00.0: probe with driver xe failed with error -12\n"
	}, "driver.bound", b50, fail, "error -12"},
	{"nobody", whole, func(s *setup) { s.g().Driver = "" }, "driver.bound", b50, fail, "dmesg"},
	{"about to be a VM's", whole, func(s *setup) {
		s.g().Driver, s.st.Boot.Cards[0].Next = "", model.ModeVFIO
		s.h.Set("/proc/sys/kernel/osrelease", "6.8.12-9-pve\n")
	}, "driver.bound", b50, fail, "reinicia el host"},
	{"older than the card", whole, func(s *setup) { s.g().Driver = ""; s.h.Set("/proc/sys/kernel/osrelease", "6.8.12-9-pve\n") }, "driver.bound", b50, fail, "Linux 6.12"},
	{"nobody on purpose", whole, func(s *setup) { s.g().Driver = ""; s.st.Boot.Cards[0].Next = model.ModeNone }, "driver.bound", b50, ok, ""},
	{"nobody, but the host was chosen", whole, func(s *setup) {
		s.chose(model.ModeXe)
		s.g().Driver, s.st.Boot.Cards[0].Next = "", model.ModeNone
	}, "driver.bound", b50, fail, ""},
	{"nobody, by a setting", whole, func(s *setup) {
		s.chose(model.ModeXe)
		s.g().Driver, s.st.Boot.Cards[0].Next = "", model.ModeNone
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/modprobe.d/arc.conf", Line: "blacklist xe"}}
	}, "driver.bound", b50, fail, "elige «Apartada»"},
	{"split card taken by vfio", healthy, func(s *setup) { s.g().Driver, s.g().VFs, s.g().NumVFs = "vfio-pci", nil, 0 }, "driver.bound", b50, fail, "03:00.1"},
	{"reserved for a VM", whole, func(s *setup) { s.g().Driver, s.st.Boot.Cards[0].Next = "vfio-pci", model.ModeVFIO }, "driver.bound", b50, ok, ""},
	{"reserved for a VM, and a split kept for another day", healthy, func(s *setup) {
		s.merged()
		s.chose(model.ModeVFIO)
		s.g().Driver, s.st.Boot.Cards[0].Next = "vfio-pci", model.ModeVFIO
	}, "driver.bound", b50, ok, "reservada entera"},
	{"left behind by a VM", whole, func(s *setup) { s.g().Driver = "vfio-pci" }, "driver.bound", b50, info, ""},
	{"in a running VM", whole, func(s *setup) { s.g().Driver, s.g().Users = "vfio-pci", []model.User{{Kind: "vm", Running: true}} }, "driver.bound", b50, ok, ""},
	{"wrong driver", whole, func(s *setup) { s.g().Driver = "i915" }, "driver.bound", b50, warn, "i915"},
	{"dead link", whole, func(s *setup) { s.log += xe("Running in SR-IOV VF mode") }, "driver.bound", b50, fail, "PCIe"},
	{"chosen vfio, boots on xe", whole, func(s *setup) { s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = model.ModeVFIO }) }, "driver.bound", b50, warn, ""},
	{"wedged", whole, func(s *setup) { s.log += xe("*ERROR* CRITICAL: Xe has declared device 0000:03:00.0 as wedged.") }, "driver.wedged", b50, fail, "wedged"},
	{"wedged, as 7.4 says it", whole, func(s *setup) { s.log += xe("*ERROR* SIGID=102 FATAL (-EIO) WEDGED: Device declared wedged!") }, "driver.wedged", b50, fail, "SIGID=102"},
	{"wedged, in any kernel", whole, func(s *setup) { s.log += xe("device wedged, needs recovery") }, "driver.wedged", b50, fail, "needs recovery"},
	{"reset, as 7.3 says it", whole, func(s *setup) { s.log += xe("Tile0: GT0: reset queued from xe_guc_exec_queue_trigger") }, "driver.hangs", b50, warn, "reset queued"},
	{"no GuC, as 7.4 says it", whole, func(s *setup) {
		s.g().Driver = ""
		s.log += xe("Tile0: GT0: GuC firmware xe/bmg_guc_70.bin not found")
	}, "driver.firmware", b50, fail, "not found"},
	{"wedged, then reloaded", whole, func(s *setup) {
		s.log += xe("*ERROR* CRITICAL: Xe has declared device 0000:03:00.0 as wedged.") + "[ 950.0] [drm] Initialized xe 1.1.0 for 0000:03:00.0 on minor 1\n"
	}, "driver.wedged", b50, ok, ""},
	{"other card wedged", healthy, func(s *setup) {
		s.log += "[9.0] xe 0000:43:00.0: [drm] *ERROR* Xe has declared device 0000:43:00.0 as wedged.\n"
	}, "driver.wedged", b50, ok, ""},
	{"no log, no verdict", whole, func(s *setup) { s.log = "" }, "driver.wedged", b50, "", ""},
	{"job timed out in a partition", healthy, func(s *setup) { s.log += "[ 70.0] xe 0000:03:00.2: [drm] GT0: Timedout job: seqno=4\n" }, "driver.hangs", b50, warn, "Timedout job"},
	{"no GuC", whole, func(s *setup) {
		s.g().Driver = ""
		s.log = bootLog[:80] + "\n[ 4.0] xe 0000:03:00.0: Direct firmware load for xe/bmg_guc_70.bin failed with error -2\n"
	}, "driver.firmware", b50, fail, "bmg_guc_70"},
	{"no HuC", whole, func(s *setup) {
		s.log += "[ 4.0] xe 0000:03:00.0: Direct firmware load for xe/bmg_huc.bin failed with error -2\n"
	}, "driver.firmware", b50, warn, "bmg_huc"},
	{"no HuC, and no driver", whole, func(s *setup) {
		s.g().Driver = ""
		s.log += "[ 4.0] xe 0000:03:00.0: Direct firmware load for xe/bmg_huc.bin failed with error -2\n"
	}, "driver.firmware", b50, fail, "Sin el GuC o el HuC el driver no llega a arrancar"},
	{"no DMC, and no driver for some other reason", whole, func(s *setup) {
		s.g().Driver = ""
		s.log += "[ 4.0] xe 0000:03:00.0: Direct firmware load for i915/bmg_dmc.bin failed with error -2\n"
	}, "driver.firmware", b50, warn, "bmg_dmc"},
	{"no late binding files", whole, func(s *setup) {
		s.log += "[ 4.0] xe 0000:03:00.0: Direct firmware load for xe/fan_control_8086_e20b_8086_1100.bin failed with error -2\n"
	}, "driver.firmware", b50, ok, "70.65.0"},
	{"old GuC", whole, func(s *setup) { s.log = strings.ReplaceAll(bootLog, "70.65.0", "70.44.1") }, "driver.firmware", b50, info, "70.44.1"},
	{"newer GuC", whole, func(s *setup) { s.log = strings.ReplaceAll(bootLog, "70.65.0", "71.2.0") }, "driver.firmware", b50, ok, ""},
	{"GuC does not start", whole, func(s *setup) { s.g().Driver = ""; s.log += xe("*ERROR* GT0: GuC init failed (-EIO)") }, "driver.firmware", b50, fail, "Debian 13"},
	{"GuC does not start, and a newer one may not be enough", whole, func(s *setup) { s.g().Driver = ""; s.log += xe("*ERROR* GT0: GuC init failed (-EIO)") }, "driver.firmware", b50, fail, "borra la CMOS"},
	{"runtime PM error", whole, func(s *setup) { s.g().Runtime = "error" }, "driver.power", b50, warn, "power/control"},
	{"forcewake", whole, func(s *setup) { s.log += xe("GT0: Force wake domain 0 failed to ack wake (-ETIMEDOUT)") }, "driver.power", b50, warn, "failed to ack"},
	{"no MEI", whole, func(s *setup) { s.g().MEI = "" }, "driver.mei", b50, warn, "mei_gsc"},

	{"no IOMMU", whole, func(s *setup) { s.st.Host.IOMMU = false }, "platform.iommu", "", warn, "AMD-Vi"},
	{"no IOMMU, needed", healthy, func(s *setup) { s.st.Host.IOMMU, s.st.Host.CPUVendor = false, "intel" }, "platform.iommu", "", fail, "intel_iommu=on"},
	{"lockdown, sysfs", whole, func(s *setup) { s.st.Host.Lockdown = "integrity" }, "platform.lockdown", "", info, ""},
	{"lockdown, debugfs", whole, func(s *setup) { s.st.Host.Lockdown, s.g().SRIOV.Method = "integrity", "debugfs" }, "platform.lockdown", "", warn, "7.1"},
	{"useless parameters", whole, func(s *setup) { s.st.Host.Cmdline = "amd_iommu=on iommu=pt xe.enable_sriov=1 xe.max_vfs=8" }, "platform.params", "", info, "enable_sriov"},
	{"known parameters", whole, func(s *setup) {
		s.st.Host.Cmdline = "iommu=pt pci=noats xe.max_vfs=8 xe.vram_bar_size=-1 xe.force_probe=!e212"
	}, "platform.params", "", ok, ""},
	{"parameter of a newer kernel", whole, func(s *setup) { s.h.Set("/sys/module/xe/parameters/novelty", "1"); s.st.Host.Cmdline = "xe.novelty=1" }, "platform.params", "", ok, ""},
	{"dangerous parameter", whole, func(s *setup) { s.st.Host.Cmdline = "pcie_aspm=force" }, "platform.params", "", warn, "pcie_aspm=force"},

	{"IOMMU stuck now", whole, func(s *setup) { s.log += hangLine }, "pci.hang", "", fail, "pci=noats"},
	{"IOMMU stuck before", whole, func(s *setup) { s.was = "[ 99.0] iommu ivhd0: AMD-Vi: Completion-Wait loop timed out\n" }, "pci.hang", "", fail, "Completion-Wait"},
	{"IOMMU stuck before, remedied", whole, func(s *setup) { s.was, s.st.Host.Cmdline = hangLine, "pci=realloc,noats" }, "pci.hang", "", info, ""},
	{"IOMMU stuck in spite of noats", whole, func(s *setup) { s.log, s.st.Host.Cmdline = s.log+hangLine, "pci=noats" }, "pci.hang", "", fail, "BIOS"},
	{"another device stuck", whole, func(s *setup) { s.log += strings.ReplaceAll(hangLine, "03:00.0", "0a:00.0") }, "pci.hang", "", ok, ""},
	{"no room for the card", whole, func(s *setup) { s.lost(b50, 2) }, "pci.window", b50, fail, "Above 4G"},
	{"no room for the partitions", whole, func(s *setup) { s.lost(b50, 9) }, "pci.window", b50, warn, "24"},
	{"no room for the partitions, wanted", whole, func(s *setup) {
		s.lost(b50, 9)
		s.g().SRIOV.Desired = &model.SRIOVConfig{VFs: make([]model.VFConfig, 2)}
		s.g().ReBAR, s.g().PFBar = false, 256<<20
	}, "pci.window", b50, fail, "vram_bar_size"},
	{"an early message is no proof", whole, func(s *setup) {
		s.log += "[ 1.0] pci 0000:03:00.0: VF BAR 2 [mem size 0xc00000000 64bit pref]: can't assign; no space\n"
	}, "pci.window", b50, ok, ""},
	{"the kernel refused", whole, func(s *setup) { s.log += "[ 9.0] xe 0000:03:00.0: not enough MMIO resources for SR-IOV\n" }, "pci.window", b50, warn, "MMIO"},
	{"Partitions in the card's group", func() *setup {
		o := sim.B50(3)
		o.SharedGroup = true
		h := sim.New(sim.Options{Cards: []sim.CardOptions{o}})
		h.WriteAttr(pci.Dev(b50, "sriov_numvfs"), "2")
		h.Changes()
		return from(h)
	}, nil, "pci.group", b50, fail, "ACS"},
	{"Partitions in pairs", healthy, func(s *setup) { s.g().VFs[1].IOMMUGroup = s.g().VFs[0].IOMMUGroup }, "pci.group", b50, warn, "03:00.1 + 03:00.2"},
	{"with a disk", whole, func(s *setup) { s.g().GroupPeers = []string{"0000:05:00.0"} }, "pci.group", b50, info, "05:00.0"},
	{"with a disk, reserved", whole, func(s *setup) { s.g().GroupPeers, s.st.Boot.Cards[0].Next = []string{"0000:05:00.0"}, model.ModeVFIO }, "pci.group", b50, warn, "05:00.0"},
	{"with its own audio", whole, func(s *setup) { s.g().GroupPeers = []string{s.g().Audio} }, "pci.group", b50, ok, ""},
	{"no ReBAR", whole, func(s *setup) { s.g().ReBAR, s.g().PFBar = false, 256<<20 }, "pci.rebar", b50, warn, "256 MiB"},
	{"half the lanes", whole, func(s *setup) { s.g().Link.Width = 4 }, "pci.link", b50, warn, "x4"},
	{"slow while idle", whole, func(s *setup) { s.g().Link.Speed = "2.5 GT/s" }, "pci.link", b50, info, "reposo"},
	{"slow while working", whole, func(s *setup) { s.g().Link.Speed = "16.0 GT/s"; s.in.Samples[0].GTs[0].ActMHz = 2300 }, "pci.link", b50, warn, "Gen4"},
	{"short slot", whole, func(s *setup) { s.attr("0000:00:03.1", "max_link_width", "4\n"); s.g().Link.Width = 4 }, "pci.link", b50, info, "ranura"},
	{"Gen4 slot", whole, func(s *setup) {
		s.attr("0000:00:03.1", "max_link_speed", "16.0 GT/s PCIe\n")
		s.g().Link.Speed = "16.0 GT/s"
	}, "pci.link", b50, ok, ""},
	{"link errors", whole, func(s *setup) {
		s.h.Set("/proc/uptime", "7200.5 1.0\n")
		s.attr("0000:00:03.1", "aer_dev_correctable", "RxErr 9000\nTOTAL_ERR_COR 9000\n")
	}, "pci.errors", b50, warn, "9000"},
	{"few link errors", whole, func(s *setup) { s.attr("0000:01:00.0", "aer_dev_correctable", "RxErr 3\nTOTAL_ERR_COR 3\n") }, "pci.errors", b50, ok, "3"},
	{"serious link errors", whole, func(s *setup) { s.attr("0000:01:00.0", "aer_dev_nonfatal", "TOTAL_ERR_NONFATAL 1\n") }, "pci.errors", b50, warn, "nonfatal"},
	{"ATS on", whole, nil, "pci.ats", b50, info, "pci=noats"},
	{"ATS off", whole, func(s *setup) { s.g().ATS = "off" }, "pci.ats", b50, ok, ""},
	{"card moved", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = model.ModeSRIOV })
		s.in.Config.Cards["0000:08:00.0"], s.in.Config.Cards = s.in.Config.Cards[b50], map[string]*config.Card{"0000:08:00.0": s.in.Config.Cards[b50]}
	}, "pci.moved", "", warn, "08:00.0"},
	{"another card in its place", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = model.ModeSRIOV; c.Device = "e211" })
	}, "pci.moved", "", warn, "otro modelo"},
	{"card in its place", whole, func(s *setup) { s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = model.ModeXe }) }, "pci.moved", "", ok, ""},

	{"fwupd loose", whole, func(s *setup) { s.in.Firmware[b50].Fwupd.Blocked = false }, "firmware.fwupd", b50, warn, "24"},
	{"fwupd loose, card in rescue mode", whole, func(s *setup) {
		s.g().HWTotalVFs, s.in.Firmware[b50].Fwupd.Blocked, s.in.Firmware[b50].Profile = 0, false, &model.Profile{VFs: 24, Golden: true}
	}, "firmware.fwupd", b50, warn, "quitaría las 24 particiones"},
	{"old fwupd", whole, func(s *setup) { s.in.Firmware[b50].Fwupd = model.FwupdState{Installed: true, Version: "2.0.8"} }, "firmware.fwupd", b50, info, "2.0.8"},
	{"fwupd with a public card", func() *setup {
		o := sim.B50(3)
		o.FWData = sim.Public41B50
		return from(sim.New(sim.Options{Cards: []sim.CardOptions{o}}))
	}, func(s *setup) { s.in.Firmware[b50].Fwupd.Blocked = false }, "firmware.fwupd", b50, "", ""},
	{"firmware changed by others", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) {
			c.Seen = &config.Seen{TotalVFs: 24, Parts: []model.FWPart{{Component: model.FWData, Version: "203.31"}}}
		})
	}, "firmware.changed", b50, warn, "203.31 -> 203.37"},
	{"Partitions lost", whole, func(s *setup) {
		s.g().HWTotalVFs, s.g().TotalVFs = 2, 2
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Seen = &config.Seen{TotalVFs: 24} })
	}, "firmware.changed", b50, warn, "24 -> 2"},
	{"only the FW code changed", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) {
			c.Seen = &config.Seen{TotalVFs: 24, Parts: []model.FWPart{{Component: model.FWCode, Version: "21.1180"}}}
		})
	}, "firmware.changed", b50, warn, "no se pueden volver atrás, y no hace falta"},
	{"the FWDATA changed", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) {
			c.Seen = &config.Seen{TotalVFs: 24, Parts: []model.FWPart{{Component: model.FWCode, Version: "21.1180"}, {Component: model.FWData, Version: "203.31"}}}
		})
	}, "firmware.changed", b50, warn, "escribe otra vez la anterior desde la página Firmware"},
	{"Partitions lost, and how to get them back", whole, func(s *setup) {
		s.g().HWTotalVFs, s.g().TotalVFs = 2, 2
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Seen = &config.Seen{TotalVFs: 24} })
	}, "firmware.changed", b50, warn, "Para recuperarlas, escribe otra vez"},
	{"firmware changed by us", whole, func(s *setup) {
		s.in.Config = cardOf(s.g(), func(c *config.Card) {
			c.Seen = &config.Seen{TotalVFs: 2, Parts: []model.FWPart{{Component: model.FWData, Version: "203.41"}}}
			c.Written = []config.Written{{Component: model.FWData, Version: "203.37", At: time.Now()}}
		})
	}, "firmware.changed", b50, ok, ""},
	{"power cycle pending", whole, func(s *setup) { s.in.Firmware[b50].ColdBootPending = []model.Component{model.FWCode} }, "firmware.restart", b50, warn, "30 segundos"},
	{"restart pending", whole, func(s *setup) { s.in.Firmware[b50].RestartPending = []model.Component{model.OpromData} }, "firmware.restart", b50, warn, "Basta con un reinicio normal"},
	{"both pending", whole, func(s *setup) {
		s.in.Firmware[b50].ColdBootPending, s.in.Firmware[b50].RestartPending = []model.Component{model.FWCode}, []model.Component{model.FWData}
	}, "firmware.restart", b50, warn, "(FWDATA). La tarjeta sigue con la versión anterior hasta que se queda sin corriente"},
	{"the restart takes partitions away", whole, func(s *setup) {
		s.in.Firmware[b50].RestartPending, s.in.Firmware[b50].Profile = []model.Component{model.FWData}, &model.Profile{Version: "203.41", VFs: 2}
	}, "firmware.restart", b50, warn, "pasará de 24 particiones a 2"},
	{"the restart takes partitions away, and there is time", whole, func(s *setup) {
		s.in.Firmware[b50].RestartPending, s.in.Firmware[b50].Profile = []model.Component{model.FWData}, &model.Profile{Version: "203.41", VFs: 2, Exact: true}
	}, "firmware.restart", b50, warn, "Si quieres conservarlas, no reinicies ni apagues todavía"},
	{"the restart may take partitions away", whole, func(s *setup) {
		s.in.Firmware[b50].RestartPending, s.in.Firmware[b50].Profile, s.in.Firmware[b50].ImageFirst = []model.Component{model.FWData}, &model.Profile{Version: "203.43", VFs: -1}, true
	}, "firmware.restart", b50, warn, "No reinicies todavía: la tarjeta puede perder particiones"},
	{"the restart brings partitions", whole, func(s *setup) {
		s.g().HWTotalVFs = 2
		s.in.Firmware[b50].RestartPending, s.in.Firmware[b50].Profile = []model.Component{model.FWData}, &model.Profile{Version: "203.37", VFs: 24}
	}, "firmware.restart", b50, warn, "Reinicia el equipo cuando te venga bien"},
	{"a change of mode waits, and the restart takes partitions away", whole, func(s *setup) {
		s.next(model.ModeVFIO)
		s.in.Firmware[b50].RestartPending, s.in.Firmware[b50].Profile = []model.Component{model.FWData}, &model.Profile{Version: "203.41", VFs: 2}
	}, "boot.pending", b50, info, "Mira antes el aviso sobre el firmware"},
	{"no partitions in the firmware", whole, func(s *setup) { s.h.Drop(s.file(b50, "sriov_totalvfs")); s.g().HWTotalVFs, s.g().TotalVFs = 0, 0 }, "firmware.vfs", b50, info, ""},
	{"2 partitions", whole, func(s *setup) { s.g().HWTotalVFs = 2 }, "firmware.vfs", b50, info, "24"},
	{"noisy fan", whole, func(s *setup) { s.in.Firmware[b50].Parts[0].Version = "21.1162" }, "firmware.update", b50, warn, "ventilador"},
	{"newer in the library", whole, func(s *setup) {
		s.in.Firmware[b50].Candidates = []model.Candidate{{Image: &model.Image{Component: model.FWCode, Version: "21.1190"}, Verdict: "upgrade", Recommended: true}}
	}, "firmware.update", b50, info, "21.1190"},
	{"nothing newer", whole, func(s *setup) {
		s.in.Firmware[b50].Candidates = []model.Candidate{{Image: &model.Image{Component: model.FWData, Version: "203.41"}, Verdict: "sidegrade"}}
	}, "firmware.update", b50, ok, ""},
	{"twins that differ", func() *setup {
		o := sim.B50(0x43)
		o.FWData = sim.Public41B50
		return from(sim.New(sim.Options{Cards: []sim.CardOptions{sim.B50(3), o}}))
	}, nil, "firmware.skew", "", info, "43:00.0: 2 VFs"},

	{"kernel without SR-IOV", whole, func(s *setup) { s.g().TotalVFs = 0; s.st.Host.Kernel = "6.14.0" }, "sriov.kernel", b50, warn, "6.17"},
	{"kernel without SR-IOV, wanted", healthy, func(s *setup) { s.g().TotalVFs = 0 }, "sriov.kernel", b50, fail, ""},
	{"max_vfs=0", whole, func(s *setup) { s.g().TotalVFs = 0; s.st.Host.Cmdline = "xe.max_vfs=0" }, "sriov.kernel", b50, info, "xe.max_vfs=0"},
	{"max_vfs=4", whole, func(s *setup) { s.g().TotalVFs = 4; s.h.Set("/sys/module/xe/parameters/max_vfs", "4\n") }, "sriov.kernel", b50, info, "max_vfs=4"},
	{"saved partitions missing", healthy, (*setup).merged, "sriov.drift", b50, fail, "3"},
	{"saved partitions missing, the service failed", healthy, (*setup).merged, "sriov.drift", b50, fail, "journalctl"},
	{"a split for the next boot, with none now", ours, func(s *setup) { s.merged(); s.g().SRIOV.Staged = true }, "sriov.drift", b50, "", ""},
	{"a split for the next boot, told by the mode", ours, func(s *setup) { s.merged(); s.g().SRIOV.Staged = true }, "boot.pending", b50, info, "esperando a que reinicies"},
	{"another split for the next boot", ours, func(s *setup) {
		s.g().SRIOV.Staged = true
		s.g().SRIOV.Desired.VFs = s.g().SRIOV.Desired.VFs[:1]
	}, "sriov.drift", b50, info, "un reparto en 1 partición. Hasta que reinicies sigue el de ahora, que tiene 3"},
	{"the last boot could not create them", ours, func(s *setup) { s.merged(); s.st.Boot.Service.Failed = true }, "boot.pending", b50, "", ""},
	{"saved partitions missing, nobody creates them", healthy, func(s *setup) { s.merged(); s.next(model.ModeXe) }, "sriov.drift", b50, fail, "elige «Repartida para varias VM»"},
	{"saved partitions above what the card offers", healthy, func(s *setup) { s.merged(); s.offers(2) }, "sriov.drift", b50, warn, "usa 3 particiones y la tarjeta solo ofrece 2"},
	{"saved partitions above what the card offers, with others in their place", healthy, func(s *setup) { s.g().NumVFs = 2; s.offers(2) }, "sriov.drift", b50, warn, "usa 3 particiones y la tarjeta solo ofrece 2"},
	{"saved partitions, whole by choice", healthy, func(s *setup) {
		s.g().VFs, s.g().NumVFs = nil, 0
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Mode = model.ModeXe })
	}, "sriov.drift", b50, "", ""},
	{"drift", healthy, func(s *setup) {
		s.g().SRIOV.Drift = append(s.g().SRIOV.Drift, T("La partición 1 tiene 2 GiB.", "Partition 1 has 2 GiB."))
	}, "sriov.drift", b50, warn, "Partition 1"},
	{"partitions without memory", healthy, func(s *setup) { s.g().VFs[1].VRAM = 0 }, "sriov.memory", b50, fail, "VF 2"},
	{"a partition above its window", healthy, func(s *setup) { s.g().VFs[1].Bar = 1 << 30 }, "sriov.memory", b50, warn, "2 GiB > 1 GiB"},
	{"unreadable memory", healthy, func(s *setup) {
		for _, v := range s.g().VFs {
			v.VRAM = -1
		}
	}, "sriov.memory", b50, "", ""},
	{"endless turn", healthy, func(s *setup) { s.g().VFs[2].TimeoutUS = 0 }, "sriov.shares", b50, warn, "VF 3"},
	{"slow eviction", healthy, func(s *setup) { s.g().VFs[2].TimeoutUS = 5000000 }, "sriov.shares", b50, info, "5"},
	{"Partitions that fail", healthy, func(s *setup) { s.log += "[ 9.0] xe 0000:03:00.2: probe with driver xe failed with error -71\n" }, "sriov.vfs", b50, fail, "-71"},
	{"Partitions Proxmox cannot take", healthy, func(s *setup) { s.g().VFs[0].Driver, s.g().VFs[0].Override = "", "" }, "sriov.vfs", b50, warn, "03:00.1"},
	{"host without VRAM", healthy, func(s *setup) { s.g().VFs[0].VRAM = 7 << 30 }, "sriov.host", b50, info, ""},
	{"host without VRAM, in use", healthy, func(s *setup) {
		s.g().VFs[0].VRAM, s.g().Users = 7<<30, []model.User{{Kind: "process", Name: "ffmpeg", Via: "dri", Running: true}}
	}, "sriov.host", b50, warn, "ffmpeg"},
	{"no VRAM control", whole, func(s *setup) { s.g().SRIOV.CanVRAM = false }, "sriov.vram", b50, warn, "7.1"},
	{"debugfs route", whole, func(s *setup) { s.g().SRIOV.Method = "mixed" }, "sriov.vram", b50, info, "7.1"},

	{"VM with the split card", healthy, func(s *setup) { s.conf("105", "name: games\nhostpci0: 0000:03:00.0,pcie=1\n") }, "guests.card", b50, fail, "VM games:"},
	{"VM with all functions", healthy, func(s *setup) { s.conf("105", "name: games\nhostpci0: 0000:03:00,pcie=1\n") }, "guests.card", b50, fail, "VM games:"},
	{"VM with the card, hot", whole, func(s *setup) { s.conf("105", "name: games\nhostpci0: 03:00.0\n") }, "guests.card", b50, warn, "Arrancar la VM games cambiará"},
	{"VM with the card, reserved", whole, func(s *setup) {
		s.conf("105", "name: games\nhostpci0: 03:00.0\n")
		s.st.Boot.Cards[0].Next, s.g().Driver = model.ModeVFIO, "vfio-pci"
	}, "guests.card", b50, ok, "asignada a la VM games"},
	{"libvirt guest with the split card", healthy, func(s *setup) { s.g().Users = []model.User{{Kind: "vm", ID: "x", Name: "games", Via: "config"}} }, "guests.card", b50, fail, "VM games"},
	{"VM with a partition that is not there", healthy, func(s *setup) { s.conf("105", "name: games\nhostpci0: 0000:03:01.0\n") }, "guests.missing", b50, warn, "03:01.0"},
	{"mapping with a free partition", healthy, func(s *setup) {
		s.h.Set("/etc/pve/mapping/pci.cfg", "arc\n\tmap node=homelab,path=0000:03:00.3\n\tmap node=homelab,path=0000:03:01.0\n")
		s.conf("105", "name: games\nhostpci0: mapping=arc\n")
	}, "guests.missing", b50, ok, ""},
	{"VM with a partition that the card no longer offers", healthy, func(s *setup) { s.merged(); s.offers(1) }, "guests.missing", b50, warn, "la última partición que ofrece la tarjeta es la 03:00.1"},
	{"VM with a partition that can be created", healthy, func(s *setup) { s.merged(); s.offers(2) }, "guests.missing", b50, warn, "Crea suficientes particiones"},
	{"VMs with partitions of a card reserved whole", healthy, func(s *setup) {
		s.merged()
		s.next(model.ModeVFIO)
		s.chose(model.ModeVFIO)
		s.g().Driver = "vfio-pci"
	}, "guests.missing", b50, warn, "elige «Repartida para varias VM» en la página Arranque"},
	{"VM with the card, reserved, and a split kept for another day", healthy, func(s *setup) {
		s.merged()
		s.chose(model.ModeVFIO)
		s.g().Driver = "vfio-pci"
		s.conf("105", "name: games\nhostpci0: 03:00.0,pcie=1\n")
	}, "guests.card", b50, ok, "asignada a la VM games"},
	{"VMs start too early", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{}; s.next(model.ModeXe) }, "guests.order", "", warn, "win11-desk"},
	{"the service without the mode creates no partitions", healthy, func(s *setup) { s.next(model.ModeXe) }, "guests.order", "", warn, "elige «Repartida para varias VM»"},
	{"VMs start too early, no mode to choose", healthy, func(s *setup) { s.next(model.ModeXe); s.st.Boot.Supported = false }, "guests.order", "", warn, "Después de cada reinicio"},
	{"the next boot cannot be read", healthy, func(s *setup) { s.st.Host.Problem = "pid-host" }, "guests.order", "", "", ""},
	{"a script creates the partitions, who knows when", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{}; s.splits("/etc/rc.local") }, "guests.order", "", "", ""},
	{"another service creates the partitions, who knows when", healthy, func(s *setup) {
		s.st.Boot.Service = model.ServiceState{Legacy: "arc-sriov.service"}
		s.splits("/etc/systemd/system/arc-sriov.service")
	}, "guests.order", "", "", ""},
	{"Cefiro creates the partitions", ours, nil, "guests.order", "", ok, ""},
	{"the service that creates the partitions failed", ours, func(s *setup) { s.merged(); s.st.Boot.Service.Failed = true }, "guests.order", "", "", ""},
	{"the split does not fit", ours, func(s *setup) { s.merged(); s.offers(2) }, "guests.order", "", "", ""},
	{"the split does not fit, and the mode was not chosen", healthy, func(s *setup) { s.merged(); s.offers(2); s.next(model.ModeXe) }, "guests.order", "", "", ""},
	{"another service splits the other card, a script this one", healthy, func(s *setup) {
		s.st.Boot.Service = model.ServiceState{Legacy: "other.service"}
		s.splits("/etc/cron.d/arc")
		s.st.Boot.Cards[1].Next = model.ModeSRIOV
		s.st.Boot.Cards[1].Conflicts = []model.Conflict{{File: "/etc/systemd/system/other.service", Splits: true}}
	}, "guests.order", "", "", ""},
	{"Cefiro and a script", ours, func(s *setup) { s.splits("/etc/rc.local") }, "guests.order", "", ok, ""},
	{"a script creates the partitions, the service is for the tuning", healthy, func(s *setup) { s.splits("/etc/rc.local"); s.chose("") }, "guests.order", "", "", ""},
	{"a script creates the partitions, the service is disabled", ours, func(s *setup) { s.splits("/etc/rc.local"); s.st.Boot.Service.Enabled = false }, "guests.order", "", "", ""},
	{"split undecided", ours, func(s *setup) { s.merged(); s.g().SRIOV.Desired = nil }, "guests.order", "", "", ""},
	{"one card is ours, the other is not", ours, func(s *setup) {
		s.st.Boot.Cards[1].Next = model.ModeSRIOV
		s.conf("103", "name: nas\nonboot: 1\nhostpci0: 0000:43:00.1,pcie=1\n")
	}, "guests.order", "", "", ""},
	{"Windows with the golden card", whole, func(s *setup) { s.conf("105", "name: games\nostype: win11\nhostpci0: 03:00.0\n") }, "guests.reflash", b50, warn, "24"},
	{"Windows with the golden card, and what helps", whole, func(s *setup) { s.conf("105", "name: games\nostype: win11\nhostpci0: 03:00.0\n") }, "guests.reflash", b50, warn, "sin tener antes en la biblioteca la imagen"},
	{"Windows with the golden card, and with a partition", whole, func(s *setup) { s.conf("105", "name: games\nostype: win11\nhostpci0: 03:00.0\n") }, "guests.reflash", b50, warn, "Con una partición no debería pasar"},
	{"Windows with a partition", healthy, nil, "guests.reflash", b50, "", ""},
	{"i440fx", healthy, func(s *setup) { s.conf("102", "name: media\nhostpci0: 03:00.2\n") }, "guests.pcie", "", info, "i440fx"},
	{"code 43 suspects", healthy, func(s *setup) {
		s.conf("101", "ostype: win11\ncpu: host,hidden=1\nargs: -cpu host,kvm=off\nhostpci0: 03:00.1,x-vga=1\n")
	}, "guests.windows", "", info, "hidden=1, kvm=off, x-vga=1"},
	{"code 43, nested virtualization", healthy, func(s *setup) { s.conf("101", "ostype: win11\ncpu: x86-64-v3\nhostpci0: 03:00.1\n") }, "guests.windows", "", info, "«cpu: host,flags=-nested-virt»"},

	{"Intel's own driver", whole, func(s *setup) {
		s.h.Set("/sys/module/xe/version", "backported from drm-tip using backports xebr_v7.3.38_261118.23\n")
	}, "driver.separate", "", info, "xekmd-backports"},
	{"the driver of the kernel", whole, nil, "driver.separate", "", "", ""},
	{"boot service failed", healthy, func(s *setup) { s.st.Boot.Service.Failed = true }, "boot.service", "", fail, "journalctl"},
	{"boot service failed, the split does not fit", ours, func(s *setup) { s.merged(); s.offers(2); s.st.Boot.Service.Failed = true }, "boot.service", "", fail, "haz otro"},
	{"boot service, the split does not fit", healthy, func(s *setup) { s.merged(); s.offers(2); s.next(model.ModeXe); s.chose("") }, "boot.service", "", ok, ""},
	{"no boot service, the split does not fit", healthy, func(s *setup) {
		s.merged()
		s.offers(2)
		s.next(model.ModeXe)
		s.chose("")
		s.st.Boot.Service = model.ServiceState{}
	}, "boot.service", "", "", ""},
	{"no boot service", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{}; s.next(model.ModeXe) }, "boot.service", "", "", ""},
	{"no boot service, only tuning", whole, func(s *setup) {
		s.st.Boot.Service = model.ServiceState{}
		s.in.Config = cardOf(s.g(), func(c *config.Card) { c.Tuning = &model.TuningConfig{PowerProfile: "power_saving"} })
	}, "boot.service", "", warn, "Instala el servicio"},
	{"boot service without the mode", healthy, func(s *setup) { s.next(model.ModeXe); s.chose("") }, "boot.service", "", "", ""},
	{"boot service without the mode, told once", healthy, func(s *setup) { s.next(model.ModeXe); s.chose("") }, "boot.pending", b50, warn, "dejará de estar repartida"},
	{"boot service without the mode, after the restart", healthy, func(s *setup) { s.merged(); s.next(model.ModeXe); s.chose("") }, "boot.service", "", warn, "elige «Repartida para varias VM»"},
	{"boot service, no mode to choose", healthy, func(s *setup) { s.next(model.ModeXe); s.st.Boot.Supported = false }, "boot.pending", b50, warn, "Después de cada reinicio"},
	{"boot service, whole by choice", healthy, func(s *setup) { s.merged(); s.next(model.ModeXe); s.chose(model.ModeXe) }, "boot.service", "", ok, ""},
	{"boot service, split after choosing whole", healthy, func(s *setup) { s.next(model.ModeXe); s.chose(model.ModeXe) }, "boot.service", "", "", ""},
	{"boot service, reserved by choice", healthy, func(s *setup) { s.next(model.ModeVFIO); s.chose(model.ModeVFIO) }, "boot.service", "", ok, ""},
	{"boot service, taken by another setting", healthy, func(s *setup) { s.next(model.ModeVFIO); s.chose(model.ModeSRIOV) }, "boot.service", "", warn, ""},
	{"old boot service", healthy, func(s *setup) { s.st.Boot.Service.Outdated = true }, "boot.service", "", warn, "otra versión"},
	{"legacy boot service", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{Legacy: "arc-sriov.service"} }, "boot.service", "", info, "elige «Repartida para varias VM»"},
	{"legacy boot service, no mode to choose", healthy, func(s *setup) {
		s.st.Boot.Service, s.st.Boot.Supported = model.ServiceState{Legacy: "arc-sriov.service"}, false
	}, "boot.service", "", info, "Déjalo como está"},
	{"no boot service needed", whole, func(s *setup) { s.st.Boot.Service = model.ServiceState{} }, "boot.service", "", "", ""},
	{"two provisioners", healthy, func(s *setup) {
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/udev/rules.d/99-arc.rules", Line: `ATTR{sriov_numvfs}="4"`, Splits: true}}
	}, "boot.twice", "", warn, "99-arc.rules"},
	{"one provisioner that is not ours", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{}; s.splits("/etc/rc.local") }, "boot.twice", "", "", ""},
	{"a script splits the card", healthy, func(s *setup) { s.st.Boot.Service = model.ServiceState{}; s.splits("/etc/rc.local") }, "boot.service", "", info, "elige «Repartida para varias VM»"},
	{"no service, whole by choice", healthy, func(s *setup) {
		s.merged()
		s.next(model.ModeXe)
		s.chose(model.ModeXe)
		s.st.Boot.Service = model.ServiceState{}
	}, "boot.service", "", "", ""},
	{"a service counts once", healthy, func(s *setup) {
		s.st.Boot.Service.Legacy = "arc-sriov.service"
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/systemd/system/arc-sriov.service", Splits: true}}
	}, "boot.twice", "", warn, ""},
	{"another card's line", healthy, func(s *setup) {
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/rc.local", Line: "echo 7 > /sys/class/drm/card7/device/sriov_numvfs", Harmless: true}}
	}, "boot.twice", "", ok, ""},
	{"perhaps a conflict", healthy, func(s *setup) {
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/rc.local", Line: "echo 7 > /sys/class/drm/card7/device/sriov_numvfs", Harmless: true}}
	}, "boot.conflicts", b50, info, "card7"},
	{"conflict", whole, func(s *setup) {
		s.st.Boot.Cards[0].Conflicts = []model.Conflict{{File: "/etc/modprobe.d/vfio.conf", Line: "options vfio-pci ids=8086:e212", Explain: T("Atrapa la tarjeta.", "It catches the card.")}}
	}, "boot.conflicts", b50, warn, "ids=8086:e212"},
	{"mode pending", whole, func(s *setup) { s.st.Boot.Cards[0].Next = model.ModeVFIO }, "boot.pending", b50, info, "reservada"},
	{"mode chosen, split undecided", healthy, func(s *setup) { s.merged(); s.g().SRIOV.Desired = nil; s.chose(model.ModeSRIOV) }, "boot.pending", b50, info, "Falta decidir"},
	{"split until the restart", healthy, func(s *setup) { s.next(model.ModeXe) }, "boot.pending", b50, warn, "elige «Repartida para varias VM»"},
	{"split until it is reserved", healthy, func(s *setup) { s.next(model.ModeVFIO) }, "boot.pending", b50, info, "reservada"},
	{"mode chosen, the split does not fit", ours, func(s *setup) { s.merged(); s.offers(2) }, "boot.pending", b50, "", ""},

	{"too hot", whole, func(s *setup) { s.in.Samples[0].Temps[0].C = 101 }, "thermal.temp", b50, fail, "101"},
	{"almost too hot", whole, func(s *setup) { s.in.Samples[0].Temps[0].C = 97 }, "thermal.temp", b50, warn, "97"},
	{"above the person's warning", whole, func(s *setup) { s.in.Samples[0].Temps[0].C, s.in.Samples[0].Hot = 88, true }, "thermal.temp", b50, warn, "88"},
	{"above the warning and the limit", whole, func(s *setup) { s.in.Samples[0].Temps[0].C, s.in.Samples[0].Hot = 101, true }, "thermal.temp", b50, fail, "límite"},
	{"hot reading from the past", whole, func(s *setup) { s.in.Samples[0].Temps[0].C, s.in.Samples[0].Temps[0].Stale = 101, true }, "thermal.temp", b50, "", ""},
	{"60 degrees", func() *setup {
		o := sim.B50(3)
		o.FWData = sim.Public41B50
		return from(sim.New(sim.Options{Cards: []sim.CardOptions{o}}))
	}, func(s *setup) {
		s.in.Samples[0].Temps[0].C, s.in.Samples[0].GTs[0] = 61, model.GT{ActMHz: 400, ReqMHz: 2600, Throttle: []string{}}
	}, "thermal.throttle", b50, warn, "400"},
	{"60 degrees, already noticed", whole, func(s *setup) {
		s.in.Samples[0].Temps[0].C, s.in.Samples[0].GTs[0] = 61, model.GT{ActMHz: 400, ReqMHz: 2600, Throttle: []string{telemetry.FW60C}}
	}, "thermal.throttle", b50, warn, "400"},
	{"golden does not throttle", whole, nil, "thermal.throttle", b50, ok, ""},
	{"half asleep", whole, func(s *setup) {
		w, still := 38.0, 99.0
		s.in.Samples[0].Mode, s.in.Samples[0].Power.Card, s.in.Samples[0].GTs = "idle", &w, []model.GT{{Idle: true, IdlePct: &still}}
	}, "thermal.idle", b50, warn, "38 W"},
	{"half asleep, and how to read it less", whole, func(s *setup) {
		w, still := 38.0, 99.0
		s.in.Samples[0].Mode, s.in.Samples[0].Power.Card, s.in.Samples[0].GTs = "idle", &w, []model.GT{{Idle: true, IdlePct: &still}}
	}, "thermal.idle", b50, warn, "deja «Lectura de sensores» en «Inteligente»"},
	{"a load just ended", whole, func(s *setup) { w := 38.0; s.in.Samples[0].Power.Card = &w }, "thermal.idle", b50, "", ""},
	{"working", whole, func(s *setup) { w := 70.0; s.in.Samples[0].Power.Card = &w; s.in.Samples[0].GTs[0].ActMHz = 2300 }, "thermal.idle", b50, "", ""},
	{"frozen sensor", whole, func(s *setup) { s.in.Samples[0].Temps[0].Stale = true }, "thermal.sensor", b50, info, "45"},
	{"no ASPM", whole, func(s *setup) { s.g().ASPM = "off" }, "thermal.aspm", b50, info, "ASPM"},
	{"kept awake", whole, func(s *setup) { s.g().PowerControl = "on" }, "thermal.awake", b50, info, "echo auto"},
	{"tuning lost", whole, func(s *setup) {
		s.in.Tuning[b50] = &model.TuningState{Available: true, Desired: &model.TuningConfig{}, Drift: append(s.g().SRIOV.Drift, T("El límite es 84 W.", "The limit is 84 W."))}
	}, "thermal.tuning", b50, warn, "84 W"},
	{"holding", whole, holding(70, 58), "thermal.hold", b50, ok, "70 °C"},
	{"holding, at the minimum and still hot", whole, holding(76, 35), "thermal.hold", b50, warn, "35 W"},
	{"holding, at the minimum and enough", whole, holding(71, 35), "thermal.hold", b50, ok, ""},
	{"holding, on its way", whole, holding(88, 50), "thermal.hold", b50, info, "88 °C"},
	{"holding, and it cannot", whole, func(s *setup) { holding(88, 50)(s); s.in.Tuning[b50].Hold.Failing = true }, "thermal.hold", b50, "", ""},
	{"a temperature that nobody keeps", whole, func(s *setup) {
		holding(88, 50)(s)
		s.in.Tuning[b50].Hold.Failing = true
		s.in.Tuning[b50].Drift = append(s.g().SRIOV.Drift, T("No consigue bajarlo.", "It cannot lower it."))
	}, "thermal.tuning", b50, warn, "no mantiene la temperatura"},
	{"holding, just gone over", whole, holding(88, 70), "thermal.hold", b50, "", ""},
	{"nobody holds it", whole, func(s *setup) { holding(88, 70)(s); s.in.Tuning[b50].Hold.Value = 0 }, "thermal.hold", b50, "", ""},
	{"settings that cannot be applied", whole, func(s *setup) {
		s.st.Host.ReadOnly = true
		s.in.Tuning[b50] = &model.TuningState{Available: true, Desired: &model.TuningConfig{}, Drift: append(s.g().SRIOV.Drift, T("Nadie la vigila.", "Nobody watches it."))}
	}, "thermal.tuning", b50, warn, "CEFIRO_GPU_MANAGER_READONLY"},
	{"tuning in force", whole, func(s *setup) { s.in.Tuning[b50] = &model.TuningState{Available: true, Desired: &model.TuningConfig{}} }, "thermal.tuning", b50, ok, ""},
}

func TestRules(t *testing.T) {
	troubled := map[string]bool{}
	for _, c := range ruleCases {
		t.Run(c.id+"/"+c.name, func(t *testing.T) {
			s := c.base()
			if c.do != nil {
				c.do(s)
			}
			got := find(s.run(t), c.id, c.gpu)
			switch {
			case got == nil:
				if c.want != "" {
					t.Fatalf("no check, want %s", c.want)
				}
				return
			case got.Status != c.want:
				t.Fatalf("%s, want %q: %s\n%s", got.Status, c.want, got.Title.EN, got.Evidence)
			}
			if all := both(got.Title) + both(got.Detail) + both(got.Fix) + got.Evidence; !strings.Contains(all, c.has) {
				t.Errorf("does not mention %q:\n%s", c.has, all)
			}
			troubled[c.id] = troubled[c.id] || got.Status != ok
		})
	}
	for _, r := range rules {
		if !troubled[r.id] {
			t.Errorf("no case makes %s complain", r.id)
		}
	}
}

// The page no longer has that button.
func TestNoRefreshButton(t *testing.T) {
	for _, l := range ruleTexts(t) {
		if l = strings.ToLower(l); strings.Contains(l, "refresh sensors") || strings.Contains(l, "refrescar sensores") || strings.Contains(l, "refrescar los sensores") {
			t.Error(l)
		}
	}
}

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"2.0.8", "2.0.13", true}, {"203.7", "203.46", true}, {"21.1182", "21.1162", false}, {"2.0", "2.0.1", true}, {"2.0.13", "2.0.13", false}, {"x", "1", false}, {"", "1", false}} {
		if got := older(c.a, c.b); got != c.want {
			t.Errorf("older(%q, %q) = %t", c.a, c.b, got)
		}
	}
}

// Installing only the service disables the other services, not the scripts: the
// card would start unsplit with the first ones and not with the second.
func TestOnlyTheService(t *testing.T) {
	for _, c := range []struct {
		file, legacy string
		want         bool
	}{{"/etc/systemd/system/arc-sriov.service", "arc-sriov.service", true}, {"/etc/cron.d/arc", "", false}} {
		s := healthy()
		s.st.Boot.Service = model.ServiceState{Legacy: c.legacy}
		s.splits(c.file)
		k := find(s.run(t), "boot.service", "")
		if k == nil || k.Status != info || !strings.Contains(k.Fix.ES, "elige «Repartida para varias VM»") {
			t.Fatalf("%s: %+v", c.file, k)
		}
		if es, en := strings.Contains(k.Fix.ES, "No instales solo el servicio"), strings.Contains(k.Fix.EN, "Do not just install the service"); es != c.want || en != c.want {
			t.Errorf("%s: %q", c.file, k.Fix)
		}
	}
}

// The files for the card come from another place in each system, and what its own apt says
// goes first.
func TestNewerBlobs(t *testing.T) {
	const missing, old = "[ 4.0] xe 0000:03:00.0: Direct firmware load for xe/bmg_guc_70.bin failed with error -2\n", "GuC firmware from xe/bmg_guc_70.bin version 70.44.1"
	apt := func(pkg, installed, candidate, from string) string {
		return pkg + ":\n  Installed: " + installed + "\n  Candidate: " + candidate + "\n  Version table:\n *** " + installed + " 100\n        500 " + from + "\n"
	}
	const repo, nowhere = "http://deb.example.org trixie/main amd64 Packages", "/var/lib/dpkg/status"
	for _, c := range []struct {
		name, release string
		p             model.Platform
		log, apt      string
		says, not     string
	}{
		{"Proxmox, newer", "", model.Proxmox, xe(old), apt("pve-firmware", "3.18-9", "3.18-10", repo), "ya ofrece la versión 3.18-10 de «pve-firmware»; la instalada es la 3.18-9. Actualízala y reinicia con las VM apagadas. Orden: «apt update; apt install --only-upgrade pve-firmware; update-initramfs -u -k all».", "&&"},
		{"Proxmox, nothing newer", "", model.Proxmox, xe(old), apt("pve-firmware", "3.18-10", "3.18-10", repo), "apt no propone ninguna versión de «pve-firmware» más nueva que la instalada, la 3.18-10.", "ya ofrece"},
		{"Proxmox, without its repository", "", model.Proxmox, missing, apt("pve-firmware", "3.17-2", "3.17-2", nowhere), "Ningún repositorio de este equipo ofrece «pve-firmware»", "--reinstall"},
		{"Proxmox, there but missing", "", model.Proxmox, missing, apt("pve-firmware", "3.18-10", "3.18-10", repo), "apt install --reinstall pve-firmware; update-initramfs -u -k all", "ya ofrece"},
		{"Proxmox, apt does not answer", "", model.Proxmox, missing, "", "apt install --only-upgrade pve-firmware; update-initramfs -u -k all", "apt no"},
		{"Debian 13", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_CODENAME=trixie\n", model.Debian, xe(old), apt("firmware-intel-graphics", "20250410-2", "20250410-2", repo), "apt install -t trixie-backports firmware-intel-graphics", "pve-firmware"},
		{"Ubuntu 24.04", "PRETTY_NAME=\"Ubuntu 24.04.4 LTS\"\nID=ubuntu\nID_LIKE=debian\n", model.Debian, xe(old), apt("linux-firmware-intel-graphics", "20240318-0ubuntu3.1", "20240318-0ubuntu3.1", repo), "Ubuntu 24.04 no tenía una versión más nueva", "Orden"},
		{"Ubuntu 26.04", "PRETTY_NAME=\"Ubuntu 26.04.1 LTS\"\nID=ubuntu\nID_LIKE=debian\n", model.Debian, missing, "\n", "apt install linux-firmware-intel-graphics", "backports"},
		{"TrueNAS", "", model.TrueNAS, missing, apt("linux-firmware", "1", "2", repo), "27.0.1", "apt"},
		{"Unraid", "", model.Unraid, missing, "", "Actualiza Unraid", "apt"},
		{"Fedora", "", model.Fedora, missing, "", "«intel-gpu-firmware»", "apt"},
		{"Arch", "", model.Arch, missing, "", "«linux-firmware-intel»", "apt"},
	} {
		s := from(sim.New(sim.Options{Platform: c.p, Cards: []sim.CardOptions{sim.B50(3)}}))
		if c.release != "" {
			s.h.Set("/etc/os-release", c.release)
		}
		s.h.Handle("apt-cache", func(ctx context.Context, _ host.Cmd) (host.Result, error) {
			if ctx.Err() != nil {
				return host.Result{}, ctx.Err()
			}
			if c.apt == "" {
				return host.Result{Code: 1}, nil
			}
			return sim.OK(c.apt)
		})
		s.h.Changes()
		s.log += c.log
		k := s.check(t, "driver.firmware", b50)
		if k == nil || !strings.Contains(k.Fix.ES, c.says) || strings.Contains(k.Fix.ES, c.not) || k.Status == ok {
			t.Errorf("%s: %+v", c.name, k)
		}
		if c.p == model.Proxmox && k != nil && strings.Contains(k.Fix.EN, "firmware-intel-graphics") {
			t.Errorf("%s: that package conflicts with its own: %s", c.name, k.Fix.EN)
		}
	}
}
