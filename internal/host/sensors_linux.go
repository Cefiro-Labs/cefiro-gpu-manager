package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// perfEventAttr is struct perf_event_attr, version 0 (64 bytes).
type perfEventAttr struct {
	Type, Size                   uint32
	Config, Period               uint64
	SampleType, ReadFormat, Bits uint64
	Wakeup, BPType               uint32
	Config1                      uint64
}

const (
	formatGroup      = 1 << 3
	perfFlagCloexec  = 1 << 3
	drmIoctlXeQuery  = 0xc0286440 // DRM_IOWR(DRM_COMMAND_BASE + 0, struct drm_xe_device_query)
	queryMemRegions  = 1
	memRegionClassVR = 1
)

// PerfDelta implements Sensors.
func (r *Real) PerfDelta(ctx context.Context, pmu string, configs []uint64, window time.Duration) ([]uint64, error) {
	if len(configs) == 0 || strings.Contains(pmu, "/") {
		return nil, errors.New("invalid counter request")
	}
	b, err := os.ReadFile("/sys/bus/event_source/devices/" + pmu + "/type")
	if err != nil {
		return nil, err
	}
	typ, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 32)
	if err != nil {
		return nil, err
	}
	fds := make([]int, 0, len(configs))
	defer func() {
		for _, fd := range fds {
			syscall.Close(fd)
		}
	}()
	leader := -1
	for _, c := range configs {
		attr := perfEventAttr{Type: uint32(typ), Config: c, ReadFormat: formatGroup}
		attr.Size = uint32(unsafe.Sizeof(attr))
		fd, _, errno := syscall.Syscall6(syscall.SYS_PERF_EVENT_OPEN, uintptr(unsafe.Pointer(&attr)), ^uintptr(0), 0, uintptr(leader), perfFlagCloexec, 0)
		runtime.KeepAlive(&attr)
		if errno != 0 {
			return nil, fmt.Errorf("perf_event_open(%#x): %w", c, errno)
		}
		fds = append(fds, int(fd))
		if leader < 0 {
			leader = int(fd)
		}
	}
	read := func() ([]uint64, error) {
		buf := make([]byte, 8*(1+len(configs)))
		n, err := syscall.Read(leader, buf)
		if err != nil {
			return nil, err
		}
		if n != len(buf) {
			return nil, errors.New("short read of perf counters")
		}
		v := make([]uint64, len(configs))
		for i := range v {
			v[i] = binary.NativeEndian.Uint64(buf[8*(i+1):])
		}
		return v, nil
	}
	first, err := read()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(window):
	}
	second, err := read()
	if err != nil {
		return nil, err
	}
	for i := range second {
		second[i] -= first[i]
	}
	return second, nil
}

// deviceQuery is struct drm_xe_device_query.
type deviceQuery struct {
	Extensions  uint64
	Query, Size uint32
	Data        uint64
	Reserved    [2]uint64
}

// VRAMUse implements Sensors.
func (r *Real) VRAMUse(render string) (total, used int64, err error) {
	f, err := os.OpenFile(render, os.O_RDWR, 0)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	q := deviceQuery{Query: queryMemRegions}
	call := func() error {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), drmIoctlXeQuery, uintptr(unsafe.Pointer(&q)))
		if errno != 0 {
			return errno
		}
		return nil
	}
	if err := call(); err != nil {
		return 0, 0, err
	}
	if q.Size < 8 || q.Size > 1<<16 {
		return 0, 0, errors.New("unexpected answer from the driver")
	}
	buf := make([]byte, q.Size)
	q.Data = uint64(uintptr(unsafe.Pointer(&buf[0])))
	err = call()
	runtime.KeepAlive(buf)
	if err != nil {
		return 0, 0, err
	}
	// struct drm_xe_query_mem_regions: u32 count, u32 pad, then regions of
	// 88 bytes: u16 class, u16 instance, u32 min page, u64 total, u64 used, ...
	const head, size = 8, 88
	n := int(binary.NativeEndian.Uint32(buf))
	for i := range n {
		o := head + i*size
		if o+size > len(buf) {
			break
		}
		if binary.NativeEndian.Uint16(buf[o:]) == memRegionClassVR {
			total += int64(binary.NativeEndian.Uint64(buf[o+8:]))
			used += int64(binary.NativeEndian.Uint64(buf[o+16:]))
		}
	}
	return total, used, nil
}

// Pulse implements Sensors.
func (r *Real) Pulse(p string, hold time.Duration) error {
	f, err := os.Open(r.RealPath(p))
	if err != nil {
		return err
	}
	time.Sleep(min(hold, time.Second))
	return f.Close()
}
