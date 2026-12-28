package sim

import (
	"strconv"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/model"
)

func dev(d, sv, sd uint16) []fwimage.Device {
	return []fwimage.Device{{Vendor: 0x8086, Device: d, SubVendor: sv, SubDevice: sd}}
}

// Images of the B50 and the B60, as Intel's catalogue describes them.
var (
	GoldenB50 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 37, Format: 2, ArbSVN: 1, Date: "2025-10-01",
		VFs: 24, VFBarMiB: 2048, TempMin: 60, TempMax: 100, PowerMin: 35, PowerMax: 84, Devices: dev(0xe212, 0x8086, 0x1114)}
	Public37B50 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 37, Format: 2, ArbSVN: 1, Date: "2025-11-06",
		VFs: 2, VFBarMiB: 8192, Devices: dev(0xe212, 0x8086, 0x1114)}
	Public41B50 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 41, Format: 2, ArbSVN: 1, Date: "2026-02-03",
		VFs: 2, VFBarMiB: 8192, Devices: dev(0xe212, 0x8086, 0x1114)}
	Old31B50 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 31, Format: 2, ArbSVN: 1, Date: "2025-07-30",
		VFs: 12, VFBarMiB: 2048, Devices: dev(0xe212, 0x8086, 0x1114)}
	ASRockB60v5 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 5, Format: 2, ArbSVN: 3, Date: "2026-01-20",
		VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMin: 100, PowerMax: 240, Devices: dev(0xe211, 0x1849, 0x6023)}
	ASRockB60v7 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 7, Format: 2, ArbSVN: 4, Date: "2026-05-20",
		VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMin: 100, PowerMax: 240, Devices: dev(0xe211, 0x1849, 0x6023)}
	ASRockB65v2 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 2, Format: 2, ArbSVN: 2, Date: "2026-05-12",
		VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMin: 100, PowerMax: 240, Devices: dev(0xe222, 0x1849, 0x6027)}
	ASRockB65v3 = fwimage.Info{Component: model.FWData, Major: 203, Minor: 3, Format: 2, ArbSVN: 2, Date: "2026-05-12",
		VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMin: 100, PowerMax: 240, Devices: dev(0xe222, 0x1849, 0x6027)}
)

// B50 is a card with the golden FWDATA and slightly old FW code and option ROMs.
func B50(bus int) CardOptions {
	return CardOptions{Bus: bus, Device: "e212", SubVendor: "8086", SubDevice: "1114",
		FWCode: [2]int{21, 1177}, FWData: GoldenB50, OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065}, ATS: true}
}

// B60 is an ASRock B60 Creator with its factory firmware.
func B60(bus int) CardOptions {
	return CardOptions{Bus: bus, Device: "e211", SubVendor: "1849", SubDevice: "6023",
		FWCode: [2]int{21, 1177}, FWData: ASRockB60v5, OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065}, ATS: true, Label: "B60CTPR2-3"}
}

// GunnirB50 is the same chip as Intel's B50 on another maker's board, with a
// configuration that nobody but the maker publishes.
func GunnirB50(bus int) CardOptions {
	return CardOptions{Bus: bus, Device: "e212", SubVendor: "1ef7", SubDevice: "2522", FWCode: [2]int{21, 1177},
		FWData:    fwimage.Info{Component: model.FWData, Major: 203, Minor: 1, Format: 2, ArbSVN: 1, VFs: 4, VFBarMiB: 4096, Devices: dev(0xe212, 0x1ef7, 0x2522)},
		OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065}, ATS: true, Label: "GBHB3_261721"}
}

// B65 is an ASRock Arc Pro B65 Creator 32GB with its earlier G31 firmware.
func B65(bus int) CardOptions {
	return CardOptions{Bus: bus, Device: "e222", SubVendor: "1849", SubDevice: "6027",
		FWCode: [2]int{31, 1058}, FWData: ASRockB65v2, OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065},
		ATS: true, TDP: 200, MaxClock: 2400}
}

// B65Super is a simulated Arc Pro B65 Super (260 W reference TBP, 2750 MHz boost)
// on a partner board whose FWDATA Intel does not publish.
func B65Super(bus int) CardOptions {
	return CardOptions{Bus: bus, Device: "e222", SubVendor: "1043", SubDevice: "8999",
		FWCode: [2]int{31, 1058},
		FWData: fwimage.Info{Component: model.FWData, Major: 203, Minor: 1, Format: 2, ArbSVN: 1,
			VFs: 7, VFBarMiB: 8192, TempMin: 60, TempMax: 100, PowerMin: 130, PowerMax: 280, Devices: dev(0xe222, 0x1043, 0x8999)},
		OpromCode: [2]int{23, 1065}, OpromData: [2]int{23, 1065},
		ATS: true, TDP: 260, MaxClock: 2750}
}

// Platforms are the systems the demo can pass for.
var Platforms = []model.Platform{model.Debian, model.Proxmox, model.TrueNAS, model.Unraid, model.Fedora, model.SUSE, model.Arch}

// Demo is the machine of the demo mode: a host with a golden B50 split among three
// guests and a B60 with nothing done to it yet.
func Demo(p model.Platform) *Host {
	h := New(Options{Platform: p, Kernel: "7.2", Cards: []CardOptions{B50(3), B60(0x43)}, VMs: []VM{
		{ID: 101, Name: "win11-desktop", Devices: []string{"0000:03:00.1"}},
		{ID: 102, Name: "jellyfin", Devices: []string{"0000:03:00.2"}},
		{ID: 103, Name: "ollama", Devices: []string{"0000:03:00.3"}},
		{ID: 110, Name: "win11-games", Devices: []string{"0000:43:00.0"}},
	}})
	c := h.Cards[0]
	r := c.real(c.BDF)
	h.WriteAttr(r+"/sriov_drivers_autoprobe", "0")
	for k, gib := range []int64{0, 4, 2, 8} {
		if k > 0 {
			c.setVRAM(k, strconv.FormatInt(gib<<30, 10))
		}
	}
	h.WriteAttr(r+"/sriov_numvfs", "3")
	for k := 1; k <= 3; k++ {
		h.WriteAttr("/sys/bus/pci/devices/"+c.VFAddr(k)+"/driver_override", "vfio-pci")
		h.WriteAttr("/sys/bus/pci/drivers_probe", c.VFAddr(k))
		h.Start(100 + k)
	}
	h.keepLogs()
	h.Fake.Step = 120 * time.Millisecond // a flash that can be followed
	h.Changes()
	return h
}
