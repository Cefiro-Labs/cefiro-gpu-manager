// Package sim is a make-believe host: an in-memory /sys, /etc and /proc that
// react to writes the way the xe driver and the card do. It powers the demo
// mode and lets the tests exercise flashing and provisioning, failures
// included, without a card.
package sim

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"syscall"

	"cefiro-gpu-manager/internal/host"
)

type node struct {
	data  []byte
	link  string
	dir   bool
	read  func() string        // dynamic content
	write func(v string) error // attribute behaviour
	ro    bool
	perm  fs.FileMode // 0 stands for the usual one
	owner string      // "uid:gid"; "" stands for root
}

// FS is the in-memory filesystem. Its methods are safe for concurrent use;
// hooks run with the lock released, so they may use the FS themselves.
type FS struct {
	mu    sync.Mutex
	nodes map[string]*node
	// Log records every change, in order: "attr path=value", "file path",
	// "rm path", "run command".
	log []string
	cmd func(ctx context.Context, c host.Cmd) (host.Result, error)
	// OnWrite, when set, sees every attribute write first. An error makes the write
	// fail with it: it is how tests inject kernel failures.
	OnWrite func(p, v string) error
}

func newFS() *FS { return &FS{nodes: map[string]*node{"/": {dir: true}}} }

// Set creates or replaces a file, with its parent directories.
func (f *FS) Set(p, content string) { f.put(p, &node{data: []byte(content)}) }

// Attr creates a writable attribute that stores what it is given.
func (f *FS) Attr(p, content string) {
	f.put(p, &node{data: []byte(content), write: func(v string) error {
		f.Set2(p, strings.TrimSpace(v)+"\n")
		return nil
	}})
}

// Set2 changes the content of an existing node and keeps its behaviour.
func (f *FS) Set2(p, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := f.nodes[path.Clean(p)]; n != nil {
		n.data = []byte(content)
	}
}

// Hook creates an attribute with behaviour. A nil write makes it read-only.
func (f *FS) Hook(p string, read func() string, write func(string) error) {
	f.put(p, &node{read: read, write: write, ro: write == nil})
}

// Own changes the mode and the owner ("uid:gid") of a file or directory.
func (f *FS) Own(p string, perm fs.FileMode, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, n := f.get(p, true); n != nil {
		n.perm, n.owner = perm, owner
	}
}

// Access tells the mode and the owner of a file or directory, "" if it is not there.
func (f *FS) Access(p string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, n := f.get(p, true)
	if n == nil {
		return ""
	}
	perm, owner := n.perm, n.owner
	if perm == 0 {
		perm = 0o644
		if n.dir {
			perm = 0o755
		}
	}
	if owner == "" {
		owner = "0:0"
	}
	return fmt.Sprintf("%o %s", perm, owner)
}

// Link creates a symlink.
func (f *FS) Link(p, target string) { f.put(p, &node{link: target}) }

// Dir creates a directory.
func (f *FS) Dir(p string) { f.put(p, &node{dir: true}) }

func (f *FS) put(p string, n *node) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p = f.resolve(p, false)
	for d := path.Dir(p); d != "/"; d = path.Dir(d) {
		if f.nodes[d] == nil {
			f.nodes[d] = &node{dir: true}
		}
	}
	if old := f.nodes[p]; old != nil && old.dir && n.dir {
		return
	}
	f.nodes[p] = n
}

// Drop removes a node and everything below it.
func (f *FS) Drop(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p = f.resolve(p, false)
	for k := range f.nodes {
		if k == p || strings.HasPrefix(k, p+"/") {
			delete(f.nodes, k)
		}
	}
}

// resolve follows symlinks in every component but, unless last, the final one.
func (f *FS) resolve(p string, last bool) string {
	done, rest := "/", strings.Split(strings.Trim(path.Clean("/"+p), "/"), "/")
	for hops := 0; len(rest) > 0 && hops < 40; {
		next := path.Join(done, rest[0])
		rest = rest[1:]
		n := f.nodes[next]
		if n == nil || n.link == "" || (len(rest) == 0 && !last) {
			done = next
			continue
		}
		hops++
		t := n.link
		if !path.IsAbs(t) {
			t = path.Join(done, t)
		}
		rest = append(strings.Split(strings.Trim(path.Clean(t), "/"), "/"), rest...)
		done = "/"
	}
	return done
}

func (f *FS) get(p string, last bool) (string, *node) {
	r := f.resolve(p, last)
	return r, f.nodes[r]
}

func pathErr(op, p string, err error) error { return &os.PathError{Op: op, Path: p, Err: err} }

// ReadFile implements host.Host.
func (f *FS) ReadFile(p string) ([]byte, error) {
	f.mu.Lock()
	_, n := f.get(p, true)
	if n == nil {
		f.mu.Unlock()
		return nil, pathErr("open", p, syscall.ENOENT)
	}
	if n.dir {
		f.mu.Unlock()
		return nil, pathErr("read", p, syscall.EISDIR)
	}
	read, data := n.read, append([]byte(nil), n.data...)
	f.mu.Unlock()
	if read != nil {
		return []byte(read()), nil
	}
	return data, nil
}

// record is called with f.mu held. The demo has no consumer for Changes.
func (f *FS) record(entry string) {
	const limit = 8192
	if len(f.log) >= limit {
		f.log = append([]string(nil), f.log[limit/2:]...)
	}
	f.log = append(f.log, entry)
}

func kernelFile(p string) bool {
	switch strings.SplitN(strings.TrimPrefix(path.Clean("/"+p), "/"), "/", 2)[0] {
	case "proc", "dev", "sys":
		return true
	}
	return false
}

// WriteFile implements host.Host. Like the real one it leaves a new file, of root.
func (f *FS) WriteFile(p string, data []byte, perm fs.FileMode) error {
	f.mu.Lock()
	r := f.resolve(p, true)
	if kernelFile(p) || kernelFile(r) {
		f.mu.Unlock()
		return pathErr("write", p, syscall.EPERM)
	}
	f.record("file " + p)
	f.mu.Unlock()
	f.put(r, &node{data: append([]byte(nil), data...), perm: perm})
	return nil
}

// WriteAttr implements host.Host.
func (f *FS) WriteAttr(p, v string) error {
	f.mu.Lock()
	_, n := f.get(p, true)
	if n == nil {
		f.mu.Unlock()
		return pathErr("open", p, syscall.ENOENT)
	}
	if n.dir {
		f.mu.Unlock()
		return pathErr("open", p, syscall.EISDIR)
	}
	w := n.write
	if w == nil {
		f.mu.Unlock()
		return pathErr("open", p, syscall.EACCES)
	}
	f.record(fmt.Sprintf("attr %s=%s", p, strings.TrimSpace(v)))
	inject := f.OnWrite
	f.mu.Unlock()
	if inject != nil {
		if err := inject(p, strings.TrimSpace(v)); err != nil {
			return pathErr("write", p, err)
		}
	}
	if err := w(strings.TrimSpace(v)); err != nil {
		return pathErr("write", p, err)
	}
	return nil
}

// Remove implements host.Host.
func (f *FS) Remove(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, n := f.get(p, false)
	if kernelFile(p) || kernelFile(r) {
		return pathErr("remove", p, syscall.EPERM)
	}
	if n == nil {
		return nil
	}
	f.record("rm " + p)
	delete(f.nodes, r)
	return nil
}

// MkdirAll implements host.Host.
func (f *FS) MkdirAll(p string) error { f.Dir(p); return nil }

// ReadDir implements host.Host.
func (f *FS) ReadDir(p string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, n := f.get(p, true)
	if n == nil {
		return nil, pathErr("open", p, syscall.ENOENT)
	}
	if !n.dir {
		return nil, pathErr("readdir", p, syscall.ENOTDIR)
	}
	prefix := strings.TrimSuffix(r, "/") + "/"
	var out []string
	for k := range f.nodes {
		if rest, ok := strings.CutPrefix(k, prefix); ok && rest != "" && !strings.Contains(rest, "/") {
			out = append(out, rest)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Readlink implements host.Host.
func (f *FS) Readlink(p string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, n := f.get(p, false)
	if n == nil {
		return "", pathErr("readlink", p, syscall.ENOENT)
	}
	if n.link == "" {
		return "", pathErr("readlink", p, syscall.EINVAL)
	}
	return n.link, nil
}

// Exists implements host.Host.
func (f *FS) Exists(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, n := f.get(p, true)
	return n != nil
}

// Run implements host.Host.
func (f *FS) Run(ctx context.Context, c host.Cmd) (host.Result, error) {
	f.mu.Lock()
	if !c.Safe {
		f.record("run " + c.String())
	}
	h := f.cmd
	f.mu.Unlock()
	if h == nil {
		return host.Result{}, fmt.Errorf("%s: not found", c.Name)
	}
	if c.MustFinish {
		ctx = context.WithoutCancel(ctx)
	}
	return h(ctx, c)
}

// RealPath implements host.Host.
func (f *FS) RealPath(p string) string { return p }

// Changes returns the record of changes so far and clears it.
func (f *FS) Changes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.log
	f.log = nil
	return l
}
