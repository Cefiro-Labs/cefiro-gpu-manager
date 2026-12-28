package sim

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"path"
	"strings"

	"cefiro-gpu-manager/internal/pci"
)

// real is the device's directory under /sys/devices.
func (c *Card) real(bdf string) string {
	b := c.Opt.Bus
	return fmt.Sprintf("/sys/devices/pci0000:00/%s/0000:%02x:00.0/0000:%02x:01.0/%s", c.rootPort(), b-2, b-1, bdf)
}

func (c *Card) rootPort() string { return fmt.Sprintf("0000:00:%02x.1", c.Opt.Bus) }

// device creates the attributes any PCI device has.
func (c *Card) device(real, vendor, dev, class string, group int) {
	h := c.h
	bdf := real[strings.LastIndexByte(real, '/')+1:]
	h.Set(real+"/vendor", "0x"+vendor+"\n")
	h.Set(real+"/device", "0x"+dev+"\n")
	h.Set(real+"/class", "0x"+class+"\n")
	h.Set(real+"/revision", "0x00\n")
	h.Link("/sys/bus/pci/devices/"+bdf, "../../../devices/"+strings.TrimPrefix(real, "/sys/devices/"))
	g := fmt.Sprintf("/sys/kernel/iommu_groups/%d", group)
	h.Link(g+"/devices/"+bdf, real)
	h.Link(real+"/iommu_group", g)
}

func (c *Card) group(n int) int {
	if c.Opt.SharedGroup {
		return 10 * c.Opt.Bus
	}
	if n > 0 {
		return 10*c.Opt.Bus + 5 + n
	}
	return 10 * c.Opt.Bus
}

// build creates the card and the bridges above it.
func (c *Card) build() {
	h, b := c.h, c.Opt.Bus
	root := "/sys/devices/pci0000:00/" + c.rootPort()
	up := fmt.Sprintf("%s/0000:%02x:00.0", root, b-2)
	rootVendor, rootDevice := "1022", "14db"
	if h.Opt.Intel {
		rootVendor, rootDevice = "8086", "a70d"
	}
	c.device(root, rootVendor, rootDevice, "060400", 10*b-3)
	c.device(up, "8086", "e2ff", "060400", 10*b-2)
	c.device(up+fmt.Sprintf("/0000:%02x:01.0", b-1), "8086", "e2f0", "060400", 10*b-1)
	c.device(up+fmt.Sprintf("/0000:%02x:02.0", b-1), "8086", "e2f1", "060400", 10*b+1)
	width := "8\n"
	if pci.Specs[c.Opt.Device].Chip == "G31" {
		width = "16\n"
	}
	for _, d := range []string{root, up} {
		h.Set(d+"/current_link_speed", "32.0 GT/s PCIe\n")
		h.Set(d+"/max_link_speed", "32.0 GT/s PCIe\n")
		h.Set(d+"/current_link_width", width)
		h.Set(d+"/max_link_width", width)
		h.Set(d+"/config", string(expressConfig(2)))
	}
	audio := up + fmt.Sprintf("/0000:%02x:02.0/0000:%02x:00.0", b-1, b+1)
	c.device(audio, "8086", "e2f7", "040300", 10*b+2)
	sound := "snd_hda_intel"
	if o := h.BootOverride(path.Base(audio)); o != "" {
		sound = o
		h.Attr(audio+"/driver_override", o+"\n")
	} else {
		h.Attr(audio+"/driver_override", "(null)\n")
	}
	h.Link(audio+"/driver", "/sys/bus/pci/drivers/"+sound)

	real := c.real(c.BDF)
	c.function(real, 0)
	h.Set(real+"/boot_vga", map[bool]string{true: "1\n", false: "0\n"}[c.Opt.BootVGA])
	h.Set(real+"/config", string(c.config()))
	c.setResource()
	c.addSRIOV()
	if c.Driver != "" {
		h.Link(real+"/driver", "/sys/bus/pci/drivers/"+c.Driver)
		h.Link("/sys/bus/pci/drivers/"+c.Driver+"/"+c.BDF, real)
	}
	if c.Driver == "xe" {
		c.addDriverFiles()
	}
}

// function creates the PF (n = 0) or a VF.
func (c *Card) function(real string, n int) {
	h := c.h
	c.device(real, "8086", c.Opt.Device, "030000", c.group(n))
	h.Set(real+"/subsystem_vendor", "0x"+c.Opt.SubVendor+"\n")
	h.Set(real+"/subsystem_device", "0x"+c.Opt.SubDevice+"\n")
	h.Set(real+"/current_link_speed", "2.5 GT/s PCIe\n")
	h.Set(real+"/max_link_speed", "2.5 GT/s PCIe\n")
	h.Set(real+"/current_link_width", "1\n")
	h.Set(real+"/max_link_width", "1\n")
	h.Set(real+"/power/runtime_status", "active\n")
	h.Attr(real+"/power/control", "auto\n")
	h.Set(real+"/reset_method", "flr bus\n")
	bdf := real[strings.LastIndexByte(real, '/')+1:]
	o := "(null)"
	if n == 0 && c.Override != "" {
		o = c.Override
	}
	cur := o
	h.Hook(real+"/driver_override", func() string { return cur + "\n" }, func(v string) error {
		if cur = v; v == "" {
			cur = "(null)"
		}
		if bdf == c.BDF {
			c.mu.Lock()
			c.Override = v
			c.mu.Unlock()
		}
		return nil
	})
}

const mib = int64(1) << 20

// window is the address space reserved at boot for the VFs' VRAM windows.
func (c *Card) window() int64 { return int64(c.Running.Data.VFs) * c.Running.Data.VFBarMiB * mib }

func (c *Card) pfBar() int64 {
	vram := pci.Specs[c.Opt.Device].VRAM
	return int64(1) << (bits.Len64(uint64(vram - 1)))
}

// vfBar is the window each VF gets with n VFs.
func (c *Card) vfBar(n int) int64 {
	if n == 0 {
		return 0
	}
	each := c.window() / int64(n)
	if each <= 0 {
		return 0
	}
	return min(c.pfBar(), int64(1)<<(bits.Len64(uint64(each))-1))
}

func resource(sizes map[int]int64, base int64) string {
	var b strings.Builder
	for i := range 17 {
		if s := sizes[i]; s > 0 {
			fmt.Fprintf(&b, "0x%016x 0x%016x 0x000000000014220c\n", base, base+s-1)
			base += s
		} else {
			b.WriteString("0x0000000000000000 0x0000000000000000 0x0000000000000000\n")
		}
	}
	return b.String()
}

func (c *Card) setResource() {
	c.h.Set(c.real(c.BDF)+"/resource", resource(map[int]int64{0: 16 * mib, 2: c.pfBar(), 7: 16 * mib, 9: c.window()}, int64(c.Opt.Bus)<<40))
}

// expressConfig is a configuration space with just a PCI Express capability.
func expressConfig(aspm byte) []byte {
	b := make([]byte, 4096)
	b[0x06], b[0x34] = 0x10, 0x70
	b[0x70], b[0x80] = 0x10, aspm
	return b
}

// config is the card's configuration space: PCI Express, ATS and SR-IOV.
func (c *Card) config() []byte {
	b := expressConfig(0)
	put := func(o int, v uint32) { binary.LittleEndian.PutUint32(b[o:], v) }
	put(0x100, 0x0f|1<<16|0x320<<20)
	if c.Opt.ATS {
		b[0x107] = 0x80
	}
	put(0x320, 0x10|1<<16)
	binary.LittleEndian.PutUint16(b[0x32e:], uint16(c.Running.Data.VFs))
	return b
}

// addDriverFiles creates what xe publishes when it binds the card.
func (c *Card) addDriverFiles() {
	h, real := c.h, c.real(c.BDF)
	idx := 0
	for i, k := range h.Cards {
		if k == c {
			idx = i
		}
	}
	h.Dir(fmt.Sprintf("%s/drm/card%d", real, idx+1))
	h.Dir(fmt.Sprintf("%s/drm/renderD%d", real, 128+idx))
	h.Link(fmt.Sprintf("/sys/class/drm/card%d", idx+1), strings.Replace(fmt.Sprintf("%s/drm/card%d", real, idx+1), "/sys", "../..", 1))
	h.Set(fmt.Sprintf("/dev/dri/card%d", idx+1), "")
	h.Set(fmt.Sprintf("/dev/dri/renderD%d", 128+idx), "")
	h.Link("/dev/dri/by-path/pci-"+c.BDF+"-render", fmt.Sprintf("../renderD%d", 128+idx))
	mei := fmt.Sprintf("%s/xe.mei-gscfi.%d/mei/mei%d", real, c.Opt.Bus<<8, idx)
	h.Set(mei+"/kind", "gscfi\n")
	h.Set(mei+"/dev_state", "ENABLED\n")
	h.Link(fmt.Sprintf("/sys/class/mei/mei%d", idx), strings.Replace(mei, "/sys", "../..", 1))
	h.Set(fmt.Sprintf("/dev/mei%d", idx), "")
	c.addSRIOVDriver()
	c.addTelemetry()
}

func (c *Card) dropDriverFiles() {
	h, real := c.h, c.real(c.BDF)
	h.Drop(real + "/drm")
	h.Drop(real + "/tile0")
	h.Drop(real + "/hwmon")
	h.Drop(real + "/sriov_admin")
	h.Drop("/sys/kernel/debug/dri/" + c.BDF)
	h.Drop(fmt.Sprintf("%s/xe.mei-gscfi.%d", real, c.Opt.Bus<<8))
	for i, k := range h.Cards {
		if k == c {
			h.Drop(fmt.Sprintf("/sys/class/mei/mei%d", i))
			h.Drop(fmt.Sprintf("/dev/mei%d", i))
			h.Drop(fmt.Sprintf("/sys/class/drm/card%d", i+1))
			h.Drop(fmt.Sprintf("/dev/dri/card%d", i+1))
			h.Drop(fmt.Sprintf("/dev/dri/renderD%d", 128+i))
			h.Drop("/dev/dri/by-path/pci-" + c.BDF + "-render")
		}
	}
	c.setTotalVFs(0)
}

// addVFNodes creates the graphics nodes of a VF bound to xe on the host.
func (c *Card) addVFNodes(n int) {
	h, bdf := c.h, c.VFAddr(n)
	k := 128 + c.Opt.Bus*10 + n
	h.Dir(fmt.Sprintf("%s/drm/renderD%d", c.real(bdf), k))
	h.Set(fmt.Sprintf("/dev/dri/renderD%d", k), "")
}
