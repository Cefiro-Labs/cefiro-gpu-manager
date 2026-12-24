package doctor

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

const (
	fwSHA    = "3c9f1b0f6a4d2e8890b7c5a1d3e4f60718293a4b5c6d7e8f9012233445566778"
	otherSHA = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
)

// personal is a healthy host with a person in it.
func personal() *setup {
	s := healthy()
	h := s.h
	h.Set("/etc/hostname", "atlas.fernandez.example\n")
	h.Set("/proc/sys/kernel/hostname", "atlas\n")
	s.st.Host.Hostname = "atlas"
	h.Set("/etc/hosts", "127.0.0.1 localhost\n192.168.1.40 atlas.fernandez.example atlas\n192.168.1.7 cronos synology # the NAS\nfe80::1 ip6-allnodes\n")
	h.Set("/etc/resolv.conf", "search casafdez.net\nnameserver 192.168.1.1\n")
	h.Set("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nmarta:x:1000:1000:Marta Fernández,,,:/home/marta:/bin/bash\nleo:x:1001:1001::/home/leo:/bin/sh\nnobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n")
	h.Set("/etc/pve/user.cfg", "user:root@pam:1:0:::root@mi-correo.example:::\nuser:nkarlsson@pve:1:0:Nils:Karlsson:nils@karlsson.example::\n")
	h.Dir("/home/abuela")
	h.Set("/sys/class/dmi/id/board_serial", "M80-F4021500123\n")
	h.Set("/sys/class/dmi/id/product_serial", "Default string\n")
	h.Set("/sys/class/dmi/id/chassis_serial", "0000000000\n")
	h.Set("/sys/class/dmi/id/product_uuid", "4c4c4544-0051-3510-8052-b4c04f564433\n")
	h.Set("/sys/class/dmi/id/board_name", "X670E Tomahawk\n")
	h.Set("/etc/machine-id", "9f86d081884c7d659a2feaa0c55ad015\n")
	h.Set("/etc/pve/lxc/210.conf", "arch: amd64\nhostname: pihole-marta\n")
	s.conf("101", "name: contabilidad\nmachine: q35\nostype: win11\ncpu: host\nonboot: 1\nsmbios1: uuid=7d1e8c3a-1111-4222-8333-944455566677\nnet0: virtio=BC:24:11:0A:0B:0C,bridge=vmbr0\nhostpci0: 0000:03:00.1,pcie=1\n")
	s.conf("102", "name: jellyfin-leo\nhostpci0: 0000:03:00.2,pcie=1\n")
	s.conf("104", "name: camaras\nmemory: 2048\n") // it has no card, but its name may show up anywhere
	g := s.g()
	g.VFs[0].Label, g.VFs[0].Users = "Contabilidad", []model.User{{Kind: "vm", ID: "101", Name: "contabilidad", Running: true, Via: "vfio", PID: 4242}}
	g.VFs[1].Label = "sala de estar"
	g.Users = []model.User{{Kind: "container", ID: "f3b1c2d4e5f6", Name: "fotos-abuela", Via: "dri"}, {Kind: "process", ID: "77", Name: "/home/marta/bin/render", Via: "dri"}}
	g.SRIOV.Desired.VFs[2].Label = "portátil de Nils"
	s.in.Samples[0].Clients = []model.Client{{PID: 77, Name: "python /home/leo/Secret Project/train.py"}}
	s.in.Firmware[b50].Profile = &model.Profile{SHA256: fwSHA, Version: "203.37", VFs: 24, Golden: true}
	s.in.Firmware[b50].Candidates = []model.Candidate{{Image: &model.Image{SHA256: fwSHA, Component: model.FWData, Version: "203.37", File: "marta-b50.bin"}, Verdict: "same"}}
	s.st.Host.Cmdline = "root=UUID=7d1e8c3a-aaaa-4222-8333-944455566677 ip=192.168.1.40::192.168.1.1:255.255.255.0:atlas:eno1:off iommu=pt nfsroot=192.168.1.7:/volume1/marta"
	h.Set("/etc/modprobe.d/vfio.conf", "# from marta@fernandez.example\noptions vfio-pci ids=8086:e212 # sn: 9XK4\noptions xe max_vfs=4\n")
	h.Set("/etc/udev/rules.d/90-net.rules", "SUBSYSTEM==\"net\", ATTR{address}==\"bc:24:11:de:ad:01\", NAME=\"lan0\"\n")
	s.log = bootLog + `[    1.000000] pci 0000:05:00.0: [8086:125c] igc MAC a8:a1:59:12:34:56 serial 2107123456
[    1.100000] vfio-pci: started by marta on ATLAS from 2a02:9130:84b2:1::7f and fe80::aaa1:59ff:fe12:3456%eno1
[    1.200000] xe 0000:03:00.0: process /home/marta/Documentos/tesis.py [contabilidad] token=ghp_a8Zk31LmQ9xYtR7vB2nC5dE8fG1hJ4kL6mN0
[    1.300000] DMAR: board M80-F4021500123 uuid 4c4c4544-0051-3510-8052-b4c04f564433
[    1.400000] usb 1-1: SerialNumber: 0123ABCD9999
`
	s.was = "[ 99.0] iommu: camaras talks to 100.101.102.103 and cronos.fernandez.example\n"
	h.Changes()
	return s
}

// everything that must not be in the report. Case does not matter.
var secrets = []string{
	"atlas", "fernandez", "fernández", "cronos", "synology", "casafdez", "marta", "leo", "nils", "karlsson", "abuela", "mi-correo",
	"M80-F4021500123", "4c4c4544", "9f86d081884c", "b4c04f564433", "7d1e8c3a", "944455566677",
	"contabilidad", "jellyfin", "camaras", "pihole", "sala de estar", "portátil", "fotos-", "tesis", "Documentos", "Secret Project", "train.py",
	"192.168.", "100.101.102.103", "2a02:9130", "fe80::", "aaa1:59ff", "bc:24:11", "a8:a1:59", "2107123456", "0123ABCD", "ghp_", "a8Zk31",
}

func unzip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		s, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		name, inside := strings.CutPrefix(f.Name, "cefiro-gpu-manager-report/")
		if !inside {
			t.Errorf("%s is outside the folder", f.Name)
		}
		out[name] = string(s)
	}
	return out
}

func TestBundleHidesThePerson(t *testing.T) {
	s := personal()
	cs := s.run(t)
	// Checks may quote anything: these repeat what a rule could have picked up.
	cs = append(cs, model.Check{ID: "x", Area: "app", Status: warn, Title: T("La VM 101 (contabilidad) de marta", "VM 101 (contabilidad), marta's"),
		Detail: T("Está en atlas.", "It is on atlas."), Fix: T("Mira /home/marta/x.", "See /home/marta/x."), Evidence: s.log + s.was})
	var b bytes.Buffer
	if err := Bundle(t.Context(), s.h, s.in, cs, &b); err != nil {
		t.Fatal(err)
	}
	if c := s.h.Changes(); len(c) > 0 {
		t.Errorf("the report changed the machine: %v", c)
	}
	files := unzip(t, b.Bytes())
	for name, text := range files {
		low := strings.ToLower(text)
		for _, x := range secrets {
			if i := strings.Index(low, strings.ToLower(x)); i >= 0 {
				t.Errorf("%s gives away %q: ...%q", name, x, low[max(0, i-60):min(len(low), i+60)])
			}
		}
	}
	// And yet it must be of use.
	for name, wants := range map[string][]string{
		"README.txt":               {"INFORME", "REPORT"},
		"report-es.txt":            {"Cefiro GPU Manager 1.0.0", "Arc Pro B50", "fwcode 21.1182", "kernel 7.2.5-1-pve", "[INFO] pci.ats 0000:03:00.0"},
		"report-en.txt":            {"ATS is on", "iommu=pt"},
		"kernel.txt":               {"GuC firmware from xe/bmg_guc_70.bin version 70.65.0", "[mac]", "[ip]", "0000:03:00.0"},
		"kernel-previous-boot.txt": {"[guest", "[ip]"},
		"devices.txt":              {"== card 0000:03:00.0", "== vf1 0000:03:00.1", "== audio 0000:04:00.0", "== port 0000:01:00.0", "device: 0xe212", "driver: vfio-pci", "X670E Tomahawk"},
		"settings.txt":             {"options vfio-pci ids=8086:e212", "/etc/modprobe.d/vfio.conf"},
		"guests.txt":               {"VM [guest ", ": starts with the host true, windows true, machine q35\n", "hostpci0: 0000:03:00.1,pcie=1"},
		"state.json":               {`"hwTotalVfs": 24`, `"hostname": "[host]"`, `"kernel": "7.2.5-1-pve"`, `"platform": "proxmox"`, `"label": "[guest`},
		"checks.json":              {`"id": "pci.ats"`, `"status": "info"`},
		"firmware.json":            {fwSHA, `"igsc": "1.0.1.0"`, `"golden": true`},
		"samples.json":             {`"mode": "live"`},
	} {
		text, there := files[name]
		if !there {
			t.Errorf("%s is missing", name)
		}
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q:\n%.3000s", name, w, text)
			}
		}
		if strings.HasSuffix(name, ".json") && !json.Valid([]byte(text)) {
			t.Errorf("%s is not JSON", name)
		}
	}
	if strings.Contains(files["devices.txt"], "sriov_numvfs") {
		t.Error("reading sriov_numvfs may block")
	}
	// The same guest gets the same name everywhere, or the report cannot be followed.
	var st model.State
	if err := json.Unmarshal([]byte(files["state.json"]), &st); err != nil {
		t.Fatal(err)
	}
	v := st.GPUs[0].VFs[0]
	if v.Label == "" || v.Label != v.Users[0].Name || !strings.Contains(files["report-en.txt"], "VM 101 ("+v.Label+")") {
		t.Errorf("label %q, user %q", v.Label, v.Users[0].Name)
	}
	if s.g().VFs[0].Label != "Contabilidad" {
		t.Error("the report changed the state of the app")
	}
}

func redactorOf(s *setup) *redactor { return newRedactor(s.h, s.in) }

// Every secret, stuck to whatever may surround it.
func TestRedactAdversarial(t *testing.T) {
	r := redactorOf(personal())
	kinds := map[string][]string{
		"host":   {"atlas", "ATLAS", "atlas.fernandez.example", "cronos", "Synology", "printer.lan", "cam-1.casa.local", "box.tail1234.ts.net"},
		"user":   {"marta", "MARTA", "Fernández", "leo", "nkarlsson", "Karlsson", "abuela", "someone@gmail.com", "svc@pam"},
		"guest":  {"contabilidad", "jellyfin-leo", "camaras", "pihole-marta", "sala de estar", "fotos-abuela"},
		"serial": {"M80-F4021500123", "m80-f4021500123"},
		"id":     {"9f86d081884c7d659a2feaa0c55ad015", "4C4C4544-0051-3510-8052-B4C04F564433", "0f8fad5b-d9cb-469f-a165-70867728950e"},
		"mac":    {"a8:a1:59:12:34:56", "A8-A1-59-12-34-56", "a8a1.5912.3456", "00:11:22:33:44:55:66:77"},
		"ipv4":   {"10.0.0.5", "192.168.1.40", "172.31.255.1", "100.64.0.9", "83.45.12.200", "010.001.002.003"},
		"ipv6":   {"2a02:9130:84b2:1::7f", "fe80::aaa1:59ff:fe12:3456", "fd00:1234:5678:0001:0002:0003:0004:0005", "FD00::42", "2001:db8::"},
		"path":   {"/home/marta/a.py", "/home/unknown/keys/id_rsa", "/var/home/zoe/x", "/root/notes.txt", "/mnt/tank/photos/1.jpg", "/media/usb-zoe", "/Users/zoe/Desktop"},
		"token": {"ghp_a8Zk31LmQ9xYtR7vB2nC5dE8fG1hJ4kL6mN0", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
			"AKIAIOSFODNN7EXAMPLE", "tskey-auth-kAbCdEf12CNTRL-xYz987654321", "sk-proj-Ab12Cd34Ef56Gh78Ij90", otherSHA, "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=", "aB/cD3/eF5/gH7/iJ9/kL1/mN3/oP5/qR7/sT9/uV0w="},
	}
	around := []string{"%s", " %s ", "\"%s\"", "'%s'", "(%s)", "[%s]", "<%s>", "%s,", "%s;x", "a=%s", "x: %s", "%s\n%s", "\t%s\t", "{%s}", "|%s|", "%s."}
	core := map[string]func(string) []string{ // what must not survive: any telling piece
		"ipv4": func(s string) []string { f := strings.Split(s, "."); return []string{strings.Join(f[1:], ".")} },
		"ipv6": func(s string) []string {
			f := strings.FieldsFunc(s, func(r rune) bool { return r == ':' })
			return []string{f[0] + ":", ":" + f[len(f)-1]}
		},
		"path": func(s string) []string { return []string{s[strings.LastIndexByte(s, '/')+1:]} },
		"host": func(s string) []string { return strings.SplitN(s, ".", 2)[:1] },
	}
	for kind, list := range kinds {
		for _, x := range list {
			parts := []string{x}
			if f := core[kind]; f != nil {
				parts = f(x)
			}
			for _, a := range around {
				in := strings.ReplaceAll(a, "%s", x)
				out := strings.ToLower(r.text(in))
				for _, p := range parts {
					if len(p) > 1 && strings.Contains(out, strings.ToLower(p)) {
						t.Errorf("%s: %q gives %q", kind, in, out)
					}
				}
			}
		}
	}
}

func TestRedactContexts(t *testing.T) {
	r := redactorOf(personal())
	for _, c := range []struct{ in, secret string }{
		{"PVEAPIToken=root@pam!cefiro-gpu-manager=5f0c7b1e-0000-4444-8888-123456789abc", "cefiro-gpu-manager=5f0c"},
		{"Authorization: Bearer abc.def-123456", "abc.def"},
		{"https://admin:hunter2@nas:5001/x", "hunter2"},
		{"mount -o username=zoe,password=hunter2 //10.0.0.7/share", "hunter2"},
		{"mount -o username=zoe,password=hunter2 //10.0.0.7/share", "zoe"},
		{`{"password":"hunter2 with spaces","x":1}`, "hunter2"},
		{"DB_PASSWORD='hunter2 x'", "hunter2"},
		{"api_key: hunter2", "hunter2"},
		{"wpa psk=hunter2", "hunter2"},
		{"-----BEGIN PRIVATE KEY-----\nMIIabc\nhunter2\n-----END PRIVATE KEY-----", "hunter2"},
		{"-----BEGIN PRIVATE KEY-----\ncut short hunter2", "hunter2"},
		{"Device Serial Number aa-bb-cc-ff-ff-dd-ee-0f", "aa-bb-cc"},
		{"Serial Number: S5GXNX0T123", "S5GXNX"},
		{"board s/n ABC123", "ABC123"},
		{"\"serial\": \"ABC-1\"", "ABC-1"},
		{"/dev/disk/by-id/nvme-Samsung_SSD_980_S5GXNX0T123", "S5GXNX"},
		{"ip=10.9.8.7::10.9.8.1:255.255.255.0:zoe-pc.lan:eno1:off", "10.9"},
		{"ip=10.9.8.7::10.9.8.1:255.255.255.0:zoe-pc.lan:eno1:off", "zoe-pc"},
		{"192.168.1.40.2049 > 10.9.8.7.51002", "9.8.7"},
		{"peer 10.9.8.7:8006", "10.9.8"},
		{"[fe80::12:34]:8006", "12:34"},
		{"GPU:fe80::12:34:", "12:34"},
		{"addr:2001:db8:1:2:3:4:5:6", "db8"},
		{"::ffff:10.9.8.7", "9.8.7"},
		{"from ip-10-9-8-7.ec2", "9-8-7"},
		{"enxa8a159123456: link up", "a8a159"},
		{"mac a8a159123456", "a8a159"},
		{"see http://nas-zoe.local/ now", "nas-zoe"},
		{"cd ~zoe/x", "zoe"},
		{"python /home/zoe/My Secret Project/train.py --x", "train"},
		{"Fernandez, FERNÁNDEZ", "fern"},
		{"mail.casafdez.net", "casafdez"},
		{"marta@zoe-asesores.example wrote", "asesores"},
		{"atlas.cuarto.lan", "cuarto"},
		{"/home/marta/atlas/zoe", "zoe"},
		{`open "/home/zoe/My Photos/1.jpg" failed`, "Photos"},
		{`/home/zoe/My\ Photos/1.jpg`, "Photos"},
		{"/home/zoe/My\\040Photos", "Photos"},
		{"file:///home/zoe/x", "zoe"},
		{"/HOME of marta2 and marta_old, martaNAS", "marta"},
		{"VM 999 (unknown-guest) uses it", "unknown-guest"},
		{"ZFS tank/fernandez@auto", "fernandez"},
		{"ruta “marta”", "marta"},
		{"Ｍarta leo's", "leo"},
		{"xe 0000:03:00.0: [drm] GT0: Timedout job: seqno=1, lrc_seqno=1, guc_id=2, flags=0x0 in yue-server [5523]", "yue"},
		{"Out of memory: Killed process 4121 (yue-server) total-vm:1kB", "yue"},
		{"INFO: task yue-server:5523 blocked for more than 120 seconds.", "yue"},
		{"CPU: 3 PID: 5523 Comm: yue-server Tainted", "yue"},
		{"Kernel command line: BOOT_IMAGE=/vmlinuz luks.key=abcd1234 iommu=pt", "abcd"},
		{"/usr/bin/kvm -id 107 -name 'Portatil de Zoe,debug-threads=on' -no-shutdown", "portatil"}, // no longer on the host
		{"/usr/bin/kvm -id 107 -name portatil -no-shutdown", "portatil"},
		{"qemu-system-x86_64 -name guest=portatil,debug-threads=on -S", "portatil"},
		{"internal error: QEMU unexpectedly closed the monitor (vm='Zoe's portatil'): vfio 0000:03:00.1: error", "portatil"},
		{"-iscsi 'initiator-name=iqn.1993-08.org.debian:01:9f8e7d6c5b4a'", "9f8e"},
		{"file=iscsi://10.0.0.7/iqn.2005-10.org.freenas.ctl:zoe/0", "zoe"},
		{"-drive file=/dev/zvol/tank-garcia/vm-107-disk-0,if=none", "garcia"},
	} {
		if out := r.text(c.in); strings.Contains(strings.ToLower(out), strings.ToLower(c.secret)) {
			t.Errorf("%q gives %q", c.in, out)
		}
	}
}

// The device mapper doubles the dashes of a volume group, and Debian's installer
// names it after the host.
func TestRedactDoubledDashes(t *testing.T) {
	s := whole()
	s.h.Set("/etc/hostname", "nas-garcía-2\n")
	r := redactorOf(s)
	for in, want := range map[string]string{
		"root=/dev/mapper/nas--garcia--2--vg-root ro quiet": "root=/dev/mapper/[host]--vg-root ro quiet",
		"root=/dev/mapper/nas--garcía--2--vg-root ro quiet": "root=/dev/mapper/[host]--vg-root ro quiet",
		"/dev/nas-garcia-2-vg/root":                         "/dev/[host]-vg/root",
	} {
		if got := r.text(in); got != want {
			t.Errorf("%q gives %q", in, got)
		}
	}
	for name, want := range map[string]int{"atlas": 1, "nas-ana": 2, "garcía": 2, "nas-garcía": 4} {
		r := &redactor{}
		if r.add(name, "[host]", false); len(r.names) != want {
			t.Errorf("%s is looked for in %d ways, want %d", name, len(r.names), want)
		}
	}
}

// Without these the report would not be of any help.
func TestRedactKeepsTheTechnicalData(t *testing.T) {
	for _, l := range []string{"INFO: task kvm:4121 blocked for more than 120 seconds.", "Kernel command line: quiet intel_iommu=on iommu=pt pci=noats xe.max_vfs=4",
		"xe 0000:03:00.0: [drm] GT0: Timedout job: seqno=1 in no process [-1]", "2026-12-24 10:03:07.120  kernel  ok      vfio-pci 0000:03:00.1: reset done"} {
		if got := redactorOf(personal()).text(l); got != l {
			t.Errorf("%q becomes %q", l, got)
		}
	}
	s := personal()
	s.in.Firmware[b50].IGSC = "1.0.1.0"
	r := redactorOf(s)
	for _, x := range []string{
		"xe 0000:03:00.0: [drm] GT0: Using GuC firmware from xe/bmg_guc_70.bin version 70.65.0",
		"[   12.345678] pci 0000:03:00.0: BAR 2 [mem 0x6000000000-0x63ffffffff 64bit pref]: assigned",
		"0x0000006000000000 0x00000063ffffffff 0x000000000014220c",
		"pci 0000:03:00.0: VF BAR 2 [mem size 0xc00000000 64bit pref]: can't assign; no space",
		"iommu ivhd0: AMD-Vi: Event logged [IOTLB_INV_TIMEOUT device=0000:03:00.0 address=0x100]",
		"AMD-Vi: Event logged [IO_PAGE_FAULT domain=0x0024 address=0xfffffffdf8000000 flags=0x0008]",
		"BOOT_IMAGE=/vmlinuz-7.2.5-1-pve root=/dev/mapper/pve-root ro quiet iommu=pt pci=noats",
		"pcie_acs_override=downstream,multifunction default_hugepagesz=1G xe.vram_bar_size=-1 initcall_blacklist=sysfb_init",
		"03:00.1, 03:00.2, 03:01.0", "8086:e212/8086:1114", "203.37", "21.1182", "igsc 1.0.1.0, fwupd 2.0.16", "driver 32.0.101.8314",
		"32.0 GT/s x8", "48 GiB", "~500 MiB", "2026-12-23T10:20:30Z", "10:20:30", "2025-10-01", "options vfio-pci ids=8086:e212 disable_vga=1",
		"hostpci0: 0000:03:00.1,pcie=1,x-vga=1", "fwdata sha256 " + fwSHA,
		"echo auto > /sys/bus/pci/devices/0000:03:00.0/power/control", "/etc/rc.local", "/etc/modprobe.d/vfio.conf", "/boot/config/sriov.cfg",
		"/sys/kernel/debug/dri/0000:03:00.0/gt0/pf/exec_quantum_ms", "arc-sriov.service", "xe-vfio-pci", "snd_hda_intel", "iommu.passthrough=1",
		"Direct firmware load for xe/fan_control_8086_e20b_8086_1100.bin failed with error -2",
		"Proxmox VE 9.3.2 (pve-manager)", "VF 1: 4 GiB > 2 GiB", "Initialized xe 1.1.0 for 0000:03:00.0 on minor 1",
	} {
		if got := r.text(x); got != x {
			t.Errorf("%q\nturns into\n%q", x, got)
		}
	}
	for _, x := range append(ruleTexts(t), readme) { // nor the app's own words
		if got := r.text(x); got != x {
			t.Errorf("%q\nturns into\n%q", x, got)
		}
	}
}

// ruleTexts are the words of every check that the rule cases bring out.
func ruleTexts(t *testing.T) (out []string) {
	for _, c := range ruleCases {
		s := c.base()
		if c.do != nil {
			c.do(s)
		}
		s.logs()
		for _, k := range Run(t.Context(), s.h, s.in) {
			if k.ID == c.id && k.Area != "guests" { // those name guests
				out = append(out, both(k.Title), both(k.Detail), both(k.Fix))
			}
		}
	}
	return out
}

// A machine whose names are ordinary words must still give a readable report.
func TestCommonNames(t *testing.T) {
	s := whole()
	s.h.Set("/etc/hostname", "pve\n")
	s.h.Set("/proc/sys/kernel/hostname", "pve\n")
	s.st.Host.Hostname = "pve"
	s.h.Set("/etc/passwd", "admin:x:1000:1000:Local Administrator:/home/admin:/bin/bash\n")
	s.conf("100", "name: 100\n")
	s.conf("101", "name: gpu\nhostpci0: 03:00.0\n")
	s.conf("102", "name: cefiro-gpu-manager\n")
	s.h.Set("/sys/class/dmi/id/board_serial", "Unknown\n")
	s.h.Set("/sys/class/dmi/id/product_serial", "00000000\n")
	r := redactorOf(s)
	for _, x := range []string{"kernel 7.2.5-1-pve", "Unknown header type 7f", "0x0000000000000000", "GPU HANG", "Runtime PM", "100 MHz", "xe driver of the local admin", "quiet cefiro-gpu-manager.off=1 ro", "/usr/local/sbin/cefiro-gpu-manager-bind"} {
		if got := r.text(x); got != x {
			t.Errorf("%q turns into %q", x, got)
		}
	}
	if b, err := r.json(s.st); err != nil || !strings.Contains(string(b), `"hostname": "[host]"`) {
		t.Errorf("%v %s", err, b)
	}
}

type badWriter struct{ left int }

func (w *badWriter) Write(b []byte) (int, error) {
	if w.left -= len(b); w.left < 0 {
		return 0, errors.New("the browser left")
	}
	return len(b), nil
}

func TestBundleReportsWriteErrors(t *testing.T) {
	s := healthy()
	s.logs()
	for _, left := range []int{0, 5000} {
		if err := Bundle(t.Context(), s.h, s.in, []model.Check{}, &badWriter{left}); err == nil {
			t.Errorf("no error after %d bytes", left)
		}
	}
}

func TestBundleWithNothing(t *testing.T) {
	var b bytes.Buffer
	if err := Bundle(t.Context(), sim.New(sim.Options{Platform: model.Unraid}), Input{}, nil, &b); err != nil {
		t.Fatal(err)
	}
	files := unzip(t, b.Bytes())
	if files["README.txt"] == "" || files["report-es.txt"] == "" {
		t.Errorf("%v", files)
	}
	for n, s := range files {
		if s == "" || s == "null\n" {
			t.Errorf("%s is empty", n)
		}
	}
}

// slow blocks on some files, as sysfs does while the kernel waits for a device.
type slow struct {
	host.Host
	on      string
	release chan struct{}
}

func (s slow) ReadFile(p string) ([]byte, error) {
	if strings.HasSuffix(p, s.on) {
		<-s.release
	}
	return s.Host.ReadFile(p)
}

func TestBundleDoesNotHang(t *testing.T) {
	s := healthy()
	s.logs()
	for _, on := range []string{"/power_state", "/etc/passwd"} {
		h := slow{s.h, on, make(chan struct{})}
		if on == "/power_state" {
			s.h.Set(s.file(b50, "power_state"), "D0\n")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		start := time.Now()
		err := Bundle(ctx, h, s.in, nil, io.Discard)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: took %s", on, d)
		}
		if on == "/etc/passwd" && err == nil {
			t.Error("a report was made without knowing which names to hide")
		}
		cancel()
		close(h.release)
	}
}

func TestDevicesSkipsWhatWakesOrBlocks(t *testing.T) {
	s := healthy()
	s.h.Hook(s.file(b50, "sriov_numvfs"), func() string { t.Error("sriov_numvfs was read"); return "0\n" }, nil)
	out := devices(s.h, s.st.GPUs)
	for _, w := range []string{b50, vf1, pci.Group(s.h, b50), "sriov_totalvfs: 24", "resource 9: 0x0000030402000000 0x0000031001ffffff"} {
		if !strings.Contains(out, w) {
			t.Errorf("lacks %q:\n%s", w, out)
		}
	}
}

// No name of a guest is too short, too common or too much like something else to be hidden.
func TestBundleHidesOddNames(t *testing.T) {
	const id = "c39e9acf"
	names := map[string][]string{ // the name, and what must not be left of it
		"ia": {"VM ia"}, "pc": {"VM pc"}, "2024": {"VM 2024"}, "win11": {"VM win11"}, "contabilidad-10-0-0-5": {"contabilidad"},
		"Contabilidad 192.168.1.50": {"ontabilidad"}, "Asesoria (win.lan)": {"sesoria"}, "Ana 10.0.0.9": {"Ana"},
	}
	for name, pieces := range names {
		for _, p := range []model.Platform{model.Proxmox, model.TrueNAS} {
			s := healthy()
			s.st.Host.Platform = p
			u := model.User{Kind: "vm", ID: "101", Name: name, Running: true, Via: "vfio"}
			if p == model.Proxmox {
				s.conf("101", "name: "+name+"\nmachine: pc-i440fx-10.0\nostype: win11\nhostpci0: 0000:03:00.0\n")
			} else {
				u.ID = id
				s.h.Set("/etc/libvirt/qemu/"+id+".xml", "<domain type='kvm'><name>"+id+"</name><title>"+name+"</title><os><type machine='pc-i440fx-10.0'>hvm</type></os><devices>"+
					"<hostdev type='pci'><source><address domain='0x0000' bus='0x03' slot='0x00' function='0x0'/></source></hostdev></devices></domain>")
			}
			s.g().Users = []model.User{u, {Kind: "container", ID: "104", Name: name, Running: true, Via: "dri"}}
			s.g().SRIOV.UsableVRAM = 1 // nothing is left for the host: the check names the container
			checks := s.run(t)
			if strings.Contains(name, " ") || strings.Contains(name, "-") { // the ones that look like nothing else, wherever they are
				checks = append(checks, model.Check{ID: "x", Area: "app", Status: warn, Title: T("Aviso de "+name+".", "Notice from "+name+".")})
			}
			var b bytes.Buffer
			if err := Bundle(t.Context(), s.h, s.in, checks, &b); err != nil {
				t.Fatal(err)
			}
			files := unzip(t, b.Bytes())
			for file, text := range files {
				for _, x := range append(pieces, id) {
					if i := strings.Index(text, x); i >= 0 {
						t.Errorf("%s, %s: %s gives away %q: ...%q", p, name, file, x, text[max(0, i-60):min(len(text), i+60)])
					}
				}
			}
			if !strings.Contains(files["report-es.txt"], "container [guest ") {
				t.Errorf("%s, %s: the container is not mentioned:\n%s", p, name, files["report-es.txt"])
			}
			if !strings.Contains(files["guests.txt"], "VM [guest ") || !strings.Contains(files["report-es.txt"], "VM [guest ") {
				t.Errorf("%s, %s: the VM is not mentioned:\n%s\n%s", p, name, files["guests.txt"], files["report-es.txt"])
			}
			var st model.State
			if err := json.Unmarshal([]byte(files["state.json"]), &st); err != nil {
				t.Fatal(err)
			}
			if got := st.GPUs[0].Users[0]; p == model.TrueNAS && got.ID != got.Name || p == model.Proxmox && got.ID != "101" {
				t.Errorf("%s, %s: %+v", p, name, got)
			}
		}
	}
}

// The boot settings are where each system keeps them.
func TestBundleSettings(t *testing.T) {
	for _, c := range []struct {
		p     model.Platform
		files map[string]string
		wants []string
	}{
		{model.Unraid, map[string]string{"/boot/config/vfio-pci.cfg": "BIND=0000:03:00.0|8086:e212\n", "/boot/config/go": "#!/bin/bash\nemhttp &\n/usr/local/sbin/cefiro-gpu-manager provision\n",
			"/boot/syslinux/syslinux.cfg": "label Unraid OS\n  append initrd=/bzroot pci=noats\n", "/boot/config/sriovvfs.cfg": "BIND=0000:03:00.1\n", "/boot/config/modprobe.d/xe.conf": "options xe max_vfs=4\n"},
			[]string{"BIND=0000:03:00.0", "cefiro-gpu-manager provision", "append initrd=/bzroot pci=noats", "BIND=0000:03:00.1", "max_vfs=4"}},
		{model.Arch, map[string]string{"/boot/loader/entries/arch.conf": "title Arch\noptions root=/dev/sda1 pci=noats\n"}, []string{"options root=/dev/sda1 pci=noats"}},
		{model.TrueNAS, nil, []string{"kernel_extra_options: ", "isolated_gpu_pci_ids: "}},
	} {
		h := sim.New(sim.Options{Platform: c.p, Cards: []sim.CardOptions{sim.B50(3)}})
		for p, text := range c.files {
			h.Set(p, text)
		}
		got := settings(t.Context(), h, c.p)
		for _, w := range c.wants {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %q:\n%s", c.p, w, got)
			}
		}
		if strings.Contains(got, "emhttp") {
			t.Errorf("%s: it takes what does not concern the card:\n%s", c.p, got)
		}
	}
}
