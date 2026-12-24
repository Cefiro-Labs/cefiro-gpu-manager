package doctor

import (
	"strings"
	"testing"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/model"
)

// adviceCase is what the fix of a check has to say, and what it must not.
type adviceCase struct {
	base func() *setup
	do   func(*setup, *model.FirmwareState)
	says string
	not  string
}

func advice(t *testing.T, id string, cases map[string]adviceCase) {
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := c.base()
			c.do(s, s.in.Firmware[b50])
			k := find(s.run(t), id, b50)
			if k == nil || k.Status != warn {
				t.Fatalf("%+v", k)
			}
			if !strings.Contains(k.Fix.ES, c.says) || c.not != "" && strings.Contains(k.Title.ES+k.Fix.ES, c.not) {
				t.Errorf("%s\n%s", k.Title.ES, k.Fix.ES)
			}
		})
	}
}

// waiting is an FWDATA that somebody else wrote and has not started yet.
func waiting(f *model.FirmwareState, p model.Profile) {
	f.RestartPending, f.Profile, f.RestartFirst = []model.Component{model.FWData}, &p, !p.Exact
}

// The previous FWDATA is only asked for when the card would take it, and in the order in
// which it would.
func TestGoingBack(t *testing.T) {
	had := func(vfs int) func() *setup {
		return func() *setup {
			s := whole()
			s.in.Config = cardOf(s.g(), func(c *config.Card) {
				c.Seen = &config.Seen{TotalVFs: vfs, Parts: []model.FWPart{{Component: model.FWData, Version: "203.31"}}}
			})
			return s
		}
	}
	const again, never, bolt = "escribe otra vez", "ya no se puede volver a poner", "Bloquea ahí también a fwupd"
	advice(t, "firmware.changed", map[string]adviceCase{
		"it can":             {had(24), func(_ *setup, f *model.FirmwareState) { f.Fwupd.Blocked = false }, "Necesitas tener su imagen en la biblioteca. " + bolt, never},
		"fwupd is blocked":   {had(24), func(*setup, *model.FirmwareState) {}, again, bolt},
		"there is no fwupd":  {had(24), func(_ *setup, f *model.FirmwareState) { f.Fwupd = model.FwupdState{} }, again, bolt},
		"nothing is known":   {had(48), func(s *setup, _ *model.FirmwareState) { delete(s.in.Firmware, b50) }, "Para recuperarlas, " + again, bolt},
		"the number went up": {had(24), func(_ *setup, f *model.FirmwareState) { f.NoReturn = true }, never, again},
		"nothing to do then": {had(24), func(_ *setup, f *model.FirmwareState) { f.NoReturn = true }, "no tienes que hacer nada", "biblioteca"},
		"lost for good":      {had(48), func(_ *setup, f *model.FirmwareState) { f.NoReturn = true }, never, "no tienes que hacer nada"},
		"nobody knows it":    {had(24), func(_ *setup, f *model.FirmwareState) { waiting(f, model.Profile{Version: "203.43", VFs: -1}) }, "la imagen de la anterior, reinicia el equipo y vuelve a escribirla", again},
		"it can be told apart": {had(24), func(_ *setup, f *model.FirmwareState) {
			waiting(f, model.Profile{Version: "203.41", VFs: 2, Exact: true})
		}, again, "reinicia"},
	})
	const get, spare = "podrás volver a ponerla después de reiniciar", "en la biblioteca ya hay una imagen que las da"
	unknown, public := model.Profile{Version: "203.43", VFs: -1}, model.Profile{Version: "203.41", VFs: 2, Exact: true}
	pending := func(p model.Profile, noReturn, imageFirst bool) func(*setup, *model.FirmwareState) {
		return func(_ *setup, f *model.FirmwareState) {
			waiting(f, p)
			f.NoReturn, f.ImageFirst = noReturn, imageFirst
		}
	}
	advice(t, "firmware.restart", map[string]adviceCase{
		"it can":                       {whole, pending(public, false, false), "antes, " + again, spare},
		"nobody knows it":              {whole, pending(unknown, false, true), get, again},
		"and the image is there":       {whole, pending(unknown, false, false), spare, "No reinicies todavía"},
		"one of two alike":             {whole, pending(model.Profile{Version: "203.37", VFs: 2}, false, true), get, "No se sabe"},
		"the number went up":           {whole, pending(public, true, false), never, again},
		"it went up, and nobody knows": {whole, pending(unknown, true, false), never, "No reinicies todavía"},
		"ours, and nobody knows it": {whole, func(_ *setup, f *model.FirmwareState) {
			waiting(f, unknown)
			f.RestartFirst = false
		}, "antes, " + again, spare},
	})
}

// TestMissingUntilTheRestart: with the split already chosen, the VMs that wait for their
// partitions are left alone.
func TestMissingUntilTheRestart(t *testing.T) {
	away := func() *setup { // the card is in a VM, and comes back with the next restart
		s := ours()
		s.merged()
		s.g().Driver, s.st.Boot.Cards[0].Now = "vfio-pci", model.ModeVFIO
		return s
	}
	const come, leave, choose = "Se crearán en el próximo reinicio", "Quita ese dispositivo", "Después, elige el reparto"
	advice(t, "guests.missing", map[string]adviceCase{
		"saved":           {away, func(*setup, *model.FirmwareState) {}, come, leave},
		"not chosen":      {away, func(s *setup, _ *model.FirmwareState) { s.next(model.ModeVFIO) }, leave, come},
		"no split saved":  {away, func(s *setup, _ *model.FirmwareState) { s.g().SRIOV.Desired = nil }, choose, come},
		"it does not fit": {away, func(s *setup, _ *model.FirmwareState) { s.offers(2) }, choose, come},
		"it will not fit": {away, func(_ *setup, f *model.FirmwareState) {
			waiting(f, model.Profile{Version: "203.41", VFs: 2, Exact: true})
		}, choose, come},
		"one after the last": {away, func(s *setup, _ *model.FirmwareState) { s.conf("105", "name: games\nhostpci0: 03:00.4\n") }, "llega hasta la 03:00.3", come},
		"any of a mapping": {away, func(s *setup, _ *model.FirmwareState) {
			s.h.Set("/etc/pve/mapping/pci.cfg", "arc\n\tmap node=homelab,path=0000:03:00.3\n\tmap node=homelab,path=0000:03:00.4\n")
			s.conf("105", "name: games\nhostpci0: mapping=arc\n")
		}, come, leave},
		"whole on the host until then": {ours, func(s *setup, _ *model.FirmwareState) { s.merged(); s.g().SRIOV.Staged = true }, come, "Crea suficientes"},
		"it should be there now":       {ours, func(s *setup, _ *model.FirmwareState) { s.merged() }, "Crea suficientes", come},
	})
}
