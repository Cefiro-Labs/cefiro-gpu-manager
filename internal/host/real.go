package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const hostPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// Real is the actual machine, reached natively or from a privileged container.
type Real struct {
	info    Info
	stuckMu sync.Mutex
	stuck   map[string]struct{}
}

// NewReal detects how to reach the host. root overrides the detection.
func NewReal(root string) *Real {
	info := Info{Root: root}
	if root == "" {
		self, err1 := os.Readlink("/proc/self/ns/mnt")
		init, err2 := os.Readlink("/proc/1/ns/mnt")
		switch {
		case err1 == nil && err2 == nil && self != init:
			info.Container, info.Root = true, "/proc/1/root"
			if _, err := os.Stat("/proc/1/root/.dockerenv"); err == nil {
				info.Problem = "pid-host"
			} else if _, err := os.Stat("/proc/1/root/etc"); err != nil {
				info.Problem = "privileged"
			}
			if b, err := os.ReadFile("/proc/self/uid_map"); err == nil && !wholeMap(string(b)) {
				info.Problem = "rootless"
			}
		case inContainer():
			// Process 1 shares our mount namespace: the container has no pid: host.
			info.Container, info.Problem = true, "pid-host"
		}
	} else {
		info.Container = true
	}
	return &Real{info: info, stuck: map[string]struct{}{}}
}

// wholeMap reports whether root here is root on the host. It is not in rootless
// Docker or Podman, nor with userns-remap.
func wholeMap(uidMap string) bool {
	return strings.Join(strings.Fields(uidMap), " ") == "0 0 4294967295"
}

func inContainer() bool {
	for _, f := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

// Info implements Host.
func (r *Real) Info() Info { return r.info }

// kernelPath reports paths that belong to the running kernel. They are the same
// inside a privileged container, so they are opened directly.
func kernelPath(p string) bool {
	for _, d := range []string{"/sys", "/proc", "/dev"} {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// hostSubmount reports sysfs submounts that live on the host and are not visible
// through the container's own /sys mount.
func hostSubmount(p string) bool {
	for _, d := range []string{"/sys/kernel/security", "/sys/firmware/efi/efivars"} {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// hostRelative turns a resolved path back into a host-relative path.
func (r *Real) hostRelative(dst string) string {
	if r.info.Root != "" {
		if rest, ok := strings.CutPrefix(dst, r.info.Root); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			return path.Clean("/" + rest)
		}
	}
	return path.Clean("/" + dst)
}

// RealPath implements Host. Symlinks are resolved inside the host's root: an
// absolute link followed through /proc/1/root would otherwise land in the
// container's own filesystem.
func (r *Real) RealPath(p string) string {
	p = path.Clean("/" + p)
	if r.info.Root == "" {
		return p
	}
	if p == r.info.Root || strings.HasPrefix(p, r.info.Root+"/") {
		return p
	}
	if kernelPath(p) && !(r.info.Container && hostSubmount(p)) {
		return p
	}
	done, rest := "/", strings.Split(strings.Trim(p, "/"), "/")
	for hops := 0; len(rest) > 0; {
		next := path.Join(done, rest[0])
		rest = rest[1:]
		target, err := os.Readlink(r.info.Root + next)
		if err != nil {
			done = next
			continue
		}
		if hops++; hops > 40 {
			return r.info.Root + p
		}
		if !path.IsAbs(target) {
			target = path.Join(done, target)
		}
		rest = append(strings.Split(strings.Trim(path.Clean(target), "/"), "/"), rest...)
		done = "/"
	}
	return r.info.Root + done
}

// ErrStuck means that the kernel did not answer in time. The access cannot be
// cancelled: it stays blocked in the kernel until whatever holds the device lets
// go, and usually only a reboot clears it.
var ErrStuck = errors.New("the kernel is not answering (the device may be held by a VM); a reboot may be needed")

const (
	readDeadline  = 5 * time.Second
	writeDeadline = 60 * time.Second // enabling 24 VFs takes a while
)

func (r *Real) isStuck(key string) bool {
	r.stuckMu.Lock()
	defer r.stuckMu.Unlock()
	_, ok := r.stuck[key]
	return ok
}

func (r *Real) markStuck(key string) {
	r.stuckMu.Lock()
	if r.stuck == nil {
		r.stuck = map[string]struct{}{}
	}
	r.stuck[key] = struct{}{}
	r.stuckMu.Unlock()
}

func (r *Real) clearStuck(key string) {
	r.stuckMu.Lock()
	delete(r.stuck, key)
	r.stuckMu.Unlock()
}

// deadline runs f, and stops waiting for it when the time is over.
func deadline[T any](d time.Duration, f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() { v, err := f(); ch <- result{v, err} }()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-t.C:
		var zero T
		return zero, ErrStuck
	}
}

// guarded runs f with a deadline and remembers paths that timed out so further
// callers return ErrStuck immediately without piling up blocked goroutines.
func guarded[T any](r *Real, key string, d time.Duration, f func() (T, error)) (T, error) {
	if r.isStuck(key) {
		var zero T
		return zero, ErrStuck
	}
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	var mu sync.Mutex
	timedOut := false
	go func() {
		v, err := f()
		mu.Lock()
		if timedOut {
			r.clearStuck(key)
		} else {
			ch <- result{v, err}
		}
		mu.Unlock()
	}()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case res := <-ch:
		return res.v, res.err
	case <-t.C:
		mu.Lock()
		select {
		case res := <-ch:
			mu.Unlock()
			return res.v, res.err
		default:
			timedOut = true
			r.markStuck(key)
			mu.Unlock()
			var zero T
			return zero, ErrStuck
		}
	}
}

// ReadFile implements Host.
func (r *Real) ReadFile(p string) ([]byte, error) {
	real := r.RealPath(p)
	if !strings.HasPrefix(r.hostRelative(real), "/sys/") {
		return os.ReadFile(real)
	}
	return guarded(r, real, readDeadline, func() ([]byte, error) { return os.ReadFile(real) })
}

// Exists implements Host.
func (r *Real) Exists(p string) bool { _, err := os.Stat(r.RealPath(p)); return err == nil }

// Readlink implements Host. The link itself is not followed.
func (r *Real) Readlink(p string) (string, error) {
	return os.Readlink(path.Join(r.RealPath(path.Dir(p)), path.Base(p)))
}

// ReadDir implements Host.
func (r *Real) ReadDir(p string) ([]string, error) {
	es, err := os.ReadDir(r.RealPath(p))
	if err != nil {
		return nil, err
	}
	names := make([]string, len(es))
	for i, e := range es {
		names[i] = e.Name()
	}
	return names, nil
}

// MkdirAll implements Host.
func (r *Real) MkdirAll(p string) error { return os.MkdirAll(r.RealPath(p), 0o755) }

const msdosSuperMagic = 0x4d44

func isFAT(dir string) bool {
	var st syscall.Statfs_t
	return syscall.Statfs(dir, &st) == nil && st.Type == msdosSuperMagic
}

// Remove implements Host. A missing file is not an error. Only the parent
// directory is resolved so symlinks themselves are removed, not their target.
func (r *Real) Remove(p string) error {
	clean := path.Clean("/" + p)
	if kernelPath(clean) {
		return fmt.Errorf("refusing to remove %s", p)
	}
	dir := r.RealPath(path.Dir(clean))
	if kernelPath(r.hostRelative(dir)) {
		return fmt.Errorf("refusing to remove %s", p)
	}
	err := os.Remove(path.Join(dir, path.Base(clean)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// WriteFile implements Host: write aside, sync, rename.
func (r *Real) WriteFile(p string, data []byte, perm fs.FileMode) error {
	clean := path.Clean("/" + p)
	if kernelPath(clean) {
		return fmt.Errorf("refusing to replace %s", p)
	}
	dst := r.RealPath(clean)
	// Rename would replace the link itself. Follow existing native targets
	// and reject dangling links, cycles and aliases for kernel files.
	if r.info.Root == "" {
		// Check the nearest existing ancestor even for a brand new file.
		base := dst
		for {
			_, err := os.Lstat(base)
			if err == nil {
				target, err := filepath.EvalSymlinks(base)
				if err != nil {
					return err
				}
				dst = filepath.Join(target, strings.TrimPrefix(dst, base))
				break
			}
			if !errors.Is(err, fs.ErrNotExist) || base == filepath.Dir(base) {
				return err
			}
			base = filepath.Dir(base)
		}
	}
	if kernelPath(r.hostRelative(dst)) {
		return fmt.Errorf("refusing to replace %s", p)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".cefiro-gpu-manager-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	chmodErr := tmp.Chmod(perm)
	if chmodErr != nil && (errors.Is(chmodErr, syscall.EPERM) || errors.Is(chmodErr, syscall.ENOTSUP)) && isFAT(filepath.Dir(dst)) {
		chmodErr = nil
	}
	err = errors.Join(err, chmodErr, tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// WriteAttr implements Host. The value goes in a single write(2), as sysfs
// expects, and the file is never created.
func (r *Real) WriteAttr(p, value string) error {
	real := r.RealPath(p)
	do := func() (struct{}, error) {
		f, err := os.OpenFile(real, os.O_WRONLY, 0)
		if err != nil {
			return struct{}{}, err
		}
		_, err = f.WriteString(value)
		return struct{}{}, errors.Join(err, f.Close())
	}
	var err error
	if strings.HasPrefix(r.hostRelative(real), "/sys/") {
		_, err = guarded(r, real, writeDeadline, do)
	} else {
		_, err = deadline(writeDeadline, do)
	}
	return err
}

// Run implements Host.
func (r *Real) Run(ctx context.Context, c Cmd) (Result, error) {
	if c.Timeout == 0 {
		c.Timeout = 2 * time.Minute
	}
	if c.MustFinish {
		ctx = context.WithoutCancel(ctx)
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	name, args := c.Name, c.Args
	if c.OnHost && r.info.Container {
		if r.info.Problem != "" {
			return Result{}, fmt.Errorf("cannot run %s on the host: the container lacks access (%s)", c.Name, r.info.Problem)
		}
		name = "nsenter"
		args = append([]string{"-t", "1", "-m", "-u", "-i", "-n", "-p", "--", c.Name}, c.Args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append([]string{hostPath, "LC_ALL=C", "LANG=C", "HOME=/root", "TERM=dumb"}, c.Env...)
	cmd.Stdin = c.Stdin
	// Its own process group: a Ctrl-C on the app must not reach a flash in progress.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	out, errOut := &lineWriter{fn: c.OnLine}, &lineWriter{fn: c.OnLine}
	var err error
	if c.MustFinish {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // closing the terminal must not reach it either
		err = follow(cmd, c.Timeout, c.OnLate, out, errOut)
	} else {
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			} else {
				return err
			}
		}
		cmd.Stdout, cmd.Stderr = out, errOut
		err = cmd.Run()
	}
	out.flush()
	errOut.flush()
	res := Result{Stdout: out.all.String(), Stderr: errOut.all.String(), Truncated: out.truncated}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ctx.Err() == nil {
		res.Code = ee.ExitCode()
		return res, nil
	}
	if ctx.Err() != nil {
		return res, fmt.Errorf("%s: %w", c.Name, ctx.Err())
	}
	// WaitDelay is reported only when the command succeeded. Do not
	// roll back a completed change because a child kept a pipe open.
	if errors.Is(err, exec.ErrWaitDelay) {
		res.Incomplete = true
		return res, nil
	}
	return res, err
}

// follow runs a command that writes to files, and copies them to out and errOut
// as they grow. It never kills it. Without late, it stops waiting at the timeout.
func follow(cmd *exec.Cmd, timeout time.Duration, late func(), out, errOut io.Writer) error {
	copyNew := func() {}
	for _, w := range []struct {
		to   io.Writer
		file *io.Writer
	}{{out, &cmd.Stdout}, {errOut, &cmd.Stderr}} {
		f, err := os.CreateTemp("", "cefiro-gpu-manager-out-*")
		if err != nil {
			return err
		}
		defer f.Close()
		os.Remove(f.Name()) // it lives while somebody has it open
		*w.file = f
		// Its own position in the file: the descriptor shares the command's.
		prev, at := copyNew, int64(0)
		copyNew = func() {
			prev()
			n, _ := io.Copy(w.to, io.NewSectionReader(f, at, maxOutput))
			at += n
		}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	tick, limit := time.NewTicker(200*time.Millisecond), time.NewTimer(timeout)
	defer tick.Stop()
	defer limit.Stop()
	for {
		select {
		case err := <-done:
			copyNew()
			return err
		case <-limit.C:
			copyNew()
			if late == nil {
				return ErrLeftRunning
			}
			late()
		case <-tick.C:
			copyNew()
		}
	}
}

// lineWriter keeps the output and reports it line by line.
type lineWriter struct {
	mu        sync.Mutex
	all       bytes.Buffer
	truncated bool
	line      []byte
	fn        func(string)
}

const maxLine = 256 << 10
const maxOutput = 4 << 20

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(b) > maxOutput-w.all.Len() {
		w.truncated = true
	}
	if w.all.Len() < maxOutput {
		w.all.Write(b[:min(len(b), maxOutput-w.all.Len())])
	}
	if w.fn == nil {
		return len(b), nil
	}
	for _, ch := range b {
		if ch == '\n' || ch == '\r' {
			w.emit()
			continue
		}
		if len(w.line) < maxLine {
			w.line = append(w.line, ch)
		}
	}
	return len(b), nil
}

func (w *lineWriter) emit() {
	if s := strings.TrimRight(string(w.line), " \t"); s != "" {
		w.fn(s)
	}
	w.line = w.line[:0]
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fn != nil {
		w.emit()
	}
}
