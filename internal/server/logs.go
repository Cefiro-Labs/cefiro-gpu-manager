package server

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/doctor"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/logs"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// deeds remembers what the app has done, as its own log tells it.
type deeds struct {
	mu   sync.Mutex
	was  fs.FileInfo
	list []logs.Own
}

// did lists it for the system's logs: a change by Cefiro explains many of the lines
// that come after.
func (s *Server) did() []logs.Own {
	d := &s.deeds
	d.mu.Lock()
	defer d.mu.Unlock()
	i, err := os.Stat(filepath.Join(s.opt.DataDir, "audit.jsonl"))
	if err != nil || d.was != nil && d.was.Size() == i.Size() && d.was.ModTime().Equal(i.ModTime()) {
		return d.list
	}
	jobs, err := s.audit()
	if err != nil {
		return d.list
	}
	d.was, d.list = i, nil
	for _, raw := range slices.Backward(jobs) {
		var j plan.Job
		if json.Unmarshal(raw, &j) != nil || j.Started.IsZero() {
			continue
		}
		o := logs.Own{T: j.Started, GPU: j.GPU, Text: j.Title}
		if j.Error != nil {
			o.Bad = true
			o.Text = i18n.T(j.Title.ES+": "+j.Error.ES, j.Title.EN+": "+j.Error.EN)
		}
		d.list = append(d.list, o)
	}
	return d.list
}

func (s *Server) readLogs(r *http.Request, g *model.GPU, rev string) (*model.Logs, error) {
	boot, err := strconv.Atoi(r.URL.Query().Get("boot"))
	if r.URL.Query().Has("boot") && (err != nil || boot > 0 || boot < -100) {
		return nil, errBody
	}
	return s.logs.Read(r.Context(), g, boot, rev), nil
}

// missing says what is not among the lines, for whoever reads them somewhere else.
func missing(l *model.Logs) string {
	var b strings.Builder
	for _, x := range l.Sources {
		if !x.Reason.Empty() {
			fmt.Fprintf(&b, "[%s] %s\n", x.ID, x.Reason.EN)
		}
	}
	if !l.Whole {
		b.WriteString("Some lines of this start are missing: they are no longer kept, or could not be read.\n")
	}
	if l.More {
		b.WriteString("The last lines of this start are missing: they had not been read yet.\n")
	}
	if l.Cut > 0 {
		fmt.Fprintf(&b, "%d of the oldest lines are left out, the least important first.\n", l.Cut)
	}
	if b.Len() > 0 {
		b.WriteByte('\n')
	}
	return b.String()
}

// whoUses is how Cefiro says who had the card when something went wrong. The name is that of
// a program, or of a guest that may be gone. What it says next stays, if it is known.
var whoUses = regexp.MustCompile(`(?s)\bby (?:VM|container|process) .*?(\. (?:Shut it down|Nothing was written).*|\.?\s*$)`)

// guestLogLine matches the fixed header of a guests line in getLogFile's output.
var guestLogLine = regexp.MustCompile(`^(?:-|\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3})  guests  \S+\s+`)

func isDaemonPrefix(p string) bool {
	l := strings.ToLower(p)
	switch l {
	case "start failed", "internal error", "error", "warning", "kvm", "qemu":
		return true
	}
	return strings.HasPrefix(l, "qemu-") || strings.HasPrefix(l, "vfio") || strings.HasPrefix(l, "vm ") || strings.HasPrefix(l, "[guest") || strings.HasPrefix(l, "[vm")
}

// redactGuestPrefixes hides "<guest>: " prefixes on guests lines that doctor.Redact
// leaves untouched (such as short, numeric or common-word guest names).
func redactGuestPrefixes(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		loc := guestLogLine.FindStringIndex(line)
		if loc == nil {
			continue
		}
		if prefix, rest, ok := strings.Cut(line[loc[1]:], ": "); ok && !isDaemonPrefix(prefix) {
			lines[i] = line[:loc[1]] + "[VM]: " + rest
		}
	}
	return strings.Join(lines, "\n")
}

// getLogFile sends the same lines as text, without anything that tells who the person is.
func (s *Server) getLogFile(w http.ResponseWriter, r *http.Request, g *model.GPU) error {
	l, err := s.readLogs(r, g, "")
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Cefiro GPU Manager %s\n%s, kernel %s, UTC\n\n", s.opt.Version, g.Model, s.state.get().Host.Kernel)
	b.WriteString(missing(l))
	for _, x := range l.Lines {
		at := "-"
		if x.T > 0 {
			at = time.UnixMilli(x.T).UTC().Format("2006-01-02 15:04:05.000")
		}
		text := x.Text
		if x.Own != nil {
			text = x.Own.EN
		}
		if x.Source == logs.Cefiro {
			text = whoUses.ReplaceAllString(text, "by [guest or program]$1")
		}
		fmt.Fprintf(&b, "%s  %-7s %-7s %s", at, x.Source, x.Level, text)
		if x.Count > 1 {
			fmt.Fprintf(&b, " (x%d)", x.Count)
		}
		if x.Unsure {
			b.WriteString(" (it does not say which device or VM)")
		}
		b.WriteByte('\n')
	}
	text, err := doctor.Redact(r.Context(), s.host, s.doctorInput(r.Context()), b.String())
	if err != nil {
		return err
	}
	text = redactGuestPrefixes(text)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", `attachment; filename="cefiro-gpu-manager-logs-`+time.Now().UTC().Format("20060102-150405")+`.txt"`)
	_, _ = w.Write([]byte(text))
	return nil
}
