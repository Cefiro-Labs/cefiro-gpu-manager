package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/guests"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/sriov"
)

// PlanFlash writes the given images (by SHA-256, at most one per component).
func (m *Manager) PlanFlash(ctx context.Context, g *model.GPU, images []string) (*plan.Plan, error) {
	items := map[model.Component]*item{}
	for _, sha := range images {
		it := m.item(sha)
		if it == nil {
			return nil, i18n.Err("Una de las imágenes ya no está en la biblioteca.", "One of the images is no longer in the library.")
		}
		if o := items[it.img.Component]; o != nil && o != it {
			return nil, i18n.Err("Has elegido dos imágenes para la misma parte (%[1]s). Deja solo una.", "You chose two images for the same part (%[1]s). Leave only one.", title(it.img.Component))
		}
		items[it.img.Component] = it
	}
	if len(items) == 0 {
		return nil, i18n.Err("No has elegido ninguna imagen.", "You did not choose any image.")
	}

	st, c := m.inspect(ctx, g, true)
	now := pci.Read(m.h, g.BDF)
	data, code := items[model.FWData], items[model.FWCode]
	p := &plan.Plan{Kind: "firmware.flash", GPU: g.BDF, Risk: plan.RiskCritical, After: plan.Reboot}
	var names []string
	for _, k := range order {
		if it := items[k]; it != nil {
			names = append(names, title(k)+" "+it.img.Version)
		}
	}
	p.Title = i18n.F("Actualizar el firmware de la %[1]s", "Update the firmware of the %[1]s", g.Model)
	p.Summary = i18n.F("Se va a escribir %[1]s en la tarjeta %[2]s. Tarda unos minutos y no se puede interrumpir.", "%[1]s will be written to the card at %[2]s. It takes a few minutes and cannot be interrupted.", strings.Join(names, ", "), g.BDF)

	if !st.Available {
		p.Block("unavailable", i18n.T("Ahora no se puede escribir en esta tarjeta", "This card cannot be written now"), st.Reason, i18n.Text{})
	} else if s := meiState(m.h, now.MEI); s != "ENABLED" {
		p.Block("mei", i18n.T("El canal de firmware de la tarjeta no está listo", "The card's firmware channel is not ready"),
			i18n.F("El kernel dice que %[1]s está en estado «%[2]s» y tiene que estar en «ENABLED».", "The kernel says that %[1]s is in state \"%[2]s\" and it must be \"ENABLED\".", now.MEI, s),
			i18n.T("Espera un minuto y vuelve a intentarlo. Si sigue igual, reinicia el equipo.", "Wait a minute and try again. If nothing changes, restart the machine."))
	}
	var was split
	if now.NumVFs > 0 {
		was = m.split(now, c.saved)
	}
	room := -1 // VFs the card will offer; -1: the ones it does
	if data != nil {
		room = data.info.VFs
	}
	m.inUse(p, now, was, room)

	for _, k := range order {
		it := items[k]
		if it == nil {
			continue
		}
		o := c.judge(it)
		p.Changes = append(p.Changes, o.changes...)
		p.Notices = append(p.Notices, o.notices...)
		p.Notices = append(p.Notices, o.losses...)
		if err := m.intact(it); err != nil {
			t := i18n.FromError(err)
			p.Block("damaged-image", i18n.F("La copia de %[1]s está dañada", "The copy of %[1]s is damaged", it.img.File), t,
				i18n.T("Bórrala de la biblioteca y vuelve a descargarla.", "Delete it from the library and download it again."))
		}
	}
	p.Changes, p.Notices = tidy(p.Changes), once(p.Notices)
	if data == nil {
		// Not when another one waits for the restart and takes them away: the server tells it.
		if _, fewer := Shrinks(g, st); !fewer {
			p.Notice(plan.Notice{Code: "fwdata-kept", Level: plan.Info,
				Title: i18n.T("La FWDATA se queda como está", "FWDATA stays as it is"),
				Body:  i18n.T("Es la parte que decide cuántas particiones hay. No se escribe, así que no se pierde ninguna.", "It is the part that decides how many partitions there are. It is not written, so none are lost.")})
		}
	} else {
		// The other parts say that the VFs stay, which is true of them but not of this plan.
		p.Changes = slices.DeleteFunc(p.Changes, func(r plan.Change) bool { return r == c.untouched() })
		m.guardData(p, st, c, data, code != nil)
	}
	p.Notice(plan.Notice{Code: "flash-risk", Level: plan.Danger, Ack: true,
		Title: i18n.T("No apagues ni reinicies mientras escribe", "Do not turn off or restart while it writes"),
		Body: i18n.T("Es la única operación de Cefiro que puede dejar la tarjeta sin arrancar. No hemos encontrado a nadie a quien le haya pasado con igsc, y la tarjeta tiene un modo de rescate en el que aún acepta firmware, pero un corte de luz a mitad es un riesgo real.",
			"It is the only thing Cefiro does that can leave the card unable to start. We have found nobody it happened to with igsc, and the card has a rescue mode in which it still takes firmware, but a power cut halfway is a real risk."),
		Fix: i18n.T("Si tienes SAI, mejor. Detén antes las VM importantes.", "A UPS helps. Stop important VMs first.")})
	if !st.HasBackup && len(m.regions(g.BDF)) > 0 {
		p.Notice(plan.Notice{Code: "no-backup", Level: plan.Warn,
			Title: i18n.T("No tienes copia de la memoria de la tarjeta", "You have no copy of the card's memory"),
			Body:  i18n.T("Tarda unos segundos y no cambia nada. Cefiro no puede restaurarla, pero es lo que pediría quien tuviera que repararla.", "It takes a few seconds and changes nothing. Cefiro cannot restore it, but it is what anyone repairing the card would ask for."),
			Fix:   i18n.T("Hazla desde esta misma página antes de seguir.", "Make one from this same page before going on.")})
	}

	job := &flashJob{m: m, g: g, from: c.r.parts, power: now.PowerControl, fwupd: st.Fwupd.Installed && host.HasCommand(m.h, "systemctl"), busy: fwupdHas(m.h, pci.Discover(m.h)) != "" || fwupdInhibiting(m.h)}
	p.Add(job.prepare())   // first: it may have to give up, and then nothing has been touched
	noVFs, newData := 0, 0 // the steps that remove the VFs and write the FWDATA
	if now.NumVFs > 0 {
		p.Add(job.removeVFs(now, was))
		noVFs = len(p.Steps)
	}
	for _, k := range order {
		if it := items[k]; it != nil {
			from, _ := c.r.parts[k] // without it the plan is blocked
			p.Add(job.write(it, from, now.MEI))
		}
	}
	if data != nil {
		newData = len(p.Steps) // it goes last
	}
	p.Finally = job.finish
	p.OnFailure = func(e *plan.Exec) {
		e.Warn("stopped at the first failure: the parts that follow were not written")
	}
	if code != nil {
		p.After = plan.ColdBoot
	}
	stays := st.Rare
	if data != nil {
		stays = rare(g, data.info.VFs)
	}
	p.AfterDo = after(st.Fwupd, code != nil, newData, room, stays)
	if noVFs > 0 {
		p.AfterDo = append(p.AfterDo, was.again(noVFs, room))
	}
	p.Rollback = i18n.T(
		"El FW code y las OPROM no tienen vuelta atrás: Intel solo deja instalar versiones más nuevas. No hace falta para nada más, porque no quitan funciones.",
		"FW code and the OPROMs have no way back: Intel only lets newer versions in. Nothing else needs it, because they remove no features.")
	if data != nil {
		p.Rollback = i18n.T(
			"La FWDATA se puede cambiar otra vez por la que tenías con este mismo procedimiento, siempre que tengas su imagen en la biblioteca, lleve otro número de versión y su número antirretroceso no sea menor.",
			"FWDATA can be changed back to the one you had with this same procedure, as long as its image is in the library, it has a different version number and its anti-rollback number is not lower.")
	}
	p.Fingerprint = func() string { return m.fingerprint(g, images) }
	p.Expect(p.Fingerprint())
	return p, nil
}

// tidy leaves one row saying that the VFs do not change.
func tidy(rows []plan.Change) []plan.Change {
	var out []plan.Change
	for _, r := range rows {
		if !slices.ContainsFunc(out, func(o plan.Change) bool { return o.Label == r.Label && o.Before == r.Before && o.After == r.After }) {
			out = append(out, r)
		}
	}
	return out
}

// once merges notices with the same code, which is what an acknowledgement names.
func once(ns []plan.Notice) []plan.Notice {
	var out []plan.Notice
	for _, n := range ns {
		i := slices.IndexFunc(out, func(o plan.Notice) bool { return o.Code == n.Code })
		if i < 0 {
			out = append(out, n)
		} else if n.Body != out[i].Body {
			out[i].Body = join([]i18n.Text{out[i].Body, n.Body})
		}
	}
	return out
}

// guardData adds what only an FWDATA change needs.
func (m *Manager) guardData(p *plan.Plan, st *model.FirmwareState, c *current, it *item, withCode bool) {
	p.Phrase = fmt.Sprintf("FWDATA %s %d VF", it.img.Version, it.info.VFs) // two may share the version
	if st.Protected {
		p.Block("fwdata-locked", i18n.T("La FWDATA está protegida", "FWDATA is protected"),
			i18n.T("Cefiro la protege por defecto, porque cambiarla puede quitarte particiones y cambiar los límites con los que trabaja la tarjeta.", "Cefiro protects it by default, because changing it can take away partitions and change the limits the card works with."),
			i18n.T("Si de verdad quieres cambiarla, quita la protección en la página Firmware y vuelve a generar el plan.", "If you really want to change it, remove the protection on the Firmware page and create the plan again."))
	}
	if withCode {
		p.Notice(plan.Notice{Code: "two-goes", Level: plan.Info,
			Title: i18n.T("Quizá prefieras hacerlo en dos veces", "You may prefer to do it in two goes"),
			Body:  i18n.T("La receta más contada escribe el FW code, corta la corriente y después escribe la FWDATA. No sabemos de nadie a quien le haya fallado hacerlo seguido, pero tampoco de quien lo haya confirmado.", "The best known recipe writes the FW code, cuts the power and then writes FWDATA. We know of nobody for whom doing it in a row failed, but of nobody who confirmed it either.")})
	}
	if old := c.profile; old != nil && old.SHA256 != "" && m.item(old.SHA256) == nil {
		n := plan.Notice{Code: "no-way-back", Level: plan.Warn,
			Title: i18n.F("No tienes guardada la FWDATA que llevas ahora (%[1]s)", "You have not kept the FWDATA you have now (%[1]s)", old.Version),
			Body:  i18n.T("Para volver a ella la necesitarías, y algún día Intel puede retirarla.", "You would need it to go back, and some day Intel may take it down."),
			Fix:   i18n.T("No sabemos dónde se puede descargar.", "We do not know where it can be downloaded.")}
		if s := m.origin(old.SHA256); s != "" {
			n.Fix = i18n.F("Está en %[1]s: descárgalo antes desde esta página.", "It is in %[1]s: download it first from this page.", s)
		}
		if old.Golden {
			n.Level = plan.Danger
		}
		p.Notice(n)
	}
}

// origin names the lightest source of a published image.
func (m *Manager) origin(sha string) string {
	e := m.lookup(sha)
	if e == nil {
		return ""
	}
	s := m.lightest(func(s *source) bool { return s.has(e) })
	if s == nil {
		return ""
	}
	return s.Name
}

// intact checks that the copy on disk is still the image it was.
func (m *Manager) intact(it *item) error {
	data, err := os.ReadFile(m.imagePath(it.img.SHA256))
	if err != nil {
		return i18n.Err("No se puede leer el archivo.", "The file cannot be read.")
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != it.img.SHA256 {
		return i18n.Err("Su contenido ha cambiado en el disco desde que se guardó.", "Its contents have changed on disk since it was saved.")
	}
	return nil
}

func meiState(h host.Host, mei string) string {
	s, _ := host.ReadString(h, "/sys/class/mei/"+strings.TrimPrefix(mei, "/dev/")+"/dev_state")
	return s
}

// holders are those who have the card or its VFs open now.
func holders(h host.Host, g *model.GPU) (card, vfs []model.User) {
	card, vfs, _ = checkedHolders(h, g)
	return card, vfs
}

func checkedHolders(h host.Host, g *model.GPU) (card, vfs []model.User, err error) {
	if g == nil {
		return nil, nil, plan.ErrStale
	}
	all := []string{g.BDF}
	for _, v := range g.VFs {
		all = append(all, v.BDF)
	}
	open, err := guests.CheckedOpen(h, all...)
	for i, b := range all {
		for _, u := range open[b] {
			if i == 0 {
				card = append(card, u)
			} else if !slices.ContainsFunc(vfs, func(o model.User) bool { return o.Kind == u.Kind && o.ID == u.ID }) {
				vfs = append(vfs, u)
			}
		}
	}
	return card, vfs, err
}

// others leaves fwupd out: a plan does not mind it, because it is waited for and
// stopped before writing.
func others(us []model.User) []model.User {
	return slices.DeleteFunc(slices.Clone(us), isFwupd)
}

// split is how the VFs that are on the card now were shared out, to go back to it.
type split struct {
	cfg    *model.SRIOVConfig // nil when nobody saved it and it cannot be read whole
	found  bool               // it is not saved: people arrive with one made by a script
	uneven bool               // its turns differ between the units of the card
	lost   i18n.Text          // it is another one that is saved, cfg, and nobody remembers this
}

// split finds out the one of a card just read. What the person saved is never replaced.
func (m *Manager) split(g *model.GPU, saved *config.Card) split {
	sriov.Fill(m.h, g, nil)
	now, s := sriov.Current(g), saved.SRIOV
	switch {
	case s == nil || len(s.VFs) == 0:
		return split{cfg: now, found: now != nil, uneven: g.SRIOV.TurnsDiffer}
	case now != nil && !sriov.Same(*now, *s):
		return split{cfg: s, lost: sriov.SplitText(*now)}
	case now == nil && len(g.VFs) != len(s.VFs):
		n := i18n.Partitions(len(g.VFs))
		return split{cfg: s, lost: i18n.T(n.ES+", y Cefiro no puede leer cuánta VRAM tiene cada una.", n.EN+", and Cefiro cannot read how much VRAM each one has.")}
	}
	return split{cfg: s}
}

// fits tells whether a card with room for so many VFs takes it.
func (s split) fits(room int) bool { return s.cfg == nil || room < 0 || len(s.cfg.VFs) <= room }

// mine names the split that will be on the Partitions page.
func (s split) mine() i18n.Text {
	if s.lost.Empty() {
		return i18n.T("Tu reparto", "Your split")
	}
	return i18n.T("Tu reparto guardado", "Your saved split")
}

// notices tell, before, what happens to the VFs and to their split.
func (s split) notices(n, room int) []plan.Notice {
	active, used := i18n.F("Se quitan las %[1]d particiones activas", "The %[1]d active partitions are removed", n), i18n.Text{}
	if n == 1 {
		active = i18n.T("Se quita la partición activa", "The active partition is removed")
	}
	if s.cfg != nil {
		used = i18n.Partitions(len(s.cfg.VFs))
	}
	gone := plan.Notice{Code: "vfs-removed", Level: plan.Warn, Ack: true,
		Title: active,
		Body:  i18n.T("Nadie las está usando, así que no se interrumpe nada, pero no vuelven solas al terminar.", "Nobody is using them, so nothing is interrupted, but they do not come back by themselves at the end."),
		Fix:   i18n.T("Si en la página Arranque esta tarjeta está en «Repartida para varias VM», Cefiro las crea otra vez al reiniciar. Si no, aplica de nuevo el reparto en la página Particiones.", "If this card is set to \"Split for several VMs\" on the Boot page, Cefiro creates them again at the next restart. Otherwise apply the split again on the Partitions page.")}
	switch {
	case s.cfg == nil:
		gone.Fix = i18n.T("Cefiro no puede leer cuánta VRAM tiene cada una, así que no va a recordar este reparto. Apúntalo antes de seguir: después tendrás que volver a hacerlo en la página Particiones.", "Cefiro cannot read how much VRAM each one has, so it will not remember this split. Write it down before going on: afterwards you will have to make it again on the Partitions page.")
	case !s.fits(room):
		gone.Fix = i18n.F(s.mine().ES+" usa "+used.ES+" y con la FWDATA nueva la tarjeta solo ofrecerá %[1]d, así que no cabe. Después tendrás que hacer otro en la página Particiones.", s.mine().EN+" uses "+used.EN+" and with the new FWDATA the card will only offer %[1]d, so it does not fit. Afterwards you will have to make another one on the Partitions page.", room)
	case !s.lost.Empty():
		gone.Fix = i18n.T("Si en la página Arranque esta tarjeta está en «Repartida para varias VM», Cefiro crea al reiniciar las del reparto guardado, no las de ahora. Si no, la página Particiones te ofrecerá el guardado.", "If this card is set to \"Split for several VMs\" on the Boot page, Cefiro creates the ones of the saved split at the next restart, not the present ones. Otherwise the Partitions page will offer you the saved one.")
	}
	if !s.lost.Empty() {
		other := sriov.SplitText(*s.cfg)
		return []plan.Notice{gone, {Code: "other-split", Level: plan.Warn,
			Title: i18n.T("El reparto de ahora no es el que tienes guardado, y no se va a recordar", "The present split is not the one you saved, and it will not be remembered"),
			Body: i18n.T("El de ahora:\n\n"+s.lost.ES+"\n\nEl guardado, que es el que ofrecerá después la página Particiones:\n\n"+other.ES,
				"The present one:\n\n"+s.lost.EN+"\n\nThe saved one, which is what the Partitions page will offer afterwards:\n\n"+other.EN),
			Fix: i18n.T("Apunta el de ahora. O guárdalo antes de seguir, en lugar del otro, con el botón del final de la página Particiones, sin cambiar nada.", "Write the present one down. Or save it before going on, in place of the other, with the button at the end of the Partitions page, without changing anything.")}}
	}
	if !s.found {
		return []plan.Notice{gone}
	}
	kept := plan.Notice{Code: "adopted", Level: plan.Info,
		Title: i18n.T("Se guarda el reparto que tienes ahora: "+used.ES, "The split you have now is saved: "+used.EN),
		Body:  i18n.T("Con la misma VRAM y los mismos turnos. Seguirá en la página Particiones cuando ya no estén las particiones. El modo de arranque de la tarjeta no cambia.", "With the same VRAM and the same turns. It will still be on the Partitions page when the partitions are gone. The card's boot mode does not change.")}
	if s.uneven {
		turns := sriov.TurnsText(*s.cfg)
		kept.Level = plan.Warn
		kept.Body = i18n.T(
			"Con la misma VRAM. Los turnos no eran iguales en las dos unidades de la tarjeta, la de gráficos y la de vídeo, o no se podían leer. Se guardan estos para las dos:\n\n"+turns.ES,
			"With the same VRAM. The turns were not the same in both units of the card, graphics and video, or they could not be read. These are saved for both:\n\n"+turns.EN)
		kept.Fix = i18n.T("Si no son los que quieres, cámbialos en la página Particiones.", "If they are not the ones you want, change them on the Partitions page.")
	}
	return []plan.Notice{gone, kept}
}

// again is what is left to do about the VFs once the given step has removed them. It
// also has to be true when the job fails afterwards and the FWDATA stays as it was.
func (s split) again(step, room int) plan.Notice {
	how := i18n.T("Aplica el reparto en la página Particiones antes de encenderlas. Si en la página Arranque esta tarjeta está en «Repartida para varias VM», también se crean solas cada vez que arranca el equipo.", "Apply the split on the Partitions page before starting those VMs. If this card is set to \"Split for several VMs\" on the Boot page, they are also created by themselves each time the machine starts.")
	switch {
	case s.cfg == nil:
		how = i18n.T("Vuelve a hacer el reparto en la página Particiones antes de encenderlas: Cefiro no pudo leer el que había.", "Make the split again on the Partitions page before starting those VMs: Cefiro could not read the one there was.")
	case !s.fits(room):
		used := i18n.Partitions(len(s.cfg.VFs))
		how = i18n.F("Aplica el reparto en la página Particiones antes de encenderlas. Si la FWDATA nueva ya está escrita, tienes que hacer otro: el tuyo usa "+used.ES+" y con ella la tarjeta solo ofrece %[1]d.", "Apply the split on the Partitions page before starting those VMs. If the new FWDATA is already written, you have to make another one: yours uses "+used.EN+" and with it the card only offers %[1]d.", room)
	}
	if !s.lost.Empty() {
		n := i18n.Partitions(len(s.cfg.VFs))
		how = i18n.T("La página Particiones te ofrece el reparto guardado, de "+n.ES+", y no el que había. "+how.ES, "The Partitions page offers you the saved split, of "+n.EN+", and not the one there was. "+how.EN)
	}
	return plan.Notice{Code: "vfs-again", Level: plan.Info, Step: step,
		Title: i18n.T("Vuelve a crear las particiones", "Create the partitions again"),
		Body:  i18n.T("Se quitaron para escribir el firmware, y sin ellas no arrancan las VM que las usan. "+how.ES, "They were removed to write the firmware, and the VMs that use them do not start without them. "+how.EN)}
}

// inUse blocks the plan while somebody uses the card, and warns that its VFs
// will go otherwise. fwupd does not block it: the job waits for it.
func (m *Manager) inUse(p *plan.Plan, now *model.GPU, was split, room int) {
	card, vfs := holders(m.h, now)
	if slices.ContainsFunc(card, isFwupd) {
		p.Notice(plan.Notice{Code: "fwupd-busy", Level: plan.Warn,
			Title: i18n.T("fwupd está usando la tarjeta", "fwupd is using the card"),
			Body:  i18n.T("Es el actualizador de firmware de Linux y puede estar actualizándola ahora mismo. Cefiro espera a que la suelte. Si tarda demasiado, o si ha cambiado alguna versión, se detiene sin escribir nada ni quitar las particiones, y tendrás que volver a generar el plan.", "It is Linux's firmware updater and may be updating it right now. Cefiro waits for it to let go of the card. If it takes too long, or if it changed some version, Cefiro stops without writing anything or removing the partitions, and you will have to create the plan again."),
			Fix:   i18n.T("Si has ejecutado «fwupdmgr update», espera a que termine y vuelve a generar el plan.", "If you ran \"fwupdmgr update\", wait for it to finish and create the plan again.")})
	} else if fwupdInhibiting(m.h) {
		p.Notice(plan.Notice{Code: "fwupd-busy", Level: plan.Warn,
			Title: i18n.T("fwupd tiene una actualización en marcha", "fwupd has an update in progress"),
			Body:  i18n.T("Es el actualizador de firmware de Linux y mantiene un bloqueo de apagado activo. Cefiro espera a que termine antes de detenerlo. Si tarda demasiado, o si ha cambiado alguna versión, se detiene sin escribir nada ni quitar las particiones, y tendrás que volver a generar el plan.", "It is Linux's firmware updater and holds a shutdown inhibitor. Cefiro waits for it to finish before stopping it. If it takes too long, or if it changed some version, Cefiro stops without writing anything or removing the partitions, and you will have to create the plan again."),
			Fix:   i18n.T("Si has ejecutado «fwupdmgr update», espera a que termine y vuelve a generar el plan.", "If you ran \"fwupdmgr update\", wait for it to finish and create the plan again.")})
	}
	if card = others(card); len(card) > 0 {
		who := model.Names(card)
		p.Block("card-in-use", i18n.T("Alguien está usando la tarjeta", "Someone is using the card"),
			i18n.T("La tiene abierta "+who.ES+". Al escribir el firmware la tarjeta se reinicia por dentro y se quedaría colgado.", "It is held by "+who.EN+". Writing the firmware restarts part of the card and would leave it hanging."),
			i18n.T("Páralo y vuelve a generar el plan.", "Stop it and create the plan again."))
	}
	if len(vfs) > 0 {
		who := model.Names(vfs)
		p.Block("vfs-in-use", i18n.T("Hay particiones en uso", "There are partitions in use"),
			i18n.T("Las usa "+who.ES+". Antes de escribir hay que quitar las particiones, y quitar una que está en uso bloquea el kernel hasta que la suelten.", "They are used by "+who.EN+". The partitions must be removed before writing, and removing one in use blocks the kernel until it is let go."),
			i18n.T("Apaga esas VM o contenedores y vuelve a generar el plan.", "Shut those VMs or containers down and create the plan again."))
	} else if now.NumVFs > 0 {
		p.Notices = append(p.Notices, was.notices(now.NumVFs, room)...)
	}
}

// after tells what is left to do. data is the step that writes the FWDATA, or 0, vfs how
// many it brings, and rare that the card is left with one that the public updates would
// replace.
func after(fwupd model.FwupdState, code bool, data, vfs int, rare bool) []plan.Notice {
	var out []plan.Notice
	if code {
		out = append(out, plan.Notice{Code: "cold-boot", Level: plan.Warn,
			Title: i18n.T("Apaga y corta la corriente 30 segundos", "Shut down and cut the power for 30 seconds"),
			Body:  i18n.T("Reiniciar no basta: la placa sigue dando un hilo de corriente a la tarjeta y esta sigue con el FW code antiguo.", "Restarting is not enough: the motherboard keeps feeding the card a trickle of power and it goes on with the old FW code."),
			Fix:   i18n.T("Apaga el equipo, desenchúfalo o baja el interruptor de la fuente, espera 30 segundos y enciéndelo. El ventilador puede ir a tope el primer minuto.", "Shut the machine down, unplug it or flip the switch on the power supply, wait 30 seconds and turn it on. The fan may run at full speed for the first minute.")})
	} else {
		out = append(out, plan.Notice{Code: "reboot", Level: plan.Warn,
			Title: i18n.T("Reinicia el equipo", "Restart the machine"),
			Body:  i18n.T("Lo nuevo está escrito, pero la tarjeta sigue con lo anterior hasta que arranque de nuevo.", "The new firmware is written, but the card goes on with the previous one until it starts again."),
			Fix:   i18n.T("Un reinicio normal vale.", "A normal restart is enough.")})
	}
	if data > 0 {
		n := i18n.Partitions(vfs)
		out = append(out, plan.Notice{Code: "check-vfs", Level: plan.Info, Step: data,
			Title: i18n.T("Comprueba las particiones al volver", "Check the partitions when it is back"),
			Body:  i18n.T("La página Firmware debe mostrar "+n.ES+". La protección de la FWDATA ya se ha vuelto a activar sola.", "The Firmware page should show "+n.EN+". FWDATA protection is already on again by itself.")})
	}
	if rare && fwupd.Installed && !fwupd.Blocked {
		out = append(out, plan.Notice{Code: "fwupd", Level: plan.Warn,
			Title: i18n.T("fwupd puede cambiar la FWDATA por su cuenta", "fwupd may change FWDATA on its own"),
			Body:  i18n.T("Un «fwupdmgr update» pondría la FWDATA pública de Intel, que en una B50 deja 2 particiones.", "A \"fwupdmgr update\" would install Intel's public FWDATA, which leaves a B50 with 2 partitions."),
			Fix:   i18n.T("Bloquéalo desde la página Firmware. El resto de sus actualizaciones sigue funcionando.", "Block it from the Firmware page. The rest of its updates keep working.")})
	}
	return out
}

// fingerprint covers what the plan took for granted. It asks igsc nothing: each
// write compares the installed version once more right before.
func (m *Manager) fingerprint(g *model.GPU, images []string) string {
	now, c := pci.Read(m.h, g.BDF), m.store.Card(g)
	card, vfs := holders(m.h, now)
	s := []string{now.Driver, now.MEI, identity(now), fmt.Sprint(now.NumVFs, now.HWTotalVFs, len(others(card)), len(vfs), c.UnlockFWData, len(c.Written), c.SRIOV != nil), c.FWDataSHA, m.bootID()}
	if now.NumVFs > 0 {
		s = append(s, m.split(now, c).lost.EN)
	}
	for _, sha := range images {
		s = append(s, strconv.FormatBool(m.item(sha) != nil))
	}
	if last := m.session(g.BDF).last.Load(); last != nil {
		for _, p := range last.list() {
			s = append(s, p.Version)
		}
	}
	return strings.Join(s, "|")
}

// flashJob is what the steps of a plan share while they run.
type flashJob struct {
	m       *Manager
	g       *model.GPU
	from    map[model.Component]version // what the card had when the plan was made
	power   string                      // power/control before
	fwupd   bool                        // it is there and has to be kept away
	busy    bool                        // and it had some card open when the plan was made
	masked  bool
	active  bool // fwupd was running when it was stopped
	touched bool // power/control was changed
}

func (j *flashJob) removeVFs(now *model.GPU, was split) plan.Step {
	attr := pci.Dev(j.g.BDF, "sriov_numvfs")
	n := i18n.Partitions(now.NumVFs)
	s := plan.AttrStep(i18n.T("Quitar "+n.ES, "Remove "+n.EN), attr, "0")
	if was.found {
		s.Title = i18n.T("Guardar el reparto y quitar "+n.ES, "Save the split and remove "+n.EN)
	}
	write := s.Run
	s.Run = func(e *plan.Exec) error {
		card, vfs, err := checkedHolders(e.Host, pci.Read(e.Host, j.g.BDF))
		if err != nil {
			return err
		}
		if len(card) > 0 {
			return i18n.Err("La tarjeta está en uso. No se han quitado las particiones.", "The card is in use. The partitions have not been removed.")
		}
		if len(vfs) > 0 {
			who := model.Names(vfs)
			return &i18n.Error{Text: i18n.T("No se quitan las particiones: ahora las usa "+who.ES+".", "The partitions were not removed: they are now used by "+who.EN+".")}
		}
		if was.found {
			if err := j.remember(e, was); err != nil {
				return i18n.Because("No se puede guardar el reparto en los datos de Cefiro, así que no se han quitado las particiones", "The split cannot be saved in Cefiro's data, so the partitions were not removed", err)
			}
		}
		if err := write(e); err != nil {
			return err
		}
		if host.ReadIntOr(e.Host, attr, -1) != 0 {
			return i18n.Err("No se ha podido confirmar que se quitaran las particiones.", "Could not confirm that the partitions were removed.")
		}
		if n := pci.Read(e.Host, j.g.BDF).NumVFs; n != 0 {
			return i18n.Err("El kernel ha aceptado quitar las particiones, pero siguen ahí: %[1]d.", "The kernel accepted removing the partitions, but they are still there: %[1]d.", n)
		}
		return nil
	}
	return s
}

// remember saves the split as it is right before the VFs go, unless the person has saved
// one since the plan was made. The boot mode of the card is not touched.
func (j *flashJob) remember(e *plan.Exec, was split) error {
	if now := j.m.split(pci.Read(e.Host, j.g.BDF), j.m.store.Card(j.g)); now.cfg != nil {
		was = now
	}
	if !was.found {
		return nil
	}
	e.Log("saving the split of the %d VFs", len(was.cfg.VFs))
	return j.m.store.UpdateCard(j.g, func(c *config.Card) { c.SRIOV = sriov.Noted(*was.cfg) })
}

func (j *flashJob) prepare() plan.Step {
	attr := pci.Dev(j.g.BDF, "power/control")
	s := plan.AttrStep(i18n.T("Mantener la tarjeta despierta durante el proceso", "Keep the card awake during the process"), attr, "on")
	if j.fwupd {
		s.Title = i18n.T("Mantener la tarjeta despierta y apartar a fwupd durante el proceso", "Keep the card awake and fwupd away during the process")
		s.Commands = append(s.Commands, maskFwupd.String(), stopFwupd.String())
	}
	s.Run = func(e *plan.Exec) error {
		// From here on nobody else in this process talks to the card, but a reading or a
		// copy of its memory may be under way.
		ses := j.m.session(j.g.BDF)
		ses.flashing.Store(true)
		if err := e.Wait(j.m.patience, "the readings under way", func() bool { return idle(&ses.mu) && idle(&ses.copying) }); err != nil {
			ses.flashing.Store(false)
			if e.Ctx.Err() != nil {
				return err
			}
			return i18n.Err("Se está leyendo la tarjeta o haciendo una copia de su memoria, y no acaba. No se ha escrito nada. Espera a que termine y vuelve a generar el plan; si no termina, reinicia el equipo.",
				"The card is being read or its memory copied, and it does not end. Nothing was written. Wait for it to finish and create the plan again; if it does not finish, restart the machine.")
		}
		j.touched = true
		if err := e.Attr(attr, "on"); err != nil {
			return err
		}
		if j.fwupd {
			if err := j.away(e); err != nil {
				return err
			}
		}
		return j.unchanged(e)
	}
	return s
}

// Stopping fwupd is not enough: anyone who calls it over D-Bus starts it again. The mask
// lives in /run, so at worst it is gone after a restart.
var (
	maskFwupd = host.Cmd{Name: "systemctl", Args: []string{"mask", "--runtime", fwupdUnit}, OnHost: true}
	stopFwupd = host.Cmd{Name: "systemctl", Args: []string{"stop", fwupdUnit}, OnHost: true}
)

// away keeps fwupd out until finish. It is masked first and stopped only when it has no
// card open: it may be in the middle of an update of its own.
func (j *flashJob) away(e *plan.Exec) error {
	// Do not take ownership of an administrator's mask.
	masked := false
	for _, dir := range []string{"/run/systemd/system/", "/etc/systemd/system/"} {
		dst, err := e.Host.Readlink(dir + fwupdUnit)
		if dst == "/dev/null" {
			masked = true
			break
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.EINVAL) {
			return err
		}
	}
	if !masked {
		if _, err := e.Command(maskFwupd); err != nil {
			e.Warn("%v", err)
		} else {
			j.masked = true
		}
	}
	active := j.m.active(e.Ctx, fwupdUnit) // asked now, to stop it as soon as it lets go
	if held, err := j.m.letGo(e, j.busy); err != nil {
		if e.Ctx.Err() != nil {
			return err
		}
		if held != "" {
			return i18n.Err(
				"fwupd está usando la tarjeta %[1]s y puede estar actualizándola. Cefiro no lo corta a medias, así que no ha escrito nada ni ha quitado ninguna partición. Espera a que termine y vuelve a generar el plan. "+stopIt.ES,
				"fwupd is using the card at %[1]s and may be updating it. Cefiro does not cut it off halfway, so it has written nothing and removed no partitions. Wait for it to finish and create the plan again. "+stopIt.EN, held)
		}
		return &i18n.Error{Text: i18n.T(
			"fwupd tiene una actualización en marcha y bloquea el apagado del equipo. Cefiro no lo corta a medias, así que no ha escrito nada ni ha quitado ninguna partición. Espera a que termine y vuelve a generar el plan. "+stopIt.ES,
			"fwupd has an update in progress and is blocking shutdown. Cefiro does not cut it off halfway, so it has written nothing and removed no partitions. Wait for it to finish and create the plan again. "+stopIt.EN)}
	}
	j.active = active
	if _, err := e.Command(stopFwupd); err != nil {
		e.Warn("%v", err)
	}
	return nil
}

// unchanged asks the card again for everything the plan was made from. Somebody, usually
// fwupd while it was waited for, may have written another part, and then what the plan
// said is lost or kept is no longer true. It comes before the VFs go.
func (j *flashJob) unchanged(e *plan.Exec) error {
	mei := pci.MEI(e.Host, j.g.BDF)
	var diff []string
	for _, k := range order {
		from, asked := j.from[k]
		if !asked {
			continue
		}
		v, err := j.m.query(e.Ctx, mei, k, min(j.m.patience, time.Minute))
		if e.Ctx.Err() != nil {
			return e.Ctx.Err()
		}
		if err != nil {
			return i18n.Because("La tarjeta no dice qué "+title(k)+" lleva, así que no se ha escrito nada ni se ha quitado ninguna partición", "The card does not say which "+title(k)+" it has, so nothing was written and no partitions were removed", err)
		}
		if !v.same(from) {
			diff = append(diff, fmt.Sprintf("%s %s → %s", title(k), from, v))
		}
	}
	if len(diff) == 0 {
		return nil
	}
	return i18n.Err(
		"El firmware de la tarjeta ha cambiado desde que se hizo el plan y no ha sido Cefiro: %[1]s. No se ha escrito nada ni se ha quitado ninguna partición. Vuelve a generar el plan.",
		"The card's firmware has changed since the plan was made and Cefiro did not do it: %[1]s. Nothing was written and no partitions were removed. Create the plan again.", strings.Join(diff, ", "))
}

func idle(l *sync.Mutex) bool {
	if !l.TryLock() {
		return false
	}
	l.Unlock()
	return true
}

// finish always runs, whatever happened.
func (j *flashJob) finish(e *plan.Exec) {
	if j.touched && j.power != "" && j.power != "on" {
		if err := e.Attr(pci.Dev(j.g.BDF, "power/control"), j.power); err != nil {
			e.Warn("%v", err)
		}
	}
	if j.masked {
		back := [][]string{{"unmask", "--runtime", fwupdUnit}}
		if j.active {
			back = append(back, []string{"start", fwupdUnit})
		}
		for _, args := range back {
			if _, err := e.Command(host.Cmd{Name: "systemctl", Args: args, OnHost: true}); err != nil {
				e.Warn("%v", err)
			}
		}
	}
	if j.touched {
		s := j.m.session(j.g.BDF)
		s.last.Store(nil)
		s.flashing.Store(false)
	}
}

// write is the step that writes one part.
func (j *flashJob) write(it *item, from version, mei string) plan.Step {
	k := it.img.Component
	return plan.Step{
		Title:    i18n.F("Escribir %[1]s %[2]s", "Write %[1]s %[2]s", title(k), it.img.Version),
		Commands: []string{updateCmd(mei, k, j.m.imagePath(it.img.SHA256)).String(), versionCmd(mei, k).String()},
		NoCancel: true,
		Run:      func(e *plan.Exec) error { return j.run(e, it, from) },
	}
}

func (j *flashJob) run(e *plan.Exec, it *item, from version) error {
	m, k := j.m, it.img.Component
	// Whatever the engine does with its context, nothing may kill igsc.
	e.Ctx = context.WithoutCancel(e.Ctx)
	if err := m.intact(it); err != nil {
		return err
	}
	short := min(m.patience, time.Minute)
	var now *model.GPU
	var card, vfs []model.User
	var inspectErr error
	// fwupd is stopped by now, but it may take a moment to let go of the card.
	_ = e.Wait(short, "fwupd to let go of the card", func() bool {
		now = pci.Read(e.Host, j.g.BDF)
		card, vfs, inspectErr = checkedHolders(e.Host, now)
		return !slices.ContainsFunc(card, isFwupd)
	})
	if inspectErr != nil {
		return inspectErr
	}
	if now == nil {
		return plan.ErrStale
	}
	if now.Driver != "xe" || now.MEI == "" || identity(now) != identity(j.g) {
		return i18n.Err("La tarjeta ha cambiado desde que se hizo el plan. No se ha escrito nada en este paso.", "The card has changed since the plan was made. Nothing was written in this step.")
	}
	if who := model.Names(append(card, vfs...)); !who.Empty() {
		return &i18n.Error{Text: i18n.T("La tarjeta la usa ahora "+who.ES+". No se ha escrito nada en este paso.", "The card is now used by "+who.EN+". Nothing was written in this step.")}
	}
	if now.NumVFs > 0 {
		return i18n.Err("Alguien ha vuelto a crear particiones en la tarjeta. No se ha escrito nada en este paso.", "Someone has created partitions on the card again. Nothing was written in this step.")
	}
	if err := e.Wait(short, now.MEI+" to be ENABLED", func() bool { return meiState(e.Host, now.MEI) == "ENABLED" }); err != nil {
		return err
	}
	var v version
	for _, c := range asked(k) {
		var err error
		if v, err = m.query(e.Ctx, now.MEI, c, short); err != nil {
			return i18n.Because("La tarjeta no dice qué "+title(c)+" lleva, así que no se ha escrito nada en este paso", "The card does not say which "+title(c)+" it has, so nothing was written in this step", err)
		}
	}
	if !v.same(from) {
		return i18n.Err("La tarjeta lleva ahora %[1]s %[2]s y no %[3]s: alguien la ha cambiado. No se ha escrito nada en este paso.", "The card now has %[1]s %[2]s and not %[3]s: someone changed it. Nothing was written in this step.", title(k), v, from)
	}
	t := m.attempt(it)
	if err := m.jot(j.g, func(n *note) { n.drop(k); n.Tried = append(n.Tried, t) }); err != nil {
		return i18n.Because("No se puede guardar nada en los datos de Cefiro, así que no se ha escrito nada en este paso", "Nothing can be saved in Cefiro's data, so nothing was written in this step", err)
	}

	c := updateCmd(now.MEI, k, m.imagePath(it.img.SHA256))
	c.OnLine = func(l string) {
		if f := reMarks.FindStringSubmatch(l); f != nil {
			done, _ := strconv.ParseFloat(f[1], 64)
			if total, _ := strconv.ParseFloat(f[2], 64); total > 0 {
				e.Progress(0.95 * done / total) // the rest is the check
			}
		}
	}
	// The step does not end while igsc is alive: Cefiro would then agree to stop, and
	// Docker kills whatever is left in the container.
	c.OnLate = func() {
		e.Warn("igsc lleva más de una hora escribiendo %s y no ha terminado. Cefiro no lo detiene y sigue esperando, porque cortarlo a medias es lo único que puede dañar la tarjeta. No apagues el equipo ni pares o reinicies Cefiro o su contenedor: Docker detendría igsc a los 70 minutos.", title(k))
		e.Warn("igsc has been writing %s for over an hour and has not finished. Cefiro does not stop it and goes on waiting, because cutting it halfway is the one thing that can damage the card. Do not turn the machine off, nor stop or restart Cefiro or its container: Docker would stop igsc after 70 minutes.", title(k))
	}
	res, failed := e.Command(c)
	if failed != nil {
		e.Warn("%v", failed)
	}

	// What igsc says is not proof: it can end with 0 having written nothing, and
	// with an error having written everything. The card decides.
	var err error
	if v, err = m.query(e.Ctx, now.MEI, k, m.patience); err != nil {
		return i18n.Err(
			"Tras escribir %[1]s, la tarjeta no contesta (%[2]v). No sabemos si ha quedado bien. No escribas nada más: apaga, corta la corriente 30 segundos, enciende y mira qué versión dice aquí. Si no arranca con normalidad, entrará en modo de rescate y esta página te dirá qué se puede hacer.",
			"After writing %[1]s the card does not answer (%[2]v). We do not know whether it went well. Write nothing else: shut down, cut the power for 30 seconds, turn it on and see which version it says here. If it does not start normally it will enter rescue mode, and this page will tell you what can be done.", title(k), err)
	}
	if !t.took(v) {
		if err := m.jot(j.g, func(n *note) { n.drop(k) }); err != nil {
			e.Warn("%v", err)
		}
		if failed != nil {
			why := trouble(res)
			if res.Code == 0 { // it is not igsc that complains: it may not even have started
				why = failed.Error()
			}
			return i18n.Err("igsc no ha podido escribir %[1]s: %[2]s. La tarjeta sigue contestando y dice llevar la %[3]s.", "igsc could not write %[1]s: %[2]s. The card still answers and says it has %[3]s.", title(k), why, v)
		}
		return i18n.Err("igsc ha terminado sin error, pero la tarjeta sigue diciendo que lleva %[1]s %[2]s: ha rechazado la imagen sin explicarlo.", "igsc ended without an error, but the card still says it has %[1]s %[2]s: it refused the image without explaining it.", title(k), v)
	}
	e.Log("%s %s written; the card reports %s", title(k), it.img.Version, v)
	if err := m.record(j.g, t, v); err != nil {
		e.Warn("the firmware was written, but Cefiro could not note it down: %v", err)
	}
	return nil
}
