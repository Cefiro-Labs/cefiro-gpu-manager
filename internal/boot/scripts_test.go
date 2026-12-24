package boot

import (
	"encoding/json"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
)

// Scripts, commands and units like those that owners write. What cannot be followed whole
// may be shown as a doubt, or not at all, but it is never sure.
func TestNeverSureByMistake(t *testing.T) {
	const (
		D       = "/sys/bus/pci/devices/"
		G       = D + "0000:03:00.0"
		w       = "echo 4 > " + G + "/sriov_numvfs"
		W       = "echo 4 > " + G + "/sriov_numvfs\n"
		F       = "/mnt/tank/scripts/gpu.sh"
		A       = "/mnt/tank/scripts/arc-setup.sh"
		E       = "ENABLE=0\n"
		T       = "[ \"$ENABLE\" = 1 ]"
		no, yes = "none doubt", "SURE-sriov doubt"
	)
	u := func(x string) string {
		return "[Unit]\nDescription=x\n" + x + "\n[Install]\nWantedBy=multi-user.target\n"
	}
	for _, c := range []struct {
		name, file, command, script string
		first, second               string // what may be said of each card; there is only one without the second
	}{
		{"control", F, F, W, "SURE-sriov", ""},
		{"control unit", F, u("[Service]\nExecStart=" + F), W, "SURE-sriov", ""},
		{"control two cards", F, F, W, "SURE-sriov", "none"},
		{"cond || exit 0", F, F, "ENABLE=0\n[ \"$ENABLE\" = 1 ] || exit 0\n" + W, no, ""},
		{"arg || exit", F, F + " status", "[ \"$1\" = sriov ] || exit 0\n" + W, no, ""},
		{"if != then exit", F, F, "MODE=vfio\nif [ \"$MODE\" != sriov ]; then\n  exit 0\nfi\n" + W, no, ""},
		{"if one line exit", F, F, "if [ -e /mnt/tank/no-sriov ]; then exit 0; fi\n" + W, no, ""},
		{"grep cmdline || exit", F, F, "grep -q arc.sriov=1 /proc/cmdline || exit 0\n" + W, no, ""},
		{"fn return", F, F, "SPLIT=no\nsplit() {\n  [ \"$SPLIT\" = yes ] || return 0\n  " + W + "}\nsplit\n", no, ""},
		{"fn return first", F, F, "split() {\n  return 0\n  " + W + "}\nsplit\n", no, ""},
		{"and brace block", F, F, "ENABLE=0\n[ \"$ENABLE\" = 1 ] && {\n" + W + "}\n", no, ""},
		{"and paren block", F, F, "ENABLE=0\n[ \"$ENABLE\" = 1 ] && (\n" + W + ")\n", no, ""},
		{"and newline", F, F, "ENABLE=0\n[ \"$ENABLE\" = 1 ] &&\n  " + W, no, ""},
		{"if and newline", F, F, "ENABLE=0\nif [ -e " + G + " ] &&\n   [ \"$ENABLE\" = 1 ]; then\n" + W + "fi\n", no, ""},
		{"flag file", F, F, "if [ -f /mnt/tank/enable-sriov ]; then\n" + W + "fi\n", no, ""},
		{"flag file and", F, F, "[ -e /etc/arc-sriov.enabled ] && " + W, no, ""},
		{"heredoc apostrophe, commented", F, F, "cat <<EOF\nIt doesn't split the card now\nEOF\n# " + W, no, ""},
		{"heredoc backslash", F, F, "cat <<\\EOF\n" + W + "EOF\n", no, ""},
		{"loop continue", F, F, "for d in 0000:03:00.0 0000:43:00.0; do\n  [ \"$d\" = 0000:43:00.0 ] || continue\n  echo 4 > " + D + "$d/sriov_numvfs\ndone\n", no, yes},
		{"loop break", F, F, "for d in 0000:03:00.0; do\n  break\n  echo 4 > " + D + "$d/sriov_numvfs\ndone\n", no, ""},
		{"last assign wins", F, F, "PF=0000:03:00.0\nPF=0000:43:00.0\necho 4 > " + D + "$PF/sriov_numvfs\n", no, yes},
		{"addr default, arg nic", F, F + " 0000:0a:00.0", "PF=${1:-0000:03:00.0}\necho 4 > " + D + "$PF/sriov_numvfs\n", no, ""},
		{"addr default, env nic", F, "PF=0000:0a:00.0 " + F, "PF=${PF:-0000:03:00.0}\necho 4 > " + D + "$PF/sriov_numvfs\n", no, ""},
		{"addr default inline", F, F + " 0000:0a:00.0", "echo 4 > " + D + "${1:-0000:03:00.0}/sriov_numvfs\n", no, ""},
		{"count default, env 0", F, "VFS=0 " + F, "N=${VFS:-4}\necho $N > " + G + "/sriov_numvfs\n", no, ""},
		{"count from a file", F, F, "N=$(cat /mnt/tank/vfs)\necho $N > " + G + "/sriov_numvfs\n", no, ""},
		{"count from conf", F, F, ". /etc/arc.conf\necho $VFS > " + G + "/sriov_numvfs\n", no, ""},
		{"split and undone", F, F, W + "sleep 1\necho 0 > " + G + "/sriov_numvfs\n", no, ""},
		{"lspci tail", F, F, "PF=$(lspci -Dnd 8086:e212 | tail -1 | cut -d' ' -f1)\necho 4 > " + D + "$PF/sriov_numvfs\n", no, yes},
		{"driver changes", F, F, "DRV=vfio-pci\nDRV=xe\necho $DRV > " + G + "/driver_override\n", no, ""},
		{"vfio and back", F, F, "echo vfio-pci > " + G + "/driver_override\necho xe > " + G + "/driver_override\n", no, ""},
		{"arc nic lspci", A, A, "NIC=$(lspci -D | grep -i mellanox | cut -d' ' -f1)\necho 8 > " + D + "$NIC/sriov_numvfs\n", no, ""},
		{"arc nic glob", A, A, "for d in /sys/bus/pci/drivers/ixgbe/0000:*; do\necho 8 > $d/sriov_numvfs\ndone\n", no, ""},
		{"arc nic infiniband", A, A, "echo 8 > /sys/class/infiniband/mlx5_0/device/sriov_numvfs\n", no, ""},
		{"arc nic cd", A, A, "cd /sys/class/infiniband/mlx5_0/device\necho 8 > sriov_numvfs\n", no, ""},
		{"arc two cards lspci", A, A, "PF=$(lspci -D | grep 'Arc Pro' | tail -1 | cut -d' ' -f1)\necho 4 > " + D + "$PF/sriov_numvfs\n", no, yes},
		{"arc from conf", A, A, ". /etc/arc.conf\necho 4 > " + D + "$PF/sriov_numvfs\n", yes, ""},
		{"line: flag && script", F, "[ -f /mnt/tank/split ] && " + F, W, no, ""},
		{"line: test = && script", F, "[ \"$(hostname)\" = nas2 ] && " + F + " sriov", W, no, ""},
		{"line: cond && sh -c", F, "[ \"$(hostname)\" = nas2 ] && sh -c 'echo 4 > " + G + "/sriov_numvfs'", "", no, ""},
		{"line: commented script", F, "true # " + F + " sriov", W, no, ""},
		{"line: chmod", F, "chmod +x " + F, W, no, ""},
		{"line: cp", F, "cp " + F + " /root/gpu.sh", W, no, ""},
		{"line: cat log", F, "cat " + F + " | logger", W, no, ""},
		{"line: bash -n", F, "bash -n " + F, W, no, ""},
		{"line: false &&", F, "false && " + F, W, no, ""},
		{"line: sleep && script", F, "sleep 10 && " + F, W, yes, ""},
		{"unit ConditionPathExists", F, u("ConditionPathExists=/etc/arc-sriov.enabled\n[Service]\nExecStart=" + F), W, no, ""},
		{"unit ConditionKernel", F, u("ConditionKernelCommandLine=arc.sriov\n[Service]\nExecStart=" + F), W, no, ""},
		{"unit ExecCondition", F, u("[Service]\nExecCondition=/usr/bin/test -f /etc/arc-on\nExecStart=" + F), W, no, ""},
		{"unit Environment 0", F, u("[Service]\nEnvironment=VFS=0\nExecStart=/bin/sh -c 'echo ${VFS} > " + G + "/sriov_numvfs'"), "", no, ""},
		{"unit Environment nic", F, u("[Service]\nEnvironment=PF=0000:0a:00.0\nExecStart=" + F), "PF=${PF:-0000:03:00.0}\necho 4 > " + D + "$PF/sriov_numvfs\n", no, ""},
		{"unit status", F, u("[Service]\nExecStart=" + F + " status"), "case \"$1\" in\nstart) " + strings.TrimSpace(W) + " ;;\nstatus) lspci ;;\nesac\n", no, ""},
		{"unit ExecStop only", F, u("[Service]\nExecStart=/bin/true\nExecStop=" + F), W, no, ""},
		{"unit commented Exec", F, u("[Service]\n#ExecStart=" + F + "\nExecStart=/bin/true"), W, no, ""},
		{"unit reset Exec", F, u("[Service]\nExecStart=" + F + "\nExecStart=\nExecStart=/bin/true"), W, no, ""},
		{"set -n / exec", F, F, "exec /usr/bin/true\n" + W, no, ""},
		{"while false", F, F, "while false; do\n" + W + "done\n", no, ""},
		{"else", F, F, "if [ -e " + G + " ]; then\n  true\nelse\n  " + W + "fi\n", no, ""},
		{"until", F, F, "if ! [ -e " + G + " ]; then\n" + W + "fi\n", no, ""},
		// must show
		{"brace on next line", F, F, "split()\n{\n  " + W + "}\nsplit\n", yes, ""},
		{"function kw next line", F, F, "function split\n{\n  " + W + "}\nsplit\n", yes, ""},
		{"nested braces", F, F, "split() {\n  [ -e " + G + " ] || {\n    echo no\n    return 1\n  }\n  " + W + "}\nsplit \"$@\"\n", yes, ""},
		{"main at end", F, F, "main() {\n  modprobe xe\n  split\n}\nsplit() {\n  " + W + "}\nmain \"$@\"\n", yes, ""},
		{"arg path", F, F + " /mnt/tank/arc.conf", "case \"$1\" in\n\"\") exit 1 ;;\n*) . \"$1\" ;;\nesac\n" + W, yes, ""},
		{"arg path arm", F, F + " /mnt/tank/arc.conf", "case \"$1\" in\nstop) exit 0 ;;\n*)\n" + W + ";;\nesac\n", yes, ""},
		{"wait loop", F, F, "for i in $(seq 1 30); do\n  [ -e " + G + "/sriov_numvfs ] && break\n  sleep 1\ndone\n" + W, yes, ""},
		{"sleep append", F, F, "(sleep 20; echo 4 > " + G + "/sriov_numvfs) &\n", yes, ""},
		{"stmt after fi", F, F, "if [ \"$(cat " + G + "/sriov_numvfs)\" -eq 0 ]; then echo 4 > " + G + "/sriov_numvfs; fi\n", yes, ""},

		// Not understood, or not to be missed.
		{"root guard", F, F, "[ \"$(id -u)\" -eq 0 ] || {\n  echo root\n  exit 1\n}\n" + W, "doubt", ""},
		{"guard in parentheses", F, F, "(\n  sleep 1\n  exit 0\n) &\n" + W, yes, ""},
		{"awk in a function", F, F, "find() {\n  lspci | awk '{\n    print $1\n  }'\n}\n" + W, "SURE-sriov", ""},
		{"it closes at the end of a line", F, F, "log() {\n  echo \"$1\"; }\n" + W, "SURE-sriov", ""},
		{"a function in parentheses", F, F, "f() (\n  true\n)\n" + W, "SURE-sriov", ""},
		{"a block inside a function nobody calls", F, F, "f() {\n  [ -e x ] || { echo no\n    true\n  }\n  " + W + "}\n", "doubt", ""},
		{"called by its argument", F, F + " start", "start() {\n  " + W + "}\n\"$1\"\n", "doubt", ""},
		{"called by part of its name", F, F + " sriov", "do_sriov() {\n  " + W + "}\n\"do_$1\"\n", "doubt", ""},
		{"it calls itself", F, F, "case \"$1\" in\nsriov)\n  " + W + "  ;;\n*) \"$0\" sriov ;;\nesac\n", "doubt", ""},
		{"line: after sh -c", F, "sh -c 'modprobe xe'; echo 4 > " + G + "/sriov_numvfs", "", "doubt", ""},
		{"line: before sh -c", F, "echo 4 > " + G + "/sriov_numvfs; sh -c 'modprobe xe'", "", "doubt", ""},
		{"line: two sh -c", F, "sh -c 'modprobe xe'; sh -c 'echo 4 > " + G + "/sriov_numvfs'", "", "doubt", ""},
		{"line: sh -c, quiet", F, "sh -c 'echo 4 > " + G + "/sriov_numvfs' >/dev/null 2>&1 &", "", "SURE-sriov", ""},
		{"python", F, F, "python3 -c \"open('" + G + "/sriov_numvfs','w').write('4')\"\n", "doubt", ""},
		{"cp", F, F, "cp /etc/n " + G + "/sriov_numvfs\n", "doubt", ""},
		{"a helper that gets the path", F, F, "put() {\n  echo \"$2\" > \"$1\"\n}\nput " + G + "/sriov_numvfs 4\n", "doubt", ""},
		{"after esac, one line", F, F + " on", "case \"$1\" in off) exit 0 ;; esac; " + W, "SURE-sriov", ""},
		{"after esac, off", F, F + " off", "case \"$1\" in off) exit 0 ;; esac; " + W, no, ""},
		{"after esac", F, F + " on", "case \"$1\" in\noff) exit 0 ;;\nesac; " + W, "SURE-sriov", ""},
		{"line: glued to what follows", F, F + " sriov>/dev/null", "case \"$1\" in sriov) " + strings.TrimSpace(W) + " ;; esac\n", "SURE-sriov", ""},
		{"line: glued to another", F, F + " sriov;true", "case \"$1\" in sriov) " + strings.TrimSpace(W) + " ;; esac\n", yes, ""},
		{"it sets its own argument", F, F, "[ $# -eq 0 ] && set -- sriov\ncase \"$1\" in\nsriov)\n  " + W + "  ;;\nesac\n", "doubt", ""},
		{"a pattern that denies", F, F + " on", "case \"$1\" in\n[!0]*)\n  " + W + "  ;;\nesac\n", "SURE-sriov", ""},
		{"unit with a comment inside", F, u("[Service]\nExecStart=/bin/sh -c 'modprobe xe; \\\n# wait\n  echo 4 > " + G + "/sriov_numvfs'"), "", "SURE-sriov", ""},
		{"it only looks", F, F, "N=" + G + "/sriov_numvfs\ncat $N\n[ -e $N ] && test -r \"$N\" && [ \"$(cat " + G + "/sriov_numvfs)\" -gt 0 ] && logger split\n", "none", ""},
		{"a network card, in python", F, F, "python3 -c \"open('" + D + "0000:0a:00.0/sriov_numvfs','w').write('4')\"\n", "none", ""},
		{"nobody knows whose", F, F, "python3 -c \"open(path + '/sriov_numvfs','w').write('4')\"\n", "none", ""},

		{"usage() exits", F, F + " status", "usage() {\n  echo \"usage: $0 sriov\"\n  exit 1\n}\n[ \"$1\" = sriov ] || usage\n" + W, no, ""},
		{"die one-liner", F, F, E + "die() { echo \"$*\"; exit 1; }\n" + T + " || die off\n" + W, no, ""},
		{"preflight exits", F, F, "preflight() {\n  [ -f /mnt/tank/enable ] || exit 0\n}\npreflight\n" + W, no, ""},
		{"if usage", F, F + " status", "usage() { echo x; exit 0; }\nif [ \"$1\" != sriov ]; then\n  usage\nfi\n" + W, no, ""},
		{"set -e test", F, F, "set -e\n" + E + T + "\n" + W, no, ""},
		{"set -e grep", F, F, "set -euo pipefail\ngrep -q arc.sriov=1 /proc/cmdline\n" + W, no, ""},
		{"defaults then conf", F, F, "PF=0000:03:00.0\nVFS=4\n[ -f /etc/arc.conf ] && . /etc/arc.conf\necho $VFS > " + D + "$PF/sriov_numvfs\n", no, ""},
		{"read count", F, F, "N=4\nread -r N < /mnt/tank/vfs\necho $N > " + G + "/sriov_numvfs\n", no, ""},
		{"arith count", F, F, "N=4\n((N=0))\necho $N > " + G + "/sriov_numvfs\n", no, ""},
		{"var named as fn", F, F, "split=no\nsplit() {\n  " + W + "}\n[ \"$split\" = yes ] && split\n", no, ""},
		{"fn first line return", F, F, E + "split() { " + T + " || return 0\n  " + W + "}\nsplit\n", no, ""},
		{"fn first line if", F, F, E + "split() { if " + T + "; then\n  " + W + "  fi\n}\nsplit\n", no, ""},
		{"fn inside if", F, F, E + "if " + T + "; then\n  split() {\n    " + W + "  }\n  split\nfi\n", no, ""},
		{"done in text", F, F, E + "if " + T + "; then\n  echo \"xe loaded; done\"\n  " + W + "fi\n", no, ""},
		{"fi ; if", F, F, E + "for i in 1; do\n true\ndone; if " + T + "; then\n  " + W + "fi\n", no, ""},
		{"paren if", F, F, E + "(if " + T + "; then\n  " + W + "fi)\n", no, ""},
		{"else at end", F, F, "if [ -e " + G + " ]; then true; else\n" + W + "fi\n", no, ""},
		{"sys module", F, F, "if [ -d /sys/module/i915 ]; then\n" + W + "fi\n", no, ""},
		{"state file", F, F, "echo 4 > /mnt/tank/state/0000:03:00.0.sriov_numvfs\n", no, ""},
		{"backup dir", F, F, "echo 4 > /tmp/0000:03:00.0/sriov_numvfs\n", no, ""},
		{"inline nested case", F, F + " status", "case \"$1\" in\nstatus)\n  [ -n \"$2\" ] && case \"$2\" in\n    a) lspci ;;\n  esac\n  ;;\nsriov)\n  " + W + "  ;;\nesac\n", no, ""},
		{"if nested case", F, F + " status", "case \"$1\" in\nstatus)\n  if true; then case \"$(uname)\" in\n    Linux) lspci ;;\n  esac; fi\n  ;;\nsriov)\n  " + W + "  ;;\nesac\n", no, ""},
		{"esac redirect", F, F + " status", "case \"$1\" in\nstatus) lspci ;;\nsriov) " + w + " ;;\nesac >/dev/null 2>&1\n", no, ""},
		{"esac tail cond", F, F, E + "case \"$1\" in\nstatus) lspci ;;\nesac; " + T + " && " + W, no, ""},
		{"esac tail if", F, F, E + "case \"$1\" in\nstatus) lspci ;;\nesac; if " + T + "; then\n" + W + "fi\n", no, ""},
		{"esac && ", F, F, E + "case \"$1\" in\nstatus) lspci ;;\nesac && " + T + " && " + W, no, ""},
		{"arm default var", F, F + " off", "D=sriov\ncase \"${1:-$D}\" in\nsriov) " + w + " ;;\noff) ;;\nesac\n", no, ""},
		{"arm early exit cond", F, F + " sriov", E + "case \"$1\" in\nsriov)\n  " + T + " || exit 0\n  " + W + "  ;;\nesac\n", no, ""},
		{"arm exit then after", F, F + " status", "case \"$1\" in\nstatus) lspci; exit ;;\nesac\n" + W, no, ""},
		{"awk braces", F, F, E + "split() {\n  lspci | awk '{ print $1 }'\n  " + T + " || return\n  " + W + "}\nsplit\n", no, ""},
		{"brace group", F, F, E + T + " || {\n  echo off\n  exit 0\n}\n" + W, no, ""},
		{"subshell exit", F, F, "(\n  exit 0\n  " + W + ")\n", no, ""},
		{"nested quote", F, F, "echo \"$(echo \"it's off\")\"\nif false; then\n" + W + "fi\necho 'x'\n", no, ""},
		{"multi-line text", F, F, "echo \"To split:\n" + W + "\"\n", no, ""},
		{"multi-line awk", F, F, "awk '\n{ print }\n" + W + "' /dev/null\n", no, ""},
		{"nested fn unused", F, F, "outer() {\n  inner() {\n    " + W + "  }\n  lspci\n}\nouter\n", no, ""},
		{"fn unused after }", F, F, "a() {\n  lspci\n} >/dev/null\nb() {\n  " + W + "}\na\n", no, ""},
		{"fn mention", F, F, "split() {\n  " + W + "}\necho split is off\n", no, ""},
		{"continue two", F, F, "for d in 0000:03:00.0; do\n  [ -e /mnt/tank/on ] || continue\n  echo 4 > " + D + "$d/sriov_numvfs\ndone\n", no, ""},
		{"line: status; cond && sriov", F, F + " status; [ -f /mnt/tank/on ] && " + F + " sriov", "case \"$1\" in\nstatus) lspci ;;\nsriov) " + w + " ;;\nesac\n", no, ""},
		{"line: status || sriov", F, F + " status || " + F + " sriov", "case \"$1\" in\nstatus) lspci ;;\nsriov) " + w + " ;;\nesac\n", no, ""},
		{"line: sh -c two", F, "sh -c '" + F + " status; [ -f /mnt/tank/on ] && " + F + " sriov'", "case \"$1\" in\nstatus) lspci ;;\nsriov) " + w + " ;;\nesac\n", no, ""},
		{"line: sh -c exit", F, "sh -c 'exit 0; " + w + "'", "", no, ""},
		{"line: sh -c cond", F, "sh -c '[ -f /mnt/tank/on ] || exit 0; " + w + "'", "", no, ""},
		{"line: sh -c then sh -c", F, "sh -c 'true'; sh -c '[ -f /x ] && " + w + "'", "", no, ""},
		{"line: two inline", F, "[ -f /mnt/tank/on ] && modprobe xe; " + w, "", yes, ""},
		{"line: ssh", F, "ssh nas2 " + F + " sriov", W, no, ""},
		{"unit two execs", F, u("[Service]\nExecStart=" + F + " status\nExecStartPost=/bin/sh -c '[ -f /on ] && " + F + " sriov'"), "case \"$1\" in\nstatus) lspci ;;\nsriov) " + w + " ;;\nesac\n", no, ""},
		// (b)
		{"B default in var", F, F, "DEFAULT=sriov\ncase \"${1:-$DEFAULT}\" in\nsriov) " + w + " ;;\n*) echo usage ;;\nesac\n", yes, ""},
		{"B default in var 2", F, F, "DEFAULT=sriov\nMODE=\"${1:-$DEFAULT}\"\ncase \"$MODE\" in\nsriov) " + w + " ;;\n*) echo usage ;;\nesac\n", yes, ""},
		{"B set sriov", F, F, "[ $# -eq 0 ] && set sriov\ncase \"$1\" in\nsriov) " + w + " ;;\n*) echo usage ;;\nesac\n", yes, ""},
		{"B z default", F, F, "MODE=$1\n[ -z \"$MODE\" ] && MODE=sriov\ncase \"$MODE\" in\nsriov) " + w + " ;;\n*) echo usage ;;\nesac\n", yes, ""},
		{"B nocasematch", F, F + " SRIOV", "shopt -s nocasematch\ncase \"$1\" in\nsriov) " + w + " ;;\n*) echo usage ;;\nesac\n", yes, ""},
		{"B extglob", F, F + " sriov", "case \"$1\" in\n@(sriov|on)) " + w + " ;;\nesac\n", yes, ""},
		{"B second arg", F, F + " card0 sriov", "case \"$2\" in\nsriov) " + w + " ;;\nesac\n", yes, ""},
		{"B quoted arg", F, F + " \"sriov\"", "case \"$1\" in\nsriov) " + w + " ;;\nesac\n", yes, ""},
		{"B sh -c arg", F, "sh -c \"" + F + " sriov\"", "case \"$1\" in\nsriov) " + w + " ;;\nesac\n", yes, ""},
		{"B no shebang", "/mnt/tank/scripts/split", "bash /mnt/tank/scripts/split", "NOSHEBANG" + W, yes, ""},
		{"B no .sh, shebang", "/mnt/tank/scripts/split", "/mnt/tank/scripts/split", W, yes, ""},
		{"B cp", F, F, "echo 4 > /tmp/n\ncp /tmp/n " + G + "/sriov_numvfs\n", yes, ""},
		{"B dd", F, F, "echo 4 | dd of=" + G + "/sriov_numvfs\n", yes, ""},
		{"B append", F, F, "echo 4 >> " + G + "/sriov_numvfs\n", yes, ""},
		{"B heredoc", F, F, "cat > " + G + "/sriov_numvfs <<EOF\n4\nEOF\n", yes, ""},
		{"B test and write", F, F, "[ -w " + G + "/sriov_numvfs ] && { echo 4; } > " + G + "/sriov_numvfs\n", yes, ""},
		{"B cat other", F, F, "cat /mnt/tank/n > " + G + "/sriov_numvfs\n", yes, ""},
		{"B glob addr", F, F, "echo 4 > /sys/bus/pci/devices/*:03:00.0/sriov_numvfs\n", yes, ""},
		{"B split helper file", F, F, "F=" + G + "/sriov_numvfs\nwr() { printf '%s' \"$2\" > \"$1\"; }\nwr $F 4\n", yes, ""},
		{"B split helper dir", F, F, "wr() { echo \"$2\" > \"$1\"; }\nwr " + G + "/sriov_numvfs 4\n", yes, ""},
		{"B zero then helper", F, F, "wr() { echo \"$2\" > \"$1\"; }\necho 0 > " + G + "/sriov_numvfs\nwr " + G + "/sriov_numvfs 4\n", yes, ""},
		{"B path from two vars", F, F, "PF=" + G + "\nATTR=sriov_numvfs\necho 4 > $PF/$ATTR\n", yes, ""},
		{"B loop attr", F, F, "for a in sriov_drivers_autoprobe sriov_numvfs; do echo 1 > " + G + "/$a; done\n", yes, ""},
		{"B vfio on nic + split", F, F, "echo vfio-pci > " + D + "0000:0a:00.0/driver_override\nwr() { echo \"$2\" > \"$1\"; }\nwr " + G + "/sriov_numvfs 4\n", yes, ""},
		{"B nic + helper", F, F, "echo 8 > /sys/class/net/eth0/device/sriov_numvfs\nwr() { echo \"$2\" > \"$1\"; }\nwr " + G + "/sriov_numvfs 4\n", yes, ""},
		{"B unit", F, u("[Service]\nExecStart=/usr/bin/bash -c \"echo 4 > " + G + "/sriov_numvfs\""), "", yes, ""},
		{"B unit tee", F, u("[Service]\nExecStart=/bin/sh -c '/bin/echo 4 | /usr/bin/tee " + G + "/sriov_numvfs'"), "", yes, ""},

		{"a switch in a variable", F, F, "FLAG=/mnt/tank/on\n[ -e \"$FLAG\" ] && " + W, no, ""},
		{"its folder in a variable", F, F, "S=" + G + "\n[ -e \"$S\" ] && " + W, "SURE-sriov", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := sim.Options{Platform: model.TrueNAS}
			if c.second != "" {
				o.Cards = []sim.CardOptions{sim.B50(3), sim.B50(0x43)}
			}
			unit := strings.HasPrefix(c.command, "[Unit]")
			if unit {
				o.Platform = ""
			}
			r := newRig(t, o, func(h *sim.Host) {
				if plain, without := strings.CutPrefix(c.script, "NOSHEBANG"); without {
					h.Set(c.file, plain)
				} else {
					h.Set(c.file, "#!/bin/bash\n"+c.script)
				}
				k := host.Cmd{Name: "systemctl", Args: []string{"enable", "gpu-vfs.service"}}
				if unit {
					h.Set(unitDir+"/gpu-vfs.service", c.command)
				} else {
					b, _ := json.Marshal(map[string]any{"type": "COMMAND", "command": c.command, "when": "PREINIT", "enabled": true})
					k = host.Cmd{Name: "midclt", Args: []string{"call", "initshutdownscript.create", string(b)}}
				}
				if _, err := h.Run(t.Context(), k); err != nil {
					t.Fatal(err)
				}
			})
			for i, k := range r.state().Cards {
				got := "none"
				for _, x := range k.Conflicts {
					got = "doubt"
					if !x.Harmless {
						got = "SURE-" + string(k.Next)
					}
				}
				if want := []string{c.first, c.second}[i]; !strings.Contains(" "+want+" ", " "+got+" ") {
					t.Errorf("card %d: %s, not %s", i, got, want)
				}
			}
		})
	}
}
