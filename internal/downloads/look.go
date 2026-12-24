package downloads

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/fetch"
	"cefiro-gpu-manager/internal/firmware"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/origin"
)

// How the last look ended.
const (
	fine        = "ok"
	unreachable = "unreachable" // nobody answered
	refused     = "refused"     // the server did not want to answer
	failed      = "failed"      // it answered, and nothing could be made of it
)

// look is what is remembered of asking a publisher.
type look struct {
	Since  time.Time  `json:"since"` // the first time
	Tried  time.Time  `json:"tried"`
	Good   time.Time  `json:"good"` // the last time it was known whether there was something new
	Next   time.Time  `json:"next"`
	Status string     `json:"status"`
	Error  i18n.Text  `json:"error"`
	Seen   fetch.Seen `json:"seen"`
	// Signed is when LVFS signed the last catalogue that was read.
	Signed time.Time `json:"signed"`
	// Found is what it brought that this version of Cefiro did not know, newest last.
	Found []string `json:"found"`
}

// Look is what is shown of it.
type Look struct {
	ID string `json:"id"` // "lvfs", "intel"
	On bool   `json:"on"`
	// Status: "" (never asked), "ok", "unreachable", "refused", "failed".
	Status string     `json:"status"`
	Error  i18n.Text  `json:"error"`
	Tried  *time.Time `json:"tried"`
	Good   *time.Time `json:"good"`
	Next   *time.Time `json:"next"`
	Found  []string   `json:"found"`
}

func (l look) show(id string, on bool) Look {
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	out := Look{ID: id, On: on, Status: l.Status, Error: l.Error, Tried: at(l.Tried), Good: at(l.Good), Found: append([]string{}, l.Found...)}
	if on {
		out.Next = at(l.Next)
	}
	return out
}

// look asks a publisher if it is time to. That it is asking is written down before doing
// it, and what the server said to recognise its page, only once the page was understood:
// otherwise "it has not changed" would hide for ever that it was not. It stops as soon as
// it is no longer allowed.
func (w *Watcher) look(ctx context.Context, name string, forced bool, of func(*memory) *look, ask func(context.Context, *look) ([]string, error), allowed func() bool) {
	m := w.memory()
	now, old := time.Now(), *of(&m)
	// A clock that has gone back must not keep it waiting for years.
	if !forced && now.Before(old.Next) && old.Next.Sub(now) < 48*time.Hour || ctx.Err() != nil || !allowed() {
		return
	}
	next := old
	next.Tried, next.Next = now, now.Add(24*time.Hour+jitter(4*time.Hour))
	if next.Since.IsZero() {
		next.Since = now
	}
	if err := w.edit(func(m *memory) { *of(m) = next }); err != nil {
		log.Printf("%s: %v", w.path(), err)
		if forced { // somebody waits for an answer
			w.mu.Lock()
			l := of(&w.mem)
			l.Status, l.Tried, l.Error = failed, now, i18n.F("Cefiro no puede guardar en su carpeta de datos, así que no ha buscado: %v", "Cefiro cannot save in its data folder, so it did not look: %v", err)
			w.mu.Unlock()
		}
		return // it could not remember having asked
	}
	w.busy(true)
	defer w.busy(false)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		t := time.NewTicker(200 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !allowed() {
					stop()
				}
			}
		}
	}()
	found, err := ask(ctx, &next)
	switch {
	case ctx.Err() != nil:
		next = old // ask at the next start, or when it is allowed again
	case err == nil || errors.Is(err, fetch.ErrSame):
		next.Good, next.Status, next.Error = now, fine, i18n.Text{}
	default:
		next.Status, next.Error = failed, i18n.FromError(err)
		if errors.Is(err, fetch.ErrRefused) {
			next.Status = refused
		} else if errors.Is(err, fetch.ErrUnreachable) {
			next.Status, next.Next = unreachable, now.Add(time.Hour+jitter(time.Hour))
		}
		log.Printf("Looking at what %s publishes / Al mirar lo que publica %s: %v", name, name, err)
	}
	for _, f := range found {
		if !slices.Contains(next.Found, f) {
			next.Found = append(next.Found, f)
		}
	}
	if err := w.edit(func(m *memory) { *of(m) = next }); err != nil {
		log.Printf("%s: %v", w.path(), err)
	}
}

func (w *Watcher) busy(yes bool) {
	w.mu.Lock()
	w.looking = yes
	w.mu.Unlock()
	w.o.Changed()
}

const (
	lvfsCDN = "https://cdn.fwupd.org/downloads/"
	// lvfsPage is the signature of the catalogue: small, and it names the catalogue.
	lvfsPage = lvfsCDN + "firmware.xml.zst.jcat"
	lvfsAny  = lvfsCDN + "firmware.xml.zst"
)

// askLVFS reads the catalogue that fwupd uses, and takes note of the packages with images
// nobody has told this version of Cefiro about. In l it leaves what to remember.
func (w *Watcher) askLVFS(ctx context.Context, l *look) (found []string, err error) {
	c := w.o.Client
	jcat, seen, err := c.Get(ctx, lvfsPage, origin.LVFSHost, 1<<20, l.Seen)
	if err != nil {
		return nil, err
	}
	name, err := origin.Catalogue(jcat)
	if err != nil {
		return nil, err
	}
	data, _, err := c.Get(ctx, lvfsCDN+name, origin.LVFSHost, 32<<20, fetch.Seen{})
	if errors.Is(err, fetch.ErrGone) { // they only keep the last few
		data, _, err = c.Get(ctx, lvfsAny, origin.LVFSHost, 32<<20, fetch.Seen{})
	}
	if err != nil {
		return nil, err
	}
	at, err := w.verify(jcat, data)
	if err != nil {
		return nil, err
	}
	if at.Before(l.Signed) {
		return nil, nil // some of their servers lag behind the others
	}
	cabs, err := w.cabs(ctx, data)
	if err != nil {
		return nil, err
	}
	for _, cab := range cabs {
		if !slices.ContainsFunc(cab.Images, func(i origin.Image) bool { return !w.o.Firmware.Knows(i.SHA256) }) {
			continue
		}
		p := firmware.Package{Name: "LVFS " + cabVersion(cab.File, cab.SHA256), URL: cab.URL, Bytes: cab.Bytes, SHA256: cab.SHA256, Date: at.Format(time.DateOnly)}
		p.Tag = p.Name
		p.ID = strings.ReplaceAll(strings.ToLower(p.Name), " ", "-")
		added, err := w.o.Firmware.Found(p)
		if err != nil {
			return found, err
		}
		if added {
			found = append(found, p.Name)
		}
	}
	l.Seen, l.Signed = seen, at
	return found, nil
}

var versionInName = regexp.MustCompile(`-(\d{1,3}\.\d{1,6})\.cab$`)

// cabVersion is how a package is called: "21.1190", or by its hash when its name does not
// say it.
func cabVersion(name, sha string) string {
	if m := versionInName.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return sha[:8]
}

// cabs unpacks the catalogue, whose signature has been checked, and reads it.
func (w *Watcher) cabs(ctx context.Context, data []byte) ([]origin.Cab, error) {
	dir, err := os.MkdirTemp(w.tmp(), "lvfs-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	pkg, out := filepath.Join(dir, "firmware.xml.zst"), filepath.Join(dir, "out")
	if err := os.WriteFile(pkg, data, 0o600); err != nil {
		return nil, err
	}
	if fetch.Free(dir) < fetch.Reserve {
		return nil, fetch.ErrDisk
	}
	if _, err := host.Output(ctx, w.o.Host, host.Cmd{Name: "7zzs", Args: []string{"x", "-y", "-bd", "-o" + out, pkg}, Timeout: 5 * time.Minute}); err != nil {
		return nil, err
	}
	var files []string
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files = append(files, p)
		}
		return err
	})
	if err != nil || len(files) != 1 {
		return nil, errors.Join(origin.ErrFormat, err)
	}
	f, err := os.Open(files[0])
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return origin.Cabs(f)
}

const (
	intelPage = "https://dsadata.intel.com/data/en"
	bmg       = "Graphics/ifwi/bmg/"
	// Between two requests to Intel's servers, which block who asks for much in a row.
	pause = 1500 * time.Millisecond
)

// askIntel reads what Intel's own assistant reads, and looks inside the drivers that it
// has not looked at yet, without downloading them: only one with firmware that nobody has
// told this version of Cefiro about is worth 900 MB.
func (w *Watcher) askIntel(ctx context.Context, l *look) (found []string, err error) {
	feed, seen, err := w.o.Client.Get(ctx, intelPage, origin.IntelHost, 8<<20, l.Seen)
	if err != nil {
		return nil, err
	}
	list, err := origin.Installers(feed)
	if err != nil {
		return nil, err
	}
	var bad error // of the ones that could not be looked into, which do not hide the others
	for _, i := range list {
		if w.o.Firmware.KnowsDriver(i.Build) || slices.Contains(w.memory().Read, i.URL) {
			continue
		}
		get := w.o.Client.Range(i.URL, origin.IntelHost, pause)
		s, err := w.sign(ctx, i.Bytes, get)
		if err != nil {
			bad = errors.Join(bad, fmt.Errorf("driver %s: %w", i.Build, err))
			if away(ctx, err) {
				return found, bad
			}
			continue
		}
		files, err := w.list(ctx, i.Bytes, get)
		if err != nil {
			bad = errors.Join(bad, fmt.Errorf("driver %s: %w", i.Build, err))
			if away(ctx, err) {
				return found, bad
			}
			// It took many requests to find out, and tomorrow it would end the same.
			if err := w.read(i.URL); err != nil {
				return found, errors.Join(bad, err)
			}
			continue
		}
		images, news := 0, 0
		for _, f := range files {
			if strings.HasPrefix(f.Name, bmg) && f.Size > 0 {
				images++
				if !w.o.Firmware.KnowsCRC(f.CRC32) {
					news++
				}
			}
		}
		if images == 0 {
			bad = errors.Join(bad, fmt.Errorf("driver %s: %w", i.Build, origin.ErrFormat))
		}
		if news > 0 {
			name := "Intel driver 101." + i.Build
			// Nobody signs the date of the list, and firmware has to be some time in the open
			// before it is recommended.
			if signed := s.At.UTC().Format(time.DateOnly); !s.At.IsZero() && i.Date < signed {
				i.Date = signed
			}
			added, err := w.o.Firmware.Found(firmware.Package{ID: "intel-" + i.Build, Name: name, Tag: "driver " + i.Build, URL: i.URL, Bytes: i.Bytes, Exact: true,
				Date: i.Date, Signed: hex.EncodeToString(s.Digest[:])})
			if err != nil {
				return found, err
			}
			if added {
				found = append(found, name)
			}
		}
		if err := w.read(i.URL); err != nil {
			return found, err
		}
	}
	if bad == nil {
		l.Seen = seen
	}
	return found, bad
}

// away tells whether an error is of the server, or of having been told to stop, and says
// nothing of the file.
func away(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, fetch.ErrUnreachable) || errors.Is(err, fetch.ErrRefused)
}

// read notes down that there is no need to look inside a driver again.
func (w *Watcher) read(address string) error {
	return w.edit(func(m *memory) { m.Read = append(m.Read, address) })
}
