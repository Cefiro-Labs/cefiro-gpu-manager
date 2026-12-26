package boot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
)

// Self is what must be copied to the host for the boot service.
type Self struct {
	// Binary is the path of this executable, as this process opens it.
	Binary string
	// DataDir on the host, for systems whose /etc and /usr do not persist
	// (TrueNAS). Empty: /etc/cefiro-gpu-manager and /usr/local/sbin.
	DataDir string
}

// Files of the boot service, next to each other.
const (
	configName = "config.json"
	sumName    = "cefiro-gpu-manager.sha256" // of the program, to notice an old copy
)

// unit runs before anything that may take a card; systemd ignores the services
// that are not there. In Proxmox the guests of an HA cluster are started by
// pve-ha-lrm, which comes earlier than pve-guests. It has no ExecStop:
// at shutdown it would remove the VFs while the VMs still hold them.
//
// Units with names of their own, such as the ones Podman makes of each container, wait
// for network-online.target.
const unit = `# Managed by cefiro-gpu-manager: do not edit, use the app.
[Unit]
Description=Cefiro GPU Manager: split and tune the Intel Arc cards before the guests start
After=systemd-modules-load.service sys-kernel-debug.mount local-fs.target
Wants=sys-kernel-debug.mount
Before=pve-guests.service pve-ha-lrm.service
Before=libvirtd.service virtqemud.service libvirt-guests.service docker.service
Before=incus.service incus-startup.service snap.lxd.daemon.service lxc.service
Before=podman-restart.service network-online.target
ConditionPathExists=/etc/cefiro-gpu-manager/config.json
ConditionKernelCommandLine=!cefiro-gpu-manager.off=1

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=180
ExecStart=/usr/local/sbin/cefiro-gpu-manager provision --config /etc/cefiro-gpu-manager/config.json

[Install]
WantedBy=multi-user.target
`

const (
	unraidGo = "/boot/config/go"
	goBegin  = "# cefiro-gpu-manager: begin (managed by cefiro-gpu-manager, do not edit)"
	goEnd    = "# cefiro-gpu-manager: end"
	// Programs cannot run from the USB drive, so it goes to memory first.
	goBlock = goBegin + `
install -m 0755 ` + unraidDir + `/cefiro-gpu-manager /usr/local/sbin/cefiro-gpu-manager && timeout 180 /usr/local/sbin/cefiro-gpu-manager provision --config ` + unraidDir + `/config.json 2>&1 | logger -t cefiro-gpu-manager
` + goEnd + "\n"
)

// withoutBlock takes our lines out of Unraid's go file.
func withoutBlock(t string) string {
	a := strings.Index(t, goBegin)
	if a < 0 {
		return t
	}
	b := strings.Index(t[a:], goEnd)
	if b < 0 {
		return t
	}
	return t[:a] + strings.TrimPrefix(t[a+b+len(goEnd):], "\n")
}

// withBlock puts them right after the first line: later ones start the web UI and
// with it the array and the VMs.
func withBlock(t string) string {
	t = withoutBlock(t)
	at := 0
	if strings.HasPrefix(t, "#!") {
		if at = strings.IndexByte(t, '\n') + 1; at == 0 {
			t += "\n"
			at = len(t)
		}
	}
	return t[:at] + goBlock + t[at:]
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// running is the digest of the program that is running, "" when it cannot be read.
var running = sync.OnceValue(func() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return sum(b)
})

// serviceState describes the boot service for the UI.
func (m *machine) serviceState() model.ServiceState {
	s := model.ServiceState{Installed: m.svc.installed, Enabled: m.svc.enabled}
	if s.Installed && m.svc.dir != "" {
		was, _, _ := strings.Cut(text(m.h, m.svc.dir+"/"+sumName), " ")
		s.Outdated = running() != "" && was != running()
	}
	for _, g := range m.gpus {
		for _, c := range m.unitConflicts(g) {
			if c.unit != "" && c.makes == model.ModeSRIOV {
				s.Legacy = c.unit
			}
		}
	}
	switch {
	case !s.Installed:
	case m.appliance():
		s.Failed = m.h.Exists(failedMark)
	default:
		out, err := ask(m.ctx, m.h, "systemctl", "show", "--property=ActiveState", Unit)
		s.Failed = err == nil && strings.Contains(out, "ActiveState=failed")
	}
	return s
}

var poolPath = regexp.MustCompile(`^/mnt/[A-Za-z0-9._/-]+$`)

// place says where the service goes on this host, or what is missing to know it.
func (m *machine) place(self Self) (dir, bin string, missing *plan.Notice) {
	switch m.info.Platform {
	case model.TrueNAS:
		if d := filepath.Clean(self.DataDir); poolPath.MatchString(d) {
			// A folder of its own: the app may keep its data right above.
			return d + "/boot", d + "/boot/cefiro-gpu-manager", nil
		}
		return "", "", &plan.Notice{Code: "data-dir", Level: plan.Block,
			Title: i18n.T("Falta decir en qué pool guardar el servicio", "It is not known which pool to keep the service on"),
			Body: i18n.T("TrueNAS sustituye su sistema en cada actualización, así que el servicio de arranque tiene que vivir en un dataset tuyo.",
				"TrueNAS replaces its system on every update, so the boot service has to live on a dataset of yours."),
			Fix: i18n.T("Pon en la configuración de la app la variable CEFIRO_GPU_MANAGER_HOST_DATA con la ruta de ese dataset en TrueNAS, sin espacios (por ejemplo /mnt/tank/cefiro-gpu-manager), y vuelve a iniciarla. El dataset no puede estar bloqueado con contraseña al arrancar.",
				"Set the CEFIRO_GPU_MANAGER_HOST_DATA variable in the app's configuration to the path of that dataset on TrueNAS, without spaces (for example /mnt/tank/cefiro-gpu-manager), and start it again. The dataset must not be locked with a passphrase at boot.")}
	case model.Unraid:
		if !m.h.Exists(unraidGo) {
			return "", "", &plan.Notice{Code: "go-file", Level: plan.Block,
				Title: i18n.T("Falta el archivo de arranque de Unraid", "Unraid's start-up file is missing"),
				Body:  i18n.F("No encuentro %s, donde Unraid lee lo que tiene que ejecutar al arrancar.", "I cannot find %s, where Unraid reads what to run at boot.", unraidGo)}
		}
		return unraidDir, unraidDir + "/cefiro-gpu-manager", nil
	}
	if !host.HasCommand(m.h, "systemctl") {
		return "", "", &plan.Notice{Code: "systemd", Level: plan.Block,
			Title: i18n.T("Este sistema no usa systemd", "This system does not use systemd"),
			Body:  i18n.T("El servicio de arranque se instala como unidad de systemd. No sé dejarlo puesto en otro sistema de arranque.", "The boot service is installed as a systemd unit. I do not know how to set it up with another init system.")}
	}
	return "/etc/cefiro-gpu-manager", "/usr/local/sbin/cefiro-gpu-manager", nil
}

// install adds what the boot service needs and does not have yet.
func (c *change) install(self Self, cfg *config.Config) error {
	m := c.m
	dir, bin, missing := m.place(self)
	if missing != nil {
		c.p.Notice(*missing)
		return nil
	}
	b, err := os.ReadFile(self.Binary)
	if err != nil {
		return i18n.Err("No puedo leer mi propio ejecutable para copiarlo al host: %v", "I cannot read my own executable to copy it to the host: %v", err)
	}
	digest := sum(b)
	if old, err := m.h.ReadFile(bin); err != nil || sum(old) != digest {
		c.p.Add(plan.Step{
			Title:    i18n.F("Copia Cefiro al host (%d MB): es quien prepara las tarjetas al arrancar, sin depender de Docker", "Copies Cefiro to the host (%d MB): it prepares the cards at boot, without relying on Docker", (len(b)+1<<19)>>20),
			Commands: []string{"install -m 0755 " + host.Quote(self.Binary) + " " + host.Quote(bin)},
			File:     bin,
			Run: func(e *plan.Exec) error {
				b, err := os.ReadFile(self.Binary)
				if err != nil {
					return err
				}
				if sum(b) != digest {
					return i18n.Err("El ejecutable de Cefiro ha cambiado mientras revisabas el plan. Vuelve a generarlo.", "Cefiro's executable changed while you were reviewing the plan. Create it again.")
				}
				if _, err := c.remember(e, bin); err != nil {
					return err
				}
				e.Log("writing %s", bin)
				if err := e.Host.WriteFile(bin, b, 0o755); err != nil {
					return err
				}
				return same(e.Host, bin, string(b))
			},
		})
		// A dataset may forbid running programs. Unraid's USB drive always does: there
		// it is copied to memory first.
		if m.info.Platform != model.Unraid {
			c.service = append(c.service, func() {
				try := onHost(bin, "version")
				try.Timeout = 30 * time.Second
				c.p.Add(plan.CmdStep(i18n.T("Comprueba que esa copia funciona en el host", "Checks that the copy runs on the host"), try))
			})
		}
	}
	c.put(file{i18n.T("Apunta qué versión se ha copiado", "Notes which version was copied"), dir + "/" + sumName, digest + "  " + bin + "\n"})
	c.put(file{i18n.T("Copia tu configuración al host", "Copies your configuration to the host"), dir + "/" + configName, string(cfg.JSON())})
	switch m.info.Platform {
	case model.TrueNAS:
		c.dataset(filepath.Dir(dir))
		c.service = append(c.service, func() { c.installNAS(dir, bin) })
	case model.Unraid:
		c.patch(i18n.T("Lo ejecuta al arrancar, antes que el array y las VM", "Runs it at boot, before the array and the VMs"), unraidGo, withBlock)
	default:
		c.put(file{i18n.T("Servicio que se ejecuta antes que las VM y los contenedores", "Service that runs before the VMs and the containers"), unitPath, unit})
		c.service = append(c.service, c.enableUnit)
	}
	c.svc = service{dir: dir, bin: bin, installed: true, enabled: true, cfg: cfg}
	return nil
}

// dataset looks at who can write where TrueNAS will run our program from, as root:
// whoever can write in a folder above it can put another one in its place.
func (c *change) dataset(data string) {
	paths := []string{data + "/boot"}
	for d := data; d != "/mnt"; d = filepath.Dir(d) {
		paths = append(paths, d)
	}
	// Those that do not exist yet will be made by us, and be of root.
	list, _ := ask(c.m.ctx, c.m.h, "stat", append([]string{"-L", "-c", "%a %u %n"}, paths...)...)
	var open []string
	for l := range strings.Lines(list) {
		f := strings.SplitN(strings.TrimSpace(l), " ", 3)
		if mode, err := strconv.ParseUint(f[0], 8, 32); len(f) == 3 && (err != nil || mode&0o022 != 0 || f[1] != "0") {
			open = append(open, f[2])
		}
	}
	if len(open) > 0 {
		c.p.Notice(plan.Notice{Code: "dataset", Level: plan.Warn, Ack: true,
			Title: i18n.T("Alguien más puede cambiar lo que root ejecuta al arrancar", "Somebody else can change what root runs at boot"),
			Body: i18n.F("TrueNAS ejecutará como root un programa guardado en %s, y en estas carpetas puede escribir otro usuario: %s. Quien entre con él podría poner otro programa en su lugar, o cambiar la contraseña de esta app.",
				"TrueNAS will run as root a program kept in %s, and another user can write in these folders: %s. Whoever gets in as that user could put another program in its place, or change the password of this app.", data, strings.Join(open, ", ")),
			Fix: i18n.T("En Datasets, haz que sean de root y que solo root pueda escribir. Usa ese dataset solo para Cefiro, no lo compartas por SMB ni NFS y no le pongas el ajuste «Apps», que deja escribir a las aplicaciones.",
				"In Datasets, make root their owner and the only one who can write. Use that dataset only for Cefiro, do not share it over SMB or NFS and do not give it the \"Apps\" preset, which lets applications write.")})
	} else if !c.m.svc.installed {
		c.p.Notice(plan.Notice{Code: "dataset", Level: plan.Info,
			Title: i18n.T("El dataset de Cefiro tiene que ser solo de root", "Cefiro's dataset has to be root's alone"),
			Body: i18n.F("TrueNAS ejecutará como root un programa guardado en %s. Sus permisos básicos están bien, pero las ACL no se ven desde aquí: comprueba en Datasets que nadie más puede escribir, y no lo compartas por SMB ni NFS.",
				"TrueNAS will run as root a program kept in %s. Its basic permissions are fine, but ACLs cannot be seen from here: check in Datasets that nobody else can write, and do not share it over SMB or NFS.", data)})
	}
}

func (c *change) enableUnit() {
	m := c.m
	fresh := text(m.h, unitPath) != unit
	if !fresh && m.svc.enabled {
		return
	}
	reload := onHost("systemctl", "daemon-reload")
	cmds := []host.Cmd{onHost("systemctl", "enable", Unit)}
	if fresh {
		cmds = append([]host.Cmd{reload}, cmds...)
	}
	check := func(e *plan.Exec) error {
		if s, err := ask(e.Ctx, e.Host, "systemctl", "is-enabled", Unit); err != nil || s != "enabled" {
			return i18n.Err("systemd no da el servicio por activado (%s).", "systemd does not consider the service enabled (%s).", s)
		}
		return nil
	}
	c.run(i18n.T("Activa el servicio para los próximos arranques", "Enables the service for the next boots"), check, func() {
		if !m.svc.enabled {
			c.undo = append(c.undo, repeat([]host.Cmd{onHost("systemctl", "disable", Unit)}))
		}
		if fresh {
			c.redo = append(c.redo, repeat([]host.Cmd{reload}))
		}
	}, cmds...)
}

func (c *change) installNAS(dir, bin string) {
	m := c.m
	want := map[string]any{"type": "COMMAND", "command": bin + " provision --config " + dir + "/" + configName,
		"when": "PREINIT", "enabled": true, "timeout": 180, "comment": nasComment} // by default it gets 10 seconds
	title := i18n.T("Lo ejecuta al arrancar, antes que las VM y las apps", "Runs it at boot, before the VMs and the apps")
	check := func(e *plan.Exec) error {
		n := *m
		n.h, n.ctx = e.Host, e.Ctx
		if n.readNAS(); n.nas.err != nil {
			return n.nas.err
		}
		if s := n.nas.script; s == nil || !s.Enabled || s.Command != want["command"] {
			return i18n.Err("TrueNAS no ha guardado el script de arranque.", "TrueNAS did not save the init script.")
		}
		return nil
	}
	if s := m.nas.script; s != nil {
		if s.Enabled && s.Command == want["command"] {
			return
		}
		update := func(command string, on bool) host.Cmd {
			return onHost("midclt", "call", "initshutdownscript.update", strconv.Itoa(s.ID), jsonText(map[string]any{"command": command, "enabled": on}))
		}
		c.command(title, check, []host.Cmd{update(s.Command, s.Enabled)}, update(bin+" provision --config "+dir+"/"+configName, true))
		return
	}
	c.run(title, check, func() {
		c.undo = append(c.undo, func(e *plan.Exec) {
			n := *m
			n.h, n.ctx = e.Host, e.Ctx
			if n.readNAS(); n.nas.script != nil {
				repeat([]host.Cmd{nasDelete(n.nas.script.ID)})(e)
			}
		})
	}, onHost("midclt", "call", "initshutdownscript.create", jsonText(want)))
}

func nasDelete(id int) host.Cmd {
	return onHost("midclt", "call", "initshutdownscript.delete", strconv.Itoa(id))
}

// uninstall removes everything that install left.
func (c *change) uninstall(self Self) {
	m, s := c.m, c.m.svc
	files := []string{s.dir + "/" + configName, s.dir + "/" + sumName}
	// Installed natively, the program there may be this very one.
	if p, err := filepath.EvalSymlinks(self.Binary); m.info.Container || err != nil || p != s.bin {
		files = append(files, s.bin)
	}
	gone := i18n.T("Borra el programa y la copia de tu configuración", "Deletes the program and the copy of your configuration")
	switch m.info.Platform {
	case model.TrueNAS:
		sc := m.nas.script
		c.command(i18n.T("Quita el script de arranque de TrueNAS", "Removes TrueNAS's init script"), nil,
			[]host.Cmd{onHost("midclt", "call", "initshutdownscript.create", jsonText(map[string]any{"type": "COMMAND", "command": sc.Command, "when": "PREINIT", "enabled": sc.Enabled, "timeout": 180, "comment": nasComment}))},
			nasDelete(sc.ID))
	case model.Unraid:
		c.write(file{i18n.T("Quita las líneas de Cefiro del arranque de Unraid", "Removes Cefiro's lines from Unraid's start-up file"), unraidGo, withoutBlock(text(m.h, unraidGo))})
	default:
		if s.enabled {
			c.command(i18n.T("Desactiva el servicio", "Disables the service"), nil, []host.Cmd{onHost("systemctl", "enable", Unit)}, onHost("systemctl", "disable", Unit))
		}
		files = append([]string{unitPath}, files...)
	}
	c.remove(gone, append(files, s.dir)...)
	if s.dir == "/etc/cefiro-gpu-manager" {
		c.generate(i18n.T("Avisa a systemd", "Tells systemd"), onHost("systemctl", "daemon-reload"))
	}
}

// PlanService installs, updates or removes the boot service.
func PlanService(ctx context.Context, h host.Host, info model.HostInfo, install bool, self Self, store *config.Store) (*plan.Plan, error) {
	m := read(ctx, h, info, pci.Discover(h))
	p := &plan.Plan{Kind: "boot.service", Risk: plan.RiskCaution, After: plan.NoReboot}
	c := newChange(m, p)
	cfg := store.Get()
	if err := m.upToDate(store); err != nil {
		return nil, err
	}
	m.watch(p, self, store, "")
	if why := m.why(); !why.Empty() && (m.info.Problem != "" || m.info.Virtual != "" || m.nas.err != nil) {
		p.Title = i18n.T("Servicio de arranque", "Boot service")
		p.Block("unsupported", i18n.T("Aquí no se puede instalar", "It cannot be installed here"), why, i18n.Text{})
		return p, nil
	}
	split, tuned := []string{}, []string{}
	for _, g := range m.gpus {
		if k := cfg.Cards[g.BDF]; k != nil && k.Matches(g) {
			if k.Mode == model.ModeSRIOV {
				split = append(split, g.Model+" ("+g.BDF+")")
			}
			if k.Tuning.AtBoot() {
				tuned = append(tuned, g.Model+" ("+g.BDF+")")
			}
		}
	}
	list := func(l []string) i18n.Text {
		if len(l) == 0 {
			return i18n.T("Ninguna tarjeta", "No card")
		}
		return i18n.Same(strings.Join(l, ", "))
	}
	nothing := i18n.T("Nada: hay que hacerlo a mano tras cada arranque", "Nothing: it has to be done by hand after every boot")
	if !install {
		p.Title = i18n.T("Quitar el servicio de arranque", "Remove the boot service")
		p.Summary = i18n.T("El host deja de preparar las tarjetas al arrancar. Lo que está en marcha ahora no cambia.", "The host stops preparing the cards at boot. What is running now does not change.")
		p.Rollback = i18n.T("Vuelve a instalarlo desde aquí: tu configuración sigue guardada en la app.", "Install it again from here: your configuration is still saved in the app.")
		if !m.svc.installed {
			p.Notice(plan.Notice{Code: "nothing", Level: plan.Info, Title: i18n.T("El servicio no está instalado", "The service is not installed"), Body: i18n.T("No hay nada que quitar.", "There is nothing to remove.")})
			return p, nil
		}
		if len(split) > 0 {
			p.Changes = append(p.Changes, plan.Change{Label: i18n.T("Particiones al arrancar", "Partitions at boot"), Before: list(split), After: nothing, Effect: plan.Loss,
				Note: i18n.T("Las VM que usan una partición no arrancarán hasta que vuelvas a crearlas.", "VMs that use a partition will not start until you create them again.")})
			p.Notice(plan.Notice{Code: "no-split", Level: plan.Warn, Ack: true,
				Title: i18n.T("En el próximo arranque no habrá particiones", "There will be no partitions at the next boot"),
				Body:  i18n.F("Se crean de nuevo en cada arranque, y quien lo hace es este servicio: %s.", "They are created afresh at every boot, and this service is what does it: %s.", strings.Join(split, ", "))})
		}
		if len(tuned) > 0 {
			p.Changes = append(p.Changes, plan.Change{Label: i18n.T("Frecuencia, consumo y ventilador", "Clock, power and fan"), Before: list(tuned), After: i18n.T("Los de fábrica tras cada arranque", "Factory values after every boot"), Effect: plan.Loss})
		}
		for _, u := range m.idle {
			body, about := i18n.T("Puede que decidiera sobre la tarjeta antes que Cefiro.", "It may have decided about the card before Cefiro."), path.Ext(u.name) == ".service" // by its name
			for _, g := range m.gpus {
				switch makes, sure := m.does(u, g); {
				case !sure:
					continue
				case makes == model.ModeSRIOV:
					body = i18n.T("Es lo que repartía la tarjeta antes que Cefiro.", "It is what split the card before Cefiro.")
				default:
					body = i18n.T("Es lo que daba la tarjeta a una VM antes que Cefiro.", "It is what gave the card to a VM before Cefiro.")
				}
				about = true
			}
			if !about {
				continue
			}
			c.legacyNotice(plan.Notice{Level: plan.Info, Title: i18n.F("%s sigue desactivado", "%s is still disabled", u.name),
				Body: i18n.T(body.ES+" No lo vuelvo a activar por mi cuenta.", body.EN+" I do not enable it again on my own."),
				Fix:  i18n.T("Para volver a usarlo: "+u.on.ES, "To use it again: "+u.on.EN)}, u.name)
		}
		c.uninstall(self)
		return p, nil
	}
	p.Title = i18n.T("Instalar el servicio de arranque", "Install the boot service")
	if m.svc.installed {
		p.Title = i18n.T("Actualizar el servicio de arranque", "Update the boot service")
	}
	p.Summary = i18n.T("Deja en el host un programa que, en cada arranque y antes que las VM, vuelve a repartir y ajustar las tarjetas como las tienes guardadas. Funciona aunque Docker o esta app no lleguen a arrancar. No cambia nada ahora mismo.",
		"Leaves a program on the host that splits and tunes the cards again as you have them saved, at every boot and before the VMs. It works even if Docker or this app fail to start. It changes nothing right now.")
	p.Rollback = i18n.T("Quítalo desde la página Arranque. Para saltártelo una sola vez, añade cefiro-gpu-manager.off=1 a la línea del kernel en el menú de arranque.",
		"Remove it from the Boot page. To skip it just once, add cefiro-gpu-manager.off=1 to the kernel command line in the boot menu.")
	p.Changes = append(p.Changes,
		plan.Change{Label: i18n.T("Repartir al arrancar", "Split at boot"), Before: nothing, After: list(split), Effect: plan.Gain,
			Note: i18n.T("Solo las tarjetas en modo «Repartida para varias VM».", "Only the cards in \"Split for several VMs\" mode.")},
		plan.Change{Label: i18n.T("Frecuencia, consumo y ventilador al arrancar", "Clock, power and fan at boot"), Before: nothing, After: list(tuned), Effect: plan.Gain})
	for i, l := range [][]string{split, tuned} {
		if ch := &p.Changes[i]; m.svc.installed && m.svc.enabled {
			ch.Before, ch.Effect = ch.After, plan.Keep
		} else if len(l) == 0 {
			ch.Effect = plan.Neutral
		}
	}
	c.stopOthers()
	c.takenAway(cfg)
	c.unsplit(cfg)
	if err := c.install(self, cfg); err != nil {
		return nil, err
	}
	if p.Blocked() {
		p.Steps = nil
		return p, nil
	}
	if err := c.finish(); err != nil {
		return nil, err
	}
	c.nothingToDo()
	return p, nil
}

// stopOthers disables the services that split a card on their own, and says so.
func (c *change) stopOthers() {
	for _, g := range c.m.gpus {
		for _, k := range c.m.unitConflicts(g) {
			if k.unit == "" || k.makes != model.ModeSRIOV || slices.Contains(c.units, k.unit) {
				continue
			}
			c.units = append(c.units, k.unit)
			c.legacyNotice(plan.Notice{Level: plan.Warn, Ack: true,
				Title: i18n.F("%s dejará de ejecutarse al arrancar", "%s will no longer run at boot", k.unit),
				Body: i18n.F("Ya hay un servicio que reparte la tarjeta en cada arranque, y dos a la vez se estorban: el segundo encuentra la tarjeta repartida y falla. Solo se desactiva; %s y sus scripts se quedan donde están, y su reparto no se copia a Cefiro."+alsoStops.ES,
					"A service that splits the card at every boot already exists, and two of them get in each other's way: the second one finds the card already split and fails. It is only disabled; %s and its scripts stay where they are, and its settings are not copied to Cefiro."+alsoStops.EN, k.File),
				Fix: i18n.T("Para volver atrás: "+c.m.rival(k.unit).on.ES, "To go back: "+c.m.rival(k.unit).on.EN)}, k.unit)
		}
	}
}

// takenAway warns about the cards that would not be split because something else gives them
// to a VM. Only choosing the mode disables it.
func (c *change) takenAway(cfg *config.Config) {
	for _, g := range c.m.gpus {
		if k := cfg.Cards[g.BDF]; k == nil || !k.Matches(g) || k.Mode != model.ModeSRIOV {
			continue
		}
		for _, k := range c.m.unitConflicts(g) {
			if k.unit == "" || k.makes != model.ModeVFIO {
				continue
			}
			c.p.Notice(plan.Notice{Code: "taken-" + g.BDF, Level: plan.Warn, Ack: true,
				Title: i18n.F("%s seguirá quitándole la tarjeta a xe", "%s will still take the card away from xe", k.unit),
				Body:  i18n.F("Se la da a una VM en cada arranque, así que %s (%s) no quedará repartida.", "It gives it to a VM at every boot, so %s (%s) will not end up split.", g.Model, g.BDF),
				Fix:   i18n.T("Vuelve a elegir «Repartida para varias VM» en la página Arranque: ese plan lo desactiva.", "Choose \"Split for several VMs\" again on the Boot page: that plan disables it.")})
			break
		}
	}
}

// unsplit warns about the cards that would start whole although they are split
// now: the service only does what the mode of each card says.
func (c *change) unsplit(cfg *config.Config) {
	m := c.m
	var cards []string
	for _, g := range m.gpus {
		split := g.NumVFs > 0
		if k := cfg.Cards[g.BDF]; k != nil && k.Matches(g) {
			// Chosen on purpose. "Whole on the host" does not count when the card is
			// split now: that may well have come later.
			if k.Mode != "" && (k.Mode != model.ModeXe || g.NumVFs == 0) {
				continue
			}
			split = split || k.SRIOV != nil && len(k.SRIOV.VFs) > 0
		}
		// Some other setting may split it anyway. The services are being disabled here.
		if split && !slices.ContainsFunc(m.conflicts(g, ""), func(k conflict) bool { return k.makes == model.ModeSRIOV && k.unit == "" }) {
			cards = append(cards, g.Model+" ("+g.BDF+")")
		}
	}
	if len(cards) == 0 {
		return
	}
	who := strings.Join(cards, ", ")
	n := plan.Notice{Code: "mode-needed", Level: plan.Warn, Ack: true,
		Title: i18n.T("Con esto solo, al reiniciar no habrá particiones", "With this alone there will be no partitions after a restart"),
		Body: i18n.F("El servicio solo reparte las tarjetas en modo «Repartida para varias VM», y no lo has elegido para %s. Arrancará entera en el host, y las VM que usan una partición no se pondrán en marcha.",
			"The service only splits the cards in \"Split for several VMs\" mode, and you have not chosen it for %s. It will start whole on the host, and the VMs that use a partition will not start.", who),
		Fix: i18n.T("Elige «Repartida para varias VM» en la página Arranque en lugar de instalar solo el servicio: ese plan también lo instala, y usa el reparto que tengas guardado o, si no hay ninguno, el de ahora.",
			"Choose \"Split for several VMs\" on the Boot page instead of installing only the service: that plan installs it too, and uses the split you have saved or, if there is none, the current one.")}
	if !m.why().Empty() {
		n.Fix = i18n.T("En este sistema Cefiro no puede cambiar el modo de arranque. Después de cada reinicio, vuelve a aplicar el reparto en la página Particiones.",
			"On this system Cefiro cannot change the boot mode. After every restart, apply the split again on the Partitions page.")
	}
	c.p.Notice(n)
}

// nothingToDo says so when everything was already in place.
func (c *change) nothingToDo() {
	if len(c.p.Steps) == 0 && !c.p.Blocked() {
		c.p.Notice(plan.Notice{Code: "nothing", Level: plan.Info, Title: i18n.T("Ya está así", "It is already like this"),
			Body: i18n.T("Todo está en su sitio: aplicar el plan no cambia nada en el host.", "Everything is in place: applying the plan changes nothing on the host.")})
		c.p.Risk = plan.RiskSafe
	}
}

// upToDate refuses to plan on a store that has not followed the copy of the host:
// the plan would put back what was decided from another data directory.
func (m *machine) upToDate(store *config.Store) error {
	if m.svc.cfg == nil || store.Follows(m.svc.cfg) {
		return nil
	}
	return i18n.Err("La configuración del servicio de arranque acaba de cambiar o todavía no se ha podido leer. Espera un momento y vuelve a intentarlo.",
		"The configuration of the boot service has just changed or could not be read yet. Wait a moment and try again.")
}

// watch records what a plan depends on: the boot settings, the driver
// of the card and what the person has saved about each one.
func (m *machine) watch(p *plan.Plan, self Self, store *config.Store, bdf string) {
	digest := func(n *machine) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%s|%v|%s|%v|%s", n.line, n.held, jsonText(n.nas), n.svc.installed, sumOf(self.Binary))
		var decided []*config.Config
		if store != nil {
			// The host's copy too: another Cefiro may have written it since.
			decided = append(decided, store.Get(), n.svc.cfg)
		}
		for _, g := range n.gpus {
			if bdf == "" || bdf == g.BDF {
				fmt.Fprintf(&b, "|%s %s %d", ids(g), g.Driver, g.NumVFs)
			}
			for _, c := range n.conflicts(g, "") {
				b.WriteString("|" + c.File + c.Line)
			}
			for _, c := range decided {
				if c != nil {
					k := c.Card(g)
					b.WriteString(jsonText([]any{k.Mode, k.SRIOV, k.Tuning}))
				}
			}
		}
		for _, f := range n.grubFiles() {
			b.WriteString(f.text)
		}
		return sum([]byte(b.String()))
	}
	p.Expect(digest(m))
	p.Fingerprint = func() string { return digest(read(context.WithoutCancel(m.ctx), m.h, m.info, pci.Discover(m.h))) }
}

func sumOf(p string) string {
	if p == "" {
		return ""
	}
	b, _ := os.ReadFile(p)
	return sum(b)
}

// PlanCleanup removes the reservations of cards that are no longer where they
// were (BootState.Stale). It needs no card: the one they were for may be gone.
func PlanCleanup(ctx context.Context, h host.Host, info model.HostInfo, self Self, store *config.Store) (*plan.Plan, error) {
	m := read(ctx, h, info, pci.Discover(h))
	left := m.leftBehind()
	if len(left) == 0 {
		return nil, i18n.Err("No hay reservas antiguas que quitar.", "There are no old reservations to remove.")
	}
	p := &plan.Plan{Kind: "boot.cleanup", Risk: plan.RiskCaution, After: plan.NoReboot,
		Title: i18n.T("Quitar las reservas antiguas", "Remove the old reservations"),
		Summary: i18n.T("Una reserva va por la dirección de la tarjeta, y en estas ya no está. El plan las quita y rehace la imagen de arranque. Las tarjetas que tienes puestas siguen igual, ahora y al reiniciar.",
			"A reservation goes by the address of the card, and the card is no longer at these. The plan removes them and rebuilds the boot image. The cards you have in stay the same, now and after a restart."),
		Rollback: i18n.T("Si vuelves a poner una tarjeta ahí, elige su modo en la página Arranque.", "If you put a card there again, choose its mode on the Boot page."),
	}
	m.watch(p, self, store, "")
	if why := m.why(); !why.Empty() {
		p.Block("unsupported", i18n.T("Aquí no se pueden quitar", "They cannot be removed here"), why, i18n.Text{})
		return p, nil
	}
	for _, s := range left {
		p.Changes = append(p.Changes, plan.Change{Label: i18n.Same(s.BDF + " (" + s.IDs + ")"), Before: modeText(s.Mode), After: i18n.T("Sin reserva", "No reservation"), Effect: plan.Neutral})
	}
	c := newChange(m, p)
	c.reportLeft()
	c.held = slices.DeleteFunc(slices.Clone(m.held), m.stale)
	c.bystanders(&model.GPU{}) // without a reservation, nobody may load vfio-pci early
	c.keep()
	if err := c.finish(); err != nil {
		return nil, err
	}
	return p, nil
}
