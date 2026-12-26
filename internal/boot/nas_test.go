package boot

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

// A script is told by what it writes, for which card and with which argument, and not by the
// words that are in it: a wrong guess would end with somebody's settings disabled.
func TestWhatScriptsDo(t *testing.T) {
	const (
		file = "/mnt/tank/scripts/arc.sh"
		name = "arc.sh (TrueNAS Init Script 1)"
		bus  = "/sys/bus/pci/devices/"
		// It is the shape of the script that owners share.
		modes = `#!/usr/bin/env bash
set -euo pipefail
CONF=${ARC_CONF:-/etc/arc-sriov.conf}
SYS=${ARC_SYS:-/sys/bus/pci/devices}
PF=0000:03:00.0
VFS=()
die() { echo "ERROR: $*" >&2; exit 1; }
[ -r "$CONF" ] || die "there is no $CONF"
. "$CONF"
check() {
    local entry
    [ "${#VFS[@]}" -gt 0 ] || die "VFS is empty"
    for entry in "${VFS[@]}"; do
        [[ $entry =~ ^[1-9][0-9]*$ ]] || die "wrong: '$entry' (use MB)"
    done
}
driver() {
    [ -e "$SYS/$1/driver" ] && basename "$(readlink -f "$SYS/$1/driver")" || echo none
}
bind_to() {
    local dev=$1 drv=$2
    [ "$(driver "$dev")" = "$drv" ] && return 0
    echo "$drv" > "$SYS/$dev/driver_override"
    echo "$dev" > /sys/bus/pci/drivers_probe
}
case "${1:-}" in
sriov)
    check
    bind_to "$PF" xe
    num=${#VFS[@]}
    [ "$num" -le "$(cat "$SYS/$PF/sriov_totalvfs")" ] || die "too many"
    case "$(uname -r)" in
    6.*) modprobe xe ;;
    *) true
    esac
    echo 0 > "$SYS/$PF/sriov_numvfs"
    trap 'echo 0 > "$SYS/$PF/sriov_numvfs"' EXIT
    echo "$num" > "$SYS/$PF/sriov_numvfs"
    bind_to "$(basename "$(readlink -f "$SYS/$PF/virtfn0")")" vfio-pci
    ;;
passthrough|vfio)
    modprobe vfio-pci
    [ -e "$SYS/$PF/sriov_numvfs" ] && echo 0 > "$SYS/$PF/sriov_numvfs"
    bind_to "$PF" vfio-pci
    ;;
status)
    cat "$SYS/$PF/sriov_numvfs"
    ;;
*)
    echo "Usage: $0 {sriov|passthrough|status}" >&2
    exit 1
    ;;
esac
`
		byVar = "#!/bin/bash\nMODE=${1:-sriov}\nPF=0000:03:00.0\ncase $MODE in\n  sriov) echo 4 > /sys/bus/pci/devices/$PF/sriov_numvfs ;;\n  off) exit 0 ;;\nesac\n"
	)
	for _, c := range []struct {
		name, args, script string
		next               model.Mode // "" when it is only shown, xe when it is nothing
	}{
		{"split", " sriov", modes, model.ModeSRIOV},
		{"reserve", " passthrough", modes, ""},
		{"reserve, by its other name", " vfio >/dev/null 2>&1", modes, ""},
		{"only look", " status", modes, model.ModeXe},
		{"nothing", "", modes, model.ModeXe},
		{"a word it does not know", " foo", modes, model.ModeXe},
		{"an argument from who knows where", " $MODE", modes, ""},
		{"once each way", " status; " + file + " sriov", modes, model.ModeSRIOV},
		{"in a variable", "", byVar, model.ModeSRIOV},
		{"in a variable, off", " off", byVar, model.ModeXe},
		{"with an if", " vfio", "#!/bin/bash\nif [ \"$1\" = sriov ]; then\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\nfi\n", ""},
		{"inside a function", " sriov", "#!/bin/bash\nmain() {\n  case $1 in\n  sriov) echo 4 > " + bus + "0000:03:00.0/sriov_numvfs ;;\n  esac\n}\nmain off\n", ""},
		{"it leaves before", " off", "#!/bin/sh\ncase $1 in\noff)\n  exit 0\n  ;;\nesac\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeXe},
		{"it does not leave", " on", "#!/bin/sh\ncase $1 in\non)\n  modprobe xe || exit 1\n  ;;\nesac\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},
		{"all in one line", " sriov", "#!/bin/sh\ncase $1 in sriov) echo 4 > " + bus + "0000:03:00.0/sriov_numvfs ;; esac\n", model.ModeSRIOV},

		{"commented out", "", "#!/bin/bash\n# echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\nhdparm -S 1 /dev/sda\necho auto > " + bus + "0000:03:00.0/power/control\n", model.ModeXe},
		{"commented out, at the end", "", "#!/bin/bash\ntrue # echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeXe},
		{"only takes them away", "", "#!/bin/bash\necho 0 > " + bus + "0000:03:00.0/sriov_numvfs\necho '0' | sudo tee " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeXe},
		{"none, in a variable", "", "#!/bin/bash\nN=0\necho $N > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"a variable that changes", "", "#!/bin/bash\nN=0\n((N++))\necho $N > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"first none and then some", "", "#!/bin/bash\necho 0 > " + bus + "0000:03:00.0/sriov_numvfs; echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},
		{"in two lines", "", "#!/bin/bash\necho 4 \\\n  > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},

		{"a network card, and the power of this one", "", "#!/bin/bash\necho 4 > " + bus + "0000:0a:00.0/sriov_numvfs\necho auto > " + bus + "0000:03:00.0/power/control\n", model.ModeXe},
		{"a network interface, and the power of this one", "", "#!/bin/bash\necho 4 > /sys/class/net/eth0/device/sriov_numvfs\necho auto > " + bus + "0000:03:00.0/power/control\n", model.ModeXe},
		{"a network card in a variable", "", "#!/bin/bash\nNIC=0000:0a:00.0\nGPU=0000:03:00.0\necho 4 > " + bus + "$NIC/sriov_numvfs\necho auto > " + bus + "$GPU/power/control\n", model.ModeXe},
		{"this one, and the power of a network card", "", "#!/bin/bash\nNIC=0000:0a:00.0\nGPU=0000:03:00.0\necho 4 > " + bus + "${GPU}/sriov_numvfs\necho auto > " + bus + "$NIC/power/control\n", model.ModeSRIOV},
		{"both", "", "#!/bin/bash\necho 4 > " + bus + "0000:0a:00.0/sriov_numvfs\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"both, in a loop", "", "#!/bin/bash\nfor d in 0000:0a:00.0 0000:03:00.0; do\necho 4 > " + bus + "$d/sriov_numvfs\ndone\n", ""},
		{"both, through a function", "", "#!/bin/bash\nsplit() {\n  echo $2 > " + bus + "$1/sriov_numvfs\n}\nsplit 0000:0a:00.0 8\nsplit 0000:03:00.0 4\n", ""},
		{"through a function", "", "#!/bin/bash\nsplit() {\n  echo $2 > " + bus + "$1/sriov_numvfs\n}\nsplit 0000:03:00.0 4\n", ""},

		{"functions, split", " sriov", "#!/bin/bash\nstart_sriov() {\n  echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n}\nstart_vfio() {\n  echo vfio-pci > " + bus + "0000:03:00.0/driver_override\n}\nstatus() { cat " + bus + "0000:03:00.0/sriov_numvfs; }\ncase \"$1\" in\nsriov) start_sriov ;;\nvfio) start_vfio ;;\n*) status ;;\nesac\n", model.ModeSRIOV},
		{"functions, reserve", " vfio", "#!/bin/bash\nstart_sriov() {\n  echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n}\nstart_vfio() {\n  echo vfio-pci > " + bus + "0000:03:00.0/driver_override\n}\nstatus() { cat " + bus + "0000:03:00.0/sriov_numvfs; }\ncase \"$1\" in\nsriov) start_sriov ;;\nvfio) start_vfio ;;\n*) status ;;\nesac\n", model.ModeVFIO},
		{"functions, look", " status", "#!/bin/bash\nstart_sriov() {\n  echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n}\nstart_vfio() {\n  echo vfio-pci > " + bus + "0000:03:00.0/driver_override\n}\nstatus() { cat " + bus + "0000:03:00.0/sriov_numvfs; }\ncase \"$1\" in\nsriov) start_sriov ;;\nvfio) start_vfio ;;\n*) status ;;\nesac\n", ""},
		{"functions, without an argument", "", "#!/bin/bash\nstart_sriov() {\n  echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n}\nstart_vfio() {\n  echo vfio-pci > " + bus + "0000:03:00.0/driver_override\n}\nstatus() { cat " + bus + "0000:03:00.0/sriov_numvfs; }\ncase \"$1\" in\nsriov) start_sriov ;;\nvfio) start_vfio ;;\n*) status ;;\nesac\n", ""},
		{"a function nobody calls", "", "#!/bin/bash\nsplit() {\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n}\necho auto > " + bus + "0000:03:00.0/power/control\n", ""},
		{"a setting of its own, case", "", "#!/bin/bash\nMODE=vfio\ncase \"$MODE\" in\nsriov) echo 4 > " + bus + "0000:03:00.0/sriov_numvfs ;;\nesac\n", ""},
		{"a setting of its own, if", "", "#!/bin/bash\nENABLE=0\nif [ \"$ENABLE\" = 1 ]; then\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\nfi\n", ""},
		{"a setting of its own, in one line", "", "#!/bin/bash\nENABLE=0\n[ \"$ENABLE\" = 1 ] && echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"test and the argument", " off", "#!/bin/bash\ntest \"$1\" = sriov && echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"if it is there", "", "#!/bin/bash\nif [ -e " + bus + "0000:03:00.0/sriov_numvfs ]; then\n  echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\nfi\n", model.ModeSRIOV},
		{"if it is there, in one line", "", "#!/bin/bash\n[ -w " + bus + "0000:03:00.0/sriov_numvfs ] && echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},
		{"if it is not there", "", "#!/bin/bash\nif [ -e /run/off ]; then\ntrue\nelse\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\nfi\n", ""},
		{"a network card that lspci finds", "", "#!/bin/bash\nNIC=$(lspci -D | grep -i mellanox | cut -d' ' -f1)\necho 8 > " + bus + "$NIC/sriov_numvfs\necho auto > " + bus + "0000:03:00.0/power/control\n", ""},
		{"a network card by its folder", "", "#!/bin/bash\ncd /sys/class/net/eth0/device\necho 8 > sriov_numvfs\necho auto > " + bus + "0000:03:00.0/power/control\n", ""},
		{"a disk controller that lspci finds", "", "#!/bin/bash\nHBA=$(lspci -D | grep LSI | cut -d' ' -f1)\necho vfio-pci > " + bus + "$HBA/driver_override\necho auto > " + bus + "0000:03:00.0/power/control\n", ""},
		{"it left before", "", "#!/bin/bash\nexit 0\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"if false", "", "#!/bin/bash\nif false; then\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\nfi\n", ""},
		{"inside a text", "", "#!/bin/bash\n: '\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\n'\n", ""},
		{"inside a here document", "", "#!/bin/bash\ncat <<EOF\necho 4 > " + bus + "0000:03:00.0/sriov_numvfs\nEOF\n", ""},
		{"only a message", "", "#!/bin/bash\necho \"to split it: echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\"\n", ""},
		{"none by default", "", "#!/bin/bash\nVFS=${VFS:-0}\necho $VFS > " + bus + "0000:03:00.0/sriov_numvfs\n", ""},
		{"none, through a function", "", "#!/bin/bash\nn() { echo \"$1\" > " + bus + "0000:03:00.0/sriov_numvfs; }\nn 0\n", ""},
		{"the file in a variable", "", "#!/bin/bash\nF=" + bus + "0000:03:00.0/sriov_numvfs\necho 4 > \"$F\"\n", model.ModeSRIOV},
		{"forcing it", "", "#!/bin/bash\necho 4 >| " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},
		{"a hash that is no comment", "", "#!/bin/bash\necho \"card # 1\"; echo 4 > " + bus + "0000:03:00.0/sriov_numvfs\n", model.ModeSRIOV},
		{"the card and its sound", "", "#!/bin/bash\nfor d in 0000:03:00.0 0000:04:00.0; do\necho vfio-pci > " + bus + "$d/driver_override\ndone\n", model.ModeVFIO},
		{"straight to vfio-pci", "", "#!/bin/bash\nmodprobe vfio-pci\necho 0000:03:00.0 > /sys/bus/pci/drivers/vfio-pci/bind\n", model.ModeVFIO},
		{"back to the host", "", "#!/bin/bash\necho 0000:03:00.0 > /sys/bus/pci/drivers/xe/bind\n", model.ModeXe},

		{"it hands over the partitions, not the card", "", "#!/bin/bash\nfor vf in " + bus + "0000:03:00.0/virtfn*; do\necho vfio-pci > $vf/driver_override\ndone\n", model.ModeXe},
		{"it hands over one partition", "", "#!/bin/bash\necho vfio-pci > " + bus + "0000:03:00.1/driver_override\n", model.ModeXe},
		{"it hands over another device", "", "#!/bin/bash\necho vfio-pci > " + bus + "0000:0a:00.0/driver_override\necho auto > " + bus + "0000:03:00.0/power/control\n", model.ModeXe},
		{"it gives it back to xe", "", "#!/bin/bash\nmodprobe -r vfio-pci\necho xe > " + bus + "0000:03:00.0/driver_override\n", model.ModeXe},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, sim.Options{Platform: model.TrueNAS}, func(h *sim.Host) {
				h.Set(file, c.script)
				b, _ := json.Marshal(map[string]any{"type": "COMMAND", "command": file + c.args, "when": "PREINIT", "enabled": true})
				if _, err := h.Run(t.Context(), host.Cmd{Name: "midclt", Args: []string{"call", "initshutdownscript.create", string(b)}}); err != nil {
					t.Fatal(err)
				}
			})
			st := r.state()
			card, next, legacy := st.Cards[0], c.next, ""
			if next == "" {
				next = model.ModeXe
			}
			if next == model.ModeSRIOV {
				legacy = name
			}
			if card.Next != next || st.Service.Legacy != legacy || (len(card.Conflicts) == 1) != (c.next != model.ModeXe) {
				t.Fatalf("%q %q %+v", card.Next, st.Service.Legacy, card.Conflicts)
			}
			r.split()
			p := r.mode(model.ModeSRIOV)
			n := notice(p, "legacy")
			if sure := c.next == model.ModeSRIOV || c.next == model.ModeVFIO; (n != nil) != sure || sure && !strings.Contains(n.Body.EN, "that will stop too") {
				t.Errorf("%+v", p.Notices)
			}
		})
	}
	// The command itself can have a comment.
	r0 := rival{}
	new(machine).runs(&r0, "true # echo 4 > "+bus+"0000:03:00.0/sriov_numvfs")
	if r0.line != "" {
		t.Errorf("%+v", r0)
	}
	// One that is disabled and was never about this card is not offered back.
	r := newRig(t, sim.Options{Platform: model.TrueNAS}, func(h *sim.Host) {
		h.Set(file, "#!/bin/bash\necho 4 > /sys/class/net/eth0/device/sriov_numvfs\n")
		b, _ := json.Marshal(map[string]any{"type": "COMMAND", "command": file, "when": "PREINIT", "enabled": false})
		if _, err := h.Run(t.Context(), host.Cmd{Name: "midclt", Args: []string{"call", "initshutdownscript.create", string(b)}}); err != nil {
			t.Fatal(err)
		}
	})
	r.split()
	r.must(r.mode(model.ModeSRIOV))
	if p := r.service(false); notice(p, "legacy") != nil {
		t.Errorf("%+v", p.Notices)
	}
}

// Whatever a script has in it, reading it ends, and soon.
func TestOddScripts(t *testing.T) {
	const w = "echo 4 > /sys/bus/pci/devices/0000:03:00.0/sriov_numvfs\n"
	limit := 5 * time.Second
	if testing.CoverMode() != "" {
		limit *= 6 // instrumented parsing checks termination, not production speed
	}
	var vars, funcs, many strings.Builder
	for i := range 9000 {
		fmt.Fprintf(&many, "a=%d\n", i)
		fmt.Fprintf(&vars, "V%d=$V%d\n", i, i+1)
		fmt.Fprintf(&funcs, "f%d() { f%d; }\n", i, i+1)
	}
	m := &machine{gpus: []*model.GPU{{BDF: "0000:03:00.0", Device: "e212"}, {}}}
	for name, s := range map[string]string{
		"variables": vars.String() + "echo $V0 > $V1/sriov_numvfs\n" + w, "functions": funcs.String() + "f0\n" + w, "commands": strings.Repeat("$(", 60000) + "\n" + w,
		"quotes": strings.Repeat("\"'", 60000) + "\n" + w, "cases": strings.Repeat("case $1 in\na)\n", 9000) + w, "blocks": strings.Repeat("if a; then\n", 9000) + w,
		"one line": strings.Repeat("echo 4 > x/sriov_numvfs;", 5000), "values": many.String() + strings.Repeat("echo "+strings.Repeat("$a", 1900)+"\n", 30) + w, "bytes": "\x00\xff;;)(}{\n" + w, "doubling": "A=$B$B$B$B$B$B$B$B\nB=$C$C$C$C$C$C$C$C\nC=$D$D$D$D$D$D$D$D\nD=$E$E$E$E$E$E$E$E\nE=$A$A$A$A\necho 4 > $A/sriov_numvfs\n",
	} {
		start := time.Now()
		p, _ := part(uncommented(s), "a", true)
		m.does(rival{parts: []string{p}}, m.gpus[0])
		if d := time.Since(start); d > limit {
			t.Errorf("%s: %s", name, d)
		} else if testing.Verbose() {
			t.Logf("%s: %s", name, d)
		}
	}
}

// What gave the card to a VM is told as such, and installing only the service does not
// promise a split that it would prevent.
func TestAnotherGivesTheCard(t *testing.T) {
	const unit = "/etc/systemd/system/arc-vfio.service"
	give := func(h *sim.Host) {
		h.Set(unit, "[Service]\nExecStart=/bin/sh -c 'echo vfio-pci > /sys/bus/pci/devices/0000:03:00.0/driver_override'\n[Install]\nWantedBy=multi-user.target\n")
		if _, err := h.Run(t.Context(), host.Cmd{Name: "systemctl", Args: []string{"enable", "arc-vfio.service"}}); err != nil {
			t.Fatal(err)
		}
	}
	r := newRig(t, sim.Options{})
	r.split()
	r.must(r.mode(model.ModeSRIOV))
	give(r.h)
	if st := r.state(); st.Cards[0].Next != model.ModeVFIO && st.Cards[0].Conflicts == nil {
		t.Fatalf("%+v", st)
	}
	if n := notice(r.service(true), "taken-0000:03:00.0"); n == nil || !n.Ack || !strings.Contains(n.Title.EN, "arc-vfio.service") {
		t.Errorf("%+v", n)
	}
	r.must(r.mode(model.ModeSRIOV))
	if n := notice(r.service(false), "legacy"); n == nil || !strings.Contains(n.Body.EN, "gave the card to a VM") || strings.Contains(n.Body.EN, "split") {
		t.Errorf("%+v", n)
	}
}

// With another card whole for a VM, the option comes ticked and says why.
func TestNoATSForAnotherCard(t *testing.T) {
	r := newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}})
	r.must(r.mode(model.ModeVFIO, 0x43))
	for _, p := range r.state().Cards[0].Profiles {
		if p.Mode != model.ModeSRIOV {
			continue
		}
		i := slices.IndexFunc(p.Options, func(o model.ProfileOption) bool { return o.Param == "pci=noats" })
		if i < 0 || !p.Options[i].On && !p.Options[i].Set {
			t.Errorf("%+v", p.Options)
		}
	}
	r = newRig(t, sim.Options{Cards: []sim.CardOptions{sim.B50(3), sim.B50(0x43)}}, func(h *sim.Host) {
		h.Set("/etc/udev/rules.d/99-vm.rules", "KERNEL==\"0000:43:00.0\", ATTR{driver_override}=\"vfio-pci\"\n")
	})
	for _, p := range r.state().Cards[0].Profiles {
		if p.Mode != model.ModeSRIOV {
			continue
		}
		if i := slices.IndexFunc(p.Options, func(o model.ProfileOption) bool { return o.Param == "pci=noats" }); i < 0 || !p.Options[i].On || !strings.Contains(p.Options[i].Why.EN, "another of your cards") {
			t.Errorf("%+v", p.Options)
		}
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
