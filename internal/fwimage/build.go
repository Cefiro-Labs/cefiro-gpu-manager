package fwimage

import (
	"encoding/binary"
	"hash/crc32"
	"strings"

	"cefiro-gpu-manager/internal/model"
)

// Build makes an image with the structure of a real one and the given
// properties. It is unsigned, so no card would take it: the simulator and the
// tests use it because Intel's firmware may not be redistributed.
func Build(i Info) []byte {
	switch i.Component {
	case model.FWCode:
		return buildFWCode(i)
	case model.FWData:
		return buildFWData(i)
	default:
		return buildOprom(i)
	}
}

func p16(b []byte, o, v int) { binary.LittleEndian.PutUint16(b[o:], uint16(v)) }
func p32(b []byte, o, v int) { binary.LittleEndian.PutUint32(b[o:], uint32(v)) }

func putFPT(b []byte, names []string, parts []part) {
	copy(b, "$FPT")
	p32(b, 4, len(names))
	b[8], b[9], b[10] = 0x21, 0x10, 32
	for k, n := range names {
		o := 32 + 32*k
		copy(b[o:], n)
		p32(b, o+8, parts[k].off)
		p32(b, o+12, parts[k].size)
	}
	binary.LittleEndian.PutUint32(b[0x14:], crc32.ChecksumIEEE(b[:32+32*len(names)]))
}

func putCPD(b []byte, base int, name string, names []string, parts []part) {
	copy(b[base:], "$CPD")
	p32(b, base+4, len(names))
	b[base+10] = 20
	copy(b[base+12:], name)
	for k, n := range names {
		o := base + 20 + 24*k
		copy(b[o:o+12], n)
		p32(b, o+12, parts[k].off)
		p32(b, o+16, parts[k].size)
	}
}

const manifestHead = 128 + 384 + 4 + 384

func manifestSize(i Info) int { return manifestHead + 8 + 8*max(1, len(i.Devices)) }

func putManifest(b []byte, o int, i Info, v [4]int) {
	p32(b, o+4, manifestHead/4)
	date := 0
	for _, c := range strings.ReplaceAll(i.Date, "-", "") {
		date = date<<4 | int(c-'0')
	}
	p32(b, o+0x14, date)
	p32(b, o+0x18, manifestSize(i)/4)
	copy(b[o+0x1c:], "$MN2")
	for k, x := range v {
		p16(b, o+0x24+2*k, x)
	}
	p := o + manifestHead
	kind := 37
	if len(i.Devices) == 0 {
		kind = 50
	}
	p32(b, p, kind)
	p32(b, p+4, 8+8*max(1, len(i.Devices)))
	for k, d := range i.Devices {
		q := p + 8 + 8*k
		p16(b, q, int(d.Vendor))
		p16(b, q+2, int(d.Device))
		p16(b, q+4, int(d.SubVendor))
		p16(b, q+6, int(d.SubDevice))
	}
}

func buildFWData(i Info) []byte {
	b := make([]byte, 258048)
	const gdta, payload, sect = 0x1000, 0x1000, 0x400
	format := 0x402
	if i.Format == 1 {
		format = 0x401
	}
	p32(b, 0x80, format)
	p32(b, 0x84, i.Minor)
	p16(b, 0x88, i.Major)
	p16(b, 0x8a, i.VCN)
	p32(b, 0x90, i.ArbSVN)
	size := len(b) - gdta
	putCPD(b, gdta, "GDTA", []string{"GDTA.man", "GDTA"}, []part{{0x100, manifestSize(i)}, {payload, size - payload}})
	putManifest(b, gdta+0x100, i, [4]int{i.Major, i.Minor})
	p := gdta + payload
	p32(b, p, 1)
	p32(b, p+4, 0x956C4407)
	p32(b, p+8, 0x2000)
	p32(b, p+0x10, 1)
	p32(b, p+0x14, tuningSection)
	p32(b, p+0x18, sect)
	p32(b, p+0x1c, 0x584)
	s := p + sect
	for m := i.VFBarMiB; m > 1; m >>= 1 {
		b[s+0x562]++
	}
	b[s+0x563] = byte(i.VFs)
	b[s+0x38c], b[s+0x38d] = byte(i.TempMax), byte(i.TempMin)
	p16(b, s+0x398, int(i.PowerMax*8))
	p16(b, s+0x39a, int(i.PowerMin*8))
	binary.LittleEndian.PutUint32(b[p+12:], crc32.ChecksumIEEE(b[p+0x10:p+0x10+0x2000]))
	binary.LittleEndian.PutUint32(b[0xa4:], crc32.ChecksumIEEE(b[gdta:]))
	putFPT(b, []string{"INFO", "CKSM", "GDTA"}, []part{{0x80, 32}, {0xa4, 4}, {gdta, size}})
	return b
}

func buildFWCode(i Info) []byte {
	b := make([]byte, 0x4000)
	p32(b, 0x100, 1)
	copy(b[0x104:], "BMG_")
	p16(b, 0x108, i.Major)
	p16(b, 0x10a, i.Minor)
	p32(b, 0x118, i.ArbSVN)
	p32(b, 0x11c, 1)
	p32(b, 0x120, i.VCN)
	p32(b, 0x180, 1)
	p32(b, 0x184, i.HWSku)
	putFPT(b, []string{"INFO", "IMGI", "FWIM"}, []part{{0x100, 64}, {0x180, 32}, {0x1000, 0x3000}})
	return b
}

func buildOprom(i Info) []byte {
	b := make([]byte, 65536)
	b[0], b[1] = 0x55, 0xaa
	p16(b, 0x18, 0x40)
	p16(b, 0x1a, 0x100)
	copy(b[0x40:], "PCIR")
	p16(b, 0x50, len(b)/512)
	b[0x54], b[0x55] = 0xf0, 0x80
	if i.Component == model.OpromCode {
		b[0x54] = 0xf1
	}
	putCPD(b, 0x100, "OROM", []string{"OROM.man"}, []part{{0x100, manifestSize(i)}})
	putManifest(b, 0x200, i, [4]int{i.Major, i.Minor, i.Hotfix, i.Build})
	return b
}
