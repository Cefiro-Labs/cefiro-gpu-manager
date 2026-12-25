package telemetry

import (
	"encoding/binary"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// layout says where things are in a PMT block. They are the ones Intel's own
// library uses; an unknown GUID gives nothing, because fields do move.
type layout struct {
	punit bool
	// lowFirst: 64-bit counters have the low word at the lower address. The older
	// revision has it the other way round, and shifted for PCIe.
	lowFirst bool
	// regulators: the block has the temperatures of the voltage regulators.
	regulators bool
}

var layouts = map[uint64]layout{
	0x1e2f8200: {punit: true}, 0x1e2f8201: {punit: true}, 0x1e2f8202: {punit: true}, // G21
	0x1e2f8300: {punit: true}, 0x1e2f8301: {punit: true}, 0x1e2f8302: {punit: true}, // G31
	0x5e2f8210: {}, 0x5e2f8211: {lowFirst: true, regulators: true}, // G21
	0x5e2f8310: {}, 0x5e2f8311: {lowFirst: true, regulators: true}, // G31
}

// noEnergy are the first revisions of the power controller's block. The energy
// that hwmon offers comes from a place where these keep something else.
var noEnergy = map[uint64]bool{0x1e2f8200: true, 0x1e2f8300: true}

// telem is what the blocks of a card say. nil: not available.
type telem struct {
	card, pkg, vram *float64 // W, right now
	mhz             *float64 // memory clock
	gbps            *float64 // memory traffic
	rx, tx          *float64 // PCIe, MB/s
	temps           []model.Temp
	badEnergy       bool
}

// block reads little-endian words; ok turns false at the first one out of range.
type block struct {
	b  []byte
	ok bool
}

func (b *block) u32(o int) uint64 {
	if o+4 > len(b.b) {
		b.ok = false
		return 0
	}
	return uint64(binary.LittleEndian.Uint32(b.b[o:]))
}

func (b *block) u64(low, high int) uint64 { return b.u32(high)<<32 | b.u32(low) }

// readPMT decodes the telemetry blocks that hang from the card. It does not wake
// a suspended card, but it is an access like any other.
func (r *reader) readPMT(now time.Time) telem {
	var t telem
	for _, p := range host.Glob(r.h, "/sys/class/intel_pmt", "telem*") {
		// The processor has blocks of its own: the link tells whose this one is.
		if l, err := r.h.Readlink(p); err != nil || !strings.Contains(l, "/"+r.bdf+"/") {
			continue
		}
		s, _ := host.ReadString(r.h, p+"/guid")
		guid, err := strconv.ParseUint(s, 0, 32)
		if err != nil {
			continue
		}
		t.badEnergy = t.badEnergy || noEnergy[guid]
		l, known := layouts[guid]
		if !known {
			continue
		}
		data, err := r.h.ReadFile(p + "/telem")
		if err != nil || len(data) == 0 {
			continue
		}
		if l.punit {
			t.punit(&block{data, true})
		} else {
			r.oobmsm(&t, l, &block{data, true}, now)
		}
	}
	return t
}

func (t *telem) punit(b *block) {
	mhz := b.u32(56) & 0xffff
	power := b.u64(128, 132)
	if !b.ok {
		return
	}
	if mhz > 0 {
		t.mhz = ptr(float64(mhz))
	}
	eighths := func(shift int) *float64 { // U13.3 W
		if v := power >> shift & 0xffff; v > 0 && v < 1000*8 {
			return ptr(round1(float64(v) / 8))
		}
		return nil
	}
	t.pkg, t.vram, t.card = eighths(0), eighths(16), eighths(32)
}

func (r *reader) oobmsm(t *telem, l layout, b *block, now time.Time) {
	temp := func(key string, o int, mask uint64) {
		if v := b.u32(o) & mask; b.ok && v > 0 && v < 150 {
			t.temps = append(t.temps, model.Temp{Key: key, C: float64(v)})
		}
	}
	temp("pkg", 164, 0xffffffff)
	temp("vram", 168, 0xff)
	if l.regulators {
		for i, k := range []string{"vr_gt", "vr_adm", "vr_ddr", "vr_sa"} {
			temp(k, 244+4*i, 0xffffffff)
		}
	}

	rxHigh, txHigh := 276, 284
	if l.lowFirst {
		rxHigh, txHigh = 284, 292
	}
	rx, tx := b.u64(280, rxHigh), b.u64(288, txHigh)
	if !b.ok {
		return
	}
	mega := func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		return ptr(round1(*v / 1e6))
	}
	t.rx, t.tx = mega(r.rate("pcie.rx", float64(rx), now)), mega(r.rate("pcie.tx", float64(tx), now))

	// Each memory chip counts requests per channel and kind; odd kinds move 64
	// bytes and even ones 32.
	chips := b.u32(3688) & 0xff
	var bytes float64
	for d := range 8 {
		if chips&(1<<d) == 0 {
			continue
		}
		for i := range 20 {
			ch, kind := i/10, i%10
			low := 376 + 160*d + 80*ch + 8*kind
			high := low + 4
			if !l.lowFirst {
				low, high = high, low
			}
			bytes += float64(b.u64(low, high)) * float64(32*(1+kind%2))
		}
	}
	if b.ok && chips != 0 {
		if v := r.rate("vram.bytes", bytes, now); v != nil {
			t.gbps = ptr(round1(*v / 1e9))
		}
	}
}
