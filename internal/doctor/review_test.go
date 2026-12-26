package doctor

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

func TestImplicitZeroMaxVFs(t *testing.T) {
	s := whole()
	s.g().TotalVFs = 0
	s.st.Host.Kernel = "6.14.8-2-pve"
	s.st.Host.Platform = model.Proxmox
	s.h.Set("/sys/module/xe/parameters/max_vfs", "0\n") // default of xe before 6.17
	k := s.check(t, "sriov.kernel", b50)
	if !strings.Contains(k.Detail.EN, "kernel default") || !strings.Contains(k.Evidence, "/sys/") {
		t.Fatalf("%+v", k)
	}
}

func TestEarlierVFProbeFailure(t *testing.T) {
	s := healthy()
	s.log += "[    9.000000] xe 0000:03:00.2: probe with driver xe failed with error -71\n" +
		"[   20.000000] xe 0000:03:00.0: [drm] PF: Disabled 3 VFs\n" +
		"[   21.000000] xe 0000:03:00.0: [drm] PF: Enabled 3 of 24 VFs\n"
	k := s.check(t, "sriov.vfs", b50)
	if k.Status != ok {
		t.Fatalf("obsolete probe error: %+v", k)
	}
}

func TestFirmwareLabelInBundle(t *testing.T) {
	s := personal()
	s.in.Firmware[b50].Label = "SPARKLE-B50-24VF"
	var b bytes.Buffer
	if err := Bundle(t.Context(), s.h, s.in, s.run(t), &b); err != nil {
		t.Fatal(err)
	}
	files := unzip(t, b.Bytes())
	if !strings.Contains(files["firmware.json"], "SPARKLE-B50-24VF") {
		t.Fatal("firmware label removed")
	}
}

type hereHost struct{ host.Host }

func (h hereHost) Run(ctx context.Context, c host.Cmd) (host.Result, error) {
	c.OnHost = false
	return h.Host.Run(ctx, c)
}

func TestLongKernelJournal(t *testing.T) {
	dir := t.TempDir()
	const wedgedLine = "xe 0000:03:00.0: [drm] *ERROR* CRITICAL: Xe has declared device 0000:03:00.0 as wedged."
	must := func(name, body string) {
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The ring has already lost the boot, but it has the latest.
	must("dmesg", "#!/bin/sh\necho '[ 8000.000000] xe 0000:03:00.0: [drm] GT0: reset done'\necho '[ 9000.000000] "+wedgedLine+"'\n")
	// The journal has it all: the boot, 6 MB of firewall lines, and the latest.
	must("journalctl", `#!/bin/sh
case "$*" in *" -1 "*) exit 0;; esac
echo '[    0.000000] kernel: Linux version 7.2.5'
echo '[    4.900000] kernel: [drm] Initialized xe 1.1.0 for 0000:03:00.0 on minor 1'
awk 'BEGIN { for (i = 0; i < 60000; i++) printf "[ %5d.000000] kernel: [UFW BLOCK] IN=eth0 OUT= MAC=aa:bb:cc:dd:ee:ff:00:11:22:33:44:55:08:00 SRC=203.0.113.%d DST=198.51.100.7 LEN=40\n", 100+i%7000, i%250 }'
echo '[ 9000.000000] kernel: `+wedgedLine+`'
`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	k := readLog(t.Context(), hereHost{host.NewReal("/")})
	has := false
	for _, l := range k.lines {
		has = has || strings.Contains(l, "wedged")
	}
	if !k.read || !k.whole || !has {
		t.Fatalf("read=%v whole=%v lines=%d wedged=%v", k.read, k.whole, len(k.lines), has)
	}
}

func TestRedactProcessNames(t *testing.T) {
	r := redactorOf(personal())
	for _, line := range []string{
		"Killed process 123 (Secret App) total-vm:1kB",
		"INFO: task Secret App:5523 blocked",
		"CPU: 3 PID: 5523 Comm: Secret App Tainted",
		"La tiene abierta el proceso Secret App (PID 77).",
	} {
		got := r.text(line)
		if strings.Contains(got, "Secret") || strings.Contains(got, "App") || !strings.Contains(got, "[program]") {
			t.Errorf("name left in %q", got)
		}
	}
	const technical = "version 24.0.110.5 std::vector"
	if got := r.text(technical); got != technical {
		t.Errorf("technical identifiers changed: %q", got)
	}
}
