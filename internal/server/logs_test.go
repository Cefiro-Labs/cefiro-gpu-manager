package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

func TestLogs(t *testing.T) {
	var machine *sim.Host
	web, c, _ := start(t, func(o *Options) { machine = o.Host.(*sim.Host) })
	if code, _ := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/logs/file", ""); code != http.StatusUnauthorized {
		t.Errorf("the file was given to anybody: %d", code)
	}
	login(t, web.URL, c)
	of := func(gpu, q string) *model.Logs {
		t.Helper()
		code, b := call(t, c, "GET", web.URL+"/api/gpus/"+gpu+"/logs"+q, "")
		var l model.Logs
		if err := json.Unmarshal([]byte(b), &l); code != 200 || err != nil {
			t.Fatalf("%s: %d %v %.200s", q, code, err, b)
		}
		return &l
	}
	read := func(q string) *model.Logs { t.Helper(); return of("0000:03:00.0", q) }
	l := read("")
	if !l.Whole || len(l.Boots) != 2 || len(l.Lines) < 30 {
		t.Fatalf("whole %v, %d boots, %d lines", l.Whole, len(l.Boots), len(l.Lines))
	}
	seen, levels := map[string]bool{}, map[string]int{}
	for i, x := range l.Lines {
		if i > 0 && x.T < l.Lines[i-1].T {
			t.Error("the lines are not in order")
		}
		if strings.Contains(x.Text, "0000:43:") {
			t.Errorf("of another card: %s", x.Text)
		}
		if _, is := l.Means[x.Means]; x.Means != "" && !is {
			t.Errorf("%s is not explained", x.Means)
		}
		seen[x.Means] = true
		levels[x.Level]++
	}
	for _, id := range []string{"start.initialized", "sriov.enabled", "sriov.flr", "pass.reset", "hang.cat", "power.pcode", "pcie.corrected"} {
		if !seen[id] {
			t.Errorf("%s is missing", id)
		}
	}
	if levels["serious"] != 0 || levels["warn"] == 0 {
		t.Errorf("%v", levels)
	}
	if l.Unknown != 0 || l.Failed != 0 || len(l.Found) != 1 || l.Found[0].Means != "hang.cat" || l.Found[0].Count != 3 || !slices.Equal(l.Found[0].VFs, []int{2}) {
		t.Errorf("%d unknown, %d failed, %+v", l.Unknown, l.Failed, l.Found)
	}
	if again := read("?rev=" + l.Rev); !again.Same || len(again.Lines) != 0 {
		t.Error("the same lines were sent again")
	}
	if before := read("?boot=-1"); len(before.Lines) == 0 || before.Lines[0].T >= l.Lines[0].T {
		t.Error("the previous boot is not there")
	}
	// Its security controller only gives the number that it had: with two cards, it may be of either.
	for _, gpu := range []string{"0000:03:00.0", "0000:43:00.0"} {
		if l := of(gpu, "?boot=-1"); len(l.Found) != 1 || l.Found[0].Means != "fwup.not_ready?" || !l.Found[0].Unsure {
			t.Errorf("%s: %+v", gpu, l.Found)
		}
	}
	if code, _ := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/logs?boot=1", ""); code != http.StatusBadRequest {
		t.Errorf("a boot to come: %d", code)
	}

	// What Cefiro does is told among the rest.
	carryOut(t, web.URL, c, `{"kind":"boot.service","gpu":"0000:03:00.0"}`)
	for _, x := range read("").Lines {
		seen["own"] = seen["own"] || x.Own != nil && x.Source == "cefiro" && x.Own.ES != ""
	}
	if !seen["own"] {
		t.Error("a change made by Cefiro is not there")
	}

	r, err := c.Get(web.URL + "/api/gpus/0000:03:00.0/logs/file")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if !strings.HasPrefix(r.Header.Get("Content-Disposition"), "attachment") || !strings.Contains(string(b), "vfio-pci 0000:03:00.1: resetting") {
		t.Errorf("%v %.300s", r.Header, b)
	}
	if strings.Contains(string(b), "missing") {
		t.Errorf("nothing was missing: %.300s", b)
	}

	// After a restart the lines are those of the new boot.
	machine.Reboot(false)
	if l := read(""); len(l.Boots) != 3 || slices.ContainsFunc(l.Lines, func(x model.LogLine) bool { return x.Means == "hang.cat" }) || !l.Whole {
		t.Errorf("%d boots, whole %v, %d lines", len(l.Boots), l.Whole, len(l.Lines))
	}
	if l := read("?boot=-1"); !slices.ContainsFunc(l.Lines, func(x model.LogLine) bool { return x.Means == "hang.cat" }) {
		t.Error("what was the current boot is not the previous one")
	}
}

// The names of the guests that are no longer there do not go in the file either.
func TestLogFileWithoutNames(t *testing.T) {
	const file = "/var/log/libvirt/qemu/Portatil de Ana.log"
	now := time.Now()
	web, c, _ := start(t, func(o *Options) {
		h := o.Host.(*sim.Host)
		h.Set(file, now.UTC().Format("2006-01-02 15:04:05.000+0000")+": starting up\nvfio 0000:03:00.1: error disconnected\n")
		h.Handle("tail", func(context.Context, host.Cmd) (host.Result, error) {
			b, err := h.ReadFile(file)
			return host.Result{Stdout: string(b)}, err
		})
		h.Handle("journalctl", func(_ context.Context, c host.Cmd) (host.Result, error) {
			if !slices.Contains(c.Args, "-t") {
				return host.Result{}, nil
			}
			return host.Result{Stdout: fmt.Sprintf(`{"__CURSOR":"c","__REALTIME_TIMESTAMP":"%d","PRIORITY":"3","SYSLOG_IDENTIFIER":"pvedaemon","MESSAGE":%q}`, now.UnixMicro(),
				"start failed: command '/usr/bin/kvm -id 107 -name 'Portatil de Ana,debug-threads=on' -drive 'file=/dev/zvol/tank-garcia/vm-107-disk-0' -device 'vfio-pci,host=0000:03:00.1,id=hostpci0'' failed: got timeout") + "\n"}, nil
		})
	})
	login(t, web.URL, c)
	_, b := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/logs/file", "")
	if !strings.Contains(b, "-id 107 … vfio-pci,host=0000:03:00.1 …' failed: got timeout") || !strings.Contains(b, "]: vfio 0000:03:00.1: error disconnected") || strings.Contains(b, "Ana") || strings.Contains(b, "garcia") {
		t.Errorf("%s", b)
	}
}

// Nor what Cefiro said of who had the card, which stays after the guest is gone.
func TestLogFileWithoutWhoUsedTheCard(t *testing.T) {
	now := time.Now()
	var said []string
	for _, x := range []i18n.Text{
		model.Names([]model.User{{Kind: "vm", ID: "107", Name: "Portatil Dr. Ana"}, {Kind: "container", ID: "201", Name: "fotos-abuela"}}),
		model.Names([]model.User{{Kind: "process", Name: "tor-browser", PID: 4321}}),
	} {
		said = append(said, "One of the partitions is in use right now by "+x.EN+". Shut it down and try again.", "The card is now used by "+x.EN+". Nothing was written in this step.", "The partitions were not removed: they are now used by "+x.EN+".")
	}
	web, c, _ := start(t, func(o *Options) {
		var b strings.Builder
		for _, x := range said {
			raw, _ := json.Marshal(plan.Job{ID: "a", GPU: "0000:03:00.0", Title: i18n.Same("Adjust the partitions"), Started: now, Error: &i18n.Text{ES: "x", EN: x}})
			b.Write(append(raw, '\n'))
		}
		if err := os.WriteFile(filepath.Join(o.DataDir, "audit.jsonl"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Host.(*sim.Host).Handle("journalctl", func(_ context.Context, c host.Cmd) (host.Result, error) {
			if !slices.Contains(c.Args, "-t") {
				return host.Result{}, nil
			}
			var b strings.Builder
			for i, x := range [][2]string{{"cefiro-gpu-manager", "0000:03:00.0: error: " + said[0]}, {"libvirtd", "internal error: QEMU unexpectedly closed the monitor (vm='Portatil Dr. Ana'): 0000:03:00.1: got timeout"}} {
				fmt.Fprintf(&b, `{"__CURSOR":"c%d","__REALTIME_TIMESTAMP":"%d","PRIORITY":"3","SYSLOG_IDENTIFIER":%q,"MESSAGE":%q}`+"\n", i, now.UnixMicro(), x[0], x[1])
			}
			return host.Result{Stdout: b.String()}, nil
		})
	})
	login(t, web.URL, c)
	_, b := call(t, c, "GET", web.URL+"/api/gpus/0000:03:00.0/logs/file", "")
	for _, x := range []string{"Ana", "abuela", "tor-browser", "4321"} {
		if strings.Contains(b, x) {
			t.Errorf("%s is there: %s", x, b)
		}
	}
	for x, n := range map[string]int{"by [guest or program]. Shut it down and try again.": 3, "by [guest or program]. Nothing was written in this step.": 2, "now used by [guest or program].\n": 2, "(vm='[guest]'): 0000:03:00.1: got timeout": 1} {
		if strings.Count(b, x) != n {
			t.Errorf("%q is there %d times, want %d: %s", x, strings.Count(b, x), n, b)
		}
	}
}

// Whoever reads the file somewhere else must know what is not in it.
func TestLogFileSaysWhatIsMissing(t *testing.T) {
	for want, l := range map[string]*model.Logs{
		"":                         {Whole: true},
		"[kernel] it could not be": {Whole: true, Sources: []model.LogSource{{ID: "kernel", Reason: i18n.T("x", "it could not be read")}}},
		"Some lines of this start are missing: they are no longer kept, or could not be read.": {},
		"The last lines":               {Whole: true, More: true},
		"12 of the oldest lines are l": {Whole: true, Cut: 12},
	} {
		if got := missing(l); !strings.HasPrefix(got, want) || (got == "") != (want == "") {
			t.Errorf("%q: %q", want, got)
		}
	}
}
