package logs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// relevant is what the kernel says about graphics cards of this kind, the bus they
// are on, and whoever hands them to a virtual machine. journalctl understands it too.
const relevant = `\bxe\b|vfio|VFIO|AMD-Vi|DMAR|dmar_fault|\bAER\b|aer_|iommu|IOTLB|\bmei|mei_|\bgsc\b|pcieport|\bpci \d|pci_bus|BAR \d|\[drm\]|snd_hda|mtd|ATS is|[Ll]ockdown|LOCKUP|soft lockup|blocked for more than|Out of memory|Kernel panic|\bBUG: |\bOops: |kernel BUG at|general protection fault[,:]|Linux version`

var concerning = regexp.MustCompile(relevant)

// speakers are the programs whose words go to the system's log under a name of theirs.
var speakers = map[string]string{"fwupd": Fwupd, "cefiro-gpu-manager": Cefiro, "QEMU": Guests, "pvedaemon": Guests, "pvestatd": Guests, "qm": Guests,
	// These two start the guests along with the machine, or after another one has failed.
	"pve-guests": Guests, "pve-ha-lrm": Guests, "libvirtd": Guests, "virtqemud": Guests}

// asking is how the journal is asked for those of a source.
func asking(source string) (args []string) {
	for _, s := range slices.Sorted(keys(speakers)) {
		if speakers[s] == source {
			args = append(args, "-t", s)
		}
	}
	return args
}

// journald says itself what it could not keep of the kernel's words.
const journald = "systemd-journald"

var missedKernel = regexp.MustCompile(`^Missed \d+ kernel messages`)

// aboutDevices is what matters out of all that those who run the guests say.
var aboutDevices = regexp.MustCompile(`(?i)vfio|hostpci|\bpci\b|iommu|kvm run failed|internal error|exited with code|got timeout|0000:[0-9a-f]{2}:`)

// launched is the whole command of a virtual machine, which Proxmox writes when it does not
// start: thousands of characters, with the name of the machine and its disks.
var launched = regexp.MustCompile(`(?s)command '(\S*(?:kvm|qemu\S*)(?: -id \d+)?) .*' failed: `)

// shorten leaves of that command only which machine it is and the devices that it takes.
func shorten(text string) string {
	return launched.ReplaceAllStringFunc(text, func(m string) string {
		short := "command '" + launched.FindStringSubmatch(m)[1] + " …"
		for _, d := range address.FindAllString(m, -1) {
			if !strings.Contains(short, d) {
				short += " vfio-pci,host=" + d + " …"
			}
		}
		return short + "' failed: "
	})
}

// private is what the app itself writes and nobody else should read.
var private = regexp.MustCompile(`(?i)password|contraseña`)

// feed is what has been read of a boot.
type feed struct {
	mu       sync.Mutex
	h        host.Host
	boot     int
	from, to int64 // the period, in ms, when it is known

	asked, read time.Time
	// turn grows each time that something changes.
	turn  int
	whole bool // the kernel's first line is there
	lines []line

	kernel, programs stream
	kernelFrom       string // the command that worked, "" for none
	ring             string // the last line of dmesg that was read
	journal          bool   // the system keeps one, and it can be asked

	guests       []line // what those of libvirt say in files of their own
	guestsRead   time.Time
	guestsMissed bool // there was more than what was read
}

// stream is a question to the journal that goes on where it stopped.
type stream struct {
	end    ending // of the last time that it was asked
	cursor string
	lines  []line
	like   string // what the last one says, to count the same ones
	forgot bool   // some are missing: there were too many to keep, or they were gone already
	limit  time.Duration
}

// ending is how a question ended.
type ending int

const (
	unasked    ending = iota
	complete          // everything that there was
	unfinished        // its time ran out: the next one goes on from there
	refused           // it could not be read
)

// over tells whether there is nothing left to read: what an earlier boot wrote does not change.
func (f *feed) over() bool {
	return f.boot != 0 && f.kernel.end == complete && f.programs.end == complete
}

// unfinished tells whether the end is still to be read.
func (f *feed) unfinished() bool {
	return f.kernel.end == unfinished || f.programs.end == unfinished
}

// complete tells whether everything is there since the machine started.
func (f *feed) complete() bool {
	return f.whole && !f.kernel.forgot && !f.programs.forgot && !f.guestsMissed
}

func (f *feed) refresh(ctx context.Context) {
	done := make(chan bool, 1)
	go func() { // the one of the programs, at the same time
		defer func() {
			if recover() != nil {
				done <- false
			}
		}()
		args := slices.Concat(asking(Guests), asking(Fwupd), asking(Cefiro), []string{"-t", journald})
		done <- f.programs.next(ctx, f.h, f.boot, args, func(e *entry) (line, bool) {
			l := e.line(speakers[e.Name])
			if e.Name == journald {
				f.programs.forgot = f.programs.forgot || missedKernel.MatchString(l.text)
				return l, false
			}
			l.text = shorten(l.text)
			switch {
			case l.source == Guests:
				return l, aboutDevices.MatchString(l.text)
			case private.MatchString(l.text):
				return l, false
			}
			return l, l.source != ""
		})
	}()
	changed := f.readKernel(ctx)
	changed = <-done || changed
	f.journal = f.journal || f.programs.end != refused
	if f.guestsRead.IsZero() || f.boot == 0 && time.Since(f.guestsRead) > 15*time.Second {
		f.guestsRead = time.Now()
		changed = f.readGuests(ctx) || changed
	}
	if changed {
		f.lines = slices.Concat(f.kernel.lines, f.programs.lines, f.guests)
		f.turn++
	}
	f.read = time.Now()
}

// readKernel prefers the journal: it goes further back, and only the new is asked for. It
// tells whether there was something.
func (f *feed) readKernel(ctx context.Context) (changed bool) {
	want := func(e *entry) (line, bool) {
		l := e.line(Kernel)
		f.whole = f.whole || strings.HasPrefix(l.text, "Linux version")
		return l, concerning.MatchString(l.text)
	}
	if f.kernelFrom != "dmesg" {
		// A search is quicker, but it does not say how far it has looked. So it is only for
		// the first time, and after that all that is new is read.
		search := f.kernel.cursor == "" && f.kernel.end != refused
		if search {
			changed = f.kernel.next(ctx, f.h, f.boot, []string{"-k", "--case-sensitive=yes", "-g", relevant}, want)
		}
		if !search || f.kernel.end == refused { // some are built without searches
			changed = f.kernel.next(ctx, f.h, f.boot, []string{"-k"}, want) || changed
		}
		f.kernelFrom = "journalctl"
		if f.boot != 0 || f.kernel.end != refused {
			return changed
		}
	}
	return f.readRing(ctx) || changed
}

// readRing asks the kernel itself, which only remembers the latest.
func (f *feed) readRing(ctx context.Context) (changed bool) {
	start := booted(f.h)
	for _, onHost := range []bool{true, false} {
		var recent []string
		met := f.ring == ""
		r, err := eachLine(ctx, f.h, host.Cmd{Name: "dmesg", Args: []string{"-r"}, OnHost: onHost, Timeout: 4 * time.Second}, func(l string) {
			switch {
			case l == f.ring: // up to here it had been read
				recent, met = nil, true
			case strings.HasPrefix(l, "<"):
				recent = append(recent, l)
			}
		})
		if err != nil || r.Code != 0 || f.ring == "" && len(recent) == 0 {
			continue
		}
		// The ring overlaps the journal on the first fallback. Match the
		// timestamp and text so different events in the same ms survive.
		overlap := map[int64]map[string]bool{}
		if f.kernelFrom == "journalctl" {
			for _, l := range f.kernel.lines {
				if overlap[l.t] == nil {
					overlap[l.t] = map[string]bool{}
				}
				overlap[l.t][l.text] = true
			}
		}
		f.kernelFrom, f.kernel.end = "dmesg", complete
		f.kernel.forgot = f.kernel.forgot || !met // nobody saw what came after that one
		for _, x := range recent {
			f.ring = x
			l, ok := fromRing(x, start)
			f.whole = f.whole || strings.HasPrefix(l.text, "Linux version")
			if ok && !overlap[l.t][l.text] && concerning.MatchString(l.text) {
				f.kernel.add(l)
				changed = true
			}
		}
		return changed
	}
	f.kernel.end = refused
	if f.ring == "" { // with something from here already, the journal would say it twice
		f.kernelFrom = ""
	}
	return false
}

// eachLine runs a command that only reads, and hands over what it prints as it comes: a
// long answer is not cut, and what came before its time ran out is not lost.
func eachLine(ctx context.Context, h host.Host, c host.Cmd, f func(string)) (host.Result, error) {
	var mu sync.Mutex // what it says and its errors come at the same time
	c.Safe = true
	c.OnLine = func(l string) {
		mu.Lock()
		defer mu.Unlock()
		f(l)
	}
	return h.Run(ctx, c)
}

// entry is a record of the journal.
type entry struct {
	Cursor   string          `json:"__CURSOR"`
	Time     string          `json:"__REALTIME_TIMESTAMP"` // µs
	Priority string          `json:"PRIORITY"`
	Name     string          `json:"SYSLOG_IDENTIFIER"`
	Device   string          `json:"_KERNEL_DEVICE"` // "+pci:0000:03:00.0", "+auxiliary:xe.nvm.768", "c243:0"
	Message  json.RawMessage `json:"MESSAGE"`
}

func (e *entry) line(source string) line {
	us, _ := strconv.ParseInt(e.Time, 10, 64)
	prio, err := strconv.Atoi(e.Priority)
	if err != nil {
		prio = 6
	}
	dev := e.Device
	if strings.HasPrefix(dev, "+") {
		_, dev, _ = strings.Cut(dev, ":")
	}
	return line{t: us / 1000, prio: prio, source: source, text: e.text(), dev: dev}
}

// text of a message, which comes as a list of bytes when it is not plain text.
func (e *entry) text() string {
	var s string
	if json.Unmarshal(e.Message, &s) != nil {
		var b []byte
		var n []int
		if json.Unmarshal(e.Message, &n) != nil {
			return ""
		}
		for _, x := range n {
			b = append(b, byte(x))
		}
		s = string(b)
	}
	return strings.TrimSpace(strings.ToValidUTF8(s, "?"))
}

// next asks the journal for what there is after the last answer, and tells whether there
// was something wanted.
func (s *stream) next(ctx context.Context, h host.Host, boot int, args []string, want func(*entry) (line, bool)) (changed bool) {
	if boot != 0 && s.end == complete {
		return false
	}
	all := append([]string{"-b", strconv.Itoa(boot), "-q", "--no-pager", "-o", "json", "--all", "--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_KERNEL_DEVICE"}, args...)
	if s.cursor != "" {
		all = append(all, "--after-cursor="+s.cursor)
	}
	s.limit = cmp.Or(s.limit, 6*time.Second)
	from := s.cursor
	r, err := eachLine(ctx, h, host.Cmd{Name: "journalctl", Args: all, OnHost: true, Timeout: s.limit}, func(x string) {
		var e entry
		if json.Unmarshal([]byte(x), &e) != nil || e.Cursor == "" {
			return
		}
		s.cursor = e.Cursor
		if string(e.Message) == "null" { // too long to be told, which --all should prevent
			s.forgot = true
		}
		if l, wanted := want(&e); wanted && l.text != "" {
			s.add(l)
			changed = true
		}
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		s.end = unfinished
		if s.cursor == from {
			s.limit = longer(s.limit)
		}
	// A search without matches ends with 1 too, but then it says nothing.
	case err != nil || r.Code != 0 && (r.Code != 1 || strings.TrimSpace(r.Stderr) != ""):
		s.end = refused
	default:
		s.end = complete
	}
	return changed
}

// together is how close, in ms, the lines that say the same must be to be counted as one
// here, where nobody knows yet what Cefiro, or others, did in between.
const together = 10_000

// joins counts another line as this one again, if it says the same less than so many ms later.
// Whether the texts are alike has been seen already.
func (l *line) joins(o line, within int64) bool {
	if l.means != o.means || l.prio != o.prio || l.source != o.source || l.dev != o.dev || o.t < l.t || o.t-l.t >= within {
		return false
	}
	l.count, l.last = max(l.count, 1)+max(o.count, 1), max(l.last, o.t, o.last)
	return true
}

// add keeps a line, or counts it with the last one when it says the same.
func (s *stream) add(l line) {
	l.means = explain(l.text, l.prio)
	like := alike(l.text)
	if n := len(s.lines); n > 0 && like == s.like && s.lines[n-1].joins(l, together) {
		return
	}
	s.lines, s.like = append(s.lines, l), like
	if len(s.lines) < 2*kept {
		return
	}
	if s.lines, s.like = pack(s.lines), ""; len(s.lines) > kept {
		s.lines = trim(s.lines, kept, func(l *line) int { return weigh(l.level(), l.means != nil) })
		s.forgot = true
	}
}

// pack makes room without losing anything: what goes on repeating takes a line an hour. Not
// a single one, or an error would only be seen before the change that did not cure it.
func pack(all []line) []line {
	out, last := all[:0], ""
	for _, l := range all {
		like := alike(l.text)
		if n := len(out); n > 0 && like == last && out[n-1].joins(l, silence) {
			continue
		}
		out, last = append(out, l), like
	}
	return out
}

// ringLine may also say which task or processor wrote it.
var ringLine = regexp.MustCompile(`^<(\d+)>\[\s*(\d+)\.(\d+)\](?:\[\s*[TC]\d+\])?\s?(.*)$`)

// fromRing reads a line of "dmesg -r". The time there counts from the start.
func fromRing(s string, start int64) (line, bool) {
	m := ringLine.FindStringSubmatch(s)
	if m == nil {
		return line{}, false
	}
	prio, _ := strconv.Atoi(m[1])
	sec, _ := strconv.ParseInt(m[2], 10, 64)
	ms, _ := strconv.ParseInt((m[3] + "000")[:3], 10, 64)
	return line{t: start + sec*1000 + ms, prio: prio & 7, source: Kernel, text: strings.TrimSpace(m[4])}, true
}

// booted is when the machine started, in ms.
func booted(h host.Host) int64 {
	b, _ := h.ReadFile("/proc/stat")
	for l := range strings.Lines(string(b)) {
		if n, is := strings.CutPrefix(l, "btime "); is {
			s, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
			return s * 1000
		}
	}
	return 0
}

const libvirtLogs = "/var/log/libvirt/qemu"

var stamped = regexp.MustCompile(`^(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:?\d\d)?):? (.*)$`)

// dated reads the time with which a line begins: QEMU writes "…T10:00:00.000000Z" and
// libvirt "… 10:00:00.000+0000".
func dated(s string) (ms int64, ok bool) {
	s = strings.Replace(s, " ", "T", 1)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

const (
	mostGuests = 40
	endOfFile  = 64 << 10
	// farEnd is for the few that have said more than that in this period. virtlogd starts
	// another file before that size.
	farEnd = 3 << 20
)

// guestLog is what a guest has said since this period began, and maybe before. It is not
// whole when there was more than what could be read.
func (f *feed) guestLog(ctx context.Context, p string) (text string, whole bool) {
	for i, q := range []string{p, p + ".0", p + ".1"} { // virtlogd and logrotate set the previous one aside
		if i > 0 && !f.h.Exists(q) {
			continue
		}
		for size := endOfFile; ; size = farEnd {
			r, err := f.h.Run(ctx, host.Cmd{Name: "tail", Args: []string{"-c", strconv.Itoa(size), q}, OnHost: true, Safe: true, Timeout: 2 * time.Second})
			if err != nil || r.Code != 0 {
				return text, false
			}
			back, all := f.goesBack(r.Stdout), len(r.Stdout) < size
			if !back && !all && size < farEnd {
				continue
			}
			if text != "" && r.Stdout != "" && !strings.HasSuffix(r.Stdout, "\n") {
				text = r.Stdout + "\n" + text
			} else {
				text = r.Stdout + text
			}
			if back || !all {
				return text, back
			}
			break
		}
	}
	return text, true
}

// goesBack tells whether the log of a guest begins before this period does.
func (f *feed) goesBack(text string) bool {
	for l := range strings.Lines(text) {
		if m := stamped.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			if t, ok := dated(m[1]); ok {
				return t <= f.from
			}
		}
	}
	return false
}

// readGuests reads the logs of the guests of libvirt, which do not go to
// the system's log. It tells whether there is something else than before.
func (f *feed) readGuests(ctx context.Context) (changed bool) {
	names := host.Glob(f.h, libvirtLogs, "*.log")
	if len(names) == 0 || f.to == 0 {
		return false
	}
	var all []line
	missed := len(names) > mostGuests
	for _, p := range names[:min(len(names), mostGuests)] {
		text, whole := f.guestLog(ctx, p)
		s := stream{}
		at := int64(0)
		guest := strings.TrimSuffix(path.Base(p), ".log")
		for l := range strings.Lines(text) {
			l = strings.TrimSpace(l)
			if m := stamped.FindStringSubmatch(l); m != nil {
				if t, ok := dated(m[1]); ok {
					at, l = t, m[2]
				}
			}
			// The command line of a guest names its devices too, in a line of its own.
			if at < f.from || at >= f.to || len(l) > 1000 || strings.HasPrefix(l, "-") || !aboutDevices.MatchString(l) {
				continue
			}
			s.add(line{t: at, prio: 4, source: Guests, guest: guest, text: guest + ": " + l})
		}
		all = append(all, s.lines...)
		missed = missed || s.forgot || !whole
		if len(all) >= 2*kept {
			all = trim(all, kept, func(l *line) int { return weigh(l.level(), l.means != nil) })
			missed = true
		}
	}
	if len(all) > kept {
		all = trim(all, kept, func(l *line) int { return weigh(l.level(), l.means != nil) })
		missed = true
	}
	if missed == f.guestsMissed && slices.Equal(all, f.guests) {
		return false
	}
	f.guests, f.guestsMissed = all, missed
	return true
}

// readBoots lists the periods that the journal keeps.
func readBoots(ctx context.Context, h host.Host, limit time.Duration) ([]model.LogBoot, error) {
	s, err := host.Output(ctx, h, host.Cmd{Name: "journalctl", Args: []string{"--list-boots", "-q", "--no-pager", "-o", "json"}, OnHost: true, Timeout: limit})
	var list []struct {
		Index int   `json:"index"`
		First int64 `json:"first_entry"` // µs
		Last  int64 `json:"last_entry"`
	}
	out := []model.LogBoot{}
	if json.Unmarshal([]byte(s), &list) == nil {
		for _, b := range list {
			out = append(out, model.LogBoot{N: b.Index, First: b.First / 1000, Last: b.Last / 1000})
		}
	} else { // systemd before 254 only has it for people
		for l := range strings.Lines(s) {
			if w := strings.Fields(l); len(w) > 2 {
				if n, err := strconv.Atoi(w[0]); err == nil && n <= 0 {
					out = append(out, model.LogBoot{N: n})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b model.LogBoot) int { return b.N - a.N })
	return out[:min(len(out), 12)], err
}

// sources tells where the lines come from, and why there are none from a place.
func (f *feed) sources() []model.LogSource {
	b := " -b " + strconv.Itoa(f.boot)
	k := model.LogSource{ID: Kernel, Command: "journalctl -k" + b}
	if f.boot == 0 && f.kernelFrom != "journalctl" {
		k.Command = "dmesg"
	}
	shut := f.h.Info().Problem != "" // in a container that does not reach the host
	if f.kernel.end == refused {
		k.Reason = i18n.T("No se ha podido leer lo que dice el kernel. Se vuelve a intentar solo.", "What the kernel says could not be read. It is tried again by itself.")
		if shut {
			k.Reason = i18n.T("No se ha podido leer lo que dice el kernel. Dentro de un contenedor hacen falta «pid: host» y «privileged: true».", "What the kernel says could not be read. Inside a container, “pid: host” and “privileged: true” are needed.")
		}
	}
	out := []model.LogSource{k}
	for _, id := range []string{Guests, Fwupd, Cefiro} {
		x := model.LogSource{ID: id, Command: "journalctl" + b + " " + strings.Join(asking(id), " ")}
		switch {
		case id == Guests && f.h.Exists(libvirtLogs):
			x.Command = libvirtLogs + "/*.log"
			if f.to == 0 {
				x.Reason = i18n.T("El sistema no dice qué día fue ese arranque, y sin eso no se sabe qué líneas son de entonces.", "The system does not say when that start was, and without it there is no telling which lines belong to it.")
			}
		case f.programs.end != refused:
		case shut:
			x.Reason = i18n.T("No se ha podido leer. Dentro de un contenedor hacen falta «pid: host» y «privileged: true».", "It could not be read. Inside a container, “pid: host” and “privileged: true” are needed.")
		case f.journal || f.kernelFrom == "journalctl" && len(f.kernel.lines) > 0 || f.h.Exists("/run/log/journal") || f.h.Exists("/var/log/journal"):
			x.Reason = i18n.T("No se ha podido leer. Se vuelve a intentar solo.", "It could not be read. It is tried again by itself.")
		default:
			x.Reason, x.Command = i18n.T("Este sistema no guarda un registro con systemd, así que aquí solo está lo que dice el kernel.", "This system does not keep a systemd journal, so only what the kernel says is here."), ""
		}
		if id == Cefiro {
			x.Reason = i18n.Text{} // it always knows what it has done
		}
		out = append(out, x)
	}
	return out
}

func keys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
