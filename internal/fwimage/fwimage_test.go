package fwimage

import (
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"cefiro-gpu-manager/internal/model"
)

func TestBuildParse(t *testing.T) {
	dev := []Device{{0x8086, 0xe212, 0x8086, 0x1114}}
	for _, in := range []Info{
		{Component: model.FWData, Major: 203, Minor: 37, Version: "203.37", Format: 2, ArbSVN: 1, VFs: 24, VFBarMiB: 2048, TempMin: 60, TempMax: 100, PowerMin: 35, PowerMax: 84, Date: "2025-10-01", Devices: dev},
		{Component: model.FWCode, Major: 21, Minor: 1182, Version: "21.1182", ArbSVN: 2, VCN: 2, HWSku: 2},
		{Component: model.OpromCode, Major: 23, Minor: 1066, Version: "23.1066", Date: "2026-05-01"},
		{Component: model.OpromData, Major: 23, Minor: 1066, Version: "23.1066", Date: "2026-05-01", Devices: dev},
	} {
		out, err := Parse(Build(in))
		if err != nil {
			t.Fatalf("%s: %v", in.Component, err)
		}
		in.SHA256, in.Size = out.SHA256, out.Size
		if !reflect.DeepEqual(in, *out) {
			t.Errorf("got  %+v\nwant %+v", *out, in)
		}
	}
}

func TestCorruptImagesNeverPanic(t *testing.T) {
	good := Build(Info{Component: model.FWData, Major: 203, Minor: 37, Format: 2, VFs: 24, VFBarMiB: 2048, Date: "2025-10-01"})
	for _, n := range []int{0, 3, 511, 512, 4096, 9000, len(good) - 1} {
		if _, err := Parse(good[:n]); err == nil {
			t.Errorf("accepted an image cut to %d bytes", n)
		}
	}
	for o := 0; o < 0x3000; o++ {
		bad := append([]byte(nil), good...)
		bad[o] ^= 0xff
		Parse(bad) // must not panic
	}
	bad := append([]byte(nil), good...)
	bad[0x1000+0x1000+0x400+0x563] = 12 // editing the VF count breaks the checksum
	if _, err := Parse(bad); err == nil {
		t.Error("accepted a doctored image")
	}
}

// TestRealImages checks every image of the research folder, when present,
// against the catalogue made by an independent parser.
func TestRealImages(t *testing.T) {
	root := "../../.research/packages-src/"
	raw, err := os.ReadFile(root + "catalog.json")
	if err != nil {
		t.Skip("Intel's images are not in this checkout")
	}
	var cat []struct {
		SHA256, Component, Version, BuildDate, PCIDevice string
		Subsystems, Files                                []string
		VFs                                              int
		VFBarMiB                                         int64
		TempMin, TempMax                                 int
		PowerMinW, PowerMaxW                             float64
		ArbSVN                                           *int
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, c := range cat {
		for _, f := range c.Files {
			b, err := os.ReadFile(filepath.Join(root, "bin", f))
			if err != nil {
				t.Errorf("%v", err)
				continue
			}
			i, err := Parse(b)
			if err != nil {
				t.Errorf("%s: %v", f, err)
				continue
			}
			seen++
			if i.SHA256 != c.SHA256 || string(i.Component) != c.Component || i.Version != c.Version {
				t.Errorf("%s: %+v does not match the catalogue (%s %s)", f, i, c.Component, c.Version)
			}
			if c.ArbSVN != nil && i.ArbSVN != *c.ArbSVN {
				t.Errorf("%s: ARB SVN %d, want %d", f, i.ArbSVN, *c.ArbSVN)
			}
			if len(c.Subsystems) > 0 && (len(i.Devices) == 0 || i.Devices[0].String() != c.PCIDevice+"/"+c.Subsystems[0]) {
				t.Errorf("%s: boards %v, want %s/%v", f, i.Devices, c.PCIDevice, c.Subsystems)
			}
			if i.Component == model.FWData && (i.VFs != c.VFs || i.VFBarMiB != c.VFBarMiB || i.TempMax != c.TempMax || i.TempMin != c.TempMin || i.PowerMax != c.PowerMaxW || i.PowerMin != c.PowerMinW || i.Date != c.BuildDate) {
				t.Errorf("%s: %+v", f, i)
			}
		}
	}
	if seen < 100 {
		t.Errorf("only %d images were read", seen)
	}
	t.Logf("%d real images match", seen)
}

func TestManifestRequiresCompleteData(t *testing.T) {
	// A declared extension must fit in the bytes actually provided.
	data := make([]byte, 136)
	copy(data[0x1c:], "$MN2")
	binary.LittleEndian.PutUint32(data[4:], 32)
	binary.LittleEndian.PutUint32(data[0x18:], 36)
	b := buf{b: data}
	var info Info
	b.manifest(&info, 0)
	if b.err == nil || len(info.Devices) != 0 {
		t.Fatal("accepted a truncated manifest")
	}
}
