// Package logs reads what the system writes about the cards, and says what it means.
package logs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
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
	"cefiro-gpu-manager/internal/pci"
)

// Sources.
const (
	Kernel = "kernel"
	Guests = "guests"
	Fwupd  = "fwupd"
	Cefiro = "cefiro"
)

// Levels, from what matters most to what matters least.
const (
	Serious = "serious"
	Warn    = "warn"
	Info    = "info"
	OK      = "ok"
)

const (
	// most lines are sent at once.
	most = 1500
	// kept is how many a source holds in memory for each boot.
	kept = 10000
	// fresh is how old what was read may be when somebody asks.
	fresh = 2 * time.Second
	// keep is how long the previous boots stay in memory: they do not change, but
	// they are big and are seldom looked at.
	keep = 5 * time.Minute
	// silence, in ms, is what makes a message another time that it happens, and not one more.
	silence = 3600_000
	// tooMany errors of the bus are worth a look, even if each of them was repaired.
	tooMany = 100
)

// line is one as it was written.
type line struct {
	t      int64 // ms
	prio   int   // of syslog: 0 is the worst, 7 the least
	source string
	text   string
	dev    string // the device it is about, when the journal knows
	guest  string // the machine whose own log it comes from
	means  *known // nil when nobody has explained it
	count  int    // when it was written more than once in a row
	last   int64  // when the last of them was
}

// level is what it means for the person.
func (l *line) level() string {
	if l.means != nil {
		return l.means.level
	}
	return byPriority(l.prio)
}

// Own is something that Cefiro did, which it tells itself.
type Own struct {
	T    time.Time
	GPU  string // "" when it is not about a card
	Text i18n.Text
	Bad  bool
}

// Reader keeps what it has read, to ask only for what is new.
type Reader struct {
	h   host.Host
	own func() []Own

	mu       sync.Mutex
	start    int64 // when the machine started
	boots    map[int]*feed
	list     []model.LogBoot
	next     time.Time     // when to read list again
	patience time.Duration // how long to wait for it
	unlisted bool          // it could not be read
}

// NewReader prepares the reading of the logs of a machine.
func NewReader(h host.Host, own func() []Own) *Reader {
	return &Reader{h: h, own: own, boots: map[int]*feed{}}
}

// Read returns what there is about a card in a boot: 0 is the current one.
func (r *Reader) Read(ctx context.Context, g *model.GPU, boot int, rev string) *model.Logs {
	// What is read is for whoever asks next too: it goes on if this one leaves. Every
	// command has its own time limit.
	ctx = context.WithoutCancel(ctx)
	now := time.Now()
	start := booted(r.h)

	r.mu.Lock()
	if d := start - r.start; d > 2000 || d < -2000 { // it is another boot, and they are counted from it
		r.boots, r.list, r.next = map[int]*feed{}, nil, time.Time{}
	}
	r.start = start
	needList := now.After(r.next)
	patience := cmp.Or(r.patience, 4*time.Second)
	r.mu.Unlock()

	if needList {
		r.readList(ctx, patience)
	}

	r.mu.Lock()
	for n, f := range r.boots {
		if n != 0 && n != boot && now.Sub(f.asked) > keep {
			delete(r.boots, n)
		}
	}
	f := r.boots[boot]
	if f == nil {
		// No other feed has had this turn: a page may ask with what it got from the one that
		// was here before the machine, or Cefiro, was restarted.
		f = &feed{h: r.h, boot: boot, turn: int(now.UnixNano())}
		r.boots[boot] = f
	}
	f.asked = now
	from, to := r.period(boot)
	boots := slices.Clone(r.list)
	unlisted := r.unlisted
	r.mu.Unlock()

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.to == 0 && to != 0 {
		f.guestsRead = time.Time{}
		f.read = time.Time{}
	}
	if f.read.IsZero() || !f.over() && time.Since(f.read) > fresh {
		f.from, f.to = from, to
		f.refresh(ctx)
	}
	return r.answer(g, f, rev, from, to, boots, unlisted)
}

// readList asks which boots the journal keeps. What was known stays if it cannot be read.
func (r *Reader) readList(ctx context.Context, patience time.Duration) {
	l, err := readBoots(ctx, r.h, patience)
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(l) > 0 || r.list == nil {
		r.list = l
	}
	r.unlisted = err != nil && len(r.list) == 0
	r.patience = patience
	r.next = time.Now().Add(time.Minute)
	if errors.Is(err, context.DeadlineExceeded) {
		r.patience, r.next = longer(r.patience), time.Now().Add(2*r.patience)
	}
}

// longer is how long to wait the next time for what did not have enough: a slow disk, or
// one that was asleep, would never have it if each try were like the first one.
func longer(d time.Duration) time.Duration { return min(2*d, 30*time.Second) }

// period is when a boot began and when the next one did, in ms: what was done in between
// belongs to it, also after the last thing that a hang let the journal write. Without
// dates it is empty, except for the current one, which then has everything.
func (r *Reader) period(boot int) (from, to int64) {
	first, last := map[int]int64{}, map[int]int64{}
	for _, b := range r.list {
		first[b.N], last[b.N] = b.First, b.Last
	}
	if r.start > 0 {
		first[0] = r.start
	}
	if boot == 0 {
		return first[0], math.MaxInt64
	}
	if first[boot] == 0 {
		return 0, 0
	}
	return first[boot], cmp.Or(first[boot+1], last[boot])
}

// done is what Cefiro did to a card in a boot.
func (r *Reader) done(g *model.GPU, from, to int64) []Own {
	if r.own == nil {
		return nil
	}
	var out []Own
	for _, o := range r.own() {
		if t := o.T.UnixMilli(); t >= from && t < to && (o.GPU == "" || o.GPU == g.BDF) {
			out = append(out, o)
		}
	}
	return out
}

// answer makes up what a card's owner sees out of all that was read.
func (r *Reader) answer(g *model.GPU, f *feed, rev string, from, to int64, boots []model.LogBoot, unlisted bool) *model.Logs {
	who, own := about(r.h, g, f.boot), r.done(g, from, to)
	out := &model.Logs{Lines: []model.LogLine{}, Means: map[string]model.LogMeaning{}, Sources: f.sources(), Boots: boots, Whole: f.complete(), More: f.unfinished(), Over: f.over()}
	out.Unlisted = unlisted && f.journal // without a journal there is no list to miss
	sum := fnv.New64a()
	fmt.Fprint(sum, f.boot, f.turn, *who, own, out.Sources, len(out.Boots), out.Unlisted, out.Whole, out.More, out.Over)
	out.Rev = strconv.FormatUint(sum.Sum64(), 36)
	if out.Rev == rev {
		return &model.Logs{Rev: rev, Same: true}
	}
	var all []model.LogLine
	for _, l := range f.lines {
		vf, sure := who.concerns(l)
		if sure == no {
			continue
		}
		x := model.LogLine{T: l.t, Source: l.source, Text: l.text, VF: vf, Level: l.level(), Count: l.count, Last: l.last, Unsure: sure == perhaps}
		if k := l.means; k != nil {
			id, m := k.meaning(x.Unsure)
			x.Topic, x.Means, out.Means[id] = k.topic(), id, m
		}
		if x.Unsure && x.Level == Serious {
			x.Level = Warn
		}
		all = append(all, x)
	}
	for _, o := range own {
		x := model.LogLine{T: o.T.UnixMilli(), Source: Cefiro, Level: Info, Topic: Cefiro, Own: &o.Text}
		if o.Bad {
			x.Level = Warn
		}
		all = append(all, x)
	}
	slices.SortStableFunc(all, func(a, b model.LogLine) int { return cmp.Compare(a.T, b.T) })
	all = gather(all)
	// What stands out is looked for before anything is left out.
	out.Found, out.Unknown, out.Failed = standOut(all, out.Means)
	out.Cut = max(0, len(all)-most)
	out.Lines = append(out.Lines, trim(all, most, func(l *model.LogLine) int { return weigh(l.Level, l.Means != "" || l.Own != nil) })...)
	return out
}

// standOut gathers what is worth a look, the worst first and then the latest, and counts
// the different messages that were written as warnings or errors and nobody has explained,
// and what Cefiro did and went wrong.
func standOut(all []model.LogLine, means map[string]model.LogMeaning) (found []model.LogFinding, unknown, failed int) {
	type key struct {
		means  string
		unsure bool
	}
	at, strange := map[key]int{}, map[string]bool{}
	found = []model.LogFinding{}
	left, repaired := leftOut(all), 0
	for _, l := range all {
		if l.Means == corrected {
			repaired += max(l.Count, 1)
		}
	}
	many := repaired > 0 && repaired+left[corrected] >= tooMany
	for _, l := range all {
		if many && l.Means == corrected {
			l.Level = Warn
		}
		switch {
		case l.Own != nil:
			if l.Level == Warn {
				failed++
			}
		case l.Means == "":
			if l.Level != OK {
				strange[l.Source+alike(l.Text)] = true
			}
		case (l.Level == Serious || l.Level == Warn) && !means[l.Means].Harmless:
			k := key{l.Means, l.Unsure}
			i, is := at[k]
			if !is {
				i, at[k] = len(found), len(found)
				found = append(found, model.LogFinding{Means: l.Means, Level: l.Level, Unwritten: left[l.Means], VFs: []int{}, Unsure: l.Unsure})
			}
			f := &found[i]
			f.Count += max(l.Count, 1)
			f.Last = max(f.Last, l.T, l.Last)
			if l.VF > 0 && !slices.Contains(f.VFs, l.VF) {
				f.VFs = append(f.VFs, l.VF)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b model.LogFinding) int {
		return cmp.Or(weigh(b.Level, true)-weigh(a.Level, true), cmp.Compare(b.Last, a.Last))
	})
	return found, len(strange), failed
}

const corrected = "pcie.corrected"

// unwritten is how many messages the kernel left out, and the function that would have
// written them.
var unwritten = regexp.MustCompile(`\b(aer|amd_iommu_report_page_fault|dmar_fault)(?:_\w+)?: (\d+) callbacks suppressed`)

// limited is what those functions tell of.
var limited = map[string]string{"aer": corrected, "amd_iommu_report_page_fault": "iommu.amd_fault", "dmar_fault": "iommu.intel_fault"}

// leftOut counts those messages by what they mean. They do not say whose they are, so they
// only count next to others of the card.
func leftOut(all []model.LogLine) map[string]int {
	out := map[string]int{}
	for _, l := range all {
		if m := unwritten.FindStringSubmatch(l.Text); m != nil {
			n, _ := strconv.Atoi(m[2])
			out[limited[m[1]]] += n * max(l.Count, 1)
		}
	}
	return out
}

// byPriority is for what nobody has explained. Whoever wrote it said how bad it was, but
// that is a poor guide: the kernel marks as errors many things that are not. So it is
// never called serious, and what was written as a warning is never called normal.
func byPriority(p int) string {
	switch {
	case p <= 2:
		return Warn
	case p <= 4:
		return Info
	}
	return OK
}

// weigh says how much a line would be missed.
func weigh(level string, explained bool) int {
	switch {
	case level == Serious:
		return 2
	case level == Warn, level == Info && !explained:
		return 1
	}
	return 0
}

// trim leaves n lines: the ones that matter least go first, and of those the oldest.
func trim[T any](all []T, n int, weight func(*T) int) []T {
	for w := 0; len(all) > n && w <= 2; w++ {
		extra := len(all) - n
		all = slices.DeleteFunc(all, func(l T) bool {
			if extra == 0 || weight(&l) != w {
				return false
			}
			extra--
			return true
		})
	}
	return all
}

// numbers are what changes between two lines that say the same. An address or a
// partition does not: it says who the line is about. Nor how many lines the kernel left out.
var numbers = regexp.MustCompile(`((?:[0-9a-f]{4}:)?[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b|\bVF\d+|\bmei\d+|\.(?:mei-gscfi|nvm)\.\d+|\b\d+ callbacks suppressed)|0x[0-9a-fA-F]+|\d+`)

// alike is the same for the lines that say the same.
func alike(text string) string { return numbers.ReplaceAllString(text, "$1#") }

// gather joins the lines that say the same several times in a row. After a long silence it
// has come back, and that is seen at its own time.
func gather(all []model.LogLine) []model.LogLine {
	var out []model.LogLine
	last := ""
	for _, l := range all {
		if l.Own != nil {
			out, last = append(out, l), ""
			continue
		}
		key := l.Source + strconv.Itoa(l.VF) + alike(l.Text)
		if n := len(out) - 1; n >= 0 && key == last && l.Means == out[n].Means && l.Level == out[n].Level && l.T >= out[n].T && l.T-max(out[n].T, out[n].Last) < silence {
			out[n].Count = max(out[n].Count, 1) + max(l.Count, 1)
			out[n].Last = max(out[n].Last, l.T, l.Last)
			continue
		}
		out = append(out, l)
		last = key
	}
	return out
}

// subject is a card, as the logs may call it.
type subject struct {
	bus   string         // "0000:03:", shared by the card and its VFs
	vfs   map[string]int // by address
	path  map[string]bool
	audio string
	names map[string]int // of the guests that have a partition
	// mei are the firmware channels of the machine, and whether each is the card's.
	mei     map[string]bool
	before  bool // it is about an earlier boot, when they may have had other numbers
	several bool // there is another card of this kind
}

func about(h host.Host, g *model.GPU, boot int) *subject {
	s := &subject{bus: g.BDF[:8], vfs: map[string]int{}, path: map[string]bool{}, audio: g.Audio, names: map[string]int{}, mei: map[string]bool{}, before: boot != 0}
	for _, v := range g.VFs {
		s.vfs[v.BDF] = v.N
		for _, u := range v.Users {
			for _, name := range []string{u.Name, u.ID} {
				if n, is := s.names[name]; is && n != v.N {
					s.names[name] = 0 // it has several, and does not say which
				} else {
					s.names[name] = v.N
				}
			}
		}
	}
	for _, u := range g.Users {
		if u.Kind == "vm" {
			s.names[u.Name], s.names[u.ID] = 0, 0
		}
	}
	delete(s.names, "")
	// The bridges it hangs from: a fault of the link is told by the slot.
	if t, err := h.Readlink(pci.Dev(g.BDF)); err == nil {
		for _, p := range strings.Split(path.Clean(t), "/") {
			if pci.IsBDF(p) {
				s.path[p] = true
			}
		}
	}
	for _, p := range host.Glob(h, "/sys/class/mei", "mei*") {
		if t, err := h.Readlink(p); err == nil {
			ours := strings.Contains(t, "/"+g.BDF+"/")
			s.mei[path.Base(p)] = ours
			s.several = s.several || !ours && strings.Contains(t, ".mei-gscfi.")
		}
	}
	return s
}

var (
	address = regexp.MustCompile(`\b[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]\b`)
	// shortAddress is how the IOMMU and the interrupts write it.
	shortAddress = regexp.MustCompile(`\b([0-9a-f]{2}:)[0-9a-f]{2}\.[0-7]\b`)
	// theIOMMU gives its own address, which is that of no card.
	theIOMMU    = regexp.MustCompile(`IOMMU [0-9a-f:.]+`)
	partition   = regexp.MustCompile(`\bVF(\d+)\b`)
	auxiliary   = regexp.MustCompile(`\b(?:xe|i915)\.[a-z-]+\.\d+`)
	channel     = regexp.MustCompile(`\bmei (mei\d+): `)
	intelGSC    = regexp.MustCompile(`(?i)igsc|intel.?gsc`)
	otherDriver = regexp.MustCompile(`\b(?:amdgpu|radeon|nouveau|nvidia|i915|ast|mgag200|virtio|bochs|simpledrm|simple-framebuffer|vc4|hyperv)`)
)

// certainty is how sure it is that a line is about the card.
type certainty int

const (
	no      certainty = iota
	perhaps           // the line does not say which device, or which machine, it is about
	yes
)

// concerns tells whether a line is about the card or about something that affects it,
// and about which partition: 0 when it names several, as "VF1..VF4".
func (s *subject) concerns(l line) (vf int, sure certainty) {
	dev, text := spellOut(l.dev), spellOut(theIOMMU.ReplaceAllString(l.text, ""))
	if n, is := s.vfs[dev]; is {
		return n, yes
	}
	for i, m := range partition.FindAllStringSubmatch(l.text, -1) {
		n, _ := strconv.Atoi(m[1])
		if i > 0 && n != vf {
			vf = 0
			break
		}
		vf = n
	}
	if s.has(dev) {
		return vf, yes
	}
	if m := address.FindAllString(text, -1); len(m) > 0 {
		named := 0
		for _, a := range m {
			n, is := s.vfs[a]
			switch {
			case is && named != 0 && n != named:
				return 0, yes
			case is:
				named, sure = n, yes
			case s.has(a):
				sure = yes
			}
		}
		return cmp.Or(named, vf), sure
	}
	if m := shortAddress.FindStringSubmatch(text); m != nil && m[1] != s.bus[5:] {
		return 0, no
	}
	if m := channel.FindStringSubmatch(text); m != nil {
		return 0, s.controller(m[1])
	}
	if dev != "" && !strings.Contains(text, "AMD-Vi") && !strings.Contains(text, "DMAR") {
		return 0, no // of another device, which the line does not name
	}
	switch {
	case l.source == Guests:
		return s.guest(l)
	case l.source == Fwupd && !s.several && intelGSC.MatchString(text):
		return 0, yes
	case l.source == Fwupd && l.means == nil && !intelGSC.MatchString(text):
		return 0, no // fwupd looks after many other devices
	case l.source == Fwupd:
		return 0, perhaps
	case otherDriver.MatchString(l.text):
		return 0, no
	}
	return vf, yes
}

// guest is for what a machine, or whoever runs them, says without naming a device.
func (s *subject) guest(l line) (int, certainty) {
	for n, vf := range s.names {
		if l.guest == n || strings.HasPrefix(l.text, n+": ") {
			return vf, yes
		}
	}
	if l.guest == "" && l.means != nil {
		return 0, perhaps
	}
	return 0, no
}

// controller is for what the kernel says of "mei0", which may be the security controller
// of the card, that of another one, or the one of the board.
func (s *subject) controller(name string) certainty {
	ours, known := s.mei[name]
	if known && !s.before {
		if ours {
			return yes
		}
		return no
	}
	others := s.several
	for _, ours := range s.mei {
		others = others || !ours
	}
	if others {
		return perhaps
	}
	return yes
}

// has tells whether an address is the card's, or of something that hangs with it.
func (s *subject) has(a string) bool {
	return a != "" && (strings.HasPrefix(a+":", s.bus) || a == s.audio || s.path[a])
}

// spellOut writes the address of the card where a line has it as a number: the parts that
// xe leaves to other drivers are called "xe.mei-gscfi.768", which is 0000:03:00.0.
func spellOut(s string) string {
	if !strings.Contains(s, "xe.") && !strings.Contains(s, "i915.") {
		return s
	}
	return auxiliary.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseUint(m[strings.LastIndexByte(m, '.')+1:], 10, 48)
		if err != nil {
			return m
		}
		return fmt.Sprintf("%04x:%02x:%02x.%d", n>>16, n>>8&0xff, n>>3&0x1f, n&7)
	})
}
