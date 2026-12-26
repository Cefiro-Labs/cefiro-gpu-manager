package logs

import (
	"fmt"
	"testing"
	"time"
)

// The journal works at first and then fails: dmesg is read from its start.
func TestJournalThenRing(t *testing.T) {
	m := &machine{kernel: firstLine + says(1, 6, "kernel", pciB50, "xe "+b50+": [drm] Running in SR-IOV PF mode") + says(20, 3, "kernel", pciB50, wedged)}
	r := NewReader(m, nil)
	l := read(t, r, 0)
	if len(l.Found) != 1 {
		t.Fatalf("initial events: %+v", l.Found)
	}
	m.refuse = true
	m.ring = "<5>[    0.000000] Linux version 7.2.5\n<6>[    1.000000] xe " + b50 + ": [drm] Running in SR-IOV PF mode\n<3>[   20.000000] " + wedged + "\n"
	l = read(t, r, 0)
	if len(l.Lines) != 3 || len(l.Found) != 1 || l.Found[0].Count != 1 {
		t.Fatalf("duplicate events: %+v", l.Found)
	}
	for _, x := range l.Lines {
		if x.Count > 1 {
			t.Errorf("duplicate line: %+v", x)
		}
	}
}

// The list of boots fails the first time: retry the guests of the earlier boot.
func TestGuestsAfterLateList(t *testing.T) {
	day := func(n int) time.Time { return time.Unix(began, 0).Add(time.Duration(n) * 24 * time.Hour) }
	m := &machine{kernel: firstLine, list: 5 * time.Second, boots: fmt.Sprintf(`[{"index":-1,"first_entry":%d,"last_entry":%d},{"index":0,"first_entry":%d,"last_entry":%d}]`,
		day(-4).UnixMicro(), day(-2).UnixMicro(), day(0).UnixMicro(), day(1).UnixMicro())}
	m.guests = map[string]string{libvirtLogs + "/win11.log": day(-3).UTC().Format("2006-01-02 15:04:05.000+0000") + ": starting up\nerror: kvm run failed Bad address\n"}
	r := NewReader(m, nil)
	l := read(t, r, -1)
	if !l.Unlisted {
		t.Fatalf("first read: %+v", l.Boots)
	}
	m.list = 0
	l = read(t, r, -1)
	if l.Unlisted || len(l.Found) == 0 {
		t.Fatalf("missing guest failure after retry: %+v", l)
	}
}
