package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/sim"
)

// entry is a package as "apt-cache policy" shows it. Without a repository only what is
// installed is known.
func entry(name, installed, candidate string, offered bool) string {
	s := fmt.Sprintf("%s:\n  Installed: %s\n  Candidate: %s\n  Version table:\n", name, installed, candidate)
	if offered {
		s += "     " + candidate + " 500\n        500 http://deb.example.org trixie/main amd64 Packages\n"
	}
	return s + " *** " + installed + " 100\n        100 /var/lib/dpkg/status\n"
}

const (
	pve     = "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_CODENAME=trixie\n"
	pve8    = "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\nVERSION_CODENAME=bookworm\n"
	noble   = "PRETTY_NAME=\"Ubuntu 24.04.4 LTS\"\nVERSION_ID=\"24.04\"\nID=ubuntu\nID_LIKE=debian\nVERSION_CODENAME=noble\n"
	leap    = "PRETTY_NAME=\"openSUSE Leap 16.0\"\nVERSION_ID=\"16.0\"\nID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n"
	noble26 = "PRETTY_NAME=\"Ubuntu 26.04.1 LTS\"\nVERSION_ID=\"26.04\"\nID=ubuntu\nID_LIKE=debian\n"
)

func TestDrivers(t *testing.T) {
	now := fmt.Sprint(time.Now().Unix())
	then := time.Now().AddDate(0, 0, -40)
	old := fmt.Sprint(then.Unix())
	for _, c := range []struct {
		name, release string
		p             model.Platform
		apt           string // what it answers; "" when it is not there
		looked        string // what stat answers
		packages      int
		newer         bool
		says, not     string
		commands      []string
	}{
		{"Proxmox, newer files", pve, model.Proxmox, entry("pve-firmware", "3.18-9", "3.18-10", true) + entry("proxmox-default-kernel", "2.1.0", "2.1.0", true), now, 2, true,
			"newer version of \"pve-firmware\". Install it", "apt knew", []string{"apt update; apt install --only-upgrade pve-firmware; update-initramfs -u -k all"}},
		{"Proxmox, newer kernel", pve, model.Proxmox, entry("pve-firmware", "3.18-10", "3.18-10", true) + entry("proxmox-kernel-7.2", "7.2.4-1", "7.2.6-1", true) + entry("proxmox-default-kernel", "2.0.0", "2.1.0", true), now, 3, true,
			"\"proxmox-default-kernel\" and \"proxmox-kernel-7.2\"", "pve-firmware", []string{"apt update; apt install --only-upgrade proxmox-default-kernel proxmox-kernel-7.2"}},
		{"Proxmox, up to date", pve, model.Proxmox, entry("pve-firmware", "3.18-10", "3.18-10", true), now, 1, false, "nothing newer than what is installed", "apt knew", nil},
		{"Proxmox without its repository", pve, model.Proxmox, entry("pve-firmware", "3.18-9", "3.18-9", false) + entry("proxmox-default-kernel", "2.1.0", "2.1.0", false), now, 2, false, "offers \"pve-firmware\" or \"proxmox-default-kernel\", so apt cannot tell", "nothing newer", nil},
		{"Proxmox, old lists", pve, model.Proxmox, entry("pve-firmware", "3.18-9", "3.18-9", true), old + "\n" + old, 1, false, "what apt knew on " + then.Format(time.DateOnly), "", []string{"apt update"}},
		{"Proxmox, old lists with something newer", pve, model.Proxmox, entry("pve-firmware", "3.18-8", "3.18-9", true), old, 1, true, "what apt knew on", "", []string{"apt update; apt install --only-upgrade pve-firmware; update-initramfs -u -k all"}},
		{"it looked again and nothing had changed", pve, model.Proxmox, entry("pve-firmware", "3.18-9", "3.18-9", true), old + "\n" + now, 1, false, "nothing newer", "apt knew", nil},
		{"nobody knows when it looked", pve, model.Proxmox, entry("pve-firmware", "3.18-9", "3.18-9", true), "", 1, false, "nothing newer", "apt knew", nil},
		{"Proxmox with the package of Debian", pve, model.Proxmox, entry("pve-firmware", "3.18-10", "3.18-10", true) + entry("firmware-intel-graphics", "1", "2", true), now, 1, false, "nothing newer", "intel-graphics", nil},
		{"Debian", pve, model.Debian, entry("firmware-intel-graphics", "20260810-1~bpo13+1", "20261019-1~bpo13+1", true) + entry("linux-image-amd64", "7.3.8-1~bpo13+1", "7.3.8-1~bpo13+1", true), now, 2, true,
			"firmware-intel-graphics", "Proxmox", []string{"apt update; apt install --only-upgrade firmware-intel-graphics"}},
		{"Debian, not installed", pve, model.Debian, "firmware-intel-graphics:\n  Installed: (none)\n  Candidate: 20250410-2\n  Version table:\n     20250410-2 500\n        500 http://deb.example.org trixie/main amd64 Packages\n", now, 0, false, "does not know", "nothing newer than", nil},
		{"held back by its owner", pve, model.Debian, "linux-image-amd64:\n  Installed: 6.12.41-1\n  Candidate: (none)\n  Version table:\n *** 6.12.41-1 -1\n        500 http://deb.example.org trixie/main amd64 Packages\n        100 /var/lib/dpkg/status\n", now, 1, false, "nothing newer", "", nil},
		{"Ubuntu 24.04", noble, model.Debian, entry("linux-firmware-intel-graphics", "20240318-0ubuntu3.1", "20240318-0ubuntu3.1", true) + entry("linux-generic-hwe-24.04", "7.0.0-50.50~24.04.1", "7.0.0-56.56~24.04.1", true), now, 2, true,
			"linux-generic-hwe-24.04", "intel-graphics", []string{"apt update; apt install --only-upgrade linux-generic-hwe-24.04"}},
		{"apt does not answer", pve, model.Proxmox, "", now, 0, false, "could not ask apt", "nothing newer", nil},
		{"apt says nothing", pve, model.Proxmox, "\n", now, 0, false, "does not know", "nothing newer than", nil},
		{"TrueNAS", "", model.TrueNAS, entry("linux-image-amd64", "1", "2", true), now, 0, false, "System → Update", "apt", nil},
		{"Unraid", "", model.Unraid, "", now, 0, false, "Tools → Update OS", "apt", nil},
		{"Fedora", "", model.Fedora, "", now, 3, true, "newer version of \"intel-gpu-firmware\"", "apt", []string{"dnf upgrade --refresh intel-gpu-firmware; dracut -f --regenerate-all"}},
		{"openSUSE Tumbleweed", "", model.SUSE, "", now, 2, true, "newer version of \"kernel-firmware-i915\"", "apt", []string{"zypper refresh; zypper dup"}},
		{"openSUSE Leap", leap, model.SUSE, "", now, 2, true, "It is what zypper knew", "apt", []string{"zypper refresh; zypper update kernel-firmware-i915"}},
		{"Arch", "", model.Arch, "", now, 2, true, "newer version of \"linux-firmware-intel\"", "apt", []string{"pacman -Syu"}},
		{"Manjaro", "PRETTY_NAME=\"Manjaro Linux\"\nID=manjaro\nID_LIKE=arch\n", model.Arch, "", now, 2, true, "newer version", "pacman -S", nil},
		{"RHEL", "PRETTY_NAME=\"Red Hat Enterprise Linux 10\"\nID=rhel\n", model.Fedora, "", now, 3, true, "newer version", "apt", []string{"dnf upgrade --refresh intel-gpu-firmware; dracut -f --regenerate-all"}},
		{"another one", "", model.OtherOS, "", now, 0, false, "normal updates", "apt", nil},
	} {
		h := sim.New(sim.Options{Platform: c.p})
		if c.release != "" {
			h.Set("/etc/os-release", c.release)
		}
		h.Handle("apt-cache", func(context.Context, host.Cmd) (host.Result, error) {
			if c.apt == "" {
				return host.Result{Code: 127}, errors.New("apt-cache: command not found")
			}
			return sim.OK(c.apt)
		})
		h.Handle("stat", func(context.Context, host.Cmd) (host.Result, error) {
			return host.Result{Code: 1, Stdout: c.looked}, nil
		})
		h.Changes()
		d := Drivers(t.Context(), host.ReadOnly(h))
		if len(d.Packages) != c.packages || d.Newer != c.newer || !slices.Equal(d.Commands, c.commands) {
			t.Errorf("%s: %+v", c.name, d)
		}
		if !strings.Contains(d.How.EN, c.says) || c.not != "" && strings.Contains(d.How.ES+d.How.EN+strings.Join(d.Commands, " "), c.not) || d.How.ES == "" || strings.Contains(d.How.ES, "  ") {
			t.Errorf("%s: %q", c.name, d.How)
		}
		if b, _ := json.Marshal(d); strings.Contains(string(b), "null") || d.Kernel == "" || d.Separate != "" {
			t.Errorf("%s: %s", c.name, b)
		}
		if l := h.Changes(); len(l) > 0 {
			t.Errorf("%s: it changed the host: %q", c.name, l)
		}
	}
}

func TestDriversSeparate(t *testing.T) {
	h := sim.New(sim.Options{})
	for v, want := range map[string]string{
		"backported from drm-tip using backports xebr_v7.3.38_261118.23\n": "v7.3.38_261118.23",
		"1.1.0\n": "", "xebr_\n": "", "xebr_" + strings.Repeat("9", 5000): strings.Repeat("9", 64),
	} {
		h.Set("/sys/module/xe/version", v)
		if d := Drivers(t.Context(), h); d.Separate != want || d.Kernel != "7.2.5-1-pve" {
			t.Errorf("%.80q: %+v", v, d)
		}
	}
}

// The simulator answers as the real one, and somebody has something to see in it.
func TestDriversInTheDemo(t *testing.T) {
	for p, want := range map[model.Platform]int{model.Proxmox: 3, model.Debian: 2, model.Fedora: 3, model.SUSE: 2, model.Arch: 2} {
		d := Drivers(t.Context(), sim.Demo(p))
		f, ok := d.Files()
		if len(d.Packages) != want || !d.Newer || !ok || !f.Newer() || strings.Contains(d.How.EN, "apt knew") {
			t.Errorf("%s: %+v", p, d)
		}
	}
}

// A host that does not answer costs little, and nothing is claimed.
func TestDriversStuck(t *testing.T) {
	h := sim.New(sim.Options{})
	h.Handle("apt-cache", func(ctx context.Context, _ host.Cmd) (host.Result, error) {
		<-ctx.Done()
		return host.Result{}, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if d := Drivers(ctx, h); d.Newer || len(d.Packages) > 0 || !strings.Contains(d.How.EN, "could not ask") {
		t.Errorf("%+v", d)
	}
}

// What the real tools answer, and what is made of it. The rest of their answers is in the
// simulator.
func TestOtherTools(t *testing.T) {
	const dnf5 = "\nUpgrades\nkernel-core.x86_64        7.3.11-200.fc45   updates\nlinux-firmware.noarch     1:20261117-1.fc45 updates\n"
	for _, c := range []struct {
		name, tool, out, err string
		p                    model.Platform
		code                 int
		newer                string // package and version, "" for none
		says                 string
		commands             []string
	}{
		{"dnf, a heading and an epoch", "dnf", dnf5, "", model.Fedora, 100, "linux-firmware 20261117-1.fc45", "newer version of \"linux-firmware\" and \"kernel-core\"", []string{"dnf upgrade --refresh; dracut -f --regenerate-all"}},
		{"dnf, only the kernel", "dnf", "kernel-core.x86_64 7.3.11-200.fc45 updates\n", "", model.Fedora, 100, "kernel-core 7.3.11-200.fc45", "newer version of \"kernel-core\"", []string{"dnf upgrade --refresh"}},
		{"dnf, only the files", "dnf", "linux-firmware.noarch 1:20261117-1.fc45 updates\n", "", model.Fedora, 100, "linux-firmware 20261117-1.fc45", "newer version of \"linux-firmware\"", []string{"dnf upgrade --refresh linux-firmware; dracut -f --regenerate-all"}},
		{"dnf, nothing", "dnf", "", "", model.Fedora, 0, "", "dnf proposes nothing newer", []string{"dnf check-update --refresh"}},
		{"dnf without its lists", "dnf", "", "Error: Cache-only enabled but no cache for 'baseos'", model.Fedora, 1, "", "dnf does not have the list", []string{"dnf check-update --refresh"}},
		{"zypper, nothing", "zypper", "<stream>\n<update-status version=\"0.6\">\n<update-list>\n</update-list>\n</update-status>\n</stream>", "", model.SUSE, 0, "", "zypper dup proposes nothing newer", []string{"zypper refresh"}},
		{"zypper, a patch is not a package", "zypper", "<update-status><update kind=\"patch\" name=\"kernel-default\" edition=\"9\" ></update></update-status>", "", model.SUSE, 0, "", "proposes nothing newer", []string{"zypper refresh"}},
		{"zypper without repositories", "zypper", "<stream><message type=\"warning\">No repositories defined.</message></stream>", "", model.SUSE, 6, "", "zypper does not have the list", []string{"zypper refresh"}},
		{"zypper is busy", "zypper", "", "System management is locked", model.SUSE, 7, "", "zypper does not have the list", []string{"zypper refresh"}},
		{"pacman, nothing", "pacman", "", "", model.Arch, 1, "", "pacman proposes nothing newer", []string{"pacman -Syu"}},
	} {
		h := sim.New(sim.Options{Platform: c.p})
		h.Handle(c.tool, func(_ context.Context, k host.Cmd) (host.Result, error) {
			if k.Args[0] == "-Q" {
				return sim.OK("linux 7.3.10.arch1-1\n")
			}
			return host.Result{Code: c.code, Stdout: c.out, Stderr: c.err}, nil
		})
		d := Drivers(t.Context(), host.ReadOnly(h))
		got := ""
		for _, p := range d.Packages {
			if p.Newer() && got == "" {
				got = p.Name + " " + p.Candidate
			}
		}
		if got != c.newer || !strings.Contains(d.How.EN, c.says) || !slices.Equal(d.Commands, c.commands) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
	h := sim.New(sim.Options{Platform: model.SUSE})
	h.Set("/usr/sbin/transactional-update", "")
	if d := Drivers(t.Context(), h); len(d.Packages) > 0 || len(d.Commands) > 0 || !strings.Contains(d.How.EN, "does not check") {
		t.Errorf("a system that is replaced whole: %+v", d)
	}
}

func TestReinstall(t *testing.T) {
	for p, want := range map[model.Platform]string{
		model.Fedora: "dnf reinstall ", model.SUSE: "zypper install --force kernel-firmware-i915", model.Arch: "pacman -S ", model.Proxmox: "apt update; apt install --reinstall ",
	} {
		for _, release := range []string{"", leap} {
			if release != "" && p != model.SUSE {
				continue
			}
			h := sim.New(sim.Options{Platform: p})
			if release != "" {
				h.Set("/etc/os-release", release)
			}
			if f, ok := Drivers(t.Context(), h).Files(); !ok || !strings.HasPrefix(f.Reinstall(), want) {
				t.Errorf("%s: %t %q", p, ok, f.Reinstall())
			}
		}
	}
}

// zypper downloads what it has never read, whatever it is told.
func TestZypperWithoutItsLists(t *testing.T) {
	h := sim.New(sim.Options{Platform: model.SUSE})
	h.Set("/etc/zypp/repos.d/a.repo", "[openSUSE:repo-oss]\nenabled=1\nbaseurl=http://x\n[debug]\nenabled=0\n")
	asked := 0
	h.Handle("zypper", func(context.Context, host.Cmd) (host.Result, error) {
		asked++
		return sim.OK("<update-status></update-status>")
	})
	if d := Drivers(t.Context(), h); asked != 0 || !strings.Contains(d.How.EN, "does not have the list") || !slices.Equal(d.Commands, []string{"zypper refresh"}) {
		t.Errorf("%d %+v", asked, d)
	}
	h.Set("/var/cache/zypp/solv/openSUSE:repo-oss/solv", "x")
	if d := Drivers(t.Context(), h); asked != 1 || !strings.Contains(d.How.EN, "proposes nothing newer") {
		t.Errorf("%d %+v", asked, d)
	}
}

func TestPolicy(t *testing.T) {
	names := []string{"pve-firmware", "linux-generic", "linux-firmware"}
	good := entry("linux-generic", "7.0.0-50.50", "7.0.0-56.56", true) + entry("pve-firmware", "3.18-9", "3.18-9", false) + entry("other", "1", "2", true)
	want := []Package{{"pve-firmware", "3.18-9", "3.18-9", false, ""}, {"linux-generic", "7.0.0-50.50", "7.0.0-56.56", true, ""}}
	for name, s := range map[string]string{
		"as it comes":                      good,
		"with the line ends of others":     strings.ReplaceAll(good, "\n", "\r\n"),
		"another architecture":             good + entry("linux-generic:i386", "1", "2", true),
		"a version that is not one":        good + entry("linux-firmware", "<b>1</b>", "2", true),
		"a version that is far too long":   good + entry("linux-firmware", strings.Repeat("1", 101), "2", true),
		"noise before the first":           "  Installed: 9\n        500 http://x\n:\n\n" + good,
		"an entry that ends before it can": good + "linux-firmware:\n  Install",
	} {
		if got := policy(s, names); !slices.Equal(got, want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	// Whatever comes, only the packages asked for come out, with versions that look like it.
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 4000 {
		b := []byte(good)
		if i < len(b) {
			b = b[:i]
		}
		for range r.IntN(6) {
			if len(b) > 0 {
				b[r.IntN(len(b))] = byte(r.IntN(256))
			}
		}
		for _, p := range policy(string(b), names) {
			if !slices.Contains(names, p.Name) || p.Installed == "" || strings.ContainsAny(p.Installed+p.Candidate, " <>'\"") {
				t.Fatalf("%q: %+v", b, p)
			}
		}
	}
}

func TestNewerFiles(t *testing.T) {
	for name, c := range map[string]struct {
		p                  model.Platform
		release, says, not string
		command            string
	}{
		"Proxmox 9":    {model.Proxmox, pve, "pve-firmware", "Proxmox VE 9", "apt update; apt install --only-upgrade pve-firmware; update-initramfs -u -k all"},
		"Proxmox 8":    {model.Proxmox, pve8, "takes Proxmox VE 9", "", "apt update; apt install --only-upgrade pve-firmware; update-initramfs -u -k all"},
		"Debian 13":    {model.Debian, pve, "trixie-backports", "Ubuntu", backports + "; apt update; apt install -t trixie-backports firmware-intel-graphics"},
		"Debian sid":   {model.Debian, "PRETTY_NAME=\"Debian GNU/Linux forky/sid\"\nID=debian\n", "firmware-intel-graphics", "backports", "apt update; apt install firmware-intel-graphics"},
		"Ubuntu 26.04": {model.Debian, noble26, "linux-firmware-intel-graphics", "backports", "apt update; apt install linux-firmware-intel-graphics"},
		"Ubuntu 24.04": {model.Debian, noble, "did not have a newer version", "Update", ""},
		"TrueNAS":      {model.TrueNAS, "", "27.0.1", "apt", ""},
		"Unraid":       {model.Unraid, "", "Update Unraid", "apt", ""},
		"Fedora":       {model.Fedora, "", "intel-gpu-firmware", "apt", ""},
		"openSUSE":     {model.SUSE, "", "kernel-firmware-i915", "apt", ""},
		"Arch":         {model.Arch, "", "linux-firmware-intel", "apt", ""},
		"another one":  {model.OtherOS, "", "\"linux-firmware\"", "apt", ""},
	} {
		h := sim.New(sim.Options{Platform: c.p})
		if c.release != "" {
			h.Set("/etc/os-release", c.release)
		}
		how, command := NewerFiles(h)
		if !strings.Contains(how.EN, c.says) || c.not != "" && strings.Contains(how.EN, c.not) || how.ES == "" || command != c.command {
			t.Errorf("%s: %q %q", name, how.EN, command)
		}
		h.Set("/run/ostree-booted", "")
		if how, command := NewerFiles(h); !strings.Contains(how.EN, "update it whole") || command != "" {
			t.Errorf("%s, replaced whole: %q %q", name, how.EN, command)
		}
		if c.p == model.Proxmox && strings.Contains(how.EN+command, "firmware-intel-graphics") {
			t.Errorf("%s: that package conflicts with its own: %q", name, command)
		}
	}
}
