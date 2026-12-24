package origin

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"reflect"
	"testing"
)

func numbers(list ...uint64) (b []byte) {
	for _, n := range list {
		b = binary.AppendUvarint(b, n)
	}
	return b
}

// sealed puts the checksum and the size before the body of a header, or of an item of the
// quick-open record: they are the same.
func sealed(body []byte) []byte {
	b := append(numbers(uint64(len(body))), body...)
	return append(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)), b...)
}

// fileHeader has a date and a checksum, as Intel's do.
func fileHeader(kind uint64, name string, folder bool, packed int, crc uint32) []byte {
	flags := uint64(2 | 4)
	if folder {
		flags = 1
	}
	b := numbers(kind, 2, uint64(packed), flags, uint64(packed)*3, 0x20)
	if !folder {
		b = binary.LittleEndian.AppendUint32(append(b, 1, 2, 3, 4), crc)
	}
	b = append(b, numbers(0, 0, uint64(len(name)))...)
	return sealed(append(b, name...))
}

type packed struct {
	name  string
	size  int
	quick bool // its header is in the quick-open record
}

// installer builds one: a program, the archive and a signature. alter changes the parts of
// the quick-open record before they are written.
func installer(files []packed, alter func(items [][]byte) [][]byte) (b []byte, want []Entry) {
	b = append(bytes.Repeat([]byte("MZ program "), 500), rarMark...)
	var body []byte
	copies, at := [][]byte{}, []int{}
	for i, f := range files {
		h := fileHeader(blockFile, f.name, f.size == 0, f.size, uint32(i+1))
		if f.quick {
			copies, at = append(copies, h), append(at, len(body))
		}
		body = append(append(body, h...), make([]byte, f.size)...)
		if f.size > 0 {
			want = append(want, Entry{f.name, int64(f.size) * 3, uint32(i + 1)})
		}
	}
	// The distance goes inside of the main header, so it takes four bytes whatever it is.
	main := func(dist int) []byte {
		d := []byte{byte(dist) | 0x80, byte(dist>>7) | 0x80, byte(dist>>14) | 0x80, byte(dist >> 21)}
		return sealed(append(numbers(blockMain, 1, 7, 0, 6, 1, 1), d...))
	}
	start := len(main(0))
	var items [][]byte
	for i, h := range copies {
		items = append(items, sealed(append(numbers(0, uint64(len(body)-at[i]), uint64(len(h))), h...)))
	}
	if alter != nil {
		items = alter(items)
	}
	record := bytes.Join(items, nil)
	b = append(append(b, main(start+len(body))...), body...)
	b = append(append(b, fileHeader(blockService, "QO", false, len(record), 0)...), record...)
	b = append(b, sealed(numbers(blockEnd, 0, 0))...)
	return append(b, make([]byte, 10000)...), want
}

// asked serves a file and counts what is read of it.
type asked struct {
	b           []byte
	calls, read int64
}

func (a *asked) get(_ context.Context, off, n int64) ([]byte, error) {
	a.calls++
	a.read += n
	if off < 0 || n < 0 || off+n > int64(len(a.b)) {
		return nil, fmt.Errorf("outside of the file: %d+%d", off, n)
	}
	return a.b[off : off+n], nil
}

func (a *asked) list() ([]Entry, error) { return List(context.Background(), int64(len(a.b)), a.get) }

// intelLike has large files, whose headers are in the record, and runs of small ones.
func intelLike(runs int) (files []packed) {
	for i := range runs {
		files = append(files, packed{fmt.Sprintf("Graphics/big%d.dll", i), 3 << 20, true})
		for j := range 5 {
			files = append(files, packed{fmt.Sprintf("Graphics/ifwi/bmg/fwdata/%d-%d.bin", i, j), 5000, false})
		}
	}
	return append(files, packed{"Graphics/ifwi/bmg/fwdata", 0, false}, packed{"Graphics/ifwi/bmg", 0, true})
}

func TestList(t *testing.T) {
	t.Parallel()
	b, want := installer(intelLike(6), nil)
	a := asked{b: b}
	got, err := a.list()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v\n%v", err, got)
	}
	if len(got) != 36 || a.calls > 8 || a.read > 3<<20 {
		t.Errorf("%d files with %d calls and %d bytes", len(got), a.calls, a.read)
	}
	// What the record does not have is found all the same.
	b, _ = installer(intelLike(6), func(items [][]byte) [][]byte { return items[2:] })
	a = asked{b: b}
	if got, err := a.list(); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("shorter record: %v %v", err, got)
	}
	b, _ = installer(intelLike(2), func([][]byte) [][]byte { return nil })
	a = asked{b: b}
	if got, err := a.list(); err != nil || len(got) != 12 {
		t.Errorf("empty record: %v %v", err, got)
	}
}

// Nothing may be left out without saying so.
func TestListIncomplete(t *testing.T) {
	t.Parallel()
	good, _ := installer(intelLike(3), nil)
	end := bytes.LastIndex(good, sealed(numbers(blockEnd, 0, 0)))
	alter := func(f func(items [][]byte) [][]byte) []byte {
		b, _ := installer(intelLike(3), f)
		return b
	}
	ghost := fileHeader(blockFile, "ghost", false, 10, 1)
	swap := func(from, to []byte) []byte {
		if len(from) != len(to) || !bytes.Contains(good, from) {
			t.Fatal("the fixture changed")
		}
		return bytes.Replace(good, from, to, 1)
	}
	split := numbers(blockFile, 2|16, 5000, 6, 15000, 0x20)
	whole := numbers(blockFile, 2, 5000, 6, 15000, 0x20)
	small := fileHeader(blockFile, "Graphics/ifwi/bmg/fwdata/0-0.bin", false, 5000, 2)
	for name, b := range map[string][]byte{
		"no archive":             bytes.Replace(good, rarMark, []byte("Rar!\x1a\x07\x00\x00"), 1),
		"empty":                  {},
		"a header is damaged":    swap([]byte("fwdata/1-3.bin"), []byte("fwdata/1-3.bix")),
		"no end":                 append(bytes.Clone(good[:end]), make([]byte, 10000)...),
		"another volume follows": swap(sealed(numbers(blockEnd, 0, 0)), sealed(numbers(blockEnd, 0, 1))),
		"a file goes on in another volume": swap(small,
			sealed(append(split, small[4+1+len(whole):]...))),
		"encrypted":        swap(sealed(numbers(blockEnd, 0, 0)), sealed(numbers(blockCrypt, 0, 0))),
		"cut":              good[:len(good)/2],
		"cut in the end":   good[:end+3],
		"a damaged record": alter(func(i [][]byte) [][]byte { i[1][9] ^= 1; return i }),
		"a cut record":     alter(func(i [][]byte) [][]byte { i[3] = i[3][:9]; return i }),
		"a repeated item":  alter(func(i [][]byte) [][]byte { return append(i, i[0]) }),
		"a header that is not there": alter(func(i [][]byte) [][]byte {
			return append(i, sealed(append(numbers(0, 100, uint64(len(ghost))), ghost...)))
		}),
		"a header before the file": alter(func(i [][]byte) [][]byte {
			return append(i, sealed(append(numbers(0, 1<<40, uint64(len(ghost))), ghost...)))
		}),
	} {
		a := asked{b: b}
		if got, err := a.list(); got != nil || !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %d files, %v", name, len(got), err)
		}
	}
}

func TestListLimits(t *testing.T) {
	t.Parallel()
	b, _ := installer(intelLike(60), nil)
	a := asked{b: b}
	if got, err := a.list(); got != nil || !errors.Is(err, errCalls) || a.calls > maxCalls || a.read > maxRead {
		t.Errorf("many gaps: %d files, %v, %d calls, %d bytes", len(got), err, a.calls, a.read)
	}
	b, _ = installer(intelLike(3), nil)
	down := errors.New("down")
	for n := range int64(5) {
		a := asked{b: b}
		got, err := List(context.Background(), int64(len(b)), func(ctx context.Context, off, size int64) ([]byte, error) {
			if a.calls == n {
				return nil, down
			}
			return a.get(ctx, off, size)
		})
		if got != nil || !errors.Is(err, down) || errors.Is(err, ErrFormat) {
			t.Errorf("fails in call %d: %d files, %v", n, len(got), err)
		}
	}
	for _, extra := range []int{-1, 1} { // a proxy that does not respect the range
		got, err := List(context.Background(), int64(len(b)), func(_ context.Context, off, n int64) ([]byte, error) {
			return make([]byte, int(n)+extra), nil
		})
		if got != nil || err == nil {
			t.Errorf("%+d bytes: %v %v", extra, got, err)
		}
	}
}

// The checksums stop most of the damage, so here the headers are altered before they are
// sealed.
func TestListHostile(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	noise := func(b []byte) []byte {
		b = bytes.Clone(b)
		for range 1 + r.IntN(3) {
			b[r.IntN(len(b))] = byte(r.Uint32())
		}
		if r.IntN(4) == 0 {
			b = b[:r.IntN(len(b))]
		}
		return b
	}
	mainBody := numbers(blockMain, 1, 4, 0, 3, 1, 1, 50)
	fileBody := fileHeader(blockFile, "Graphics/ifwi/bmg/a.bin", false, 20, 7)[5:]
	quick := sealed(append(numbers(0, 30, 10), sealed(numbers(blockEnd, 0, 0))...))
	for range 20000 {
		parts := [][]byte{rarMark, sealed(noise(mainBody))}
		for range r.IntN(4) {
			parts = append(parts, sealed(noise(fileBody)), make([]byte, r.IntN(30)))
		}
		parts = append(parts, fileHeader(blockService, "QO", false, len(quick), 0), sealed(noise(quick[5:])), noise(quick), sealed(numbers(blockEnd, 0, 0)))
		a := asked{b: bytes.Join(parts, nil)}
		if _, err := a.list(); a.calls > maxCalls || a.read > maxRead {
			t.Fatalf("%d calls, %d bytes, %v", a.calls, a.read, err)
		}
	}
	good, want := installer([]packed{{"a", 40, false}, {"b", 50, true}, {"c", 0, true}}, nil)
	for i := range good {
		a := asked{b: good[:i]}
		a.list()
		bad := bytes.Clone(good)
		bad[i] ^= 0x81
		a = asked{b: bad}
		if got, err := a.list(); err == nil && !reflect.DeepEqual(got, want) {
			t.Errorf("byte %d: %v", i, got)
		}
	}
}
