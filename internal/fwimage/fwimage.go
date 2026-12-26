// Package fwimage reads the firmware images of Battlemage cards. It only looks at
// structure and declared contents: the signature is checked by the card itself.
package fwimage

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"

	"cefiro-gpu-manager/internal/model"
)

// MaxSize is the largest image igsc accepts.
const MaxSize = 8 << 20

// Info is what an image says about itself.
type Info struct {
	Component model.Component
	SHA256    string
	Size      int
	// Version as igsc and fwupd show it: "21.1182", "203.37", "23.1066".
	Version      string
	Major, Minor int
	Hotfix       int // OPROM only
	Build        int // OPROM only
	Date         string

	// Devices lists the boards the image is signed for. Empty for fwcode and
	// opromcode, which are common to a chip or to the family.
	Devices []Device
	ArbSVN  int
	VCN     int

	// HWSku is the chip mask of an fwcode image: 2 is G21, 8 is G31.
	HWSku int

	// FWDATA only.
	Format   int // 1 or 2
	VFs      int
	VFBarMiB int64
	TempMin  int
	TempMax  int
	PowerMin float64
	PowerMax float64
}

// Device is a PCI identity.
type Device struct{ Vendor, Device, SubVendor, SubDevice uint16 }

// String writes "8086:e212/8086:1114".
func (d Device) String() string {
	return fmt.Sprintf("%04x:%04x/%04x:%04x", d.Vendor, d.Device, d.SubVendor, d.SubDevice)
}

// Chip names the silicon an fwcode image is for.
func (i *Info) Chip() string {
	switch i.HWSku {
	case 2:
		return "G21"
	case 8:
		return "G31"
	}
	return ""
}

// Profile summarises an FWDATA image. It is nil for the other components.
func (i *Info) Profile() *model.Profile {
	if i.Component != model.FWData {
		return nil
	}
	return &model.Profile{
		SHA256: i.SHA256, Version: i.Version, VFs: i.VFs, VFBarMiB: i.VFBarMiB,
		TempMin: i.TempMin, TempMax: i.TempMax, PowerMinW: i.PowerMin, PowerMaxW: i.PowerMax,
		BuildDate: i.Date, Golden: i.VFs == 24, LimitsKnown: true, Exact: true,
	}
}

// buf is a slice whose reads never panic: the first one out of range sets err.
type buf struct {
	b   []byte
	err error
}

func (b *buf) at(o, n int) []byte {
	if b.err == nil && (o < 0 || n < 0 || o > len(b.b)-n) {
		b.err = fmt.Errorf("truncated or corrupt image (offset %#x)", o)
	}
	if b.err != nil {
		return make([]byte, max(0, min(n, 64)))
	}
	return b.b[o : o+n]
}
func (b *buf) u8(o int) int  { return int(b.at(o, 1)[0]) }
func (b *buf) u16(o int) int { return int(binary.LittleEndian.Uint16(b.at(o, 2))) }
func (b *buf) u32(o int) int { return int(binary.LittleEndian.Uint32(b.at(o, 4))) }
func (b *buf) str(o, n int) string {
	return strings.TrimRight(string(b.at(o, n)), "\x00")
}
func (b *buf) fail(format string, a ...any) {
	if b.err == nil {
		b.err = fmt.Errorf(format, a...)
	}
}

// ErrUnknown means the data is not a Battlemage firmware image.
var ErrUnknown = errors.New("not a Battlemage firmware image")

type part struct{ off, size int }

// Parse identifies an image and reads its properties.
func Parse(data []byte) (*Info, error) {
	if len(data) < 512 || len(data) > MaxSize {
		return nil, ErrUnknown
	}
	b := &buf{b: data}
	sum := sha256.Sum256(data)
	i := &Info{SHA256: hex.EncodeToString(sum[:]), Size: len(data)}
	switch {
	case bytes.HasPrefix(data, []byte("$FPT")):
		parts := b.fpt()
		if g, ok := parts["GDTA"]; ok {
			b.fwdata(i, parts, g)
		} else if _, ok := parts["FWIM"]; ok {
			b.fwcode(i, parts)
		} else {
			return nil, ErrUnknown
		}
	case data[0] == 0x55 && data[1] == 0xaa:
		b.oprom(i)
	default:
		return nil, ErrUnknown
	}
	if b.err != nil {
		return nil, b.err
	}
	return i, nil
}

func (b *buf) fpt() map[string]part {
	n := b.u32(4)
	if n < 1 || n > 56 || b.u8(8) != 0x21 || b.u8(9) != 0x10 || b.u8(10) != 32 {
		b.fail("unexpected partition table")
		return nil
	}
	head := append([]byte(nil), b.at(0, 32+32*n)...)
	want := binary.LittleEndian.Uint32(head[0x14:])
	clear(head[0x14:0x18])
	if crc32.ChecksumIEEE(head) != want {
		b.fail("the partition table is corrupt")
	}
	parts := map[string]part{}
	for k := range n {
		o := 32 + 32*k
		p := part{b.u32(o + 8), b.u32(o + 12)}
		b.at(p.off, p.size)
		parts[b.str(o, 4)] = p
	}
	return parts
}

type entry struct {
	name string
	part
}

func (b *buf) cpd(base, size int) []entry {
	if string(b.at(base, 4)) != "$CPD" {
		b.fail("no code partition directory")
		return nil
	}
	n, head := b.u32(base+4), b.u8(base+10)
	if n < 1 || n > 64 || head < 16 {
		b.fail("unexpected code partition directory")
		return nil
	}
	var out []entry
	for k := range n {
		o := base + head + 24*k
		e := entry{b.str(o, 12), part{base + b.u32(o+12)&0x1ffffff, b.u32(o + 16)}}
		if e.off+e.size > base+size {
			b.fail("an entry of the code partition is out of range")
		}
		out = append(out, e)
	}
	return out
}

// manifest reads the signed manifest: date, version and extensions.
func (b *buf) manifest(i *Info, o int) (version [4]int) {
	head, date, size := b.u32(o+4)*4, b.u32(o+0x14), b.u32(o+0x18)*4
	if string(b.at(o+0x1c, 4)) != "$MN2" || head < 128 || size < head || o < 0 || size > len(b.b)-o {
		b.fail("unexpected manifest")
		return
	}
	d := fmt.Sprintf("%08x", date)
	i.Date = d[:4] + "-" + d[4:6] + "-" + d[6:]
	for k := range version {
		version[k] = b.u16(o + 0x24 + 2*k)
	}
	for p := o + head; p+8 <= o+size && b.err == nil; {
		kind, n := b.u32(p), b.u32(p+4)
		if n < 8 || p+n > o+size {
			b.fail("unexpected manifest extension")
			return
		}
		if kind == 37 {
			if (n-8)%8 != 0 || (n-8)/8 > 65536-len(i.Devices) {
				b.fail("invalid device list")
				return
			}
			for q := p + 8; q+8 <= p+n; q += 8 {
				i.Devices = append(i.Devices, Device{uint16(b.u16(q)), uint16(b.u16(q + 2)), uint16(b.u16(q + 4)), uint16(b.u16(q + 6))})
			}
		}
		p += n
	}
	return version
}

const tuningSection = 0x10007400

func (b *buf) fwdata(i *Info, parts map[string]part, g part) {
	info, ok := parts["INFO"]
	if !ok {
		b.fail("the image has no version")
		return
	}
	i.Component = model.FWData
	i.Format = 1
	if b.u32(info.off) == 0x402 {
		i.Format = 2
	}
	i.Minor, i.Major, i.VCN = b.u32(info.off+4), b.u16(info.off+8), b.u16(info.off+10)
	i.ArbSVN = b.u32(info.off + 16)
	i.Version = fmt.Sprintf("%d.%d", i.Major, i.Minor)
	if c, ok := parts["CKSM"]; !ok || uint32(b.u32(c.off)) != crc32.ChecksumIEEE(b.at(g.off, g.size)) {
		b.fail("the image is corrupt: its checksum does not match")
		return
	}
	e := b.cpd(g.off, g.size)
	if len(e) < 2 {
		b.fail("the image has no payload")
		return
	}
	b.manifest(i, e[0].off)
	p := e[1]
	if magic := b.u32(p.off + 4); b.u32(p.off) != 1 || (magic != 0x956C4407 && magic != 0xB338FD9E) {
		b.fail("unknown payload format")
		return
	}
	n := b.u32(p.off + 8)
	if n > p.size-0x10 || crc32.ChecksumIEEE(b.at(p.off+0x10, n)) != uint32(b.u32(p.off+12)) {
		b.fail("the image is corrupt: its payload checksum does not match")
		return
	}
	count := b.u32(p.off + 0x10)
	if count > 4096 {
		b.fail("unexpected payload")
		return
	}
	for k := range count {
		o := p.off + 0x14 + 12*k
		if b.u32(o) != tuningSection {
			continue
		}
		off, size := b.u32(o+4), b.u32(o+8)
		if size < 0x566 || off+size > p.size {
			b.fail("unexpected configuration section")
			return
		}
		s := p.off + off
		if log := b.u8(s + 0x562); log < 30 {
			i.VFBarMiB = 1 << log
		}
		i.VFs = b.u8(s + 0x563)
		i.TempMax, i.TempMin = b.u8(s+0x38c), b.u8(s+0x38d)
		i.PowerMax, i.PowerMin = float64(b.u16(s+0x398))/8, float64(b.u16(s+0x39a))/8
		return
	}
	b.fail("the image has no configuration section")
}

func (b *buf) fwcode(i *Info, parts map[string]part) {
	info, ok := parts["INFO"]
	sku, ok2 := parts["IMGI"]
	if !ok || !ok2 {
		b.fail("the image has no version")
		return
	}
	if project := b.str(info.off+4, 4); project != "BMG_" {
		b.fail("the image is for another family of cards (%q)", project)
		return
	}
	i.Component = model.FWCode
	i.Major, i.Minor = b.u16(info.off+8), b.u16(info.off+10)
	i.Version = fmt.Sprintf("%d.%d", i.Major, i.Minor)
	i.ArbSVN, i.VCN = b.u32(info.off+24), b.u32(info.off+32)
	i.HWSku = b.u32(sku.off + 4)
}

func (b *buf) oprom(i *Info) {
	pcir, dir := b.u16(0x18), b.u16(0x1a)
	if string(b.at(pcir, 4)) != "PCIR" {
		b.fail("unexpected option ROM")
		return
	}
	size := b.u16(pcir+0x10) * 512
	switch b.u8(pcir + 0x14) {
	case 0xf0:
		i.Component = model.OpromData
	case 0xf1:
		i.Component = model.OpromCode
	default:
		b.fail("unexpected option ROM type")
		return
	}
	if dir == 0 {
		b.fail("the option ROM is not signed")
		return
	}
	b.at(0, size)
	// The directory's last entry may run past the declared ROM length.
	e := b.cpd(dir, len(b.b)-dir)
	if b.err != nil {
		return
	}
	v := b.manifest(i, e[0].off)
	i.Major, i.Minor, i.Hotfix, i.Build = v[0], v[1], v[2], v[3]
	i.Version = fmt.Sprintf("%d.%d", v[0], v[1])
}
