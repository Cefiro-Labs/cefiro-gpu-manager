package host

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A command that ends well but leaves a child holding its output.
func TestReviewBackgroundChild(t *testing.T) {
	res, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "sleep 8 & echo ok"}, Timeout: 30 * time.Second})
	if err != nil || res.Code != 0 || !res.Incomplete || res.Stdout != "ok\n" {
		t.Fatalf("completed command with open pipe: %+v, %v", res, err)
	}
}

// Native: a symlink at the destination.
func TestReviewWriteFileSymlink(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	os.WriteFile(target, []byte("old"), 0o644)
	os.Symlink(target, link)
	if err := (&Real{}).WriteFile(link, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Lstat(link)
	b, _ := os.ReadFile(target)
	if fi == nil || fi.Mode()&os.ModeSymlink == 0 || string(b) != "new" {
		t.Fatalf("native target: %q, link: %v", b, fi)
	}

	// Container: the same through a root.
	root := t.TempDir()
	os.MkdirAll(root+"/etc", 0o755)
	os.WriteFile(root+"/etc/target", []byte("old"), 0o644)
	os.Symlink("/etc/target", root+"/etc/link")
	if err := NewReal(root).WriteFile("/etc/link", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Lstat(root + "/etc/link")
	b, _ = os.ReadFile(root + "/etc/target")
	if fi == nil || fi.Mode()&os.ModeSymlink == 0 || string(b) != "new" {
		t.Fatalf("container target: %q, link: %v", b, fi)
	}
}

// A long line without an end.
func TestReviewLongLine(t *testing.T) {
	n := 0
	res, err := NewReal("").Run(t.Context(), Cmd{Name: "sh", Args: []string{"-c", "head -c 20000000 /dev/zero | tr '\\0' x"}, OnLine: func(l string) { n = len(l) }})
	if err != nil || !res.Truncated || n != maxLine || len(res.Stdout) != maxOutput {
		t.Fatalf("err=%v kept=%d line=%d", err, len(res.Stdout), n)
	}
}
