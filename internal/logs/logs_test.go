package logs

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/model"
)

// Every example comes from the source of the kernel or from what somebody published.
func TestCatalogue(t *testing.T) {
	b, err := os.ReadFile("testdata/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples map[string][]string
	if err := json.Unmarshal(b, &examples); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, k := range messages {
		if seen[k.id] {
			t.Errorf("%s is twice", k.id)
		}
		seen[k.id] = true
		if len(examples[k.id]) == 0 {
			t.Errorf("%s has no example", k.id)
		}
		for _, x := range examples[k.id] {
			prio := 3
			if k.minor {
				prio = 4
			}
			got := explain(x, prio)
			if got == nil || got.id != k.id {
				t.Errorf("%s: %q is taken for %v", k.id, x, got)
			}
			if !k.re.MatchString(x) || !k.fits(x) {
				t.Errorf("%s: the shortcut misses %q", k.id, x)
			}
			if !concerning.MatchString(x) && !aboutDevices.MatchString(x) && k.topic() != "vm" && k.topic() != "fwup" {
				t.Errorf("%s would never be read: %q", k.id, x)
			}
		}
		switch k.level {
		case Serious, Warn:
			if k.Harmless {
				t.Errorf("%s is harmless and %s", k.id, k.level)
			}
		case Info, OK:
		default:
			t.Errorf("%s: level %q", k.id, k.level)
		}
		for _, x := range []string{k.Text.ES, k.Text.EN, k.Do.ES, k.Do.EN, k.unsure.ES, k.unsure.EN} {
			if strings.ContainsAny(x, "!¡\"") && !strings.Contains(x, "«!»") && !strings.Contains(x, "“!”") {
				t.Errorf("%s: %s", k.id, x)
			}
		}
		if k.Text.ES == "" || k.Text.EN == "" || (k.Do.ES == "") != (k.Do.EN == "") || (k.unsure.ES == "") != (k.unsure.EN == "") {
			t.Errorf("%s lacks a text", k.id)
		}
	}
	if len(seen) != len(examples) {
		t.Errorf("%d messages, examples of %d", len(seen), len(examples))
	}
}

// Reading a long log must not take long.
func TestSpeed(t *testing.T) {
	start := time.Now()
	for range 5000 {
		explain("xe 0000:03:00.0: [drm] Tile0: GT0: something that nobody has ever seen in the log, with VF3 and 0x1234", 3)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("5000 lines take %v", d)
	}
	n := 0
	for _, k := range messages {
		if k.needs == nil {
			n++
			t.Logf("%s has no shortcut", k.id)
		}
	}
	if n > 12 {
		t.Errorf("%d patterns without a shortcut", n)
	}
}

func TestConcerns(t *testing.T) {
	alone := &subject{bus: "0000:03:", vfs: map[string]int{"0000:03:00.1": 1, "0000:03:01.0": 8}, path: map[string]bool{"0000:00:01.1": true, "0000:01:00.0": true}, audio: "0000:04:00.0", names: map[string]int{"win11": 1}, mei: map[string]bool{"mei0": true}}
	among := *alone // the board has a controller too, and there is another card
	among.mei, among.several = map[string]bool{"mei0": false, "mei1": true, "mei2": false}, true
	earlier := among
	earlier.before = true
	const resets = "reset: reached maximal consecutive resets: disabling the device"
	for _, c := range []struct {
		s                 *subject
		source, dev, text string
		vf                int
		sure              certainty
	}{
		{alone, Kernel, "", "xe 0000:03:00.0: [drm] GT0: PF: VF3 FLR", 3, yes},
		{alone, Kernel, "", "vfio-pci 0000:03:01.0: resetting", 8, yes},
		{alone, Kernel, "", "xe 0000:03:00.0: [drm] GT0: PF: VF1..VF4 provisioned with 4234149888 (3.94 GiB) LMEM", 0, yes},
		{alone, Kernel, "0000:03:00.0", "PF: VF1..VF4 provisioned with 8192 GuC context IDs", 0, yes},
		{alone, Kernel, "", "xe 0000:03:00.0: [drm] GT0: PF: VF3 FLR after VF3 paused", 3, yes},
		{alone, Guests, "", "start failed: command '/usr/bin/kvm -id 101 … vfio-pci,host=0000:03:00.1 … vfio-pci,host=0000:03:01.0 …' failed: got timeout", 0, yes},
		{alone, Kernel, "0000:03:00.1", "enabling device (0000 -> 0002)", 1, yes},
		{alone, Kernel, "0000:07:00.0", "enabling device (0000 -> 0002)", 0, no},
		{alone, Kernel, "0000:03", "pci_bus 0000:03: Allocating resources", 0, yes},
		{alone, Kernel, "0000:00:00.2", "AMD-Vi: Completion-Wait loop timed out", 0, yes},
		{alone, Kernel, "", "xe 0000:0b:00.0: [drm] PF: Enabled 8 of 12 VFs", 0, no},
		{alone, Kernel, "", "pcieport 0000:00:01.1: AER: Correctable error message received from 0000:01:00.0", 0, yes},
		{alone, Kernel, "", "pcieport 0000:00:03.1: AER: Correctable error message received from 0000:0b:00.0", 0, no},
		{alone, Kernel, "", "snd_hda_intel 0000:04:00.0: bound 0000:03:00.0 (ops intel_audio_component_bind_ops [xe])", 0, yes},
		{alone, Kernel, "", "AMD-Vi: IOMMU 0000:00:00.2: Completion-Wait loop timed out", 0, yes},
		{alone, Kernel, "", "AMD-Vi: Event logged [IOTLB_INV_TIMEOUT device=0000:0b:00.0 address=0x1]", 0, no},
		{alone, Kernel, "", "DMAR: [DMA Read NO_PASID] Request device [03:00.1] fault addr 0x1", 0, yes},
		{alone, Kernel, "", "DMAR: [DMA Read NO_PASID] Request device [0b:00.1] fault addr 0x1", 0, no},
		{alone, Kernel, "", "[drm] Initialized amdgpu 3.64.0", 0, no},

		// The parts of the card that other drivers handle have its address in a number.
		{alone, Kernel, "xe.mei-gscfi.768", "mei_gsc xe.mei-gscfi.768: " + resets, 0, yes},
		{alone, Kernel, "", "mei_gsc xe.mei-gscfi.768: wait hw ready failed", 0, yes},
		{alone, Kernel, "", "mei_gsc xe.mei-gscfi.2816: " + resets, 0, no},
		{alone, Kernel, "", "mei_gsc xe.mei-gscfi.66304: " + resets, 0, no}, // 0001:03:00.0
		{alone, Kernel, "", `Creating 4 MTD partitions on "xe.nvm.768":`, 0, yes},
		{alone, Kernel, "", `Creating 4 MTD partitions on "xe.nvm.2816":`, 0, no},
		// From 6.18 its controller only says which one it is among those of the machine.
		{alone, Kernel, "c243:0", "mei mei0: " + resets, 0, yes},
		{alone, Kernel, "c243:7", "mei mei7: " + resets, 0, yes}, // it may be gone since then
		{&among, Kernel, "c243:0", "mei mei0: " + resets, 0, no},
		{&among, Kernel, "c243:1", "mei mei1: " + resets, 0, yes},
		{&among, Kernel, "", "mei mei2: " + resets, 0, no},
		{&earlier, Kernel, "c243:0", "mei mei0: " + resets, 0, perhaps},

		{alone, Guests, "", "win11: vfio: error getting device", 1, yes},
		{alone, Guests, "", "nas: something else", 0, no},
		{alone, Guests, "", "kvm: error: kvm run failed Bad address", 0, perhaps},
		{alone, Guests, "", "kvm: vfio 0000:0b:00.0: no such host device", 0, no},

		// fwupd looks after many devices, and does not always say which.
		{alone, Fwupd, "", "FuEngine failed to update Unifying Receiver: failed to wait for reconnect", 0, perhaps},
		{alone, Fwupd, "", "FuPluginNvme failed to open /dev/nvme0", 0, no},
		{alone, Fwupd, "", "FuIgscDevice failed on chunk 12 (@0xc000)", 0, yes},
		{&among, Fwupd, "", "FuIgscDevice failed on chunk 12 (@0xc000)", 0, perhaps},
		{&among, Fwupd, "", "failed to update 0000:03:00.0: device did not reset", 0, yes},
	} {
		vf, sure := c.s.concerns(line{source: c.source, dev: c.dev, text: c.text, means: explain(c.text, 4)})
		if vf != c.vf || sure != c.sure {
			t.Errorf("%q: %d %v", c.text, vf, sure)
		}
	}
	for guest, sure := range map[string]certainty{"win11": yes, "nas": no} {
		text := guest + ": error: kvm run failed Bad address"
		if _, got := alone.concerns(line{source: Guests, guest: guest, text: text, means: explain(text, 4)}); got != sure {
			t.Errorf("the log of %s: %v", guest, got)
		}
	}
}

// A guest with several partitions does not say which one it is about.
func TestSeveralPartitionsOfOneGuest(t *testing.T) {
	vm := func(n string) []model.User { return []model.User{{Kind: "vm", ID: n, Name: n}} }
	g := &model.GPU{BDF: b50, VFs: []*model.VF{{N: 1, Users: vm("both")}, {N: 2, Users: vm("one")}, {N: 3, Users: vm("both")}, {N: 4, Users: vm("both")}}}
	if got := about(&machine{}, g, 0).names; got["both"] != 0 || got["one"] != 2 || len(got) != 2 {
		t.Errorf("%v", got)
	}
}

func TestGather(t *testing.T) {
	l := []model.LogLine{{T: 1, Text: "a 1"}, {T: 2, Text: "a 2"}, {T: 3, Text: "a 0x3f"}, {T: 4, Text: "b"}, {T: 5, Text: "a 4"}}
	got := gather(l)
	if len(got) != 3 || got[0].Count != 3 || got[0].Last != 3 || got[1].Count != 0 {
		t.Errorf("%+v", got)
	}
}
