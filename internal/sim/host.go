package sim

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/fwimage"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/model"
)

// Options describe the machine to simulate.
type Options struct {
	Platform model.Platform // default Proxmox
	// Kernel decides which SR-IOV interface xe offers: "6.17", "6.18" (debugfs),
	// "6.19", "7.0" (mixed), "7.1" and later (sysfs). Default "7.2".
	Kernel   string
	Cmdline  string // extra kernel parameters
	Lockdown bool
	// Intel makes an Intel host; the default is AMD.
	Intel bool
	Cards []CardOptions
	VMs   []VM
}

// CardOptions describe a card as the machine starts.
type CardOptions struct {
	Bus                          int // the GPU sits at 0000:<Bus>:00.0
	Device, SubVendor, SubDevice string
	FWCode                       [2]int // 21, 1182
	FWData                       fwimage.Info
	OpromCode, OpromData         [2]int // 23, 1066
	Driver                       string // "xe" by default; "vfio-pci", ""
	ATS                          bool
	Label                        string // the maker's mark in the FWDATA
	TDP                          int    // W; overrides pci.Specs[Device].TDP when > 0
	MaxClock                     int    // MHz; overrides the default rp0_freq when > 0
	// SharedGroup puts the card and its VFs in one IOMMU group.
	SharedGroup bool
	BootVGA     bool
}

// VM is a guest with a device assigned.
type VM struct {
	ID      int
	Name    string
	Devices []string // PCI addresses
	Running bool
}

// Handler emulates a command.
type Handler func(ctx context.Context, c host.Cmd) (host.Result, error)

// Host is the simulated machine.
type Host struct {
	*FS
	Opt   Options
	Cards []*Card
	// Fake says how igsc misbehaves, for the tests.
	Fake IGSCFaults

	mu       sync.Mutex
	handlers map[string]Handler
	boot     int
	started  time.Time
	log      journal
}

// Card is a simulated card. Its fields are the truth that sysfs shows.
type Card struct {
	h   *Host
	Opt CardOptions
	BDF string

	mu      sync.Mutex
	writing sync.Mutex // at most one simulated update per card
	// Running is what the card runs; Flash what its memory holds.
	Running, Flash Firmware
	Driver         string
	Override       string
	SR             SR

	heat struct {
		sync.Mutex
		limit float64 // W, as the heatsink has felt it so far
		at    time.Time
	}
}

// Firmware of a card.
type Firmware struct {
	Code                 [2]int
	Data                 fwimage.Info
	OpromCode, OpromData [2]int
}

var errNoDev = errors.New("no such device")

// New builds a machine.
func New(o Options) *Host {
	if o.Platform == "" {
		o.Platform = model.Proxmox
	}
	if o.Kernel == "" {
		o.Kernel = "7.2"
	}
	h := &Host{FS: newFS(), Opt: o, handlers: map[string]Handler{}}
	h.cmd = h.dispatch
	for _, c := range o.Cards {
		if c.Driver == "" {
			c.Driver = "xe"
		}
		if c.Driver == "none" {
			c.Driver = ""
		}
		fw := Firmware{Code: c.FWCode, Data: c.FWData, OpromCode: c.OpromCode, OpromData: c.OpromData}
		card := &Card{h: h, Opt: c, BDF: fmt.Sprintf("0000:%02x:00.0", c.Bus), Running: fw, Flash: fw, Driver: c.Driver}
		if card.Driver != "xe" {
			card.Override = card.Driver
		}
		h.Cards = append(h.Cards, card)
	}
	h.coreutils()
	h.addIGSC()
	h.addPlatform()
	h.start()
	h.Changes()
	return h
}

// start creates the parts of the machine that exist from power on.
func (h *Host) start() {
	h.mu.Lock()
	h.boot++
	h.started = time.Now()
	n := h.boot
	h.mu.Unlock()
	h.Set("/proc/sys/kernel/random/boot_id", fmt.Sprintf("00000000-0000-4000-8000-%012d\n", n))
	h.Set("/proc/version", "Linux version "+h.Release()+"\n")
	h.Set("/proc/sys/kernel/osrelease", h.Release()+"\n")
	lock := "[none] integrity confidentiality\n"
	if h.Opt.Lockdown {
		lock = "none [integrity] confidentiality\n"
	}
	h.Set("/sys/kernel/security/lockdown", lock)
	for _, d := range []string{"xe", "vfio-pci"} {
		h.Dir("/sys/bus/pci/drivers/" + d)
		h.Dir("/sys/module/" + strings.ReplaceAll(d, "-", "_"))
		h.Hook("/sys/bus/pci/drivers/"+d+"/bind", nil, func(v string) error { return h.bind(v, d) })
		h.Hook("/sys/bus/pci/drivers/"+d+"/unbind", nil, h.unbind)
	}
	h.Hook("/sys/bus/pci/drivers_probe", nil, func(v string) error {
		if o := h.overrideOf(v); o != "" {
			return h.bind(v, o)
		}
		return h.bind(v, "xe")
	})
	for _, c := range h.Cards {
		c.build()
	}
	for _, v := range h.Opt.VMs {
		h.addVM(v)
	}
}

// Release is the kernel release string.
func (h *Host) Release() string {
	if h.Opt.Platform == model.Proxmox {
		return h.Opt.Kernel + ".5-1-pve"
	}
	return h.Opt.Kernel + ".5-amd64"
}

// atLeast compares the simulated kernel version.
func (h *Host) atLeast(major, minor int) bool {
	a, b, _ := strings.Cut(h.Opt.Kernel, ".")
	x, _ := strconv.Atoi(a)
	y, _ := strconv.Atoi(b)
	return x > major || x == major && y >= minor
}

// Reboot restarts the machine: new FWDATA and option ROMs start running. Only a
// cold boot, with the power removed, starts new FW code. The persistent files stay.
func (h *Host) Reboot(cold bool) {
	h.PowerVMs(false)
	for _, c := range h.Cards {
		c.mu.Lock()
		code := c.Running.Code
		c.Running = c.Flash
		if !cold {
			c.Running.Code = code
		}
		c.SR = SR{}
		c.Driver, c.Override = h.bootDriver(c)
		c.mu.Unlock()
	}
	h.Drop("/sys")
	h.Drop("/proc")
	h.Drop("/dev")
	h.addPlatform()
	h.start()
	h.AddMTD()
	h.restarted()
}

// Info implements host.Host.
func (h *Host) Info() host.Info { return host.Info{Simulated: true, Container: true, Root: "/"} }

// Handle registers a command.
func (h *Host) Handle(name string, f Handler) {
	h.mu.Lock()
	h.handlers[name] = f
	h.mu.Unlock()
}

// OK is a successful result.
func OK(stdout string) (host.Result, error) { return host.Result{Stdout: stdout}, nil }

func (h *Host) dispatch(ctx context.Context, c host.Cmd) (host.Result, error) {
	h.mu.Lock()
	f := h.handlers[path.Base(c.Name)]
	h.mu.Unlock()
	if f == nil {
		return host.Result{Code: 127}, fmt.Errorf("%s: command not found", c.Name)
	}
	r, err := f(ctx, c)
	if c.OnLine != nil {
		for l := range strings.Lines(r.Stdout + r.Stderr) {
			c.OnLine(strings.TrimRight(l, "\n"))
		}
	}
	return r, err
}

// Card finds the card that owns a PF or VF address, with the VF number.
func (h *Host) Card(bdf string) (*Card, int) {
	for _, c := range h.Cards {
		if c.BDF == bdf {
			return c, 0
		}
		c.mu.Lock()
		n := c.SR.NumVFs
		c.mu.Unlock()
		for k := 1; k <= n; k++ {
			if c.VFAddr(k) == bdf {
				return c, k
			}
		}
	}
	return nil, 0
}

// VFAddr is the address of VF n: 03:00.1 ... 03:00.7, 03:01.0 ...
func (c *Card) VFAddr(n int) string {
	return fmt.Sprintf("0000:%02x:%02x.%d", c.Opt.Bus, n/8, n%8)
}

func (h *Host) overrideOf(bdf string) string {
	s, _ := host.ReadString(h, "/sys/bus/pci/devices/"+bdf+"/driver_override")
	if s == "(null)" {
		return ""
	}
	return s
}

func (h *Host) bind(bdf, driver string) error {
	c, n := h.Card(bdf)
	if c == nil {
		return errNoDev
	}
	d := "/sys/bus/pci/devices/" + bdf
	if h.Exists(d + "/driver") {
		return errors.New("device or resource busy")
	}
	if o := h.overrideOf(bdf); o != "" && (o != driver || driver == "xe" && h.atLeast(7, 5)) {
		return errNoDev
	}
	if driver == "vfio-pci" && h.overrideOf(bdf) == "" {
		return errNoDev
	}
	if n > 0 && h.overrideOf(bdf) == "" && host.ReadIntOr(h, "/sys/bus/pci/devices/"+c.BDF+"/sriov_drivers_autoprobe", 1) == 0 {
		return errNoDev
	}
	h.Link(c.real(bdf)+"/driver", "/sys/bus/pci/drivers/"+driver)
	h.Link("/sys/bus/pci/drivers/"+driver+"/"+bdf, c.real(bdf))
	if n == 0 {
		c.mu.Lock()
		c.Driver = driver
		c.mu.Unlock()
		if driver == "xe" {
			c.addDriverFiles()
		}
	} else if driver == "xe" {
		c.addVFNodes(n)
	}
	if driver == "vfio-pci" {
		h.Set("/dev/vfio/"+host.LinkBase(h, d+"/iommu_group"), "")
	}
	return nil
}

func (h *Host) unbind(bdf string) error {
	c, n := h.Card(bdf)
	if c == nil {
		return errNoDev
	}
	if !h.Exists(c.real(bdf) + "/driver") {
		return errNoDev
	}
	if h.held(bdf) {
		return host.ErrStuck // the kernel waits for the VM to let go
	}
	real := c.real(bdf)
	h.Drop("/sys/bus/pci/drivers/" + host.LinkBase(h, real+"/driver") + "/" + bdf)
	h.Drop(real + "/driver")
	h.Drop(real + "/drm")
	if n == 0 {
		c.mu.Lock()
		c.Driver = ""
		c.mu.Unlock()
		c.dropDriverFiles()
	}
	return nil
}

// held reports whether a running VM has the device open.
func (h *Host) held(bdf string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.Opt.VMs {
		if !v.Running {
			continue
		}
		for _, d := range v.Devices {
			if d == bdf {
				return true
			}
		}
	}
	return false
}

// Stop shuts a VM down; Start turns it on.
func (h *Host) Stop(id int)  { h.power(id, false) }
func (h *Host) Start(id int) { h.power(id, true) }

// PowerVMs turns every VM on or off. One whose devices are missing cannot start.
func (h *Host) PowerVMs(on bool) {
	h.mu.Lock()
	var ids []int
	for _, v := range h.Opt.VMs {
		ready := true
		for _, d := range v.Devices {
			c, _ := h.Card(d)
			ready = ready && c != nil && h.Exists("/sys/bus/pci/devices/"+d) && host.LinkBase(h, "/sys/bus/pci/devices/"+d+"/driver") == "vfio-pci"
		}
		if ready || !on {
			ids = append(ids, v.ID)
		}
	}
	h.mu.Unlock()
	for _, id := range ids {
		h.power(id, on)
	}
}

func (h *Host) power(id int, on bool) {
	h.mu.Lock()
	var vm *VM
	changed := false
	for i := range h.Opt.VMs {
		if h.Opt.VMs[i].ID == id {
			changed = h.Opt.VMs[i].Running != on
			h.Opt.VMs[i].Running = on
			vm = &h.Opt.VMs[i]
		}
	}
	h.mu.Unlock()
	if vm != nil {
		h.Drop("/proc/" + strconv.Itoa(vmPID(id)))
		h.addVM(*vm)
		for _, d := range vm.Devices {
			if changed {
				h.log.add(h.cleaned(d, time.Now())...)
			}
		}
	}
}

func vmPID(id int) int { return 20000 + id }

// addVM writes the guest's configuration and, if it runs, its process.
func (h *Host) addVM(v VM) {
	if h.Opt.Platform == model.Proxmox {
		var b strings.Builder
		fmt.Fprintf(&b, "cores: 8\nmemory: 16384\nname: %s\n", v.Name)
		for i, d := range v.Devices {
			fmt.Fprintf(&b, "hostpci%d: %s,pcie=1\n", i, d)
		}
		if strings.HasPrefix(v.Name, "win") {
			b.WriteString("cpu: host\nmachine: pc-q35-10.0\nostype: win11\n")
		}
		h.Set(fmt.Sprintf("/etc/pve/qemu-server/%d.conf", v.ID), b.String())
	} else {
		h.Set("/etc/libvirt/qemu/"+h.domain(v)+".xml", h.definition(v))
	}
	if !v.Running {
		return
	}
	p := fmt.Sprintf("/proc/%d", vmPID(v.ID))
	comm, args := "kvm", []string{"/usr/bin/kvm", "-id", strconv.Itoa(v.ID), "-name", v.Name + ",debug-threads=on"}
	if h.Opt.Platform != model.Proxmox {
		comm, args = "qemu-system-x86", []string{"/usr/bin/qemu-system-x86_64", "-name", "guest=" + h.domain(v) + ",debug-threads=on"}
	}
	h.Set(p+"/comm", comm+"\n")
	fd := 40
	for _, d := range v.Devices {
		args = append(args, "-device", "vfio-pci,host="+d)
		h.Link(fmt.Sprintf("%s/fd/%d", p, fd), "/dev/vfio/"+host.LinkBase(h, "/sys/bus/pci/devices/"+d+"/iommu_group"))
		fd++
	}
	h.Link(p+"/fd/3", "/dev/vfio/vfio")
	h.Set(p+"/cmdline", strings.Join(args, "\x00")+"\x00")
	h.Set(p+"/status", fmt.Sprintf("Name:\t"+comm+"\nPid:\t%d\nPPid:\t1\nUid:\t0\t0\t0\t0\n", vmPID(v.ID)))
}

// domain is what libvirt calls a VM. TrueNAS gives it a UUID and keeps the name in
// the title.
func (h *Host) domain(v VM) string {
	if h.Opt.Platform == model.TrueNAS {
		return fmt.Sprintf("5f0c1c1e-0000-4000-8000-%012d", v.ID)
	}
	return v.Name
}

// definition is the XML of a VM, as virt-manager and the like write it.
func (h *Host) definition(v VM) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<domain type='kvm'>\n  <name>%s</name>\n  <title>%s</title>\n", h.domain(v), v.Name)
	b.WriteString("  <os><type arch='x86_64' machine='pc-q35-10.0'>hvm</type></os>\n  <features><acpi/>")
	if strings.HasPrefix(v.Name, "win") {
		b.WriteString("<hyperv mode='custom'><relaxed state='on'/></hyperv>")
	}
	b.WriteString("</features>\n  <cpu mode='host-passthrough'/>\n  <devices>\n")
	for _, d := range v.Devices {
		fmt.Fprintf(&b, "    <hostdev mode='subsystem' type='pci' managed='yes'><source><address domain='0x%s' bus='0x%s' slot='0x%s' function='0x%s'/></source></hostdev>\n", d[:4], d[5:7], d[8:10], d[11:])
	}
	b.WriteString("  </devices>\n</domain>\n")
	return b.String()
}

// Load is how busy the card is, from 0 to 1, at a moment. It moves like a real
// workload would, so the demo has something to draw.
func (c *Card) Load(t time.Time) float64 {
	c.mu.Lock()
	n := c.SR.NumVFs
	c.mu.Unlock()
	busy := 0
	for k := 1; k <= n; k++ {
		if c.h.held(c.VFAddr(k)) {
			busy++
		}
	}
	if busy == 0 {
		return 0
	}
	s := float64(t.UnixMilli()) / 1000
	v := 0.45 + 0.3*math.Sin(s/23) + 0.18*math.Sin(s/7.3+1) + 0.07*math.Sin(s*1.7)
	return max(0.02, min(1, v))
}
