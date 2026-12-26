// Package host is the only door to the machine being managed. Everything the
// app reads or changes (sysfs, /etc, commands) goes through Host, which is what
// makes the read-only mode, the simulator and the container mode possible.
//
// Paths are always written as the host sees them ("/etc/modprobe.d/x.conf"),
// whether the process runs natively or inside a container.
package host

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"
)

// ErrReadOnly is returned for every change while the app runs in read-only mode.
var ErrReadOnly = errors.New("read-only mode: the change was not made")

// Cmd describes a command. Commands never go through a shell.
type Cmd struct {
	Name string
	Args []string
	// OnHost runs the command inside the host's namespaces (its own binaries).
	// Otherwise the binary comes from the app's own image.
	OnHost bool
	// Safe marks commands that only read. Read-only mode refuses all others.
	Safe    bool
	Stdin   io.Reader
	Env     []string
	Timeout time.Duration
	// OnLine receives output as it is produced. "\r" also ends a line, so that
	// progress bars can be followed. Stdout and stderr may call it concurrently.
	// The real host retains at most 256 KiB of each line.
	OnLine func(line string)
	// MustFinish is for a command that is dangerous to interrupt, such as writing
	// firmware. It is never killed, not even when Timeout is over: Run then gives
	// up with ErrLeftRunning. Its output goes through a file, so that it does not
	// die of a broken pipe if this program does.
	MustFinish bool
	// OnLate is for a MustFinish command that has to be waited for whatever it takes:
	// when Timeout is over it is called, once, and Run goes on waiting.
	OnLate func()
}

// ErrLeftRunning means that a command that must not be killed is taking too long
// and goes on by itself.
var ErrLeftRunning = errors.New("the command is taking too long; it was left running, because stopping it is dangerous")

// String shows the command the way a person would type it.
func (c Cmd) String() string {
	parts := make([]string, 0, len(c.Args)+1)
	for _, a := range append([]string{c.Name}, c.Args...) {
		parts = append(parts, Quote(a))
	}
	return strings.Join(parts, " ")
}

// Quote makes s safe to paste in a POSIX shell.
func Quote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=,+@%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Result is the outcome of a command that did start.
type Result struct {
	Code       int
	Stdout     string
	Stderr     string
	Incomplete bool // a descendant kept the command's output open
	Truncated  bool // stdout exceeded the capture limit
}

// Host gives access to the managed machine.
type Host interface {
	ReadFile(p string) ([]byte, error)
	// WriteFile replaces a regular file atomically.
	WriteFile(p string, data []byte, perm fs.FileMode) error
	// WriteAttr writes to a kernel attribute (sysfs, debugfs) in one write.
	WriteAttr(p, value string) error
	Remove(p string) error
	MkdirAll(p string) error
	ReadDir(p string) ([]string, error)
	Readlink(p string) (string, error)
	Exists(p string) bool
	Run(ctx context.Context, c Cmd) (Result, error)
	// RealPath gives the path that this process (or a tool started from its own
	// image) must open to reach the host's p.
	RealPath(p string) string
	Info() Info
	Sensors
}

// Sensors are the readings that do not go through a plain file.
type Sensors interface {
	// PerfDelta opens the counters of a PMU ("xe_0000_03_00.0"), waits for the
	// window and returns how much each one advanced. They are closed at once: an
	// open xe counter keeps the GPU awake.
	PerfDelta(ctx context.Context, pmu string, configs []uint64, window time.Duration) ([]uint64, error)
	// VRAMUse asks the driver, through a render node, for total and used bytes.
	VRAMUse(render string) (total, used int64, err error)
}

// Info says how the app reaches the host.
type Info struct {
	Container bool   `json:"container"`
	ReadOnly  bool   `json:"readOnly"`
	Simulated bool   `json:"simulated"`
	Root      string `json:"root"`
	// Problem explains a deployment mistake (for example a missing pid: host).
	Problem string `json:"problem,omitempty"`
}

// BootID tells one start of the machine from another. It is "" when it cannot be read.
func BootID(h Host) string {
	s, _ := ReadString(h, "/proc/sys/kernel/random/boot_id")
	return s
}

// ReadString reads an attribute without its trailing newline.
func ReadString(h Host, p string) (string, error) {
	b, err := h.ReadFile(p)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// ReadInt reads a decimal or 0x-prefixed attribute.
func ReadInt(h Host, p string) (int64, error) {
	s, err := ReadString(h, p)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(s, 0, 64)
}

// ReadIntOr reads a number, or returns def when it is missing or malformed.
func ReadIntOr(h Host, p string, def int64) int64 {
	v, err := ReadInt(h, p)
	if err != nil {
		return def
	}
	return v
}

// LinkBase returns the last element of a symlink's target ("" when missing).
// It is how sysfs names the driver, the IOMMU group or the module of a device.
func LinkBase(h Host, p string) string {
	t, err := h.Readlink(p)
	if err != nil || t == "" {
		return ""
	}
	return path.Base(t)
}

// Glob is path.Match over one directory level: dir + pattern.
func Glob(h Host, dir, pattern string) []string {
	names, err := h.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, n := range names {
		if ok, _ := path.Match(pattern, n); ok {
			out = append(out, path.Join(dir, n))
		}
	}
	return out
}

// Output runs a read-only command and returns its trimmed stdout.
func Output(ctx context.Context, h Host, c Cmd) (string, error) {
	c.Safe = true
	r, err := h.Run(ctx, c)
	if err != nil {
		return "", err
	}
	if r.Code != 0 {
		return strings.TrimSpace(r.Stdout), errors.New(c.Name + ": exit status " + strconv.Itoa(r.Code) + ": " + strings.TrimSpace(r.Stderr))
	}
	if r.Incomplete || (r.Truncated && c.OnLine == nil) {
		return "", errors.New(c.Name + ": incomplete output")
	}
	return strings.TrimSpace(r.Stdout), nil
}

// HasCommand reports whether the host has a binary in its standard path.
func HasCommand(h Host, name string) bool {
	for _, d := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin", "/usr/local/sbin", "/usr/local/bin"} {
		if h.Exists(path.Join(d, name)) {
			return true
		}
	}
	return false
}
