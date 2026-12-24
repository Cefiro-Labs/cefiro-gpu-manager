package guests

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/sim"
)

const (
	pf  = "0000:03:00.0"
	vf1 = "0000:03:00.1"
	vf2 = "0000:03:00.2"
	vf3 = "0000:03:00.3"
	vf8 = "0000:03:01.0"
)

// machine has a golden B50 with n VFs on their way to VMs, except the last,
// which stays on the host.
func machine(t *testing.T, o sim.Options, n int) *sim.Host {
	t.Helper()
	o.Cards = []sim.CardOptions{sim.B50(3)}
	h := sim.New(o)
	write := func(p, v string) {
		if err := h.WriteAttr(p, v); err != nil {
			t.Fatal(err)
		}
	}
	write(pci.Dev(pf, "sriov_drivers_autoprobe"), "0")
	write(pci.Dev(pf, "sriov_numvfs"), fmt.Sprint(n))
	for k := 1; k < n; k++ {
		write(pci.Dev(pci.VF(h, pf, k), "driver_override"), "vfio-pci")
		write("/sys/bus/pci/drivers_probe", pci.VF(h, pf, k))
	}
	write(pci.Dev(pf, "sriov_drivers_autoprobe"), "1")
	write("/sys/bus/pci/drivers/xe/bind", pci.VF(h, pf, n))
	return h
}

// process creates one with the given open files.
func process(h *sim.Host, pid int, comm, cmdline, cgroup string, files ...string) {
	p := fmt.Sprintf("/proc/%d", pid)
	h.Set(p+"/comm", comm+"\n")
	h.Set(p+"/cmdline", strings.ReplaceAll(cmdline, " ", "\x00")+"\x00")
	h.Set(p+"/cgroup", "0::"+cgroup+"\n")
	h.Dir(p + "/fd")
	h.Link(p+"/fd/0", "/dev/null")
	for i, f := range files {
		h.Link(fmt.Sprintf("%s/fd/%d", p, i+3), f)
	}
}

// show writes the users of each device in one line.
func show(h host.Host) map[string]string {
	g := pci.Read(h, pf)
	Fill(h, []*model.GPU{g})
	out := map[string]string{pf: line(g.Users)}
	for _, v := range g.VFs {
		out[v.BDF] = line(v.Users)
	}
	return out
}

func line(us []model.User) string {
	var s []string
	for _, u := range us {
		state := "stopped"
		if u.Running {
			state = "running"
		}
		s = append(s, fmt.Sprintf("%s %s %s %s %s", u.Kind, u.ID, u.Name, state, u.Via))
	}
	return strings.Join(s, "; ")
}

func expect(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for b, w := range want {
		if got[b] != w {
			t.Errorf("%s: %q, want %q", b, got[b], w)
		}
	}
}

func TestRunning(t *testing.T) {
	const id = "4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c"
	h := machine(t, sim.Options{Platform: model.Debian}, 8)
	group := func(b string) string { return "/dev/vfio/" + pci.Group(h, b) }
	render := pci.Render(h, vf8)
	real, _ := h.Readlink(pci.Dev(vf2))
	h.Dir("/sys/bus/pci/devices/" + real + "/vfio-dev/vfio7")
	h.Set("/var/lib/docker/containers/"+id+"/config.v2.json", `{"ID":"x","Name":"/jellyfin","Config":{"Env":["SECRET=1"]}}`)
	h.Set("/etc/pve/lxc/105.conf", "arch: amd64\nhostname: plex\n")

	process(h, 100, "kvm", "/usr/bin/kvm -id 101 -name win11,debug-threads=on -pidfile /run/qemu-server/101.pid", "/qemu.slice/101.scope", "/dev/vfio/vfio", group(vf1))
	process(h, 200, "qemu-system-x86", "/usr/bin/qemu-system-x86_64 -name guest=debian,debug-threads=on -S", `/machine.slice/machine-qemu\x2d2\x2ddebian.scope`, "/dev/iommu", "/dev/vfio/devices/vfio7")
	process(h, 300, "ffmpeg", "ffmpeg", "/system.slice/docker-"+id+".scope", render, render)
	process(h, 301, "jellyfin", "jellyfin", "/system.slice/docker-"+id+".scope", render)
	process(h, 400, "Plex Transcoder", "plex", "/lxc/105/ns/docker/"+id, "/dev/dri/renderD128")
	process(h, 500, "Xorg", "/usr/lib/Xorg", "/user.slice", "/dev/dri/card1 (deleted)")
	process(h, 600, "fwupd", "fwupd", "/system.slice/fwupd.service", "/dev/mei0")
	process(h, 700, "bash", "bash", "/user.slice", "/dev/pts/0")

	expect(t, show(h), map[string]string{
		vf1: "vm 101 win11 running vfio",
		vf2: "vm debian debian running vfio",
		vf3: "",
		vf8: "container 4f1c0e7d9b2a jellyfin running dri",
		pf:  "container 105 plex running dri; process 500 Xorg running dri; process 600 fwupd running mei",
	})
	if us := Holders(h, vf1); len(us) != 1 || us[0].PID != 100 {
		t.Errorf("%+v", us)
	}
	if us := Holders(h, vf3); us == nil || len(us) != 0 {
		t.Errorf("%#v", us)
	}
}

// A container may see its VF under the name of the card's own node.
func TestHoldersAskTheDriver(t *testing.T) {
	h := machine(t, sim.Options{Platform: model.Debian}, 1)
	process(h, 300, "ffmpeg", "ffmpeg", "/docker/x", "/dev/dri/renderD128")
	h.Set("/proc/300/fdinfo/3", "pos:\t0\ndrm-driver:\txe\ndrm-pdev:\t"+vf1+"\n")
	if us := Open(h, pf, vf1); len(us[pf]) != 0 || len(us[vf1]) != 1 {
		t.Errorf("%+v", us)
	}
}

func TestConfigured(t *testing.T) {
	conf := func(l string) map[string]string {
		return map[string]string{"/etc/pve/qemu-server/101.conf": "#hostpci0: 03:00.3\nname: a\n" + l + "\nmemory: 1\n\n[before]\nhostpci0: 0000:03:00.2\n"}
	}
	lxc := func(l string) map[string]string {
		return map[string]string{"/etc/pve/lxc/105.conf": "hostname: a\n" + l + "\n[old]\ndev0: /dev/dri/renderD128\n"}
	}
	hostdev := func(name, dom, bus, slot, fn string) map[string]string {
		return map[string]string{"/etc/libvirt/qemu/" + name + ".xml": "<!-- edited -->\n<domain type='kvm'><name>" + name + "</name><devices>" +
			"<hostdev mode='subsystem' type='usb'><source><address bus='1' device='2'/></source></hostdev>" +
			"<hostdev mode='subsystem' type='pci' managed='yes'><driver name='vfio'/><source><address domain='" + dom + "' bus='" + bus + "' slot='" + slot + "' function='" + fn + "'/></source>" +
			"<address type='pci' domain='0x0000' bus='0x06' slot='0x00' function='0x0'/></hostdev></devices></domain>"}
	}
	const vm, ct = "vm 101 a stopped config", "container 105 a stopped config"
	mapping := map[string]string{
		"/etc/pve/mapping/pci.cfg": "nic\n\tmap id=1,node=pve1,path=0000:05:00.0\n\narc-vf\n\tmap id=8086:e212,iommugroup=36,node=pve1,path=0000:03:00.1,subsystem-id=8086:1114\n" +
			"\tmap id=8086:e212,node=pve1,path=0000:03:00.3;0000:03:01.0\n\tmap id=8086:e212,node=pve2,path=0000:03:00.2\n",
		"/etc/pve/qemu-server/101.conf": "name: a\nhostpci0: mapping=arc-vf,pcie=1\n",
	}
	for _, c := range []struct {
		name  string
		files map[string]string
		want  map[string]string
	}{
		{"short", conf("hostpci0: 03:00.1,pcie=1"), map[string]string{vf1: vm, pf: "", vf2: "", vf3: ""}},
		{"full with key", conf("hostpci3: host=0000:03:01.0,rombar=0"), map[string]string{vf8: vm, pf: "", vf1: ""}},
		{"several", conf("hostpci0: 03:00.1;0000:03:00.3"), map[string]string{vf1: vm, vf2: "", vf3: vm}},
		{"every function", conf("hostpci0: 0000:03:00,x-vga=1"), map[string]string{pf: vm, vf1: vm, vf3: vm, vf8: ""}},
		{"another card", conf("hostpci0: 04:00.0"), map[string]string{pf: "", vf1: ""}},
		{"garbage", conf("hostpci0: ../../x"), map[string]string{pf: "", vf1: ""}},
		{"mapping", mapping, map[string]string{vf1: vm, vf2: "", vf3: vm, vf8: vm, pf: ""}},
		{"lxc device", lxc("dev0: /dev/dri/renderD166,gid=104"), map[string]string{vf8: ct, pf: ""}},
		{"lxc mount", lxc("lxc.mount.entry: /dev/dri/card1 dev/dri/card1 none bind,optional"), map[string]string{pf: ct, vf8: ""}},
		{"lxc directory", lxc("lxc.mount.entry = /dev/dri dev/dri none bind,optional,create=dir"), map[string]string{pf: ct, vf8: ""}},
		{"lxc by path", lxc("dev0: path=/dev/dri/by-path/pci-0000:03:01.0-render"), map[string]string{vf8: ct, pf: ""}},
		{"lxc nothing", lxc("dev0:"), map[string]string{pf: "", vf8: ""}},
		{"libvirt", hostdev("win", "0x0000", "0x03", "0x01", "0x0"), map[string]string{vf8: "vm win win stopped config", pf: ""}},
		{"libvirt with a title", map[string]string{"/etc/libvirt/qemu/5f0c.xml": strings.Replace(hostdev("5f0c", "0x0000", "0x03", "0x01", "0x0")["/etc/libvirt/qemu/5f0c.xml"], "<devices>", "<title>win</title><devices>", 1)}, map[string]string{vf8: "vm 5f0c win stopped config", pf: ""}},
		{"broken xml", map[string]string{"/etc/libvirt/qemu/x.xml": "<domain><name>"}, map[string]string{pf: ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := machine(t, sim.Options{}, 8)
			h.Link("/etc/pve/local", "nodes/pve1")
			for p, s := range c.files {
				h.Set(p, s)
			}
			expect(t, show(h), c.want)
		})
	}
}

// People know their machines by name: the number only tells two of them apart.
func TestNames(t *testing.T) {
	h := machine(t, sim.Options{VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{vf1}, Running: true}, {ID: 102, Name: "win11", Devices: []string{vf2}}, {ID: 103, Name: "media", Devices: []string{vf1, vf2}}}}, 2)
	h.Set("/etc/pve/lxc/104.conf", "hostname: win11\ndev0: /dev/dri/card1\n") // a container is not a VM
	g := pci.Discover(h)
	Fill(h, g)
	for want, us := range map[string][]model.User{
		"la VM win11 (101) y la VM media": g[0].VFs[0].Users,
		"la VM win11 (102) y la VM media": g[0].VFs[1].Users,
		"el contenedor win11":             g[0].Users,
	} {
		if got := model.Names(us).ES; got != want {
			t.Errorf("%q, not %q", got, want)
		}
	}
	if got := model.Names([]model.User{{Kind: "vm", ID: "101"}, {Kind: "vm", ID: "101"}, {Kind: "process", ID: "7", Name: "ffmpeg", PID: 7}}).EN; got != "VM 101 and process ffmpeg (PID 7)" {
		t.Error(got)
	}
}

// TrueNAS calls its machines by a UUID: nobody must see it, running or not.
func TestTrueNASNames(t *testing.T) {
	h := machine(t, sim.Options{Platform: model.TrueNAS, VMs: []sim.VM{{ID: 1, Name: "win11", Devices: []string{vf1}}}}, 2)
	for _, on := range []bool{false, true} {
		h.PowerVMs(on)
		g := pci.Discover(h)
		Fill(h, g)
		us := g[0].VFs[0].Users
		if len(us) != 1 || us[0].Name != "win11" || us[0].Running != on {
			t.Errorf("running %t: %+v", on, us)
		}
		if us := Holders(h, vf1); on && (len(us) != 1 || us[0].Name != "win11") {
			t.Errorf("holders: %+v", us)
		}
	}
}

func TestRunningWins(t *testing.T) {
	h := machine(t, sim.Options{VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{vf1}}, {ID: 99, Name: "old", Devices: []string{vf1}}}}, 2)
	expect(t, show(h), map[string]string{vf1: "vm 99 old stopped config; vm 101 win11 stopped config"})
	h.Start(101)
	expect(t, show(h), map[string]string{vf1: "vm 101 win11 running vfio; vm 99 old stopped config"})
}

func TestStartingVM(t *testing.T) {
	h := machine(t, sim.Options{}, 2)
	now := time.Now().Unix()
	h.Set("/run/qemu-server/pci-id-reservations", fmt.Sprintf("%s 101 time:%d\n%s 102 time:%d\n%s 103 pid:55\n", vf1, now+30, vf2, now-30, pf))
	if us := Open(h, pf, vf1, vf2); line(us[vf1]) != "vm 101  running vfio" || len(us[vf2]) != 0 || len(us[pf]) != 0 {
		t.Errorf("%+v", us)
	}
}

func TestFast(t *testing.T) {
	h := machine(t, sim.Options{}, 3)
	for i := range 1000 {
		process(h, 30000+i, "worker", "worker", "/system.slice", "/dev/null", "socket:[1]", "/var/log/x")
	}
	process(h, 40000, "kvm", "/usr/bin/kvm -id 7 -name x", "/qemu.slice/7.scope", "/dev/vfio/"+pci.Group(h, vf1))
	start := time.Now()
	expect(t, show(h), map[string]string{vf1: "vm 7 x running vfio"})
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
}

// Whatever is asked with Open names the guests as Fill does: two that share a name are
// two, and the app must not ask to stop the same one twice.
func TestOpenTellsTwinsApart(t *testing.T) {
	h := machine(t, sim.Options{VMs: []sim.VM{{ID: 101, Name: "win11", Devices: []string{vf1}}, {ID: 102, Name: "win11", Devices: []string{vf2}}}}, 3)
	h.Start(101)
	h.Start(102)
	open := Open(h, vf1, vf2)
	if got := model.Names(append(open[vf1], open[vf2]...)).ES; got != "la VM win11 (101) y la VM win11 (102)" {
		t.Error(got)
	}
	// Each is called the same everywhere, also when the other one is off or not asked for.
	if got := model.Names(Open(h, vf1)[vf1]).ES; got != "la VM win11 (101)" {
		t.Error(got)
	}
	g := pci.Discover(h)
	FillExact(h, g)
	if got := model.Names(append(g[0].VFs[0].Users, g[0].VFs[1].Users...)).ES; got != "la VM win11 (101) y la VM win11 (102)" {
		t.Error(got)
	}
}

// Containers and machines by the name their owner gave them, whoever runs them.
func TestIdentify(t *testing.T) {
	const id = "4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c0e7d9b2a4f1c"
	h := machine(t, sim.Options{Platform: model.TrueNAS}, 2)
	see := func(want, comm, cmdline, cgroup string) {
		t.Helper()
		process(h, 300, comm, cmdline, cgroup, pci.Render(h, vf2))
		if got := line(Open(h, vf2)[vf2]); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	podman := "/machine.slice/libpod-" + id + ".scope/container"
	see("container 4f1c0e7d9b2a  running dri", "ffmpeg", "ffmpeg", podman) // not "ffmpeg"
	h.Set("/var/lib/containers/storage/overlay-containers/containers.json", `[{"id":"x","names":["other"]},{"id":"`+id+`","names":["jellyfin"],"image":"y"}]`)
	see("container 4f1c0e7d9b2a jellyfin running dri", "ffmpeg", "ffmpeg", podman)
	h.Set("/var/lib/containers/storage/overlay-containers/containers.json", `[]`)
	h.Set("/var/lib/containers/storage/overlay-containers/volatile-containers.json", `[{"id":"`+id+`","names":["frigate"]}]`)
	see("container 4f1c0e7d9b2a frigate running dri", "ffmpeg", "ffmpeg", podman)

	lxc := `/machine.slice/machine-lxc\x2d63139\x2dc39e9acf\x2d1a2b.scope`
	see("container c39e9acf-1a2b c39e9acf-1a2b running dri", "jellyfin", "jellyfin", lxc)
	h.Set("/etc/libvirt/lxc/c39e9acf-1a2b.xml", "<domain type='lxc'><name>c39e9acf-1a2b</name><title>media</title></domain>")
	see("container c39e9acf-1a2b media running dri", "jellyfin", "jellyfin", lxc)

	see("vm a,b a,b running dri", "qemu-system-x86", "/usr/bin/qemu-system-x86_64 -name guest=a,,b,debug-threads=on", "/machine.slice/x.scope")

	// Renamed while it runs: its owner no longer knows it by the old name.
	kvm := "/usr/bin/kvm -id 102 -name win11,debug-threads=on"
	see("vm 102 win11 running dri", "kvm", kvm, "/qemu.slice/102.scope")
	h.Set("/etc/pve/qemu-server/102.conf", "name: juegos\nmemory: 4096\n\n[before]\nname: win10\n")
	see("vm 102 juegos running dri", "kvm", kvm, "/qemu.slice/102.scope")
}
