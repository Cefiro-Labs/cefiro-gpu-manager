package logs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

const began = 1766490000 // when the machine of these tests started, in s

// machine is one that only has what is read here.
type machine struct {
	host.Host
	kernel, programs string            // what its journal says of the current boot
	refuse           bool              // the journal cannot be read
	slow             int               // how many entries it has time to give, 0 for all
	ring             string            // of dmesg
	guests           map[string]string // the logs of libvirt
	boots            string
	later            int           // how long after the usual it started, in s
	first, list      time.Duration // what its journal needs for the first entry, and for the boots
	problem          string        // of the container
	mu               sync.Mutex    // two are asked at the same time
	asked            [][]string
}

var (
	message = regexp.MustCompile(`"MESSAGE":"[^"]*"`)
	named   = regexp.MustCompile(`"SYSLOG_IDENTIFIER":"([^"]*)"`)
)

func (m *machine) Run(ctx context.Context, c host.Cmd) (r host.Result, err error) {
	if err := ctx.Err(); err != nil {
		return r, err
	}
	switch {
	case m.problem != "" && c.OnHost:
		return r, errors.New("the container lacks access")
	case c.Name == "tail":
		s := m.guests[c.Args[2]]
		n, _ := strconv.Atoi(c.Args[1])
		r.Stdout = s[max(0, len(s)-n):]
	case c.Name == "dmesg" && m.ring != "":
		r.Stdout = m.ring
	case c.Name != "journalctl" || m.refuse:
		return host.Result{Code: 1, Stderr: "it cannot be read"}, nil
	case slices.Contains(c.Args, "--list-boots"):
		if c.Timeout < m.list {
			return r, context.DeadlineExceeded
		}
		r.Stdout = m.boots
	default:
		m.mu.Lock()
		m.asked = append(m.asked, c.Args)
		m.mu.Unlock()
		if c.Timeout < m.first {
			return r, context.DeadlineExceeded
		}
		s := m.kernel
		if !slices.Contains(c.Args, "-k") {
			var b strings.Builder
			for l := range strings.Lines(m.programs) { // only those that it is asked for
				if slices.Contains(c.Args, named.FindStringSubmatch(l)[1]) {
					b.WriteString(l)
				}
			}
			s = b.String()
		}
		if last := c.Args[len(c.Args)-1]; strings.HasPrefix(last, "--after-cursor=") {
			_, s, _ = strings.Cut(s, `"`+strings.TrimPrefix(last, "--after-cursor=")+`"`)
			_, s, _ = strings.Cut(s, "\n")
		}
		s = message.ReplaceAllStringFunc(s, func(x string) string { // as journalctl does with the long ones
			if len(x) > 4096 && !slices.Contains(c.Args, "--all") {
				return `"MESSAGE":null`
			}
			return x
		})
		if l := slices.Collect(strings.Lines(s)); m.slow > 0 && len(l) > m.slow {
			s, err = strings.Join(l[:m.slow], ""), context.DeadlineExceeded
		}
		r.Stdout = s
	}
	if c.OnLine != nil {
		for l := range strings.Lines(r.Stdout) {
			c.OnLine(strings.TrimRight(l, "\n"))
		}
	}
	return r, err
}

func (m *machine) ReadFile(p string) ([]byte, error) {
	if p == "/proc/stat" {
		return fmt.Appendf(nil, "btime %d\n", began+m.later), nil
	}
	return nil, fs.ErrNotExist
}

func (m *machine) ReadDir(p string) (out []string, err error) {
	for k := range m.guests {
		if name, is := strings.CutPrefix(k, p+"/"); is {
			out = append(out, name)
		}
	}
	return out, nil
}
func (m *machine) Exists(p string) bool {
	_, is := m.guests[p]
	return is || p == libvirtLogs && m.guests != nil
}
func (m *machine) Readlink(string) (string, error) { return "", fs.ErrNotExist }
func (m *machine) Info() host.Info                 { return host.Info{Problem: m.problem} }

// says is an entry of the journal, so many seconds after the start.
func says(at, prio int, name, dev, text string) string {
	return fmt.Sprintf(`{"__CURSOR":"c%s%d","__REALTIME_TIMESTAMP":"%d000000","PRIORITY":"%d","SYSLOG_IDENTIFIER":%q,"_KERNEL_DEVICE":%q,"MESSAGE":%q}`+"\n", name, at, began+at, prio, name, dev, text)
}

const (
	b50    = "0000:03:00.0"
	pciB50 = "+pci:" + b50
	wedged = "xe " + b50 + ": [drm] *ERROR* CRITICAL: Xe has declared device " + b50 + " as wedged."
)

var firstLine = says(0, 5, "kernel", "", "Linux version 7.2.5")

func read(t *testing.T, r *Reader, boot int) *model.Logs {
	t.Helper()
	g := &model.GPU{BDF: b50, VFs: []*model.VF{{N: 1, BDF: "0000:03:00.1", Users: []model.User{{Kind: "vm", ID: "win11", Name: "win11"}}}}}
	for _, f := range r.boots { // as if some time had gone by
		f.read, f.guestsRead = f.read.Add(-time.Minute), f.guestsRead.Add(-time.Minute)
	}
	r.next = time.Time{}
	return r.Read(t.Context(), g, boot, "")
}

func found(l *model.Logs) (out []string) {
	for _, f := range l.Found {
		out = append(out, f.Means+" "+f.Level)
	}
	return out
}

// here runs the commands on this machine.
type here struct{ host.Host }

func (h here) Run(ctx context.Context, c host.Cmd) (host.Result, error) {
	c.OnHost = false
	// This fixture verifies all 12,000 entries. The separate slow-reader
	// tests exercise the production deadline and cursor.
	if testing.CoverMode() != "" {
		c.Timeout *= 6
	}
	return h.Host.Run(ctx, c)
}

// A long earlier start is read to its end, where the hang is: more lines than are kept, and
// more text than a command may give at once.
func TestTheEndOfALongStart(t *testing.T) {
	dir := t.TempDir()
	err := os.WriteFile(dir+"/journalctl", []byte(`#!/bin/sh
case "$*" in *list-boots*) exit 1;; *" -k "*) ;; *) exit 0;; esac
awk 'BEGIN { pad = sprintf("%400s", ""); for (i = 0; i < 12000; i++) {
	m = "vfio-pci 0000:03:00.1: AMD-Vi: Event logged [IO_PAGE_FAULT domain=0x0021 address=0xfd" i " flags=0x0020]"
	if (i == 0) m = "Linux version 7.2.5"
	if (i == 11999) m = "`+wedged+`"
	printf "{\"__CURSOR\":\"s=0a1b2c3d4e5f60718293a4b5c6d7e8f9;i=%d\",\"__REALTIME_TIMESTAMP\":\"%d000\",\"_KERNEL_DEVICE\":\"+pci:0000:03:00.1\",\"PRIORITY\":\"4\",\"MESSAGE\":\"%s\",\"PAD\":\"%s\"}\n", i, 1766400000000 + i, m, pad } }'
`), 0o755)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	l := read(t, NewReader(here{host.NewReal("/")}, nil), -1)
	if got := found(l); !slices.Equal(got, []string{"hang.wedged serious", "iommu.amd_fault warn"}) || !l.Whole || l.More {
		t.Fatalf("%v, whole %v, more %v, %d lines", got, l.Whole, l.More, len(l.Lines))
	}
	if n := l.Found[1].Count; n != 11998 {
		t.Errorf("%d faults", n)
	}
}

// When there is no time to read it all, it says so and goes on from there.
func TestReadingLittleByLittle(t *testing.T) {
	m := &machine{slow: 2, kernel: firstLine + says(1, 6, "kernel", pciB50, "xe "+b50+": [drm] Running in SR-IOV PF mode") +
		says(2, 6, "kernel", pciB50, "xe "+b50+": [drm] PF: Enabled 3 of 12 VFs") + says(3, 3, "kernel", pciB50, wedged)}
	r := NewReader(m, nil)
	if l := read(t, r, -1); !l.More || l.Over || len(l.Lines) != 2 || len(l.Found) != 0 {
		t.Errorf("first look: %+v", l)
	}
	if l := read(t, r, -1); l.More || !l.Over || len(l.Lines) != 4 || len(l.Found) != 1 {
		t.Errorf("second look: %+v", l)
	}
	n := len(m.asked)
	if read(t, r, -1); len(m.asked) != n {
		t.Errorf("a start that is over was read again: %q", m.asked[n:])
	}
}

// Only the first question searches the whole journal.
func TestOnlyTheNewIsAskedFor(t *testing.T) {
	m := &machine{kernel: firstLine}
	r := NewReader(m, nil)
	read(t, r, 0)
	m.asked = nil
	m.kernel += says(5, 3, "kernel", pciB50, wedged)
	if l := read(t, r, 0); len(l.Lines) != 2 {
		t.Errorf("%+v", l.Lines)
	}
	for _, a := range m.asked {
		if slices.Contains(a, "-k") && (slices.Contains(a, "-g") || !slices.Contains(a, "--after-cursor=ckernel0")) {
			t.Errorf("asked %q", a)
		}
	}
}

// What could not be read is not taken for nothing, and is tried again.
func TestAFailureIsNotSilence(t *testing.T) {
	m := &machine{refuse: true, kernel: firstLine + says(1, 3, "kernel", pciB50, wedged)}
	r := NewReader(m, nil)
	for _, boot := range []int{0, -1} {
		if l := read(t, r, boot); l.Sources[0].Reason.Empty() || l.Whole {
			t.Errorf("boot %d: %+v", boot, l)
		}
	}
	m.refuse = false
	for _, boot := range []int{0, -1} {
		if l := read(t, r, boot); !l.Sources[0].Reason.Empty() || !l.Whole || len(l.Found) != 1 {
			t.Errorf("boot %d, once it can: %+v", boot, l)
		}
	}

	// Whoever asks may leave before the end: it is read all the same.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if l := NewReader(m, nil).Read(ctx, &model.GPU{BDF: b50}, -1, ""); len(l.Found) != 1 {
		t.Errorf("%+v", l)
	}
}

// What matters is found and shown however much comes after it.
func TestNothingThatMattersIsCut(t *testing.T) {
	var b strings.Builder
	b.WriteString(firstLine + says(1, 3, "kernel", pciB50, wedged) + says(2, 3, "kernel", pciB50, "xe "+b50+": [drm] *ERROR* something new"))
	for i := range 400 {
		for _, x := range []string{"pcieport 0000:02:01.0: AER: Correctable error message received from " + b50, "xe " + b50 + ": PCIe Bus Error: severity=Correctable, type=Physical Layer, (Receiver ID)",
			"xe " + b50 + ":   device [8086:e212] error status/mask=00000001/00002000", "xe " + b50 + ":    [ 0] RxErr                  (First)"} {
			b.WriteString(says(3+i, 4, "kernel", pciB50, x))
		}
	}
	l := read(t, NewReader(&machine{kernel: b.String()}, nil), 0)
	if !slices.Equal(found(l), []string{"hang.wedged serious", "pcie.corrected warn"}) || l.Unknown != 1 || len(l.Lines) != most || l.Cut != 1603-most {
		t.Fatalf("%v, %d unknown, %d lines, %d cut", found(l), l.Unknown, len(l.Lines), l.Cut)
	}
	if l.Lines[0].Means != "hang.wedged" || l.Lines[1].Text != "xe "+b50+": [drm] *ERROR* something new" {
		t.Errorf("begins with %+v", l.Lines[:2])
	}
}

func TestNotEverythingIsKeptForEver(t *testing.T) {
	s := stream{}
	s.add(line{prio: 3, text: wedged})
	for i := range 2 * kept {
		s.add(line{prio: 6, text: strings.Repeat("x", i%7+1)})
	}
	if len(s.lines) >= 2*kept || !s.forgot || s.lines[0].text != wedged {
		t.Errorf("%d lines, forgot %v, begins with %+v", len(s.lines), s.forgot, s.lines[0])
	}
}

// What repeats for days does not push out the rest, and it is still seen where it comes
// back after a change.
func TestWhatRepeatsForDays(t *testing.T) {
	const why = "start failed: command '/usr/bin/kvm -id 107 … vfio-pci,host=0000:03:00.1 …' failed: got timeout"
	after := func(n, every int, name, text string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(says(100+i*every, 4, name, "", text))
		}
		return b.String()
	}
	hung := &machine{kernel: firstLine, programs: says(1, 3, "pvedaemon", "", why) + after(31000, 11, "pvestatd", "VM 105 qmp command failed - VM 105 qmp command 'query-proxmox-support' failed - got timeout")}
	if l := read(t, NewReader(hung, nil), 0); !l.Whole || len(l.Lines) != 2 || l.Lines[1].VF != 1 {
		t.Errorf("whole %v, %+v", l.Whole, l.Lines)
	}
	const change = 100 + 12000*60 + 30
	own := func() []Own { return []Own{{T: time.Unix(began+change, 0), GPU: b50, Text: i18n.Same("x")}} }
	odd := &machine{kernel: firstLine + says(1, 4, "kernel", pciB50, "vfio-pci "+b50+": not ready 1023ms after FLR; waiting") + after(21000, 60, "kernel", "xe "+b50+": [drm] something new")}
	l := read(t, NewReader(odd, own), 0)
	if !l.Whole || !slices.Equal(found(l), []string{"pcie.not_ready warn"}) || len(l.Lines) != 5 || l.Lines[3].Own == nil || l.Lines[2].Count+l.Lines[4].Count != 21000 {
		t.Fatalf("whole %v, %v, %+v", l.Whole, found(l), l.Lines)
	}
	if came := l.Lines[len(l.Lines)-1].T - l.Lines[3].T; came <= 0 || came > silence {
		t.Errorf("it is seen again %d ms after the change", came)
	}
}

// Where a guest that starts with the machine says that it could not is not where one that
// was started by hand does.
func TestAMachineThatStartsWithTheHost(t *testing.T) {
	for _, who := range []string{"pve-guests", "pve-ha-lrm"} {
		l := read(t, NewReader(&machine{kernel: firstLine, programs: says(30, 3, who, "", "start failed: command '/usr/bin/kvm -id 107 -device vfio-pci,host=0000:03:00.1' failed: got timeout")}, nil), 0)
		if len(l.Lines) != 2 || l.Lines[1].VF != 1 || l.Lines[1].Source != Guests || !strings.Contains(l.Sources[1].Command, " -t "+who) {
			t.Errorf("%s: %+v", who, l.Lines)
		}
	}
}

// When the kernel writes more than the journal can take, nobody knows what the rest said.
func TestTheJournalMissedSome(t *testing.T) {
	for text, whole := range map[string]bool{
		"Missed 495 kernel messages":                             false,
		"Suppressed 1200 messages from docker-nextcloud.service": true, // none of ours
		"Runtime Journal (/run/log/journal/0a1b) is 8M, max 64M": true,
	} {
		l := read(t, NewReader(&machine{kernel: firstLine, programs: says(5, 5, "systemd-journald", "", text)}, nil), 0)
		if l.Whole != whole || len(l.Lines) != 1 {
			t.Errorf("%s: whole %v, %+v", text, l.Whole, l.Lines)
		}
	}
}

func TestWhatNobodyHasExplained(t *testing.T) {
	m := &machine{kernel: firstLine +
		says(1, 3, "kernel", pciB50, "xe "+b50+": [drm] *ERROR* something new: 7") +
		says(2, 6, "kernel", pciB50, "xe "+b50+": [drm] something usual") +
		says(3, 3, "kernel", pciB50, "xe "+b50+": [drm] *ERROR* something new: 8") +
		says(4, 4, "kernel", pciB50, "xe "+b50+": [drm] something odd")}
	own := func() []Own { return []Own{{T: time.Unix(began+9, 0), Text: i18n.T("x", "x"), Bad: true}} }
	if l := read(t, NewReader(m, own), 0); l.Unknown != 2 || l.Failed != 1 || len(l.Found) != 0 {
		t.Errorf("%d unknown, %d failed, %v", l.Unknown, l.Failed, l.Found)
	}
	m.kernel = firstLine + says(1, 1, "kernel", "", "BUG: kernel NULL pointer dereference, address: 0000000000000010") + says(2, 4, "kernel", "", "RIP: 0010:xe_vm_bind_ioctl+0x1a2/0x900 [xe]")
	l := read(t, NewReader(m, nil), 0)
	if !slices.Equal(found(l), []string{"hang.oops serious"}) || l.Unknown != 0 || l.Lines[2].Level != Info {
		t.Errorf("%v, %+v", found(l), l.Lines)
	}
}

// A line that does not say who it is about is told apart, and is never called serious.
func TestUnsure(t *testing.T) {
	l := read(t, NewReader(&machine{kernel: firstLine, programs: says(1, 4, "fwupd", "", "failed to update Unifying Receiver: failed to wait for reconnect") +
		says(2, 4, "fwupd", "", "failed to update "+b50+": device did not reset") + says(3, 3, "QEMU", "", "kvm: error: kvm run failed Bad address")}, nil), 0)
	if !slices.Equal(found(l), []string{"vm.fwupd serious", "vm.kvm_run warn", "vm.fwupd warn"}) || l.Found[0].Unsure || !l.Found[1].Unsure || !l.Found[2].Unsure {
		t.Errorf("%+v", l.Found)
	}
}

func TestTheLogsOfTheMachines(t *testing.T) {
	const ran = "char device redirected to /dev/pts/0 (label charserial0)\nerror: kvm run failed Bad address\n"
	for _, c := range []struct {
		name, text string
		lines      int
	}{
		{"win11", "2025-12-24 10:00:00.000+0000: starting up libvirt version: 11.0.0\n" + ran, 1},
		{"win11", "2025-12-24T10:00:00.000000Z qemu-system-x86_64: warning: x\n" + ran, 1},
		{"win11", "2025-11-24 10:00:00.000+0000: starting up libvirt version: 11.0.0\n" + ran, 0}, // before the start
		{"nas", "2025-12-24 10:00:00.000+0000: starting up libvirt version: 11.0.0\n" + ran, 0},   // it does not have the card
	} {
		m := &machine{kernel: firstLine, guests: map[string]string{libvirtLogs + "/" + c.name + ".log": c.text}}
		l := read(t, NewReader(m, nil), 0)
		n := 0
		for _, x := range l.Lines {
			if x.Source == Guests {
				n++
				if x.VF != 1 || x.Level != Serious || x.T != 1766570400000 {
					t.Errorf("%+v", x)
				}
			}
		}
		if n != c.lines || !l.Whole {
			t.Errorf("%s, %.30s: %d lines, whole %v", c.name, c.text, n, l.Whole)
		}
	}
}

// What a machine has said since the start may be a lot, and in two files. When it is too
// much to read, that is said.
func TestALongLogOfAMachine(t *testing.T) {
	const log = libvirtLogs + "/win11.log"
	day := func(n int) string {
		return time.Unix(began, 0).AddDate(0, 0, n).UTC().Format("2006-01-02 15:04:05.000+0000") + ": starting up\n"
	}
	bad := "error: kvm run failed Bad address\n"
	long := func(n int) string { return strings.Repeat("something\n", n/10) }
	for name, c := range map[string]struct {
		guests map[string]string
		found  int
		whole  bool
	}{
		"longer than usual":            {map[string]string{log: day(-9) + bad + day(1) + bad + long(endOfFile) + day(2)}, 1, true},
		"all of it is from this start": {map[string]string{log: day(1) + bad + long(endOfFile) + day(2)}, 1, true},
		"set aside by logrotate":       {map[string]string{log: day(3), log + ".1": day(-9) + bad + day(1) + bad + long(endOfFile) + day(2)}, 1, true},
		"set aside by virtlogd":        {map[string]string{log: "", log + ".0": day(1) + bad}, 1, true},
		"the other one is not needed":  {map[string]string{log: day(-1) + day(1), log + ".0": day(1) + bad}, 0, true},
		"too long":                     {map[string]string{log: day(1) + bad + long(farEnd) + day(2)}, 0, false},
		"too long, without any date":   {map[string]string{libvirtLogs + "/nas.log": long(farEnd + 10)}, 0, false},
	} {
		l := read(t, NewReader(&machine{kernel: firstLine, guests: c.guests}, nil), 0)
		if len(l.Found) != c.found || c.found > 0 && l.Found[0].Count != 1 || l.Whole != c.whole {
			t.Errorf("%s: %+v, whole %v", name, l.Found, l.Whole)
		}
	}
}

// Each start has what happened in it.
func TestPeriods(t *testing.T) {
	day := func(n int) time.Time { return time.Unix(began, 0).Add(time.Duration(24*n) * time.Hour) }
	own := func() (out []Own) {
		for _, n := range []int{-30, -3, -1, 1} {
			out = append(out, Own{T: day(n), GPU: b50, Text: i18n.Same(fmt.Sprint(n))})
		}
		return out
	}
	did := func(r *Reader, boot int) (out []string) {
		for _, x := range read(t, r, boot).Lines {
			if x.Own != nil {
				out = append(out, x.Own.EN)
			}
		}
		return out
	}
	// It hung on the second day, and what was done just before never reached the journal.
	m := &machine{kernel: firstLine, boots: fmt.Sprintf(`[{"index":-1,"first_entry":%d,"last_entry":%d},{"index":0,"first_entry":%d,"last_entry":%d}]`,
		day(-4).UnixMicro(), day(-2).UnixMicro(), day(0).UnixMicro(), day(1).UnixMicro())}
	m.guests = map[string]string{libvirtLogs + "/win11.log": day(-3).UTC().Format("2006-01-02 15:04:05.000+0000") + ": starting up\nerror: kvm run failed Bad address\n"}
	r := NewReader(m, own)
	if a, b := did(r, 0), did(r, -1); !slices.Equal(a, []string{"1"}) || !slices.Equal(b, []string{"-3", "-1"}) {
		t.Errorf("now %q, before %q", a, b)
	}
	if a, b := found(read(t, r, 0)), found(read(t, r, -1)); len(a) != 0 || !slices.Equal(b, []string{"vm.kvm_run serious"}) {
		t.Errorf("now %q, before %q", a, b)
	}
	// An older systemd does not say when they were.
	m.boots = "-1 0a1b2c Mon 2025-12-22 10:00:00 CET—Tue 2025-12-23 09:00:00 CET\n 0 1a1b2c Tue 2025-12-23 10:00:00 CET—Wed 2025-12-24 09:00:00 CET\n"
	r = NewReader(m, own)
	if a, b := did(r, 0), did(r, -1); !slices.Equal(a, []string{"1"}) || len(b) != 0 {
		t.Errorf("without dates: now %q, before %q", a, b)
	}
}

// Without a journal, dmesg gives everything each time, but only the new is added.
func TestRing(t *testing.T) {
	m := &machine{refuse: true, ring: "<5>[    0.000000][    T0] Linux version 7.2.5\n<4>[   10.250000] mei_gsc xe.mei-gscfi.2816: wait hw ready failed\n<6>[   11.000000] vfio-pci 0000:03:00.1: resetting\n"}
	r := NewReader(m, nil)
	if l := read(t, r, 0); len(l.Lines) != 2 || !l.Whole || !l.Sources[0].Reason.Empty() || l.Sources[1].Reason.Empty() || l.Lines[1].T != began*1000+11000 {
		t.Errorf("%+v", l)
	}
	// By now it has forgotten the first ones.
	m.ring = "<6>[   11.000000] vfio-pci 0000:03:00.1: resetting\n<3>[   20.000000] " + wedged + "\n"
	if l := read(t, r, 0); len(l.Lines) != 3 || !l.Whole || len(l.Found) != 1 {
		t.Errorf("%+v", l)
	}
	// The last one that was read is gone too: what came after it was never seen.
	gap := NewReader(&machine{refuse: true, ring: "<5>[    0.000000] Linux version 7.2.5\n" + m.ring}, nil)
	if l := read(t, gap, 0); len(l.Lines) != 3 || !l.Whole {
		t.Errorf("%+v", l)
	}
	gap.h.(*machine).ring = "<6>[ 9000.000000] usb 1-1: new device\n"
	for range 2 {
		if l := read(t, gap, 0); len(l.Lines) != 3 || l.Whole {
			t.Errorf("%+v", l)
		}
	}
	// It fails once, and then goes on.
	ring := m.ring
	m.ring = ""
	if l := read(t, r, 0); len(l.Lines) != 3 || l.Sources[0].Reason.Empty() {
		t.Errorf("%+v", l)
	}
	m.ring, m.refuse, m.kernel = ring, false, firstLine
	if l := read(t, r, 0); len(l.Lines) != 3 || !l.Sources[0].Reason.Empty() {
		t.Errorf("%+v", l)
	}
}

// The security controller is not a PCI device, and the journal gives it another name.
func TestTheSecurityController(t *testing.T) {
	const gone = "reset: reached maximal consecutive resets: disabling the device"
	for dev, x := range map[string]struct {
		text string
		n    int
	}{
		"+auxiliary:xe.mei-gscfi.768":  {"mei_gsc xe.mei-gscfi.768: " + gone, 1},
		"+auxiliary:xe.mei-gscfi.2816": {"mei_gsc xe.mei-gscfi.2816: " + gone, 0}, // of the one at 0b:00.0
		"c243:0":                       {"mei mei0: " + gone, 1},                  // from 6.18
	} {
		l := read(t, NewReader(&machine{kernel: firstLine + says(1, 3, "kernel", dev, x.text)}, nil), 0)
		if len(l.Found) != x.n || x.n > 0 && (l.Found[0].Means != "fwup.disabled" || l.Found[0].Level != Serious) {
			t.Errorf("%s: %+v", dev, l.Found)
		}
	}
}

// What a page got before Cefiro, or the machine, was restarted is not what there is now.
func TestAnotherStartIsNotTheSame(t *testing.T) {
	m := &machine{kernel: firstLine}
	g := &model.GPU{BDF: b50}
	r := NewReader(m, nil)
	had := r.Read(t.Context(), g, 0, "")
	if l := r.Read(t.Context(), g, 0, had.Rev); !l.Same {
		t.Error("the same was sent twice")
	}
	m.kernel += says(5, 3, "kernel", pciB50, wedged)
	if l := NewReader(m, nil).Read(t.Context(), g, 0, had.Rev); l.Same || len(l.Found) != 1 {
		t.Errorf("after Cefiro was restarted: %+v", l)
	}
	m.later = 3600
	if l := r.Read(t.Context(), g, 0, had.Rev); l.Same || len(l.Found) != 1 {
		t.Errorf("after the machine was restarted: %+v", l)
	}
}

// Whoever looks at whether a change helped must see that the error came back.
func TestWhatComesBackIsSeenAgain(t *testing.T) {
	const late = "xe " + b50 + ": [drm] GT0: Timedout job: seqno=1, lrc_seqno=1, guc_id=2, flags=0x0 in python [1]"
	job := func(at ...int) (s string) {
		for _, x := range at {
			s += says(x, 5, "kernel", pciB50, late)
		}
		return s
	}
	for _, c := range []struct {
		at     []int
		change int
		want   string // the count of each line, and "own"
	}{
		{[]int{100, 8000}, 4000, "1 own 1"},
		{[]int{100, 130}, 115, "1 own 1"}, // at once
		{[]int{100, 101, 102, 130, 131}, 115, "3 own 2"},
		{[]int{100, 130, 160}, 90, "own 3"},
		{[]int{100, 130, 9000}, 90, "own 2 1"}, // much later it is another time
	} {
		own := func() []Own { return []Own{{T: time.Unix(int64(began+c.change), 0), GPU: b50, Text: i18n.Same("x")}} }
		l := read(t, NewReader(&machine{kernel: firstLine + job(c.at...)}, own), 0)
		var got []string
		for _, x := range l.Lines[1:] {
			if x.Own != nil {
				got = append(got, "own")
			} else {
				got = append(got, fmt.Sprint(max(x.Count, 1)))
			}
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%v with a change at %d: %s, want %s", c.at, c.change, s, c.want)
		}
	}
}

// A journal that is slow to open gets more time at each try, and meanwhile it is said.
func TestASlowJournal(t *testing.T) {
	m := &machine{first: 20 * time.Second, list: 15 * time.Second, kernel: firstLine, boots: `[{"index":-1},{"index":0}]`}
	r := NewReader(m, nil)
	for i := 0; ; i++ {
		l := read(t, r, 0)
		if l.Boots == nil || l.Unlisted != (len(l.Boots) == 0) {
			t.Fatalf("try %d: %d starts, unlisted %v", i, len(l.Boots), l.Unlisted)
		}
		if !l.More && !l.Unlisted {
			break
		}
		if i > 5 {
			t.Fatalf("after %d tries: %+v", i, l)
		}
	}
	// Where nobody keeps a journal there is no list to wait for.
	if l := read(t, NewReader(&machine{refuse: true, ring: "<5>[    0.000000] Linux version 7.2.5\n"}, nil), 0); l.Unlisted {
		t.Error("it waits for a list that will not come")
	}
}

// The command of a virtual machine that did not start says why at its end.
func TestALongCommand(t *testing.T) {
	const why = "start failed: command '/usr/bin/kvm -id 107 -name 'Portatil de Ana,debug-threads=on'%s -device 'vfio-pci,host=%s,id=hostpci0,bus=pci.0' -drive 'initiator-name=iqn.1993-08.org.debian:01:9f8e'' failed: got timeout"
	disk := strings.Repeat(" -blockdev '{'file':{'filename':'/dev/zvol/tank/vm-107-disk-0'}}'", 80)
	l := read(t, NewReader(&machine{kernel: firstLine, programs: says(1, 3, "pvedaemon", "", fmt.Sprintf(why, disk, "0000:03:00.1")) +
		says(2, 3, "pvedaemon", "", fmt.Sprintf(why, "", "0000:0b:00.1"))}, nil), 0)
	if len(l.Lines) != 2 || !l.Whole || l.Lines[1].VF != 1 || l.Lines[1].Text != "start failed: command '/usr/bin/kvm -id 107 … vfio-pci,host=0000:03:00.1 …' failed: got timeout" {
		t.Errorf("%+v", l.Lines)
	}
	// One that cannot be told is missed.
	if l := read(t, NewReader(&machine{kernel: firstLine, programs: strings.Replace(says(1, 3, "pvedaemon", "", "x"), `"x"`, "null", 1)}, nil), 0); l.Whole {
		t.Error("nobody said that there was one more")
	}
}

// An error of the bus that was repaired is nothing, and hundreds are a bad contact.
func TestManyRepairedErrors(t *testing.T) {
	for _, c := range []struct {
		n    int
		then string
		want []string
	}{
		{99, "", nil},
		{100, "", []string{"pcie.corrected warn"}},
		{20, "aer_ratelimit: 9143 callbacks suppressed", []string{"pcie.corrected warn"}},
		{20, "aer_ratelimit: 12 callbacks suppressed", nil},
		{20, "audit: 9143 callbacks suppressed: pci", nil},
		{0, "aer_ratelimit: 9143 callbacks suppressed", nil}, // it may be of any device
	} {
		s := firstLine
		for i := range c.n {
			s += says(1+i, 4, "kernel", "", "pcieport 0000:00:01.1: AER: Correctable error message received from "+b50)
		}
		if c.then != "" {
			s += says(200, 4, "kernel", "", c.then)
		}
		l := read(t, NewReader(&machine{kernel: s}, nil), 0)
		if got := found(l); !slices.Equal(got, c.want) || len(got) > 0 && l.Found[0].Count != c.n {
			t.Errorf("%d and %q: %+v", c.n, c.then, l.Found)
		}
	}
}

// A count that looks small is not, when the kernel says that it left out many more.
func TestWhatTheKernelLeftOut(t *testing.T) {
	const aer, amd, intel = "pcieport 0000:00:01.1: AER: Correctable error message received from " + b50, "AMD-Vi: Event logged [IO_PAGE_FAULT device=" + b50 + " domain=0x0021 address=0xfd000 flags=0x0020]", "DMAR: [DMA Read NO_PASID] Request device [03:00.1] fault addr 0x1000"
	for _, c := range []struct {
		text string
		then []string
		want int
	}{
		{aer, []string{"aer_ratelimit: 9143 callbacks suppressed"}, 9143},
		{aer, []string{"aer_ratelimit: 9000 callbacks suppressed", "aer_ratelimit: 143 callbacks suppressed"}, 9143},
		{aer, []string{"dmar_fault: 9143 callbacks suppressed", "aer_ratelimit: 95 callbacks suppressed"}, 95},
		{amd, []string{"amd_iommu_report_page_fault: 12 callbacks suppressed"}, 12},
		{intel, []string{"dmar_fault: 12 callbacks suppressed"}, 12},
		{intel, nil, 0},
	} {
		s := firstLine
		for i := range 10 {
			s += says(1+i, 4, "kernel", "", c.text)
		}
		for i, x := range c.then {
			s += says(20+i, 4, "kernel", "", x)
		}
		if l := read(t, NewReader(&machine{kernel: s}, nil), 0); len(l.Found) != 1 || l.Found[0].Count != 10 || l.Found[0].Unwritten != c.want {
			t.Errorf("%q: %+v", c.then, l.Found)
		}
	}
}

// Why there is nothing from a place is only said when it is known.
func TestWhyThereIsNothing(t *testing.T) {
	const ring = "<5>[    0.000000] Linux version 7.2.5\n"
	for want, m := range map[string]*machine{
		"This system does not keep": {refuse: true, ring: ring},
		"It could not be read. Ins": {problem: "pid-host", ring: ring},
	} {
		l := read(t, NewReader(m, nil), 0)
		if !l.Sources[0].Reason.Empty() || !strings.HasPrefix(l.Sources[1].Reason.EN, want) || !strings.HasPrefix(l.Sources[2].Reason.EN, want) {
			t.Errorf("want %s: %+v", want, l.Sources)
		}
	}
}
