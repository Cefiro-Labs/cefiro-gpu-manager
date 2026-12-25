package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWholeMap(t *testing.T) {
	for s, want := range map[string]bool{"         0          0 4294967295\n": true, "         0       1000          1\n         1     100000      65536\n": false, "0 100000 65536": false} {
		if wholeMap(s) != want {
			t.Errorf("%q", s)
		}
	}
}

func TestRunFollowsACommandThatMustFinish(t *testing.T) {
	r := NewReal("")
	var lines []string
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // it must not even notice
	res, err := r.Run(ctx, Cmd{Name: "sh", Args: []string{"-c", `printf 'a\rb\r'; sleep 0.3; echo c; echo bad >&2; exit 3`}, MustFinish: true,
		OnLine: func(l string) { lines = append(lines, l) }})
	if err != nil || res.Code != 3 || res.Stdout != "a\rb\rc\n" || res.Stderr != "bad\n" {
		t.Fatalf("%+v %v", res, err)
	}
	if got := strings.Join(lines, " "); got != "a b c bad" {
		t.Errorf("lines: %q", got)
	}
}

func TestRunLeavesItRunning(t *testing.T) {
	proof := t.TempDir() + "/done"
	_, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "echo x; sleep 1; echo y; touch " + proof}, MustFinish: true, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, ErrLeftRunning) {
		t.Fatalf("got %v", err)
	}
	for range 40 {
		if _, err := os.Stat(proof); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the command did not survive")
}

// With somebody to tell, it waits past the time limit until the command ends.
func TestRunWaitsPastTheLimit(t *testing.T) {
	late := 0
	res, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "sleep 0.6; echo end; exit 3"}, MustFinish: true, Timeout: 100 * time.Millisecond,
		OnLate: func() { late++ }})
	if err != nil || res.Code != 3 || res.Stdout != "end\n" || late != 1 {
		t.Fatalf("%+v %v, told %d times", res, err, late)
	}
}

func TestRunKillsTheRest(t *testing.T) {
	start := time.Now()
	_, err := NewReal("").Run(t.Context(), Cmd{Name: "sleep", Args: []string{"30"}, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(start))
	}
}

func TestRunKillsProcessGroup(t *testing.T) {
	start := time.Now()
	// Child holds stdout open; killing only the parent would block until WaitDelay.
	_, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "sleep 30 & wait"}, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("got %v after %s", err, time.Since(start))
	}
}

func TestRealPathHostSubmounts(t *testing.T) {
	root := t.TempDir()
	r := NewReal(root)
	if got := r.RealPath("/sys/kernel/security/lockdown"); got != root+"/sys/kernel/security/lockdown" {
		t.Errorf("securityfs: got %q", got)
	}
	if got := r.RealPath("/sys/firmware/efi/efivars/SecureBoot-8be4df61"); got != root+"/sys/firmware/efi/efivars/SecureBoot-8be4df61" {
		t.Errorf("efivars: got %q", got)
	}
	if got := r.RealPath(root + "/sys/kernel/security/lockdown"); got != root+"/sys/kernel/security/lockdown" {
		t.Errorf("already prefixed: got %q", got)
	}
	for _, p := range []string{"/sys/bus/pci/devices", "/proc/uptime", "/dev/null"} {
		if got := r.RealPath(p); got != p {
			t.Errorf("%s: got %q, want container-local", p, got)
		}
	}
}

func TestRemoveSymlinkAndKernelPaths(t *testing.T) {
	root := t.TempDir()
	r := NewReal(root)
	etcDir := filepath.Join(root, "etc")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(etcDir, "target.conf")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(etcDir, "link.conf")
	if err := os.Symlink("/etc/target.conf", link); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("/etc/link.conf"); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("symlink still exists: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Errorf("symlink target was touched: %q %v", b, err)
	}

	// Relative kernel paths and symlinks pointing into kernel paths must be refused.
	for _, bad := range []string{"sys/bus/pci/rescan", "/sys/bus/pci/rescan", "proc/sys/kernel/hostname", "dev/null"} {
		if err := r.Remove(bad); err == nil {
			t.Errorf("Remove(%q) succeeded", bad)
		}
		if err := r.WriteFile(bad, []byte("x"), 0o600); err == nil {
			t.Errorf("WriteFile(%q) succeeded", bad)
		}
	}
	sysLink := filepath.Join(etcDir, "to-sys")
	if err := os.Symlink("/sys/bus/pci/rescan", sysLink); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile("/etc/to-sys", []byte("1"), 0o600); err == nil {
		t.Error("WriteFile through symlink to /sys succeeded")
	}
	dirLink := filepath.Join(etcDir, "sysdir")
	if err := os.Symlink("/sys/bus", dirLink); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove("/etc/sysdir/pci"); err == nil {
		t.Error("Remove through symlinked dir to /sys succeeded")
	}
}

func TestStuckGuard(t *testing.T) {
	r := NewReal("")
	const key = "/sys/bus/pci/devices/0000:03:00.0/hung"
	unblock := make(chan struct{})
	var calls atomic.Int32

	_, err := guarded(r, key, 20*time.Millisecond, func() (string, error) {
		calls.Add(1)
		<-unblock
		return "ok", nil
	})
	if !errors.Is(err, ErrStuck) {
		t.Fatalf("first call: got %v, want ErrStuck", err)
	}
	if !r.isStuck(key) {
		t.Fatal("path was not marked stuck")
	}

	// Subsequent calls return ErrStuck immediately without invoking f.
	start := time.Now()
	_, err = guarded(r, key, time.Second, func() (string, error) {
		calls.Add(1)
		return "should not run", nil
	})
	if !errors.Is(err, ErrStuck) || time.Since(start) > 100*time.Millisecond || calls.Load() != 1 {
		t.Fatalf("second call: err=%v elapsed=%s calls=%d", err, time.Since(start), calls.Load())
	}

	// Unblocking the stuck call clears the guard.
	close(unblock)
	for range 50 {
		if !r.isStuck(key) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r.isStuck(key) {
		t.Fatal("path stayed stuck after unblocking")
	}
	got, err := guarded(r, key, time.Second, func() (string, error) {
		calls.Add(1)
		return "recovered", nil
	})
	if err != nil || got != "recovered" || calls.Load() != 2 {
		t.Fatalf("after recovery: got %q (%v), calls=%d", got, err, calls.Load())
	}
}
