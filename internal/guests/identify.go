package guests

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

var (
	// "/lxc/105/ns/..." in Proxmox, "/lxc.payload.name/..." elsewhere. A container
	// engine inside an LXC belongs to the LXC, which is what the person sees.
	lxcGroup = regexp.MustCompile(`/lxc(?:/|\.payload\.)([\w.-]+)`)
	// docker-<id>.scope, /docker/<id>, libpod-<id>.scope, cri-containerd-<id>.scope
	ociGroup = regexp.MustCompile(`\b[0-9a-f]{64}\b`)
	// Containers that libvirt runs, such as those of TrueNAS. systemd writes the
	// dashes of a name as "\x2d".
	virtLXC = regexp.MustCompile(`/machine-lxc\\x2d\d+\\x2d([^/]+)\.scope`)
)

// identify names the guest behind a process.
func identify(h host.Host, pid string) model.User {
	n, _ := strconv.Atoi(pid)
	dir := "/proc/" + pid
	comm, _ := host.ReadString(h, dir+"/comm")
	u := model.User{Kind: "process", ID: pid, Name: comm, PID: n, Running: true}

	cg, _ := host.ReadString(h, dir+"/cgroup")
	if m := lxcGroup.FindStringSubmatch(cg); m != nil {
		u.Kind, u.ID, u.Name = "container", m[1], m[1]
		if name := field(h, "/etc/pve/lxc/"+m[1]+".conf", "hostname"); name != "" {
			u.Name = name
		}
		return u
	}
	if m := virtLXC.FindStringSubmatch(cg); m != nil {
		id := strings.ReplaceAll(m[1], `\x2d`, "-")
		u.Kind, u.ID, u.Name = "container", id, title(h, domainsLXC, id)
		return u
	}
	if id := ociGroup.FindString(cg); id != "" {
		// Without a name it goes by its id: the one of the program is not its own.
		u.Kind, u.ID, u.Name = "container", id[:12], cmp.Or(dockerName(h, id), podmanName(h, id))
		return u
	}

	cmd, _ := h.ReadFile(dir + "/cmdline")
	args := strings.Split(strings.TrimRight(string(cmd), "\x00"), "\x00")
	if exe := path.Base(args[0]); !strings.Contains(exe, "qemu") && exe != "kvm" {
		return u
	}
	var id, name string
	for i := 1; i+1 < len(args); i++ {
		switch args[i] {
		case "-id":
			id = args[i+1]
		case "-name":
			name = strings.TrimPrefix(option(args[i+1]), "guest=")
		}
	}
	if id == "" && name != "" { // libvirt knows its guests by name
		id, name = name, title(h, domains, name)
	}
	if id != "" {
		// QEMU keeps the name it started with, and Proxmox lets a running VM be renamed.
		u.Kind, u.ID, u.Name = "vm", id, cmp.Or(field(h, "/etc/pve/qemu-server/"+id+".conf", "name"), name)
	}
	return u
}

// dockerName reads the name of a container. TrueNAS keeps Docker's data in its
// own dataset.
func dockerName(h host.Host, id string) string {
	for _, root := range []string{"/var/lib/docker", "/mnt/.ix-apps/docker"} {
		b, err := h.ReadFile(root + "/containers/" + id + "/config.v2.json")
		if err != nil {
			continue
		}
		var c struct{ Name string }
		if json.Unmarshal(b, &c) == nil {
			return strings.TrimPrefix(c.Name, "/")
		}
	}
	return ""
}

// podmanName reads the name of a container of the system's Podman. Those of each user
// are in their home.
func podmanName(h host.Host, id string) string {
	// The volatile ones are those that go away when they stop.
	for _, f := range []string{"containers.json", "volatile-containers.json"} {
		b, _ := h.ReadFile("/var/lib/containers/storage/overlay-containers/" + f)
		var all []struct {
			ID    string   `json:"id"`
			Names []string `json:"names"`
		}
		_ = json.Unmarshal(b, &all)
		for _, c := range all {
			if c.ID == id && len(c.Names) > 0 {
				return c.Names[0]
			}
		}
	}
	return ""
}

// option is the first of the options that QEMU takes separated by commas. A comma that
// belongs to it is written twice.
func option(s string) string {
	const mark = "\x00"
	s, _, _ = strings.Cut(strings.ReplaceAll(s, ",,", mark), ",")
	return strings.ReplaceAll(s, mark, ",")
}

// field reads "key: value" from the current part of a Proxmox configuration.
func field(h host.Host, p, key string) string {
	for _, kv := range current(h, p) {
		if kv[0] == key {
			return kv[1]
		}
	}
	return ""
}

// starting adds the VMs that Proxmox has reserved a device for and is still
// launching: there is no QEMU process to find yet. The time is the moment the
// reservation expires.
func starting(h host.Host, out map[string][]model.User) {
	s, _ := host.ReadString(h, "/run/qemu-server/pci-id-reservations")
	for l := range strings.Lines(s) {
		f := strings.Fields(l)
		if len(f) != 3 {
			continue
		}
		at, ok := strings.CutPrefix(f[2], "time:")
		end, err := strconv.ParseInt(at, 10, 64)
		us, ours := out[f[0]]
		if ok && err == nil && ours && end > time.Now().Unix() {
			out[f[0]] = append(us, model.User{Kind: "vm", ID: f[1], Running: true, Via: "vfio",
				Name: field(h, "/etc/pve/qemu-server/"+f[1]+".conf", "name")})
		}
	}
}
