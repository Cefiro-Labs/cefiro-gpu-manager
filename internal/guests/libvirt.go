package guests

import (
	"cmp"
	"encoding/xml"
	"fmt"
	"path"
	"strconv"
	"strings"

	"cefiro-gpu-manager/internal/host"
)

const (
	domains    = "/etc/libvirt/qemu"
	domainsLXC = "/etc/libvirt/lxc"
)

// Domain is a virtual machine defined in libvirt, as far as it matters here.
type Domain struct {
	ID   string // what libvirt calls it, unique in the host
	Name string // what its owner calls it
	// Auto: libvirt starts it with the host. TrueNAS does that by itself, and does
	// not say it here.
	Auto    bool
	Machine string // "pc-q35-10.0"
	Windows bool
	// CPU is the mode of the processor: "host-passthrough", "host-model", "custom",
	// or empty.
	CPU string
	// Hidden: the guest is told that it is not one.
	Hidden bool
	PCI    []string // addresses of the host's devices it takes
}

// definition is the XML behind it. The names have no namespace on purpose: the
// one of Unraid's template has changed over time.
type definition struct {
	Name     string `xml:"name"`
	Title    string `xml:"title"`
	Metadata struct {
		OS struct {
			ID string `xml:"id,attr"`
		} `xml:"libosinfo>os"`
		Template struct {
			OS string `xml:"os,attr"`
		} `xml:"vmtemplate"`
	} `xml:"metadata"`
	OS struct {
		Type struct {
			Machine string `xml:"machine,attr"`
		} `xml:"type"`
	} `xml:"os"`
	CPU struct {
		Mode     string `xml:"mode,attr"`
		Features []struct {
			Policy string `xml:"policy,attr"`
			Name   string `xml:"name,attr"`
		} `xml:"feature"`
	} `xml:"cpu"`
	HyperV *struct{} `xml:"features>hyperv"`
	Hidden struct {
		State string `xml:"state,attr"`
	} `xml:"features>kvm>hidden"`
	Hostdevs []struct {
		Type    string `xml:"type,attr"`
		Address struct {
			Domain   string `xml:"domain,attr"`
			Bus      string `xml:"bus,attr"`
			Slot     string `xml:"slot,attr"`
			Function string `xml:"function,attr"`
		} `xml:"source>address"`
	} `xml:"devices>hostdev"`
}

// Domains reads the virtual machines defined in libvirt.
func Domains(h host.Host) []Domain {
	var out []Domain
	for _, p := range host.Glob(h, domains, "*.xml") {
		if d, ok := domainAt(h, p); ok {
			out = append(out, d)
		}
	}
	return out
}

func domainAt(h host.Host, p string) (Domain, bool) {
	b, err := h.ReadFile(p)
	var x definition
	if err != nil || xml.Unmarshal(b, &x) != nil || x.Name == "" {
		return Domain{}, false
	}
	d := Domain{ID: x.Name, Name: cmp.Or(strings.TrimSpace(x.Title), x.Name), Machine: x.OS.Type.Machine, CPU: x.CPU.Mode,
		Auto:   h.Exists(path.Dir(p) + "/autostart/" + path.Base(p)),
		Hidden: x.Hidden.State == "on",
		// Nobody turns on Hyper-V's interfaces for another system.
		Windows: x.HyperV != nil || strings.Contains(x.Metadata.OS.ID, "microsoft.com/win") || strings.HasPrefix(x.Metadata.Template.OS, "win")}
	for _, f := range x.CPU.Features {
		d.Hidden = d.Hidden || f.Name == "hypervisor" && f.Policy == "disable"
	}
	for _, dev := range x.Hostdevs {
		if dev.Type == "pci" {
			num := func(s string) uint64 { n, _ := strconv.ParseUint(s, 0, 16); return n }
			a := dev.Address
			d.PCI = append(d.PCI, fmt.Sprintf("%04x:%02x:%02x.%x", num(a.Domain), num(a.Bus), num(a.Slot), num(a.Function)))
		}
	}
	return d, true
}

// title is the name its owner gave to a machine, or to a container. TrueNAS calls them
// by a UUID and keeps the name apart.
func title(h host.Host, dir, id string) string {
	if d, ok := domainAt(h, dir+"/"+id+".xml"); ok && d.ID == id {
		return d.Name
	}
	return id
}
