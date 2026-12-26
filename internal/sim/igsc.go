package sim

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// IGSCFaults are the ways a flash can go wrong.
type IGSCFaults struct {
	// SilentRefusal: igsc says nothing useful, writes nothing and exits with 0.
	SilentRefusal bool
	// FailAt stops the write at that percentage with an error (0: never).
	FailAt int
	// Deaf: after a write the card does not answer for this many queries.
	Deaf int
	// Mute are the parts ("fw", "fw-data") whose version the card does not tell. igsc
	// then does not write them, and without the one of "fw" it writes nothing.
	Mute []string
	// Step is the pause between progress marks.
	Step time.Duration

	silence int // queries left to ignore
}

// addIGSC emulates igsc 1.4.2: same output, same acceptance rules.
func (h *Host) addIGSC() {
	h.Handle("igsc", h.IGSC)
	h.AddMTD()
}

// AddMTD publishes the flash memory of the cards, as the mtd_intel_dg module
// does. Like all of /proc and /dev, it is gone after a Reboot.
func (h *Host) AddMTD() {
	var list strings.Builder
	list.WriteString("dev:    size   erasesize  name\n")
	n := 0
	for _, c := range h.Cards {
		for _, r := range []struct {
			name string
			size int
		}{{"DESCRIPTOR", 0x1000}, {"GSC", 0x54d000}, {"OptionROM", 0x200000}, {"DAM", 0x10000}} {
			fmt.Fprintf(&list, "mtd%d: %08x 00001000 \"xe.nvm.%d.%s\"\n", n, r.size, c.Opt.Bus<<8, r.name)
			h.Hook(fmt.Sprintf("/dev/mtd%dro", n), func() string {
				return r.name + strings.Repeat("\x00", r.size-len(r.name))
			}, nil)
			n++
		}
	}
	h.Set("/proc/mtd", list.String())
}

// Survive leaves a card in survivability mode: xe drives it only to have its
// firmware written again.
func (c *Card) Survive() {
	real := c.real(c.BDF)
	c.h.Drop(real + "/drm")
	c.h.Set(real+"/survivability_mode", "Boot\n")
}

// DemoImages are made-up copies of the images that matter to the demo's cards.
func DemoImages() []fwimage.Info {
	return []fwimage.Info{
		{Component: model.FWCode, Major: 21, Minor: 1182, ArbSVN: 2, VCN: 2, HWSku: 2},
		{Component: model.OpromCode, Major: 23, Minor: 1066, Date: "2026-02-11"},
		{Component: model.OpromData, Major: 23, Minor: 1066, Date: "2026-02-12", Devices: dev(0xe212, 0x8086, 0x1114)},
		GoldenB50, Public41B50, Old31B50, ASRockB60v5, ASRockB60v7,
	}
}

// IGSC is the simulated tool, for tests that put something in front of it.
func (h *Host) IGSC(ctx context.Context, c host.Cmd) (host.Result, error) {
	fail := func(format string, a ...any) (host.Result, error) {
		return host.Result{Code: 1, Stderr: "Error: " + fmt.Sprintf(format, a...) + "\n"}, nil
	}
	flags := map[string]string{}
	var words []string
	for i := 0; i < len(c.Args); i++ {
		a := c.Args[i]
		switch a {
		case "--device", "-d", "--image", "-i":
			if i++; i >= len(c.Args) {
				return fail("missing argument")
			}
			flags[strings.TrimLeft(a, "-")[:1]] = c.Args[i]
		default:
			words = append(words, a)
		}
	}
	cmd := strings.Join(words, " ")
	switch cmd {
	case "-V", "--version":
		return OK("igsc version 1.4.2.0\nigsc library version 1.4.2.0\n")
	case "list-devices":
		var b strings.Builder
		for i, k := range h.Cards {
			if k.driver() == "xe" {
				fmt.Fprintf(&b, "Device [%d] '/dev/mei%d': 8086:%s %s:%s 0000:%02x:00.00\n", i+1, i, k.Opt.Device, k.Opt.SubVendor, k.Opt.SubDevice, k.Opt.Bus)
			}
		}
		if b.Len() == 0 {
			b.WriteString("No device found\n")
		}
		return OK(b.String())
	}
	var img *fwimage.Info
	if p := flags["i"]; p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return fail("cannot open %s", p)
		}
		if img, err = fwimage.Parse(b); err != nil {
			return fail("The image is not valid")
		}
	}
	if img != nil && len(words) == 2 && words[1] == "version" {
		f := Firmware{Code: [2]int{img.Major, img.Minor}, Data: *img, OpromCode: [2]int{img.Major, img.Minor}, OpromData: [2]int{img.Major, img.Minor}}
		return OK(strings.Replace(versionText(words[0], f), "Device: ", "Image:  ", 1))
	}
	var k *Card
	for i, x := range h.Cards {
		if flags["d"] == fmt.Sprintf("/dev/mei%d", i) && x.driver() == "xe" {
			k = x
		}
	}
	if k == nil {
		return fail("No device found")
	}
	h.mu.Lock()
	deaf := h.Fake.silence > 0
	if deaf {
		h.Fake.silence--
	}
	mute := h.Fake.Mute
	h.mu.Unlock()
	if deaf {
		return host.Result{Code: 1, Stdout: "Firmware status: Reset in progress (0x7)\n", Stderr: "Error: Failed to get version\n"}, nil
	}
	if len(words) == 2 && (words[1] == "version" || words[1] == "update") && (slices.Contains(mute, words[0]) || words[1] == "update" && slices.Contains(mute, "fw")) {
		return fail("Cannot retrieve firmware version from device: %s", flags["d"])
	}
	k.mu.Lock()
	flash := k.Flash
	k.mu.Unlock()
	switch cmd {
	case "fw version", "fw-data version", "oprom-code version", "oprom-data version":
		return OK(versionText(words[0], flash))
	case "arbsvn get-min-allowed-svn":
		return OK("Minimal allowed ARB SVN is 0\n")
	case "oem version":
		return OK(fmt.Sprintf("OEM Version: %x\n", k.Opt.Label))
	case "fw hwconfig":
		sku := "SOC3"
		if k.Opt.Device == "e222" || k.Opt.Device == "e223" {
			sku = "SOC4"
		}
		return OK("device: hw sku: [ " + sku + " ] hw step: [ A0 ] oprom code device IDs check is not enforced, flags: 0x0000, debug_config: 0x0000\n")
	case "fw update", "fw-data update", "oprom-code update", "oprom-data update":
		if img == nil {
			return fail("missing image")
		}
		return h.flash(ctx, c, k, words[0], img)
	}
	return fail("unknown command %q", cmd)
}

func versionText(part string, f Firmware) string {
	oprom := func(v [2]int) string {
		return fmt.Sprintf("%02X %02X %02X %02X 00 00 00 00", v[0]&255, v[0]>>8, v[1]&255, v[1]>>8)
	}
	switch part {
	case "fw":
		return fmt.Sprintf("Device: FW Version: BMG__%d.%d\n", f.Code[0], f.Code[1])
	case "fw-data":
		d := f.Data
		return fmt.Sprintf("Device: Fw Data Version: Format %d, Major Version: %d, OEM Manufacturing Data Version: %d, Major VCN: %d\n    OEM Manufacturing Data Version FITB: 999999, Flags: 0X00000000, ARB SVN: %d, ARB SVN FITB: 999999\n",
			max(1, d.Format), d.Major, d.Minor, d.VCN, d.ArbSVN)
	case "oprom-code":
		return "OPROM CODE Version: " + oprom(f.OpromCode) + "\n"
	}
	return "OPROM DATA Version: " + oprom(f.OpromData) + "\n"
}

func (c *Card) driver() string { c.mu.Lock(); defer c.mu.Unlock(); return c.Driver }

func (h *Host) flash(ctx context.Context, cmd host.Cmd, k *Card, part string, img *fwimage.Info) (host.Result, error) {
	fail := func(format string, a ...any) (host.Result, error) {
		return host.Result{Code: 1, Stderr: "Error: " + fmt.Sprintf(format, a...) + "\n"}, nil
	}
	if !k.writing.TryLock() {
		return fail("device busy")
	}
	defer k.writing.Unlock()
	want := map[string]model.Component{"fw": model.FWCode, "fw-data": model.FWData, "oprom-code": model.OpromCode, "oprom-data": model.OpromData}[part]
	if img.Component != want {
		return fail("The image is of another type")
	}
	k.mu.Lock()
	cur, driver := k.Flash, k.Driver
	k.mu.Unlock()
	if driver != "xe" {
		return fail("No device found")
	}
	listed := false
	for _, d := range img.Devices {
		listed = listed || d.String() == "8086:"+k.Opt.Device+"/"+k.Opt.SubVendor+":"+k.Opt.SubDevice
	}
	older := func(now [2]int) bool { return img.Major < now[0] || img.Major == now[0] && img.Minor <= now[1] }
	hint := "In order to update run with -a | --allow-downgrade\n"
	next := cur
	switch want {
	case model.FWCode:
		if older(cur.Code) {
			return host.Result{Code: 1, Stderr: "Error: " + hint}, nil
		}
		if img.Chip() != pci.Specs[k.Opt.Device].Chip {
			return fail("The firmware image is incompatible with the device")
		}
		next.Code = [2]int{img.Major, img.Minor}
	case model.FWData:
		format := max(1, cur.Data.Format)
		switch {
		case !listed:
			return fail("The image is not compatible with the device\nDevice info doesn't match image device Id extension")
		case max(1, img.Format) != format:
			return fail("the version format is the wrong or incompatible")
		case img.Major != cur.Data.Major:
			return fail("firmware data version is not compatible with the installed one (project version)")
		case img.VCN > cur.Data.VCN:
			return fail("firmware data version is not compatible with the installed one (VCN version)")
		case img.Minor == cur.Data.Minor, format == 1 && img.Minor < cur.Data.Minor:
			return fail("firmware data version is not compatible with the installed one (OEM version)")
		case img.VCN < cur.Data.VCN:
			return OK("Installed VCN version is newer\n" + hint)
		case img.ArbSVN < cur.Data.ArbSVN:
			return fail("update image SVN version is smaller then the one on the device")
		}
		next.Data = *img
	case model.OpromCode:
		if len(img.Devices) > 0 { // these cards do not enforce the list, and then there must be none
			return fail("The image is not compatible with the device, check vid/did")
		}
		if cur.OpromCode[0] != 0 && img.Major != cur.OpromCode[0] {
			return fail("OPROM version is not compatible with the installed one")
		}
		if older(cur.OpromCode) {
			return OK("Installed version is newer or equal\n" + hint)
		}
		next.OpromCode = [2]int{img.Major, img.Minor}
	case model.OpromData:
		if !listed {
			return fail("The image is not compatible with the device, check vid/did")
		}
		if cur.OpromData[0] != 0 && img.Major != cur.OpromData[0] {
			return fail("OPROM version is not compatible with the installed one")
		}
		if older(cur.OpromData) {
			return OK("Installed version is newer or equal\n" + hint)
		}
		next.OpromData = [2]int{img.Major, img.Minor}
	}
	h.mu.Lock()
	fake := h.Fake
	h.mu.Unlock()
	if fake.SilentRefusal {
		return OK(versionText(part, cur))
	}
	for p := 0; p <= 100; p += 4 {
		if fake.FailAt > 0 && p >= fake.FailAt {
			return host.Result{Code: 1, Stdout: "Firmware status: General error (0x2)\n", Stderr: "Error: Update process failed\n"}, nil
		}
		if cmd.OnLine != nil {
			cmd.OnLine(fmt.Sprintf("Progress %d/100:%3d%%", p, p))
		}
		select {
		case <-ctx.Done():
			return host.Result{Code: -1}, ctx.Err()
		case <-time.After(fake.Step):
		}
	}
	k.mu.Lock()
	k.Flash = next
	k.mu.Unlock()
	h.mu.Lock()
	h.Fake.silence = fake.Deaf
	h.mu.Unlock()
	return OK("Firmware status: Success (0x0)\n" + versionText(part, next))
}
