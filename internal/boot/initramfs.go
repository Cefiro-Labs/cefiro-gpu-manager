package boot

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
)

// file is something the app leaves on the host.
type file struct {
	title         i18n.Text
	path, content string
}

// imageTool is how a distribution builds its initramfs: the small system that
// runs before the real one, where a card must be reserved for xe not to take it.
type imageTool struct {
	name    string // as in model.BootState
	script  string // our script on disk
	marker  string // what gives it away in the list of files of an image
	rebuild host.Cmd
	lister  string // program that lists an image
	images  func(h host.Host) []string
	files   func(es []entry) []file
	// remove are the files and directories of files, in the order to delete them.
	remove []string
	// others are the directories where people put scripts of their own.
	others []string
}

// onHost describes a command that changes the host. Rebuilding every image takes
// a minute or more, and much longer on slow disks.
func onHost(name string, args ...string) host.Cmd {
	return host.Cmd{Name: name, Args: args, OnHost: true, Timeout: 20 * time.Minute}
}

const modulesLoad = "/etc/modules-load.d/cefiro-gpu-manager.conf"

var tools = []*imageTool{
	{
		name: "initramfs-tools",
		// The scripts run in alphabetical order and this one has to come before
		// "udev", which is what loads the drivers.
		script:  "/etc/initramfs-tools/scripts/init-top/00-cefiro-gpu-manager",
		marker:  "scripts/init-top/00-cefiro-gpu-manager",
		rebuild: onHost("update-initramfs", "-u", "-k", "all"),
		lister:  "lsinitramfs",
		images:  versioned("/boot", "initrd.img-", ""),
		files: func(es []entry) []file {
			// Without the "prereqs" answer, the script would run for real on this
			// very system every time an image is built.
			fs := []file{{script, "/etc/initramfs-tools/scripts/init-top/00-cefiro-gpu-manager",
				header + "case \"$1\" in prereqs) echo; exit 0 ;; esac\n" + reserve(es) + "exit 0\n"}}
			if anyVFIO(es) {
				fs = append(fs, file{i18n.T("Mete vfio-pci en la imagen de arranque", "Puts vfio-pci in the boot image"), "/etc/initramfs-tools/hooks/cefiro-gpu-manager",
					"#!/bin/sh\n# Managed by cefiro-gpu-manager.\ncase \"$1\" in prereqs) echo; exit 0 ;; esac\n. /usr/share/initramfs-tools/hook-functions\nmanual_add_modules vfio_pci vfio_iommu_type1\n"})
			}
			return fs
		},
		remove: []string{"/etc/initramfs-tools/scripts/init-top/00-cefiro-gpu-manager", "/etc/initramfs-tools/hooks/cefiro-gpu-manager", modulesLoad},
		others: []string{"/etc/initramfs-tools/scripts", "/etc/initramfs-tools/hooks"},
	},
	{
		name:    "dracut",
		script:  "/usr/lib/dracut/modules.d/90cefiro-gpu-manager/cefiro-gpu-manager-bind.sh",
		marker:  "cefiro-gpu-manager-bind.sh",
		rebuild: onHost("dracut", "-f", "--regenerate-all"),
		lister:  "lsinitrd",
		images: func(h host.Host) []string {
			all := slices.Concat(versioned("/boot", "initramfs-", ".img")(h), versioned("/boot", "initrd.img-", "")(h),
				versioned("/boot", "initrd-", "")(h), // SUSE
				host.Glob(h, "/boot", "initramfs-linux*.img"))
			for _, e := range entryFiles(h) {
				root := path.Dir(path.Dir(path.Dir(e))) // /boot, /efi, /boot/efi
				for l := range strings.Lines(text(h, e)) {
					if f := strings.Fields(l); len(f) >= 2 && f[0] == "initrd" {
						p := path.Join(root, f[1])
						if h.Exists(p) && !slices.Contains(all, p) {
							all = append(all, p)
						}
					}
				}
			}
			return all
		},
		files: func(es []entry) []file {
			setup := "#!/bin/bash\n# Managed by cefiro-gpu-manager.\ncheck() { return 0; }\ndepends() { return 0; }\n"
			if anyVFIO(es) {
				setup += "installkernel() { hostonly='' instmods vfio_pci vfio_iommu_type1; }\n"
			}
			// pre-udev: before udev loads xe, which plymouth brings into the image.
			setup += "install() { inst_hook pre-udev 10 \"$moddir/cefiro-gpu-manager-bind.sh\"; }\n"
			return []file{
				{script, "/usr/lib/dracut/modules.d/90cefiro-gpu-manager/cefiro-gpu-manager-bind.sh", header + reserve(es)},
				{i18n.T("Mete el script en la imagen de arranque", "Puts the script in the boot image"), "/usr/lib/dracut/modules.d/90cefiro-gpu-manager/module-setup.sh", setup},
				{i18n.T("Activa ese módulo en dracut", "Enables that module in dracut"), "/etc/dracut.conf.d/90-cefiro-gpu-manager.conf", "# Managed by cefiro-gpu-manager.\nadd_dracutmodules+=\" cefiro-gpu-manager \"\n"},
			}
		},
		remove: []string{"/usr/lib/dracut/modules.d/90cefiro-gpu-manager/cefiro-gpu-manager-bind.sh", "/usr/lib/dracut/modules.d/90cefiro-gpu-manager/module-setup.sh", "/usr/lib/dracut/modules.d/90cefiro-gpu-manager", "/etc/dracut.conf.d/90-cefiro-gpu-manager.conf", modulesLoad},
		others: []string{"/usr/lib/dracut/modules.d"},
	},
	{
		name:    "mkinitcpio",
		script:  "/usr/local/sbin/cefiro-gpu-manager-bind",
		marker:  "cefiro-gpu-manager-bind",
		rebuild: onHost("mkinitcpio", "-P"),
		lister:  "lsinitcpio",
		images:  presetImages,
		files: func(es []entry) []file {
			conf := "# Managed by cefiro-gpu-manager.\nFILES+=(/usr/local/sbin/cefiro-gpu-manager-bind /etc/modprobe.d/cefiro-gpu-manager.conf)\n"
			if anyVFIO(es) {
				conf += "MODULES+=(vfio_pci vfio_iommu_type1)\n"
			}
			// Whoever loads xe, in the image or later, goes through the script first.
			// It works with both kinds of image, busybox and systemd.
			return []file{
				{script, "/usr/local/sbin/cefiro-gpu-manager-bind", header + reserveWith(es, "modprobe --ignore-install") + "exit 0\n"},
				{i18n.T("Hace que el script se ejecute siempre antes de cargar xe", "Makes the script always run before xe is loaded"), "/etc/modprobe.d/cefiro-gpu-manager.conf",
					"# Managed by cefiro-gpu-manager.\n" +
						"install xe /usr/local/sbin/cefiro-gpu-manager-bind; /usr/bin/modprobe --ignore-install xe $CMDLINE_OPTS\n" +
						"install snd_hda_intel /usr/local/sbin/cefiro-gpu-manager-bind; /usr/bin/modprobe --ignore-install snd_hda_intel $CMDLINE_OPTS\n" +
						"install vfio_pci /usr/local/sbin/cefiro-gpu-manager-bind; /usr/bin/modprobe --ignore-install vfio_pci $CMDLINE_OPTS\n"},
				{i18n.T("Mete el script en la imagen de arranque", "Puts the script in the boot image"), "/etc/mkinitcpio.conf.d/cefiro-gpu-manager.conf", conf},
			}
		},
		remove: []string{"/etc/mkinitcpio.conf.d/cefiro-gpu-manager.conf", "/etc/modprobe.d/cefiro-gpu-manager.conf", "/usr/local/sbin/cefiro-gpu-manager-bind", modulesLoad},
		others: []string{"/etc/initcpio"},
	},
}

var script = i18n.T("Script que reserva la tarjeta antes de que ningún driver la toque", "Script that reserves the card before any driver touches it")

// findImageTool picks the tool that builds the images of this host. Two may be
// installed: Ubuntu keeps update-initramfs as another name for dracut.
func findImageTool(h host.Host, info model.HostInfo) *imageTool {
	if info.Platform == model.TrueNAS || info.Platform == model.Unraid {
		return nil // they rebuild it on their own terms and drop what they did not write
	}
	switch {
	case host.HasCommand(h, "mkinitramfs") && host.HasCommand(h, "update-initramfs") && !strings.Contains(text(h, "/usr/sbin/update-initramfs"), "dracut"):
		return tools[0]
	case host.HasCommand(h, "dracut"):
		return tools[1]
	case host.HasCommand(h, "mkinitcpio"):
		return tools[2]
	}
	return nil
}

// versioned lists the images of the kernels that are still installed: backups and
// leftovers are not rebuilt.
func versioned(dir, prefix, suffix string) func(host.Host) []string {
	return func(h host.Host) []string {
		return slices.DeleteFunc(host.Glob(h, dir, prefix+"*"+suffix), func(p string) bool {
			return !h.Exists("/lib/modules/" + strings.TrimSuffix(strings.TrimPrefix(path.Base(p), prefix), suffix))
		})
	}
}

var presetImage = regexp.MustCompile(`(?m)^\s*\w+_(?:image|uki)="?([^"\s]+)"?`)

// presetImages reads the presets of mkinitcpio, which say where images go.
func presetImages(h host.Host) []string {
	var out []string
	for _, p := range host.Glob(h, "/etc/mkinitcpio.d", "*.preset") {
		for _, m := range presetImage.FindAllStringSubmatch(text(h, p), -1) {
			if h.Exists(m[1]) && !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

func anyVFIO(es []entry) bool {
	return slices.ContainsFunc(es, func(e entry) bool { return e.driver == "vfio-pci" })
}

const header = `#!/bin/sh
# Managed by cefiro-gpu-manager: do not edit, use the app.
# Reserves PCI devices before any driver takes them. To start once without it,
# add cefiro-gpu-manager.off=1 to the kernel command line from the boot menu.
`

// reserve writes the body of the script. It is a subshell because dracut sources
// it: an "exit" would take the whole boot along.
func reserve(es []entry) string { return reserveWith(es, "modprobe") }

// With mkinitcpio the bind script is itself an install hook for vfio_pci.
func reserveWith(es []entry, load string) string {
	var b strings.Builder
	b.WriteString(`(
read -r cmdline < /proc/cmdline
case " $cmdline " in *" cefiro"[-_]"gpu"[-_]"manager.off=1 "*) exit 0 ;; esac
say() { echo "cefiro-gpu-manager: $*" > /dev/kmsg; }
iommu() { set -- /sys/class/iommu/*; [ -e "$1" ]; }
vfio=
# want ADDRESS IDS DRIVER: the ids are checked because addresses move when the
# hardware changes, and this could be another device by then.
want() {
	dev=/sys/bus/pci/devices/$1
	[ -e "$dev/driver_override" ] || { say "$1 is not there, skipped"; return 0; }
	read -r v < "$dev/vendor"
	read -r d < "$dev/device"
	read -r sv < "$dev/subsystem_vendor"
	read -r sd < "$dev/subsystem_device"
	case "$v:$d:$sv:$sd" in
	"$2"*) ;;
	*) say "$1 is now $v:$d, skipped"; return 0 ;;
	esac
	if [ "$3" = vfio-pci ]; then
		iommu || { say "no IOMMU, $1 stays with the host"; return 0; }
		vfio="$vfio $1"
	fi
	echo "$3" > "$dev/driver_override"
}
`)
	for _, e := range es {
		fmt.Fprintf(&b, "want %s %s %s", e.bdf, e.ids, e.driver)
		if e.owner != "" {
			b.WriteString(" # audio of " + e.owner)
		}
		b.WriteString("\n")
	}
	b.WriteString(`[ -n "$vfio" ] || exit 0
` + load + ` vfio-pci
# A vfio-pci built into the kernel has already looked, and will not look again.
for dev in $vfio; do echo "$dev" > /sys/bus/pci/drivers_probe; done
)
`)
	return b.String()
}

// keep writes down which devices are reserved at boot, when that changes.
func (c *change) keep() {
	t, es := c.m.image, c.held
	if slices.Equal(es, c.m.held) {
		return
	}
	c.image = true
	var want []file
	if len(es) > 0 {
		want = t.files(es)
		if anyVFIO(es) {
			want = append(want, file{i18n.T("Carga vfio-pci también después, por si acaso", "Loads vfio-pci later too, just in case"), modulesLoad, "# Managed by cefiro-gpu-manager.\nvfio-pci\n"})
		}
	}
	for _, f := range want {
		c.put(f)
	}
	for _, p := range t.remove {
		if !slices.ContainsFunc(want, func(f file) bool { return f.path == p || strings.HasPrefix(f.path, p+"/") }) {
			c.gone = append(c.gone, p)
		}
	}
	c.marked = len(es) > 0
	c.vfio = anyVFIO(es)
}

// checkImages makes sure that every image has the script inside, or no longer has it.
func (c *change) checkImages(e *plan.Exec) error {
	t := c.m.image
	images := t.images(e.Host)
	if len(images) == 0 {
		return i18n.Err("No encuentro ninguna imagen de arranque que comprobar, así que no doy el cambio por bueno.",
			"I cannot find any boot image to check, so I am not taking this change as good.")
	}
	for _, p := range images {
		list, err := host.Output(e.Ctx, e.Host, host.Cmd{Name: t.lister, Args: []string{p}, OnHost: true, Timeout: 5 * time.Minute})
		if err != nil {
			return err
		}
		switch in := strings.Contains(list, t.marker); {
		case c.marked && !in:
			return i18n.Err("%s se ha generado sin el script de Cefiro dentro: la tarjeta no quedaría reservada.",
				"%s was built without Cefiro's script inside: the card would not be reserved.", p)
		case !c.marked && in:
			return i18n.Err("%s sigue llevando el script de Cefiro: la tarjeta seguiría reservada.",
				"%s still has Cefiro's script inside: the card would stay reserved.", p)
		}
		if c.vfio && !strings.Contains(list, "vfio-pci.ko") {
			e.Warn("%s does not include vfio-pci: the card stays without a driver until the system loads it later", p)
		}
		e.Log("%s: ok", p)
	}
	return nil
}
