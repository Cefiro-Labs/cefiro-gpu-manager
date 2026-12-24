package doctor

import (
	"archive/zip"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

const readme = `INFORME DE DIAGNÓSTICO DE CEFIRO GPU MANAGER

Reúne lo necesario para pedir ayuda: versiones, resultado del diagnóstico, estado
de la tarjeta y los mensajes del kernel que hablan de ella.

Antes de crearlo se han quitado el nombre del equipo, direcciones IP y MAC,
números de serie, usuarios, nombres de VM y contenedores, rutas personales y
contraseñas. Donde había uno verás algo como [host] o [guest 1]. La limpieza es
automática y puede dejarse algo: échale un vistazo antes de publicarlo.

report-es.txt    el diagnóstico, para leer o pegar en un foro
*.json           los datos completos
kernel*.txt      mensajes del kernel sobre la tarjeta (y los del arranque anterior)
devices.txt      la tarjeta, sus VF y la ranura, según el kernel
settings.txt     ajustes de arranque que afectan a la tarjeta
guests.txt       cómo reciben la tarjeta las VM


CEFIRO GPU MANAGER DIAGNOSTIC REPORT

It gathers what is needed to ask for help: versions, the outcome of the
diagnosis, the state of the card and the kernel messages about it.

Before writing it, the machine's name, IP and MAC addresses, serial numbers,
users, names of VMs and containers, personal paths and passwords were removed.
Where there was one you will see something like [host] or [guest 1]. The cleaning
is automatic and may miss something: have a look before publishing it.

report-en.txt    the diagnosis, to read or paste in a forum
*.json           the full data
kernel*.txt      kernel messages about the card (and those of the previous boot)
devices.txt      the card, its VFs and the slot, as the kernel sees them
settings.txt     boot settings that affect the card
guests.txt       how the VMs get the card
`

// Bundle writes a zip with everything needed to ask for help, without personal
// data: no serial numbers, no host name, no addresses, no guest names.
func Bundle(ctx context.Context, h host.Host, in Input, checks []model.Check, w io.Writer) error {
	e := newEnv(ctx, h, in, budget/2)
	st := e.st
	r := within(ctx, func() *redactor { return newRedactor(h, in) })
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil { // without the names there is nothing to remove them with
		return errSlow
	}
	k := e.log()

	z := zip.NewWriter(w)
	now := time.Now().UTC() // local time would tell where the person lives
	file := func(name string, b []byte) error {
		f, err := z.CreateHeader(&zip.FileHeader{Name: "cefiro-gpu-manager-report/" + name, Method: zip.Deflate, Modified: now})
		if err == nil {
			_, err = f.Write(b)
		}
		return err
	}
	if err := file("README.txt", []byte(readme)); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		text func() string
	}{
		{"report-es.txt", func() string { return report(st, in, checks, func(t i18n.Text) string { return t.ES }) }},
		{"report-en.txt", func() string { return report(st, in, checks, func(t i18n.Text) string { return t.EN }) }},
		{"kernel.txt", func() string { return tail(k.lines) }},
		{"kernel-previous-boot.txt", func() string { return tail(k.prev) }},
		{"devices.txt", func() string { return devices(h, e.gpus) }},
		{"settings.txt", func() string { return settings(ctx, h, st.Host.Platform) }},
		{"guests.txt", func() string { return assigned(e.vms()) }},
	} {
		s := within(ctx, func() *string { s := f.text(); return &s })
		if s == nil {
			s = new("(timed out)\n")
		}
		if *s == "" {
			continue
		}
		if err := file(f.name, []byte(r.text(*s))); err != nil {
			return err
		}
	}
	for _, f := range []struct {
		name string
		v    any
	}{{"state.json", st}, {"checks.json", checks}, {"firmware.json", in.Firmware}, {"tuning.json", in.Tuning}, {"samples.json", in.Samples}} {
		b, err := r.json(f.v)
		if err == nil && string(b) != "null\n" {
			err = file(f.name, b)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return z.Close()
}

// within gives up on f after a few seconds: a file of a stuck device may never
// be read. It returns nil then, or when f fails.
func within[T any](ctx context.Context, f func() *T) *T {
	done := make(chan *T, 1)
	go func() {
		var v *T
		defer func() { _ = recover(); done <- v }()
		v = f()
	}()
	select {
	case v := <-done:
		return v
	case <-time.After(budget):
	case <-ctx.Done():
	}
	return nil
}

func tail(l []string) string {
	const most = 3000
	if len(l) == 0 {
		return ""
	}
	return strings.Join(l[max(0, len(l)-most):], "\n") + "\n"
}

// report is the diagnosis as text.
func report(st *model.State, in Input, checks []model.Check, tr func(i18n.Text) string) string {
	var b strings.Builder
	hi := st.Host
	fmt.Fprintf(&b, "Cefiro GPU Manager %s (%s)\n%s, kernel %s, %s\n", st.Version, runtime.GOARCH, hi.OSName, hi.Kernel, hi.Platform)
	fmt.Fprintf(&b, "container: %t, read-only: %t, iommu: %t, lockdown: %s, cpu: %s, virtual: %q\ncmdline: %s\n", hi.Container, hi.ReadOnly, hi.IOMMU, hi.Lockdown, hi.CPUVendor, hi.Virtual, hi.Cmdline)
	for _, g := range st.GPUs {
		if g == nil {
			continue
		}
		fmt.Fprintf(&b, "\n%s %s %s (%s:%s/%s:%s)\n", g.BDF, g.Model, g.Board, g.Vendor, g.Device, g.SubVendor, g.SubDevice)
		fmt.Fprintf(&b, "  driver %s, partitions %d of %d (firmware: %d), window %s, BAR %s, link %s x%d, ATS %s, ASPM %s\n",
			g.Driver, g.NumVFs, g.TotalVFs, g.HWTotalVFs, size(g.VFWindow), size(g.PFBar), g.Link.Speed, g.Link.Width, g.ATS, g.ASPM)
		if f := in.Firmware[g.BDF]; f != nil {
			for _, p := range f.Parts {
				fmt.Fprintf(&b, "  %s %s\n", p.Component, p.Version)
			}
			fmt.Fprintf(&b, "  igsc %s, fwupd %s (blocked: %t)\n", f.IGSC, f.Fwupd.Version, f.Fwupd.Blocked)
		}
	}
	b.WriteByte('\n')
	for _, c := range checks {
		at := ""
		if c.GPU != "" {
			at = " " + c.GPU
		}
		fmt.Fprintf(&b, "[%s] %s%s: %s\n", strings.ToUpper(c.Status), c.ID, at, tr(c.Title))
		if c.Status == ok {
			continue
		}
		for _, t := range []string{tr(c.Detail), c.Evidence} {
			if t != "" {
				b.WriteString("    " + strings.ReplaceAll(t, "\n", "\n    ") + "\n")
			}
		}
	}
	return b.String()
}

// Attributes that say nothing about the person and do not wake the card.
var (
	deviceAttrs = strings.Fields("vendor device subsystem_vendor subsystem_device class revision driver_override boot_vga numa_node power_state d3cold_allowed reset_method power/control power/runtime_status")
	cardAttrs   = strings.Fields("sriov_totalvfs sriov_drivers_autoprobe sriov_offset sriov_stride sriov_vf_device survivability_mode resource")
	portAttrs   = strings.Fields("current_link_speed current_link_width max_link_speed max_link_width aer_dev_correctable aer_dev_nonfatal aer_dev_fatal")
)

func devices(h host.Host, gpus []*model.GPU) string {
	var b strings.Builder
	dump := func(name, bdf string, attrs ...[]string) {
		fmt.Fprintf(&b, "== %s %s\n", name, bdf)
		fmt.Fprintf(&b, "driver: %s\niommu_group: %s\n", pci.Driver(h, bdf), pci.Group(h, bdf))
		for _, list := range attrs {
			for _, a := range list {
				s, err := host.ReadString(h, pci.Dev(bdf, a))
				if err != nil {
					continue
				}
				if a != "resource" {
					fmt.Fprintf(&b, "%s: %s\n", a, s)
					continue
				}
				for i, l := range strings.Split(s, "\n") {
					if strings.Trim(l, "0x ") != "" {
						fmt.Fprintf(&b, "resource %d: %s\n", i, l)
					}
				}
			}
		}
		b.WriteByte('\n')
	}
	for _, g := range gpus {
		for _, p := range pci.Ancestors(h, g.BDF) {
			dump("port", p, deviceAttrs[:7], portAttrs)
		}
		dump("card", g.BDF, deviceAttrs, cardAttrs)
		if pci.IsBDF(g.Audio) {
			dump("audio", g.Audio, deviceAttrs)
		}
		for _, v := range g.VFs {
			if pci.IsBDF(v.BDF) {
				dump(fmt.Sprintf("vf%d", v.N), v.BDF, deviceAttrs, []string{"resource"})
			}
		}
	}
	for _, a := range strings.Fields("board_vendor board_name bios_version bios_date") {
		if s, err := host.ReadString(h, "/sys/class/dmi/id/"+a); err == nil {
			fmt.Fprintf(&b, "%s: %s\n", a, s)
		}
	}
	for _, p := range append(host.Glob(h, "/sys/module/xe/parameters", "*"), "/sys/module/pcie_aspm/parameters/policy", "/proc/uptime") {
		if s, err := host.ReadString(h, p); err == nil {
			fmt.Fprintf(&b, "%s: %s\n", p, s)
		}
	}
	return b.String()
}

// bootLine is a kernel's command line in a boot menu.
var bootLine = regexp.MustCompile(`^(?:append|options|linux)\s`)

var aboutCard = regexp.MustCompile(`\b(?:xe|i915|vfio\w*|kvm|8086|sriov_\w+|cefiro-gpu-manager)\b|vfio-pci|vfio_|CMDLINE_LINUX|driver_override`)

// settings gathers the boot configuration lines that concern the card.
func settings(ctx context.Context, h host.Host, p model.Platform) string {
	var b strings.Builder
	take := func(ok func(string) bool, files ...string) {
		for _, f := range files {
			for _, l := range lines(h, f) {
				if l = strings.TrimSpace(l); l != "" && l[0] != '#' && ok(l) {
					fmt.Fprintf(&b, "%s: %s\n", f, l)
				}
			}
		}
	}
	all := func(string) bool { return true }
	take(aboutCard.MatchString, "/etc/default/grub", "/etc/modules", "/etc/initramfs-tools/modules", "/etc/mkinitcpio.conf", "/etc/sysfs.conf", "/boot/config/go")
	for _, d := range []string{"/etc/default/grub.d", "/etc/modprobe.d", "/etc/modules-load.d", "/etc/udev/rules.d", "/etc/dracut.conf.d", "/etc/mkinitcpio.conf.d", "/boot/config/modprobe.d"} {
		take(aboutCard.MatchString, host.Glob(h, d, "*")...)
	}
	take(all, "/etc/kernel/cmdline", "/boot/config/vfio-pci.cfg")
	take(all, host.Glob(h, "/etc/cmdline.d", "*.conf")...)
	take(all, host.Glob(h, "/boot/config", "sriov*.cfg")...)
	for _, d := range []string{"/boot/loader/entries", "/efi/loader/entries", "/boot/efi/loader/entries"} {
		take(bootLine.MatchString, host.Glob(h, d, "*.conf")...)
	}
	switch p {
	case model.Unraid:
		take(bootLine.MatchString, "/boot/syslinux/syslinux.cfg", "/boot/grub/grub.cfg")
	case model.TrueNAS:
		b.WriteString(nas(ctx, h))
	}
	return b.String()
}

// nas are the two of TrueNAS's settings that concern the card. The rest is not read.
func nas(ctx context.Context, h host.Host) string {
	s, err := host.Output(ctx, h, host.Cmd{Name: "midclt", Args: []string{"call", "system.advanced.config"}, OnHost: true, Timeout: budget})
	var c struct {
		Options string   `json:"kernel_extra_options"`
		GPUs    []string `json:"isolated_gpu_pci_ids"`
	}
	if err != nil || json.Unmarshal([]byte(s), &c) != nil {
		return ""
	}
	return fmt.Sprintf("kernel_extra_options: %s\nisolated_gpu_pci_ids: %s\n", c.Options, strings.Join(c.GPUs, " "))
}

// assigned lists how the guests get the card, and nothing else about them.
func assigned(gs []guest) string {
	var b strings.Builder
	for _, g := range gs {
		fmt.Fprintf(&b, "%s: starts with the host %t, windows %t, machine %s", g, g.auto, g.windows, cmp.Or(g.machine, "?"))
		if len(g.suspects) > 0 {
			b.WriteString(", " + strings.Join(g.suspects, ", "))
		}
		b.WriteByte('\n')
		for _, p := range g.pci {
			fmt.Fprintf(&b, "  %s\n", p.line)
		}
	}
	return b.String()
}
