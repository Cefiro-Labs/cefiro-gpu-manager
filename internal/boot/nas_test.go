package boot

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sim"
)

// On TrueNAS people split the card with an init script, where others have a service.
func TestNASScripts(t *testing.T) {
	const (
		file  = "/mnt/tank/scripts/arc-mode.sh"
		split = "#!/bin/bash\nPF=0000:03:00.0\necho 4 > /sys/bus/pci/devices/$PF/sriov_numvfs\n"
		name  = "arc-mode.sh (TrueNAS Init Script 1)"
	)
	add := func(h *sim.Host, s map[string]any) {
		b, _ := json.Marshal(s)
		if _, err := h.Run(t.Context(), host.Cmd{Name: "midclt", Args: []string{"call", "initshutdownscript.create", string(b)}}); err != nil {
			t.Fatal(err)
		}
	}
	enabled := func(h *sim.Host) bool {
		m := read(t.Context(), h, model.HostInfo{Platform: model.TrueNAS}, nil)
		return len(m.nas.others) > 0 && m.nas.others[0].Enabled
	}
	for _, c := range []struct {
		name, text string
		script     map[string]any
		found      bool // it splits this card
		shown      bool
	}{
		{"a command", split, map[string]any{"type": "COMMAND", "command": file + " sriov", "script": "", "when": "PREINIT", "enabled": true, "comment": "B50"}, true, true},
		{"a file", split, map[string]any{"type": "SCRIPT", "command": "", "script": file, "when": "POSTINIT", "enabled": true, "comment": ""}, true, true},
		{"turned off", split, map[string]any{"type": "COMMAND", "command": file, "when": "PREINIT", "enabled": false}, false, false},
		{"when it shuts down", split, map[string]any{"type": "COMMAND", "command": file, "when": "SHUTDOWN", "enabled": true}, false, false},
		{"for a network card", strings.ReplaceAll(split, "03:00.0", "0a:00.0"), map[string]any{"type": "COMMAND", "command": file, "when": "PREINIT", "enabled": true}, false, false},
		{"without saying which", "#!/bin/bash\n. /etc/x\necho 4 > /sys/bus/pci/devices/$PF/sriov_numvfs\n", map[string]any{"type": "COMMAND", "command": "/mnt/tank/scripts/vfs.sh", "when": "PREINIT", "enabled": true}, false, true},
		{"something else", "#!/bin/bash\nhdparm -S 1 /dev/sda\n", map[string]any{"type": "COMMAND", "command": file, "when": "PREINIT", "enabled": true}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, sim.Options{Platform: model.TrueNAS}, func(h *sim.Host) {
				h.Set(file, c.text)
				h.Set("/mnt/tank/scripts/vfs.sh", c.text)
				add(h, c.script)
			})
			was := enabled(r.h)
			st := r.state()
			if k := st.Cards[0].Conflicts; (len(k) > 0) != c.shown || (st.Service.Legacy == name) != c.found || (st.Cards[0].Next == model.ModeSRIOV) != c.found {
				t.Fatalf("%+v", st)
			} else if c.shown && !c.found && (!strings.Contains(k[0].Explain.EN, "Init/Shutdown Scripts") || strings.Contains(k[0].Explain.EN, "systemctl")) {
				t.Errorf("%q", k[0].Explain.EN)
			}
			r.split()
			p := r.mode(model.ModeSRIOV)
			if n := notice(p, "legacy"); (n != nil) != c.found || c.found && (!n.Ack || !strings.Contains(n.Title.EN+n.Fix.EN, name) || strings.Contains(n.Fix.EN, "systemctl")) {
				t.Errorf("%+v", p.Notices)
			}
			r.must(p)
			if on := enabled(r.h); on != (was && !c.found) {
				t.Errorf("it is on: %v", on)
			}
			if st := r.state(); st.Service.Legacy != "" || !st.Service.Enabled || st.Cards[0].Next != model.ModeSRIOV || text(r.h, file) != c.text {
				t.Errorf("%+v", st)
			}
		})
	}
	// With the service already there, which is how both run at once, choosing the mode again
	// leaves only one. If the plan fails, the script is as it was.
	r := newRig(t, sim.Options{Platform: model.TrueNAS})
	r.split()
	r.must(r.mode(model.ModeSRIOV))
	r.h.Set(file, split)
	add(r.h, map[string]any{"type": "COMMAND", "command": file + " sriov", "when": "PREINIT", "enabled": true})
	p := r.mode(model.ModeSRIOV)
	p.Add(plan.Step{Title: script, Run: func(*plan.Exec) error { return errors.New("later failure") }})
	if j := r.apply(p); j.Status != plan.Failed || !enabled(r.h) {
		t.Errorf("%s", j.Status)
	}
	r.must(r.mode(model.ModeSRIOV))
	if enabled(r.h) || r.state().Service.Legacy != "" {
		t.Errorf("%+v", r.state())
	}
	// And taking the service out reminds of it.
	if p := r.service(false); !slices.ContainsFunc(p.Notices, func(n plan.Notice) bool { return n.Title.EN == "arc-mode.sh (TrueNAS Init Script 2) is still disabled" }) {
		t.Errorf("%+v", p.Notices)
	}
}

// Only the person knows whether the machine has hung, so the option says when to tick it.
func TestWhyNoATS(t *testing.T) {
	for _, c := range []struct {
		name string
		line string
		seen Seen
		mode model.Mode
		on   bool
		says string
	}{
		{"split", "", Seen{}, model.ModeSRIOV, false, "Tick it only if"},
		{"whole", "", Seen{}, model.ModeVFIO, true, "comes ticked because some machines"},
		{"seen in the log", "", Seen{Hang: true}, model.ModeSRIOV, true, "the logs show signs"},
		{"already set", "pci=noats", Seen{}, model.ModeSRIOV, true, "already set"},
	} {
		r := newRig(t, sim.Options{Cmdline: c.line})
		m := read(t.Context(), r.h, r.info(), []*model.GPU{r.gpu()})
		m.seen = c.seen
		for _, p := range m.profiles(r.gpu(), nil) {
			if p.Mode != c.mode {
				continue
			}
			i := slices.IndexFunc(p.Options, func(o model.ProfileOption) bool { return o.Param == "pci=noats" })
			if i < 0 || p.Options[i].On != c.on || !strings.Contains(p.Options[i].Why.EN, c.says) || p.Options[i].Title.Empty() {
				t.Errorf("%s: %+v", c.name, p.Options)
			}
		}
	}
}
