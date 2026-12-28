package firmware

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/origin"
	"cefiro-gpu-manager/internal/pci"
)

// item is an image of the library: how it is shown, and what it says of itself.
type item struct {
	img  *model.Image
	info *fwimage.Info
}

// kept is what the index remembers of an image. All the rest is read from the
// image itself, so a damaged index only loses names and dates.
type kept struct {
	File    string    `json:"file"`
	AddedAt time.Time `json:"addedAt"`
}

const (
	maxCab    = 64 << 20
	maxDriver = 2 << 30
	// What may come out of an installer. Intel's have 44 files and some 15 MB.
	maxUnpacked, maxFiles = 256 << 20, 1000
)

func (m *Manager) imagePath(sha string) string {
	return filepath.Join(m.dir, "images", sha+".bin")
}
func (m *Manager) indexPath() string { return filepath.Join(m.dir, "images", "index.json") }
func (m *Manager) tmpDir() string    { return filepath.Join(m.dir, "tmp") }

func isSHA(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// load reads the library from disk. A file that no longer matches its name is
// left out: importing it again replaces it.
func (m *Manager) load() error {
	os.RemoveAll(m.tmpDir()) // what an interrupted download left behind
	for _, d := range []string{"images", "tmp", "backups"} {
		if err := os.MkdirAll(filepath.Join(m.dir, d), 0o700); err != nil {
			return err
		}
	}
	m.loadNotes()
	m.loadFindings()
	index := map[string]kept{}
	if b, err := os.ReadFile(m.indexPath()); err == nil {
		_ = json.Unmarshal(b, &index)
	}
	files, err := filepath.Glob(filepath.Join(m.dir, "images", "*.bin"))
	if err != nil {
		return err
	}
	for _, f := range files {
		sha := strings.TrimSuffix(filepath.Base(f), ".bin")
		data, err := os.ReadFile(f)
		if err != nil || !isSHA(sha) {
			continue
		}
		if info, err := fwimage.Parse(data); err == nil && info.SHA256 == sha {
			m.items[sha] = describe(info, index[sha], m.lookup(sha))
		}
	}
	return nil
}

// describe puts together an image and what the catalogue has of it, which may be nothing.
func describe(info *fwimage.Info, k kept, e *entry) *item {
	img := &model.Image{
		SHA256: info.SHA256, Component: info.Component, Version: info.Version, Board: board(info), Devices: devices(info), Chip: info.Chip(),
		Size: int64(info.Size), Build: info.Date, ArbSVN: info.ArbSVN, Profile: info.Profile(), Sources: []string{}, File: k.File, AddedAt: k.AddedAt,
	}
	if e != nil {
		img.Known, img.Late, img.Board = true, e.late(), e.Board
		img.Sources = append(img.Sources, e.Sources...)
	}
	if img.File == "" {
		img.File = info.SHA256[:12] + ".bin"
	}
	return &item{img, info}
}

// board names what an unpublished image is for.
func board(i *fwimage.Info) string {
	switch {
	case len(i.Devices) > 0:
		if s, ok := pci.Specs[fmt.Sprintf("%04x", i.Devices[0].Device)]; ok {
			return s.Model
		}
		return i.Devices[0].String()
	case i.Chip() == "G21":
		return "B50, B60, B570, B580"
	case i.Chip() == "G31":
		return "B65, B65 Super, B70"
	}
	return ""
}

// Images lists the library: by part, then by board, newest first.
func (m *Manager) Images() []*model.Image {
	out := []*model.Image{}
	for _, it := range m.library() {
		out = append(out, it.img)
	}
	return out
}

func (m *Manager) library() []*item {
	m.mu.Lock()
	out := make([]*item, 0, len(m.items))
	for _, it := range m.items {
		out = append(out, it)
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b *item) int {
		return cmp.Or(
			cmp.Compare(slices.Index(order, a.img.Component), slices.Index(order, b.img.Component)),
			cmp.Compare(a.img.Chip, b.img.Chip), cmp.Compare(a.img.Board, b.img.Board),
			-cmp.Compare(a.info.Major, b.info.Major), -cmp.Compare(a.info.Minor, b.info.Minor),
			-cmp.Compare(a.img.Build, b.img.Build), cmp.Compare(a.img.SHA256, b.img.SHA256))
	})
	return out
}

func (m *Manager) item(sha string) *item {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.items[sha]
}

// add puts one image in the library. Having it already is fine.
func (m *Manager) add(name string, data []byte) (*model.Image, error) {
	info, err := fwimage.Parse(data)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	it, err := m.items[info.SHA256], m.want(info.SHA256, true)
	m.mu.Unlock()
	if it != nil || err != nil {
		return it.image(), err
	}
	if err := WriteFile(m.imagePath(info.SHA256), data); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	it = describe(info, kept{File: cleanName(name), AddedAt: time.Now().UTC().Truncate(time.Second)}, m.lookupLocked(info.SHA256))
	m.items[info.SHA256] = it
	return it.img, m.saveIndex()
}

func (it *item) image() *model.Image {
	if it == nil {
		return nil
	}
	return it.img
}

// saveIndex is called with the lock held.
func (m *Manager) saveIndex() error {
	index := map[string]kept{}
	for sha, it := range m.items {
		index[sha] = kept{it.img.File, it.img.AddedAt}
	}
	b, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(m.indexPath(), b)
}

// WriteFile replaces a file of the app at once, or not at all.
func WriteFile(p string, data []byte) error { return publish(p, data, os.Rename) }

// Backups link a complete temporary file into place without replacing another copy.
func publish(p string, data []byte, commit func(string, string) error) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".new-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			return fetch.ErrDisk
		}
		return err
	}
	return commit(f.Name(), p)
}

// cleanName keeps the last element of a name that came from outside.
func cleanName(s string) string {
	s = path.Base(strings.ReplaceAll(s, `\`, "/"))
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	if s == "." || s == "/" {
		return ""
	}
	return s
}

// Delete removes an image from the library, and nothing brings it back by itself.
func (m *Manager) Delete(sha string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.items[sha] == nil {
		return i18n.Err("Esa imagen no está en la biblioteca.", "That image is not in the library.")
	}
	if err := os.Remove(m.imagePath(sha)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	delete(m.items, sha)
	return errors.Join(m.saveIndex(), m.want(sha, false))
}

// Import adds the images found in an uploaded file: a .bin, an LVFS .cab or an
// Intel driver installer. What the file is, its contents say, not its name. It
// returns every image of the file, those that were in the library included.
func (m *Manager) Import(ctx context.Context, name string, r io.Reader) ([]*model.Image, error) {
	h, err := m.importFrom(ctx, name, r)
	if err != nil {
		return nil, err
	}
	return h.images, nil
}

// haul is what came out of a package.
type haul struct {
	images []*model.Image
	names  map[string][]string // of each image in the package, by its SHA-256
	odd    []string            // the images that are not understood
	jcat   []byte              // the signatures of a cabinet, and its files
	files  []file
}

// take keeps a file of a package if it is firmware of these cards.
func (m *Manager) take(h *haul, f file) error {
	img, err := m.add(f.name, f.data)
	if err != nil {
		if _, bad := fwimage.Parse(f.data); bad == nil {
			return err
		}
		switch path.Ext(f.name) {
		case ".bin":
			h.odd = append(h.odd, cleanName(f.name))
		case ".jcat":
			h.jcat = f.data
		}
		return nil
	}
	if h.names[img.SHA256] == nil {
		h.images = append(h.images, img)
	}
	h.names[img.SHA256] = append(h.names[img.SHA256], f.name)
	return nil
}

// since is the day LVFS signed a cabinet, or the one given if that is earlier or nothing
// is signed.
func (h *haul) since(d string) (string, error) {
	if h.jcat == nil {
		return d, nil
	}
	files := map[string][]byte{}
	for _, f := range h.files {
		files[f.name] = f.data
	}
	at, err := origin.Signed(h.jcat, files)
	if s := day(at); err == nil && (d == "" || s < d) {
		d = s
	}
	return d, err
}

func (m *Manager) importFrom(ctx context.Context, name string, r io.Reader) (*haul, error) {
	head := make([]byte, 4)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	head = head[:n]
	r = io.MultiReader(strings.NewReader(string(head)), r)
	if strings.HasPrefix(string(head), "MZ") {
		f, err := os.CreateTemp(m.tmpDir(), "upload-*.exe")
		if err != nil {
			return nil, err
		}
		defer os.Remove(f.Name())
		defer f.Close()
		if err := m.save(ctx, f, r, maxDriver); err != nil {
			return nil, err
		}
		return m.importDriver(ctx, f.Name(), nil)
	}
	limit := int64(fwimage.MaxSize)
	if string(head) == "MSCF" {
		limit = maxCab
	}
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errNoImages
	}
	if string(head) == "MSCF" {
		files, err := readCab(data)
		if err != nil {
			return nil, err
		}
		return m.addAll(files)
	}
	img, err := m.add(name, data)
	switch {
	case errors.Is(err, fwimage.ErrUnknown):
		return nil, errNoImages
	case err != nil:
		return nil, i18n.Err("No se puede usar este archivo: %[1]v.", "This file cannot be used: %[1]v.", err)
	}
	return &haul{images: []*model.Image{img}, names: map[string][]string{img.SHA256: {name}}}, nil
}

var errNoImages = i18n.Err(
	"En este archivo no hay firmware de estas tarjetas. Vale un .bin de Battlemage, un .cab de LVFS o el instalador .exe del driver de Intel.",
	"There is no firmware for these cards in this file. It takes a Battlemage .bin, an LVFS .cab or Intel's driver installer (.exe).")

// file is something unpacked from a package.
type file struct {
	name string
	data []byte
}

// addAll keeps the firmware among files and ignores the rest: notes, signatures.
func (m *Manager) addAll(files []file) (*haul, error) {
	h := &haul{names: map[string][]string{}, files: files}
	for _, f := range files {
		if err := m.take(h, f); err != nil {
			return nil, err
		}
	}
	if len(h.images) == 0 {
		return nil, errNoImages
	}
	return h, nil
}

// free is the disk space left for the app's data.
func (m *Manager) free() int64 { return fetch.Free(m.dir) }

// save copies r to f, up to max bytes, and never fills the disk.
func (m *Manager) save(ctx context.Context, f io.Writer, r io.Reader, max int64) error {
	const chunk = 32 << 20
	for total := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.free() < fetch.Reserve+chunk {
			return fetch.ErrDisk
		}
		n, err := io.CopyN(f, r, chunk)
		if total += n; total > max {
			return i18n.Err("El archivo es demasiado grande para ser un paquete de firmware.", "The file is too large to be a firmware package.")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

const bmgFolder = "Graphics/ifwi/bmg"

// listCmd inspects the firmware entries of a driver installer before unpacking.
func listCmd(pkg string) host.Cmd {
	return host.Cmd{Name: "7zzs", Args: []string{"l", "-slt", pkg, bmgFolder + "/*"}, Safe: true, Timeout: 5 * time.Minute}
}

// unpackCmd takes only the firmware out of a driver installer. It is a solid
// RAR5 with a 256 MiB dictionary: most unpackers either refuse it or, worse,
// succeed and leave nothing or empty files. The official 7zzs can do it.
//
// It is marked Safe because it only touches the app's own data.
func unpackCmd(pkg, out string) host.Cmd {
	return host.Cmd{Name: "7zzs", Args: []string{"x", "-y", "-bd", "-o" + out, pkg, bmgFolder + "/*"}, Safe: true, Timeout: 20 * time.Minute}
}

var errBloated = i18n.Err(
	"Este instalador trae muchos más datos de los que traen los de Intel, así que se ha descartado.",
	"This installer holds far more data than Intel's do, so it was discarded.")

// checkListing checks 7zzs -slt technical listing output before extraction: it bounds
// file count and unpacked size, and rejects symlinks, hardlinks and path traversal.
func checkListing(out string) error {
	body := ""
	switch {
	case strings.HasPrefix(out, "----------\n"):
		body = strings.TrimPrefix(out, "----------\n")
	case strings.HasPrefix(out, "----------\r\n"):
		body = strings.TrimPrefix(out, "----------\r\n")
	default:
		var ok bool
		if _, body, ok = strings.Cut(out, "\n----------\n"); !ok {
			if _, body, ok = strings.Cut(out, "\r\n----------\r\n"); !ok {
				return nil
			}
		}
	}
	files, total := 0, int64(0)
	inEntry := false
	for line := range strings.Lines(body) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			inEntry = false
			continue
		}
		k, v, ok := strings.Cut(line, " = ")
		if !ok {
			if k, v, ok = strings.Cut(line, "="); !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		}
		switch k {
		case "Path":
			if !inEntry {
				inEntry = true
				if files++; files > maxFiles {
					return errBloated
				}
			}
			norm := strings.ReplaceAll(v, `\`, "/")
			if norm == "" || strings.HasPrefix(norm, "/") || (len(norm) >= 2 && norm[1] == ':') ||
				slices.Contains(strings.Split(norm, "/"), "..") {
				return errBloated
			}
		case "Size":
			if v == "" {
				continue
			}
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return errBloated
			}
			if total += n; total > maxUnpacked {
				return errBloated
			}
		case "Symbolic Link", "Hard Link":
			if v != "" {
				return errBloated
			}
		case "Mode":
			if strings.HasPrefix(v, "l") {
				return errBloated
			}
		case "Attributes":
			fields := strings.Fields(v)
			if len(fields) > 0 && strings.ContainsRune(fields[0], 'L') {
				return errBloated
			}
			if len(fields) > 1 && strings.HasPrefix(fields[1], "l") {
				return errBloated
			}
		}
	}
	return nil
}

// bloated tells whether what an archive has left in a folder is too much, for a
// driver or for the disk.
func (m *Manager) bloated(dir string) error {
	files, total := 0, int64(0)
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // it is being written: it may be gone already
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return errBloated
		}
		if i, err := d.Info(); err == nil && d.Type().IsRegular() {
			total += i.Size()
		}
		if files++; files > maxFiles || total > maxUnpacked {
			return errBloated
		}
		return nil
	})
	if err == nil && m.free() < fetch.Reserve {
		return fetch.ErrDisk
	}
	return err
}

// importDriver unpacks an installer. run defaults to running the command as is.
func (m *Manager) importDriver(ctx context.Context, pkg string, run func(context.Context, host.Cmd) (host.Result, error)) (*haul, error) {
	out, err := os.MkdirTemp(m.tmpDir(), "driver-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(out)
	if run == nil {
		run = m.h.Run
	}
	lres, lerr := run(ctx, listCmd(pkg))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lerr != nil {
		why := lerr.Error()
		if len(why) > 300 {
			why = why[:300]
		}
		return nil, i18n.Err(
			"No se ha podido sacar el firmware del instalador con 7zzs (el 7-Zip oficial; el de las distribuciones no sirve). Detalle: %[1]s",
			"The firmware could not be taken out of the installer with 7zzs (the official 7-Zip; the one in distributions does not work). Detail: %[1]s", why)
	}
	if err := checkListing(lres.Stdout); err != nil {
		return nil, err
	}
	limited, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		t := time.NewTicker(min(100*time.Millisecond, m.pause))
		defer t.Stop()
		for {
			select {
			case <-limited.Done():
				return
			case <-t.C:
				if err := m.bloated(out); err != nil {
					stop(err)
				}
			}
		}
	}()
	res, runErr := run(limited, unpackCmd(pkg, out))
	if err := context.Cause(limited); err != nil {
		return nil, err
	}
	if err := m.bloated(out); err != nil {
		return nil, err
	}
	// The exit code proves nothing either way, so what counts is what came out.
	h := &haul{names: map[string][]string{}}
	root := filepath.Join(out, bmgFolder)
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if i, err := d.Info(); err != nil || i.Size() == 0 || i.Size() > fwimage.MaxSize {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel := filepath.Base(p)
		if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
			rel = filepath.ToSlash(r)
		}
		return m.take(h, file{rel, data})
	})
	if err != nil || len(h.images) > 0 {
		return h, err
	}
	why := strings.TrimSpace(res.Stderr)
	if runErr != nil {
		why = runErr.Error()
	}
	if why == "" {
		return nil, errNoImages
	}
	if len(why) > 300 {
		why = why[:300]
	}
	return nil, i18n.Err(
		"No se ha podido sacar el firmware del instalador con 7zzs (el 7-Zip oficial; el de las distribuciones no sirve). Detalle: %[1]s",
		"The firmware could not be taken out of the installer with 7zzs (the official 7-Zip; the one in distributions does not work). Detail: %[1]s", why)
}
