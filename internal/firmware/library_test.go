package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
)

const research = "../../.research/packages-src/"

// cabinet builds an uncompressed .cab.
func cabinet(files ...file) []byte {
	var data, list, out bytes.Buffer
	le := binary.LittleEndian
	for _, f := range files {
		binary.Write(&list, le, []uint32{uint32(len(f.data)), uint32(data.Len()), 0, 0}) // size, offset; folder, date, time, attributes
		list.WriteString(f.name + "\x00")
		data.Write(f.data)
	}
	const block = 32768
	raw := data.Bytes()
	blocks := (len(raw) + block - 1) / block
	total := 36 + 8 + list.Len() + 8*blocks + len(raw)
	for _, v := range []any{[]byte("MSCF"), uint32(0), uint32(total), uint32(0), uint32(44), uint32(0), []byte{3, 1}, uint16(1), uint16(len(files)), uint16(0), uint16(0), uint16(0),
		uint32(44 + list.Len()), uint16(blocks), uint16(0), list.Bytes()} {
		binary.Write(&out, le, v)
	}
	for len(raw) > 0 {
		b := raw[:min(block, len(raw))]
		raw = raw[len(b):]
		head := le.AppendUint16(le.AppendUint16(nil, uint16(len(b))), uint16(len(b)))
		binary.Write(&out, le, cabSum(head, cabSum(b, 0)))
		out.Write(head)
		out.Write(b)
	}
	return out.Bytes()
}

func names(images []*model.Image) string {
	var out []string
	for _, i := range images {
		out = append(out, string(i.Component)+" "+i.Version+" "+i.File)
	}
	return strings.Join(out, ", ")
}

func TestImport(t *testing.T) {
	t.Parallel()
	b := setup(t, sim.Options{})
	for _, i := range b.m.Images() {
		if err := b.m.Delete(i.SHA256); err != nil {
			t.Fatal(err)
		}
	}
	code := fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 31, Minor: 1062, HWSku: 8})
	rom := fwimage.Build(fwimage.Info{Component: model.OpromCode, Major: 23, Minor: 1066, Date: "2026-02-11"})
	good := cabinet(file{"README.txt", []byte("hello")}, file{`..\..\etc\bmg_fw.bin`, code}, file{"empty.bin", nil}, file{"again_recovery.bin", code}, file{"rom.bin", rom})
	bad := slices.Clone(good)
	bad[len(bad)/2] ^= 1
	for _, c := range []struct {
		name string
		data []byte
		want string // "" when it must be refused
	}{
		{"cab", good, "fwcode 31.1062 bmg_fw.bin, opromcode 23.1066 rom.bin"},
		{"the same again", good, "fwcode 31.1062 bmg_fw.bin, opromcode 23.1066 rom.bin"},
		{"damaged cab", bad, ""},
		{"cut cab", good[:len(good)/2], ""},
		{"cab without firmware", cabinet(file{"README.txt", []byte("hello")}), ""},
		{"text", []byte("hello world"), ""},
		{"nothing", nil, ""},
		{"too large", make([]byte, fwimage.MaxSize+1), ""},
	} {
		got, err := b.m.Import(context.Background(), "x", bytes.NewReader(c.data))
		if (err == nil) != (c.want != "") || names(got) != c.want {
			t.Errorf("%s: %s, %v", c.name, names(got), err)
		}
		if err != nil {
			if x := i18n.FromError(err); x.ES == x.EN {
				t.Errorf("%s: not translated: %v", c.name, err)
			}
		}
	}
	if left, _ := os.ReadDir(b.m.tmpDir()); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}

	// The library survives a restart, a damaged index and a damaged image.
	os.WriteFile(b.m.indexPath(), []byte("{"), 0o600)
	os.WriteFile(b.m.imagePath(strings.Repeat("a", 64)), code, 0o600)
	again, err := New(b.h, b.m.dir, b.store)
	if err != nil || len(again.Images()) != 2 || again.Images()[0].File == "" {
		t.Fatalf("%s, %v", names(again.Images()), err)
	}
	if err := again.Delete("../../x"); err == nil {
		t.Error("deleted something that is not in the library")
	}
	if b, _ := json.Marshal(again.Images()[1]); strings.Contains(string(b), "null") {
		t.Errorf("%s", b)
	}
}

func TestCabNeverPanics(t *testing.T) {
	t.Parallel()
	good := cabinet(file{"a.bin", bytes.Repeat([]byte("0123456789"), 50)}, file{"b.bin", []byte("abc")})
	if f, err := readCab(good); err != nil || len(f) != 2 || string(f[1].data) != "abc" {
		t.Fatalf("%v %v", f, err)
	}
	// Two files that share all the data.
	bomb := slices.Clone(good)
	copy(bomb[44+16+6:], bomb[44:44+8])
	if _, err := readCab(bomb); err == nil {
		t.Error("accepted more data than the cabinet has")
	}
	for i := range good {
		for _, x := range []byte{1, 0x80, 0xff} {
			b := slices.Clone(good)
			b[i] ^= x
			readCab(b)
		}
		if _, err := readCab(good[:i]); err == nil {
			t.Errorf("accepted a cabinet of %d bytes", i)
		}
	}
}

// TestDriverInstaller covers the ways unpackers fail without saying so.
func TestDriverInstaller(t *testing.T) {
	t.Parallel()
	image := fwimage.Build(fwimage.Info{Component: model.FWCode, Major: 21, Minor: 1177, HWSku: 2})
	for _, c := range []struct {
		name  string
		files map[string][]byte
		code  int
		err   error
		ok    bool
	}{
		{"works", map[string][]byte{"fwcode/bmg_g21_fwupdate.bin": image, "notes.txt": []byte("x")}, 0, nil, true},
		{"warns but works", map[string][]byte{"fwcode/bmg_g21_fwupdate.bin": image}, 2, nil, true},
		{"leaves empty files", map[string][]byte{"fwcode/bmg_g21_fwupdate.bin": {}}, 2, nil, false},
		{"says yes and leaves nothing", nil, 0, nil, false},
		{"is not installed", nil, 0, errors.New("7zzs: not found"), false},
	} {
		b := setup(t, sim.Options{})
		b.h.Handle("7zzs", func(_ context.Context, cmd host.Cmd) (host.Result, error) {
			if !cmd.Safe || cmd.OnHost || cmd.Args[len(cmd.Args)-1] != "Graphics/ifwi/bmg/*" {
				t.Errorf("%+v", cmd)
			}
			if cmd.Args[0] == "l" {
				return host.Result{}, c.err
			}
			out := strings.TrimPrefix(cmd.Args[3], "-o")
			if !filepath.IsAbs(out) {
				t.Fatalf("unexpected extraction directory %q", out)
			}
			for n, data := range c.files {
				p := filepath.Join(out, bmgFolder, n)
				os.MkdirAll(filepath.Dir(p), 0o700)
				os.WriteFile(p, data, 0o600)
			}
			return host.Result{Code: c.code}, c.err
		})
		got, err := b.m.Import(context.Background(), "gfx_win.exe", strings.NewReader("MZ and a lot more"))
		if (err == nil) != c.ok || c.ok && names(got) != "fwcode 21.1177 bmg_g21_fwupdate.bin" {
			t.Errorf("%s: %s, %v", c.name, names(got), err)
		}
		if left, _ := os.ReadDir(b.m.tmpDir()); len(left) != 0 {
			t.Errorf("%s: temporary files left: %v", c.name, left)
		}
	}
}

// TestInstallerThatGrowsTooMuch: a small archive can hold a disk full of zeros.
func TestInstallerThatGrowsTooMuch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		files int
		size  int64
		ends  bool // the unpacker ends by itself before anyone looks
	}{
		{"too large", 1, maxUnpacked + 1, false},
		{"too large in all", 40, maxUnpacked / 20, false},
		{"too many files", maxFiles + 1, 0, false},
		{"too large and quick", 1, maxUnpacked + 1, true},
	} {
		b := setup(t, sim.Options{})
		if c.ends {
			b.m.pause = time.Hour
		}
		b.h.Handle("7zzs", func(ctx context.Context, cmd host.Cmd) (host.Result, error) {
			if len(cmd.Args) > 0 && cmd.Args[0] == "l" {
				return sim.OK("")
			}
			out := strings.TrimPrefix(cmd.Args[3], "-o")
			for i := range c.files {
				p := filepath.Join(out, strconv.Itoa(i))
				if err := errors.Join(os.WriteFile(p, nil, 0o600), os.Truncate(p, c.size)); err != nil {
					t.Error(err)
				}
			}
			if c.ends {
				return sim.OK("")
			}
			select {
			case <-ctx.Done():
				return host.Result{Code: -1}, ctx.Err()
			case <-time.After(10 * time.Second):
				t.Errorf("%s: nobody stopped it", c.name)
				return sim.OK("")
			}
		})
		if got, err := b.m.Import(context.Background(), "x.exe", strings.NewReader("MZ and a lot more")); err != errBloated {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
		if left, _ := os.ReadDir(b.m.tmpDir()); len(left) != 0 {
			t.Errorf("%s: temporary files left: %v", c.name, left)
		}
	}
}

func TestCatalogue(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	goldens := 0
	for _, e := range catalogue() {
		if e.SHA256 == "" && e.Short == "" || e.SHA256 != "" && !isSHA(e.SHA256) || seen[e.SHA256] || !slices.Contains(order, e.Component) || e.Version == "" || e.Board == "" || len(e.Sources) == 0 {
			t.Errorf("%+v", e)
		}
		seen[e.SHA256] = true
		if e.Component == model.FWData && (len(e.Devices) != 1 || e.VFBarMiB == 0) {
			t.Errorf("%+v", e)
		}
		if e.VFs == 24 {
			goldens++
		}
	}
	if len(catalogue()) != 77 || goldens != 2 {
		t.Errorf("%d entries, %d with 24 VFs", len(catalogue()), goldens)
	}
	m := &Manager{}
	for _, s := range sources {
		if n := len(m.expected(&s)); n == 0 {
			t.Errorf("%s: no known image", s.ID)
		}
		var has bool
		for _, sha := range m.expected(&s) {
			for _, e := range catalogue() {
				has = has || e.SHA256 == sha && e.VFs == 24
			}
		}
		if has != s.Golden || s.Notes.Empty() || !isSHA(s.sum) || !strings.HasPrefix(s.url, "https://") {
			t.Errorf("%+v", s)
		}
	}
}

// TestRealImages: with Intel's files at hand, the parser and the catalogue must
// agree on each of them.
func TestRealImages(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob(research + "bin/*/*.bin")
	more, _ := filepath.Glob(research + "bin/*/*/*.bin")
	if files = append(files, more...); len(files) == 0 {
		t.Skip("Intel's images are not in this checkout")
	}
	b := setup(t, sim.Options{})
	b.m.items = map[string]*item{}
	b.m.extra = map[string]*entry{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		info, err := fwimage.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		e := b.m.lookup(info.SHA256)
		if e == nil {
			t.Errorf("%s: not in the catalogue", f)
			continue
		}
		if e.Component != info.Component || e.Version != info.Version || e.ArbSVN != info.ArbSVN && info.Component != model.OpromCode && info.Component != model.OpromData || e.Chip != info.Chip() || len(e.Devices)+len(info.Devices) > 0 && !slices.Equal(e.Devices, devices(info)) {
			t.Errorf("%s: %+v\n%+v", f, e, info)
		}
		if info.Component == model.FWData && !reflect.DeepEqual(e.profile(), info.Profile()) {
			t.Errorf("%s: %+v\n%+v", f, e.profile(), info.Profile())
		}
	}
	t.Logf("%d files", len(files))
}

func TestRealCabinets(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]int{"lvfs-21.1174": 0, "lvfs-21.1177": 0, "lvfs-21.1180": 0} {
		i := slices.IndexFunc(sources, func(s source) bool { return s.ID == id })
		s := &sources[i]
		data, err := os.ReadFile(research + "lvfs/" + filepath.Base(s.url))
		if err != nil {
			t.Skip("the LVFS packages are not in this checkout")
		}
		b := setup(t, sim.Options{})
		if b.m.missing(s) == want {
			t.Errorf("%s: complete before importing it", id)
		}
		got, err := b.m.Import(context.Background(), "x.cab", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if b.m.missing(s) != want || len(got) != len(b.m.expected(s)) || slices.ContainsFunc(got, func(i *model.Image) bool { return !i.Known }) {
			t.Errorf("%s: %d images, %d expected, %d missing", id, len(got), len(b.m.expected(s)), b.m.missing(s))
		}
		if k := slices.IndexFunc(b.m.Sources(), func(s model.Source) bool { return s.ID == id }); !b.m.Sources()[k].Have {
			t.Errorf("%s: not marked as present", id)
		}
	}
}
