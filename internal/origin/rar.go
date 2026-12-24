package origin

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"unicode/utf8"

	"cefiro-gpu-manager/internal/i18n"
)

// Range reads n bytes of a remote file from an offset. It fails unless it gets exactly them.
type Range func(ctx context.Context, off, n int64) ([]byte, error)

// Entry is a file inside an installer.
type Entry struct {
	Name  string // with slashes, as the installer has it: not a path to write to
	Size  int64  // unpacked
	CRC32 uint32 // 0 when the installer does not say it
}

// What List may ask for. Intel's server blocks for a while whoever insists.
const (
	maxCalls = 40
	maxRead  = 8 << 20
	maxQuick = 1 << 20   // of the quick-open record, 30 KB in Intel's
	readHead = 1 << 20   // the program that unpacks goes first: 590 KB in Intel's
	readGap  = 64 << 10  // small files come in runs, so this reads many headers at once
	minBlock = 4 + 1 + 2 // a checksum, a size, a type and flags
)

// The types of header in a RAR5 archive.
const (
	blockMain = iota + 1
	blockFile
	blockService
	blockCrypt
	blockEnd
)

var rarMark = []byte("Rar!\x1a\x07\x01\x00")

var errCalls = i18n.Err(
	"No se puede ver qué trae este instalador sin descargarlo entero.",
	"What this installer has inside cannot be seen without downloading all of it.")

// List reads the names of the files in a self-extracting RAR5 installer, without
// downloading it.
//
// The headers form a chain in which each one says where the next begins. List follows it
// from the first to the one that ends the archive, and gives an error if any of them
// cannot be read, so no file is missing from the list it returns. What the list leaves
// out are the folders and the records of RAR itself. It fails when it would take more
// than 40 calls of get or 8 MB, which happens with some old installers, and gives
// ErrFormat when it is not such a file or something in it does not add up. An error of get
// comes back wrapped.
//
// The names and checksums are what the server says: only the signature over the whole
// file proves them.
func List(ctx context.Context, size int64, get Range) ([]Entry, error) {
	r := &remote{size: size, get: get}
	head, err := r.bytes(ctx, 0, min(size, readHead))
	if err != nil {
		return nil, err
	}
	at := bytes.Index(head, rarMark)
	if at < 0 {
		return nil, fmt.Errorf("%w: there is no RAR5 archive in it", ErrFormat)
	}
	start := int64(at + len(rarMark))
	first, err := r.block(ctx, start)
	if err != nil {
		return nil, err
	}
	// An archive in several volumes would go on in a file that is not there.
	if first.kind != blockMain || first.fields.number()&1 != 0 {
		return nil, fmt.Errorf("%w: the archive does not start as expected", ErrFormat)
	}
	known, err := r.quickOpen(ctx, start, first)
	if err != nil {
		return nil, err
	}
	return r.walk(ctx, start+first.size+first.data, known)
}

// walk goes from header to header until the end of the archive.
func (r *remote) walk(ctx context.Context, pos int64, known map[int64]*block) ([]Entry, error) {
	var list []Entry
	for {
		b := known[pos]
		if b == nil {
			var err error
			if b, err = r.block(ctx, pos); err != nil {
				return nil, err
			}
		}
		delete(known, pos)
		switch b.kind {
		case blockFile:
			f, err := b.file()
			if err != nil {
				return nil, err
			}
			if !f.folder {
				list = append(list, f.Entry)
			}
		case blockService: // a comment, the quick-open record
		case blockEnd:
			// A header off the path means that one of the two accounts is wrong.
			if len(known) > 0 || b.fields.number()&1 != 0 {
				return nil, fmt.Errorf("%w: the archive ends before it should", ErrFormat)
			}
			return list, nil
		default:
			return nil, fmt.Errorf("%w: header of type %d", ErrFormat, b.kind)
		}
		pos += b.size + b.data
	}
}

// remote is a file read in pieces, which are kept because later headers may be in them.
type remote struct {
	size   int64
	get    Range
	pieces []piece
	read   int64
}

type piece struct {
	off int64
	b   []byte
}

func (r *remote) bytes(ctx context.Context, off, n int64) ([]byte, error) {
	if off < 0 || n <= 0 || n > r.size-off {
		return nil, fmt.Errorf("%w: it points outside of the file", ErrFormat)
	}
	for _, p := range r.pieces {
		if at := off - p.off; at >= 0 && at+n <= int64(len(p.b)) {
			return p.b[at : at+n], nil
		}
	}
	all := min(max(n, readGap), r.size-off)
	if r.read += all; len(r.pieces) == maxCalls || r.read > maxRead {
		return nil, errCalls
	}
	b, err := exactly(ctx, r.get, off, all)
	if err != nil {
		return nil, err
	}
	r.pieces = append(r.pieces, piece{off, b})
	return b[:n], nil
}

// exactly does not trust get to keep its word, because the offsets that follow do.
func exactly(ctx context.Context, get Range, off, n int64) ([]byte, error) {
	b, err := get(ctx, off, n)
	if err != nil {
		return nil, fmt.Errorf("reading %d bytes at %d: %w", n, off, err)
	}
	if int64(len(b)) != n {
		return nil, fmt.Errorf("reading %d bytes at %d: there are %d", n, off, len(b))
	}
	return b, nil
}

// block is a header of the archive.
type block struct {
	kind, flags uint64
	size, data  int64  // of the header, and of what follows it
	fields      cursor // those of its type
	extra       cursor
}

func (r *remote) block(ctx context.Context, off int64) (*block, error) {
	b, err := r.bytes(ctx, off, minBlock)
	if err != nil {
		return nil, err
	}
	c := cursor{b: b[4:]}
	n := c.number() // in three bytes at most, so 2 MB
	if c.bad {
		return nil, errHeader
	}
	if b, err = r.bytes(ctx, off, minBlock-int64(len(c.b))+int64(n)); err != nil {
		return nil, err
	}
	return parseBlock(b)
}

var errHeader = fmt.Errorf("%w: a header of the archive is damaged", ErrFormat)

// parseBlock reads the header that takes up all of b.
func parseBlock(b []byte) (*block, error) {
	c := cursor{b: b}
	sum, n := c.u32(), c.number()
	if c.bad || n != uint64(len(c.b)) || crc32.ChecksumIEEE(b[4:]) != sum {
		return nil, errHeader
	}
	h := &block{size: int64(len(b)), kind: c.number(), flags: c.number()}
	var extra, data uint64
	if h.flags&1 != 0 {
		extra = c.number()
	}
	if h.flags&2 != 0 {
		data = c.number()
	}
	// Half of the range, so that adding it to an offset cannot overflow.
	if c.bad || extra > uint64(len(c.b)) || data > math.MaxInt64/2 {
		return nil, errHeader
	}
	h.data = int64(data)
	h.fields.b, h.extra.b = c.b[:uint64(len(c.b))-extra], c.b[uint64(len(c.b))-extra:]
	return h, nil
}

// file is what the header of a file or of a service record says.
type file struct {
	Entry
	folder, stored bool
}

func (b *block) file() (f file, err error) {
	c := b.fields
	flags, size := c.number(), c.number()
	c.number() // attributes
	if flags&2 != 0 {
		c.u32() // date
	}
	if flags&4 != 0 {
		f.CRC32 = c.u32()
	}
	method := c.number()
	c.number() // system
	name := c.next(c.number())
	const splitBefore, splitAfter, unknownSize = 8, 16, 8
	if c.bad || len(name) == 0 || !utf8.Valid(name) || size > math.MaxInt64 ||
		flags&unknownSize != 0 || b.flags&(splitBefore|splitAfter) != 0 {
		return f, errHeader
	}
	f.Name, f.Size = string(name), int64(size)
	f.folder, f.stored = flags&1 != 0, method>>7&7 == 0
	return f, nil
}

// quickOpen reads the record in which RAR repeats the headers of the larger files. They
// are what saves asking for each one: the small ones are read in the gaps between them.
// It gives none, and no error, when the archive does not have that record.
func (r *remote) quickOpen(ctx context.Context, start int64, first *block) (map[int64]*block, error) {
	dist, err := first.locator()
	if dist == 0 || err != nil {
		return nil, err
	}
	pos := start + dist
	b, err := r.block(ctx, pos)
	if err != nil {
		return nil, err
	}
	f, err := b.file()
	if err != nil || b.kind != blockService || f.Name != "QO" || !f.stored || b.data > maxQuick {
		return nil, fmt.Errorf("%w: the quick-open record is not where the archive says", ErrFormat)
	}
	known := map[int64]*block{pos: b}
	if b.data == 0 {
		return known, nil
	}
	list, err := r.bytes(ctx, pos+b.size, b.data)
	if err != nil {
		return nil, err
	}
	// Each one has {checksum, size, flags, how far back it is, its size, the header}.
	for c := (cursor{b: list}); len(c.b) > 0; {
		sum, rest := c.u32(), c.b
		item := cursor{b: c.next(c.number())}
		item.number() // flags
		back := item.number()
		copied := item.next(item.number())
		if c.bad || item.bad || crc32.ChecksumIEEE(rest[:len(rest)-len(c.b)]) != sum || back > uint64(pos) {
			return nil, errHeader
		}
		h, err := parseBlock(copied)
		if err != nil {
			return nil, err
		}
		at := pos - int64(back)
		if known[at] != nil {
			return nil, errHeader
		}
		known[at] = h
	}
	return known, nil
}

// locator is how far from the main header the quick-open record is, 0 without one.
func (b *block) locator() (int64, error) {
	for c := b.extra; len(c.b) > 0; {
		item := cursor{b: c.next(c.number())}
		if c.bad {
			return 0, errHeader
		}
		if item.number() == 1 && item.number()&1 != 0 {
			dist := item.number()
			if item.bad || dist > math.MaxInt64/2 {
				return 0, errHeader
			}
			return int64(dist), nil
		}
	}
	return 0, nil
}

// cursor reads the fields of a header one after another. When they run out it gives
// zeros, and bad tells.
type cursor struct {
	b   []byte
	bad bool
}

func (c *cursor) next(n uint64) []byte {
	if n > uint64(len(c.b)) {
		c.b, c.bad = nil, true
		return nil
	}
	b := c.b[:n]
	c.b = c.b[n:]
	return b
}

func (c *cursor) u32() uint32 {
	b := c.next(4)
	if b == nil {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

// number has seven bits in each byte, the lowest first.
func (c *cursor) number() uint64 {
	v, n := binary.Uvarint(c.b)
	if n <= 0 {
		c.b, c.bad = nil, true
		return 0
	}
	c.b = c.b[n:]
	return v
}
