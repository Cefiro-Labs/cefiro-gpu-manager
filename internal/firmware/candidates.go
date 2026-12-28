package firmware

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/plan"
	"cefiro-gpu-manager/internal/platform"
)

// current is the card an image is compared with.
type current struct {
	g       *model.GPU
	r       *reading
	seen    map[model.Component]version // what it had last time, if it says nothing now
	profile *model.Profile              // nil when nothing is known
	waits   bool                        // another FWDATA is written, and starts with the next restart
	blind   bool                        // it was not us, and only then will it be known which one it is
	first   bool                        // because of that, the previous image has to be got before the restart
	moves   bool                        // the driver, an unofficial one, lets the card's temperature limit be moved
	saved   *config.Card
	fwupd   i18n.Text // how to run it, when the host does not have it
	all     []*entry  // the published images, nil for those of the catalogue
}

// version is the one an image is compared with. Writing takes the one in the reading.
func (c *current) version(k model.Component) *version {
	if v := c.r.version(k); v != nil {
		return v
	}
	if v, ok := c.seen[k]; ok {
		return &v
	}
	return nil
}

func (c *current) rescue() bool { return c.g.Survivability != "" }

// Verdicts of a candidate.
const (
	upgrade      = "upgrade"
	equal        = "same"
	olderThan    = "older"
	sidegrade    = "sidegrade"
	incompatible = "incompatible"
)

// b50 is the PCI id of the only card whose FWDATA images differ in more than the
// number.
const b50 = "e212"

// opinion is what writing an image on a card would mean.
type opinion struct {
	verdict string
	changes []plan.Change
	// losses are the bad ones among the changes, each to be accepted on its own.
	losses  []plan.Notice
	notices []plan.Notice
}

func (o *opinion) block(code string, title, body, fix i18n.Text) {
	o.notices = append(o.notices, plan.Notice{Code: code, Level: plan.Block, Title: title, Body: body, Fix: fix})
}

func (o *opinion) blocked() bool {
	return slices.ContainsFunc(o.notices, func(n plan.Notice) bool { return n.Level == plan.Block })
}

// change adds a row. A loss becomes something to accept too.
func (o *opinion) change(code string, c plan.Change) {
	o.changes = append(o.changes, c)
	if c.Effect == plan.Loss {
		o.losses = append(o.losses, plan.Notice{Code: code, Level: plan.Danger, Ack: true,
			Title: i18n.T(c.Label.ES+": "+c.Before.ES+" → "+c.After.ES, c.Label.EN+": "+c.Before.EN+" → "+c.After.EN), Body: c.Note})
	}
}

// candidates evaluates the library. Only the newest safe image of each part is
// recommended, and never an FWDATA: at best it changes nothing, and it is what
// can take VFs away. Nor what the card may already have, for all that is known.
func (c *current) candidates(items []*item) []model.Candidate {
	out := make([]model.Candidate, 0, len(items))
	best := map[model.Component]int{}
	for _, it := range items {
		o := c.judge(it)
		if o.verdict == upgrade && c.version(it.img.Component) != nil && it.img.Known && len(o.losses) == 0 && !o.blocked() && it.img.Component != model.FWData {
			if b, ok := best[it.img.Component]; c.ripe(it.img) && (!ok || older(out[b].Image.Version, it.img.Version)) {
				best[it.img.Component] = len(out)
			}
		}
		out = append(out, model.Candidate{Image: it.img, Verdict: o.verdict, Changes: append([]plan.Change{}, o.changes...), Notices: append([]plan.Notice{}, o.notices...)})
	}
	for _, i := range best {
		out[i].Recommended = true
	}
	return out
}

// ripe tells whether an image may be recommended on its own: one that came out after this
// version of Cefiro has to wait for as long as the stable ones.
func (c *current) ripe(img *model.Image) bool {
	i := slices.IndexFunc(c.all, func(e *entry) bool { return e.SHA256 == img.SHA256 })
	return !img.Late || i >= 0 && c.all[i].ripe(time.Now())
}

func known(s string) i18n.Text {
	if s == "" {
		return i18n.T("desconocido", "unknown")
	}
	return i18n.Same(s)
}

// judge applies igsc's own acceptance rules, so that nothing is offered that it
// would refuse, and adds what it does not say: what would be lost.
func (c *current) judge(it *item) *opinion {
	o := &opinion{}
	now := c.version(it.img.Component)
	if !it.img.Known {
		o.notices = append(o.notices, plan.Notice{Code: "unknown-image", Level: plan.Danger, Ack: true,
			Title: i18n.T("Imagen que no está en el catálogo", "Image not in the catalogue"),
			Body: i18n.F("Tiene la forma de un firmware de Intel, pero su huella no coincide con ninguno de los que conocemos (%[1]s). La tarjeta comprueba la firma y debería rechazarla si está manipulada; lo que nadie ha comprobado es qué hace. Sigue solo si sabes de dónde ha salido.",
				"It looks like Intel firmware, but its hash matches none of the ones we know (%[1]s). The card checks the signature and should reject it if it was tampered with; what nobody has checked is what it does. Go on only if you know where it came from.", it.img.File)})
	}
	if it.img.Late {
		o.notices = append(o.notices, plan.Notice{Code: "late-image", Level: plan.Info,
			Title: i18n.T("Es posterior a esta versión de Cefiro", "It is later than this version of Cefiro"),
			Body: i18n.T("Está comprobado que la publica Intel. Lo que no sabe Cefiro es si alguien le ha encontrado algún problema.",
				"That Intel publishes it has been checked. What Cefiro does not know is whether somebody has found a problem with it.")})
	}
	if len(it.img.Devices) > 0 && !slices.Contains(it.img.Devices, identity(c.g)) {
		o.verdict = incompatible
		o.block("other-board", i18n.T("Es para otra tarjeta", "It is for another card"),
			i18n.F("Esta imagen está firmada para %[1]s y tu tarjeta es %[2]s. igsc la rechazaría.", "This image is signed for %[1]s and your card is %[2]s. igsc would reject it.", strings.Join(it.img.Devices, ", "), identity(c.g)),
			i18n.T("Usa la imagen de tu placa exacta: dos tarjetas del mismo modelo y distinta marca llevan imágenes distintas.", "Use the image for your exact board: two cards of the same model and different brand take different images."))
		return o
	}
	for _, k := range asked(it.img.Component) {
		if c.r.tool != "" && c.r.version(k) == nil {
			o.block("version-unread", i18n.F("La tarjeta no dice qué %[1]s lleva", "The card does not say which %[1]s it has", title(k)),
				i18n.T("igsc se lo pregunta antes de escribir y, sin respuesta, no escribe nada.", "igsc asks before writing, and without an answer it writes nothing."),
				i18n.T("Espera un minuto y vuelve a leer la tarjeta. Si sigue igual, apaga el equipo, corta la corriente 30 segundos y enciéndelo.", "Wait a minute and read the card again. If nothing changes, shut the machine down, cut the power for 30 seconds and turn it on."))
			break
		}
	}
	switch it.img.Component {
	case model.FWCode:
		c.fwCode(o, it, now)
	case model.FWData:
		c.fwData(o, it, now)
	default:
		c.oprom(o, it, now)
	}
	return o
}

// sequence decides between newer, same and older for the parts where igsc only
// goes forward. Cefiro never passes it --allow-downgrade.
func (c *current) sequence(o *opinion, it *item, now *version, ahead int) {
	before, gain := "", plan.Neutral
	if now != nil {
		before, gain = now.String(), plan.Gain
	}
	row := plan.Change{Label: i18n.Same(title(it.img.Component)), Before: known(before), After: i18n.Same(it.img.Version), Effect: gain, Note: gloss(it.img.Component)}
	switch {
	case ahead > 0:
		o.verdict = upgrade
	case ahead == 0 && c.rescue() && c.r.version(it.img.Component) == nil:
		o.verdict, row.Effect = equal, plan.Keep // it had it; judge has told that it says nothing now
	case ahead == 0 && c.rescue():
		o.verdict, row.Effect = equal, plan.Keep
		o.block("same-version", i18n.F("igsc no escribe otra vez el mismo %[1]s", "igsc does not write the same %[1]s again", title(it.img.Component)),
			i18n.F("La tarjeta dice que ya lleva la %[1]s, y repetir la misma versión pide saltarse las comprobaciones de Intel. Cefiro no lo hace.", "The card says it already has %[1]s, and repeating the same version takes skipping Intel's checks. Cefiro does not do that.", it.img.Version),
			c.wayOut(it.img.Component))
	case ahead == 0:
		o.verdict, row.Effect = equal, plan.Keep
		o.block("same-version", i18n.F("Ya tienes este %[1]s", "You already have this %[1]s", title(it.img.Component)),
			i18n.F("La tarjeta ya lleva la versión %[1]s. Escribirla otra vez no aporta nada.", "The card already has version %[1]s. Writing it again brings nothing.", it.img.Version), i18n.Text{})
	default:
		o.verdict, row.Effect = olderThan, plan.Neutral
		o.block("older-version", i18n.F("Es más antiguo que tu %[1]s", "It is older than your %[1]s", title(it.img.Component)),
			i18n.F("La tarjeta lleva la %[1]s y esta es la %[2]s. Intel solo permite volver atrás saltándose sus comprobaciones, y Cefiro no lo hace.", "The card has %[1]s and this is %[2]s. Intel only allows going back by skipping its checks, and Cefiro does not do that.", before, it.img.Version), i18n.Text{})
	}
	o.change("", row)
}

// wayOut is what is left for a card in rescue mode that says it has the newest
// version: fwupd takes such a card as if it had version 0.0. By its identifier it
// writes one part; without it, also the public FWDATA.
func (c *current) wayOut(k model.Component) i18n.Text {
	t := i18n.F(
		"Primero apaga, corta la corriente 30 segundos y enciende. Si sigue en modo de rescate, queda fwupd, que en este modo da la tarjeta por vacía y escribe la misma versión. Ejecuta «fwupdmgr refresh» y «fwupdmgr update %[1]s», que solo toca esta parte. Lo dice su código, pero no conocemos a nadie que lo haya probado. No uses «fwupdmgr update» a secas: también podría poner la FWDATA pública, que en una B50 deja 2 particiones, y el bloqueo de Cefiro no lo impide en este modo.",
		"First shut down, cut the power for 30 seconds and turn it on. If it is still in rescue mode, there is fwupd, which in this mode takes the card for an empty one and writes the same version. Run \"fwupdmgr refresh\" and \"fwupdmgr update %[1]s\", which only touches this part. Its code says so, but we know of nobody who has tried it. Do not use \"fwupdmgr update\" on its own: it could also install the public FWDATA, which leaves a B50 with 2 partitions, and Cefiro's block does not prevent it in this mode.",
		rescueGUID(c.g, k))
	for _, more := range []i18n.Text{platform.FwupdSince(c.g.Device), c.fwupd} {
		if !more.Empty() {
			t.ES, t.EN = t.ES+" "+more.ES, t.EN+" "+more.EN
		}
	}
	return t
}

func (c *current) fwCode(o *opinion, it *item, now *version) {
	if it.img.Chip != c.g.Chip {
		o.verdict = incompatible
		o.block("other-chip", i18n.T("Es para otro chip", "It is for another chip"),
			i18n.F("Esta imagen es para el chip %[1]s y tu tarjeta lleva un %[2]s.", "This image is for the %[1]s chip and your card has a %[2]s.", cmp.Or(it.img.Chip, "?"), c.g.Chip),
			i18n.T("Las B50 y B60 usan la imagen G21; las B65, B65 Super y B70, la G31.", "B50 and B60 take the G21 image; B65, B65 Super and B70 the G31 one."))
		return
	}
	if it.info.ArbSVN < c.r.minArb {
		o.verdict = incompatible
		o.block("arb-svn", i18n.T("La tarjeta ya no acepta esta versión", "The card no longer accepts this version"),
			i18n.F("Su número de seguridad (ARB SVN) es %[1]d y la tarjeta exige al menos %[2]d. Es una protección contra versiones antiguas y no se puede quitar.", "Its security number (ARB SVN) is %[1]d and the card demands at least %[2]d. It is a protection against old versions and cannot be removed.", it.info.ArbSVN, c.r.minArb), i18n.Text{})
		return
	}
	c.sequence(o, it, now, order2(it.info.Major, it.info.Minor, now))
	if o.verdict != upgrade {
		return
	}
	o.change("", c.untouched())
	if c.brakeless(now) {
		o.change("loss-throttle", brake)
	}
}

// brakeless: owners report the brake at 60 degrees with any later FW code on an
// FWDATA without a temperature range, and not with the 21.1162 that came with it.
func (c *current) brakeless(code *version) bool {
	return c.g.Device == b50 && code != nil && code.Major == 21 && code.Minor <= 1162 && slow(c.g, c.profile)
}

// slow tells the FWDATA with which B50 owners report the brake.
func slow(g *model.GPU, p *model.Profile) bool {
	return g.Device == b50 && p != nil && p.LimitsKnown && p.TempMax == 0
}

// untouched reassures: the number of VFs lives in FWDATA and nowhere else. While another
// one waits for the restart, the number is not the one there will be.
func (c *current) untouched() plan.Change {
	what := i18n.T("sin cambios", "unchanged")
	if c.g.HWTotalVFs > 0 && !c.waits {
		n := i18n.Partitions(c.g.HWTotalVFs)
		what = i18n.T(n.ES+", sin cambios", n.EN+", unchanged")
	}
	return plan.Change{Label: i18n.T("Particiones y límites (FWDATA)", "Partitions and limits (FWDATA)"), Before: what, After: what, Effect: plan.Keep,
		Note: i18n.T("Las cuatro partes del firmware son independientes: esta no toca las particiones.", "The four parts of the firmware are independent: this one does not touch the partitions.")}
}

func (c *current) oprom(o *opinion, it *item, now *version) {
	ahead := order2(it.info.Major, it.info.Minor, now)
	if now != nil {
		if now.Major != 0 && now.Major != it.info.Major {
			o.verdict = incompatible
			o.block("other-major", i18n.T("Es de otra serie", "It is from another series"),
				i18n.F("La tarjeta lleva la %[1]s e igsc no permite pasar a la %[2]s.", "The card has %[1]s and igsc does not allow moving to %[2]s.", now, it.img.Version), i18n.Text{})
			return
		}
		// igsc takes any other build of the same version for a newer one. Here only a
		// higher one is.
		if ahead == 0 {
			ahead = it.info.Build - now.Build
		}
	}
	c.sequence(o, it, now, ahead)
	if o.verdict == upgrade {
		o.change("", c.untouched())
	}
}

// order2 compares an image with the installed version. Of a card that does not say
// it, the image may be newer.
func order2(major, minor int, now *version) int {
	if now == nil {
		return 1
	}
	return slices.Compare([]int{major, minor}, []int{now.Major, now.Minor})
}

var (
	brake = plan.Change{Label: throttleLabel, Before: i18n.T("no se ha visto con tu versión", "not seen with your version"), After: i18n.T("posible", "possible"), Effect: plan.Loss, Note: throttleNote}

	throttleLabel = i18n.T("Freno a 60 °C", "Brake at 60 °C")
	throttleNote  = i18n.T(
		"Varios dueños de una B50 cuentan que, con las FWDATA sin margen de temperatura, la GPU cae a unos 400 MHz al llegar a 60 °C y rinde a menos de la mitad. Intel no lo ha confirmado.",
		"Several B50 owners report that, with the FWDATA images without a temperature range, the GPU drops to some 400 MHz on reaching 60 °C and gives less than half its performance. Intel has not confirmed it.")
)

func gib(mib int64) string {
	if mib%1024 != 0 {
		return fmt.Sprintf("%d MiB", mib)
	}
	return fmt.Sprintf("%d GiB", mib/1024)
}

// share is the window each VF gets when n of them split the reserved space.
func share(p *model.Profile, n int) int64 {
	each, w := int64(p.VFs)*p.VFBarMiB/int64(n), int64(1)
	for w*2 <= each && w < 16<<10 {
		w *= 2
	}
	return w
}

func effect(before, after int64) plan.Effect {
	switch {
	case after > before:
		return plan.Gain
	case after < before:
		return plan.Loss
	}
	return plan.Keep
}

func (c *current) fwData(o *opinion, it *item, now *version) {
	q := it.info.Profile()
	refuse := func(code string, title, body i18n.Text) {
		o.verdict = incompatible
		o.block(code, title, body, i18n.Text{})
	}
	if now != nil {
		switch {
		case it.info.Format != now.Format || it.info.Major != now.Major || it.info.VCN != now.VCN:
			refuse("other-series", i18n.T("Es de otra serie", "It is from another series"),
				i18n.F("igsc no permite pasar de la FWDATA %[1]s a la %[2]s: el formato o la serie son distintos.", "igsc does not allow moving from FWDATA %[1]s to %[2]s: the format or the series differ.", now, it.img.Version))
			return
		case it.info.ArbSVN < now.ArbSVN:
			refuse("arb-svn", i18n.T("La tarjeta ya no acepta esta FWDATA", "The card no longer accepts this FWDATA"),
				i18n.F("Su número antirretroceso (ARB SVN) es %[1]d y el de la tarjeta %[2]d. Solo se puede subir, nunca bajar.", "Its anti-rollback number (ARB SVN) is %[1]d and the card's is %[2]d. It can only go up, never down.", it.info.ArbSVN, now.ArbSVN))
			return
		}
	}
	p := c.profile
	c.compare(o, p, q)
	if now != nil {
		o.oneWay(now.ArbSVN, it.info.ArbSVN)
	}
	noVFs := p == nil || p.VFs < 0
	if c.blind {
		fix := i18n.T("Reinicia el equipo y vuelve aquí. Un reinicio normal vale.", "Restart the machine and come back. A normal restart is enough.")
		if c.first {
			fix = i18n.T(imageFirst.ES+" Con eso hecho, reinicia el equipo y vuelve aquí. Un reinicio normal vale.", imageFirst.EN+" With that done, restart the machine and come back. A normal restart is enough.")
		}
		o.verdict = sidegrade
		o.block("restart-first", i18n.T("La FWDATA ha cambiado y falta reiniciar", "FWDATA has changed and a restart is due"),
			i18n.F("La tarjeta dice llevar la %[1]s desde este arranque, pero sigue funcionando con la anterior. Hasta que reinicies no se puede saber cuál es, ni qué perderías al cambiarla.", "The card says it has %[1]s since this start, but it still works with the previous one. Until you restart there is no way to tell which one it is, nor what you would lose by changing it.", p.Version), fix)
		return
	}
	alike := !noVFs && p.VFs == q.VFs && p.VFBarMiB == q.VFBarMiB && (!p.Exact || same(p, q))
	switch {
	case now != nil && now.Minor == it.info.Minor && (alike || noVFs || c.rescue()):
		// No hop is suggested in rescue mode, nor without knowing what would be lost.
		o.verdict = sidegrade
		if alike {
			o.verdict = equal
		}
		o.block("same-version", i18n.F("La tarjeta ya lleva una FWDATA %[1]s", "The card already has an FWDATA %[1]s", it.img.Version),
			i18n.T("igsc no escribe una FWDATA con el mismo número que la instalada.", "igsc does not write an FWDATA with the same number as the installed one."), i18n.Text{})
	case now != nil && now.Minor == it.info.Minor:
		o.verdict = sidegrade
		o.block("fwdata-hop", i18n.F("Dos FWDATA distintas se llaman %[1]s", "Two different FWDATA images are called %[1]s", it.img.Version),
			i18n.T("La de tu tarjeta y esta comparten número, e igsc se niega a escribir una FWDATA con el mismo número que la instalada.", "The one on your card and this one share the number, and igsc refuses to write an FWDATA with the same number as the installed one."),
			i18n.F("Si la acabas de escribir, reinicia y vuelve a mirar. Si no, hay que dar un salto: escribe primero otra FWDATA de tu placa con otro número%[1]s, reinicia, y después escribe esta.", "If you have just written it, restart and look again. Otherwise it takes a hop: first write another FWDATA for your board with a different number%[1]s, restart, and then write this one.", hop(c.g)))
	case !alike:
		o.verdict = sidegrade
	case now != nil && it.info.Minor < now.Minor:
		o.verdict = olderThan
	default:
		o.verdict = upgrade
	}
	if o.blocked() {
		return
	}
	if c.rescue() {
		o.notices = append(o.notices, plan.Notice{Code: "last-resort", Level: plan.Danger, Ack: true,
			Title: i18n.T("Cambiar la FWDATA es el último recurso", "Changing FWDATA is the last resort"),
			Body:  i18n.T("La tarjeta está en modo de rescate y nada indica que otra FWDATA la saque de él. Lo que sí cambia son las particiones y los límites.", "The card is in rescue mode and nothing suggests that another FWDATA gets it out. What does change is the partitions and the limits."),
			Fix:   i18n.T("Prueba antes a cortar la corriente 30 segundos y después con el FW code y las OPROM, que no quitan nada.", "First try cutting the power for 30 seconds, and then the FW code and the OPROMs, which take nothing away.")})
	}
	switch noLimits := p == nil || !p.LimitsKnown; {
	case noVFs:
		o.notices = append(o.notices, plan.Notice{Code: "unknown-losses", Level: plan.Danger, Ack: true,
			Title: i18n.T("No se puede saber qué vas a perder", "There is no way to tell what you will lose"),
			Body:  i18n.T("La tarjeta no dice cuántas particiones ofrece su FWDATA, y Cefiro no lo tenía apuntado. Si es una de las raras, como la de 24 particiones de la B50, la perderás al escribir esta.", "The card does not say how many partitions its FWDATA offers, and Cefiro had not noted it down. If it is one of the rare ones, such as the 24 partition one for the B50, you will lose it by writing this one."),
			Fix:   i18n.T("Si puedes, consigue antes que la tarjeta arranque con normalidad y mira qué dice esta página.", "If you can, first get the card to start normally and see what this page says.")})
	case noLimits && (q.TempMax == 0 || q.PowerMaxW == 0):
		o.notices = append(o.notices, plan.Notice{Code: "unknown-losses", Level: plan.Danger, Ack: true,
			Title: i18n.T("No se puede saber qué límites vas a perder", "There is no way to tell which limits you will lose"),
			Body:  i18n.T("No conocemos la FWDATA que llevas, así que no sabemos con qué límites de temperatura y consumo trabaja la tarjeta. La que vas a escribir no los declara todos.", "We do not know the FWDATA you have, so we cannot tell which temperature and power limits the card works with. The one you are about to write does not declare all of them.")})
	case !p.Exact:
		o.notices = append(o.notices, plan.Notice{Code: "inexact", Level: plan.Info,
			Title: i18n.T("No sabemos qué FWDATA exacta llevas", "We do not know which exact FWDATA you have"),
			Body:  i18n.T("Más de una imagen encaja con lo que dice la tarjeta, o ninguna. La comparación usa lo que ella misma declara: el número de particiones y su ventana.", "More than one image fits what the card says, or none does. The comparison uses what the card itself declares: the number of partitions and their window.")})
	}
	if c.untested(p, it.info.Minor, now, q) {
		o.notices = append(o.notices, plan.Notice{Code: "untested", Level: plan.Info,
			Title: i18n.T("Camino poco transitado", "A path few have walked"),
			Body:  i18n.T("Las reglas de igsc aceptan este cambio, pero la última palabra la tiene la tarjeta y no hemos encontrado a nadie que cuente haberlo hecho. Si lo rechaza, se queda como está.", "igsc's rules accept this change, but the card has the last word and we have found nobody who tells of having done it. If it refuses, it stays as it is.")})
	}
	if window := c.g.PFBar + int64(q.VFs)*q.VFBarMiB<<20; window > c.g.PFBar+c.g.VFWindow && c.g.VFWindow > 0 {
		o.notices = append(o.notices, plan.Notice{Code: "address-space", Level: plan.Warn, Ack: true,
			Title: i18n.F("La placa base tendrá que reservar %[1]s para la tarjeta", "The motherboard will have to set aside %[1]s for the card", gib(window>>20)),
			Body: i18n.F("Es espacio de direcciones, no memoria, y ahora reserva %[1]s. Con «Above 4G Decoding» activado casi todas pueden; en una que no, las particiones no se activan, y hay un caso de un servidor antiguo que se colgaba al activarlas.",
				"It is address space, not memory, and it sets aside %[1]s now. With \"Above 4G Decoding\" enabled nearly all of them can; on one that cannot, the partitions do not turn on, and there is one report of an old server that crashed when they did.", gib((c.g.PFBar+c.g.VFWindow)>>20))})
	}
	if c.g.Device == b50 && q.VFs > 2 {
		o.notices = append(o.notices, plan.Notice{Code: "unsupported", Level: plan.Info,
			Title: i18n.F("Intel no da soporte a la B50 con %[1]d particiones", "Intel does not support the B50 with %[1]d partitions", q.VFs),
			Body:  i18n.T("Las imágenes son suyas y están firmadas, pero según Intel la B50 admite 2 particiones, y si le pides ayuda te dirá que vuelvas a la FWDATA pública.", "The images are Intel's and signed, but according to Intel the B50 supports 2 partitions, and if you ask for help it will tell you to go back to the public FWDATA.")})
	}
}

// compare fills the rows of an FWDATA change. p is nil when nothing is known.
func (c *current) compare(o *opinion, p, q *model.Profile) {
	if p == nil || p.VFs < 0 {
		o.change("", plan.Change{Label: i18n.T("Particiones que ofrece", "Partitions it offers"), Before: known(""), After: i18n.Partitions(q.VFs), Effect: plan.Neutral})
		c.limits(o, p, q)
		return
	}
	row := plan.Change{Label: i18n.T("Particiones que ofrece", "Partitions it offers"), Before: i18n.Partitions(p.VFs), After: i18n.Partitions(q.VFs), Effect: effect(int64(p.VFs), int64(q.VFs))}
	if row.Effect == plan.Loss {
		row.Note = i18n.F("Cada partición es una porción de la tarjeta para una VM. Solo podrás tener %[1]d a la vez.", "Each partition is a slice of the card for one VM. You will only be able to have %[1]d at once.", q.VFs)
		n := len(c.g.VFs)
		if s := c.saved.SRIOV; s != nil && len(s.VFs) > 0 {
			n = len(s.VFs)
		}
		if n > q.VFs {
			extra := i18n.F(" Tu reparto usa %[1]d y dejará de caber.", " Your split uses %[1]d and will no longer fit.", n)
			row.Note.ES, row.Note.EN = row.Note.ES+extra.ES, row.Note.EN+extra.EN
		}
	}
	o.change("loss-vfs", row)
	if n := min(p.VFs, q.VFs); n > 0 {
		o.change("", plan.Change{Label: i18n.T("Ventana de cada partición, con todas activas", "Window of each partition, with all of them on"), Before: i18n.Same(gib(p.VFBarMiB)), After: i18n.Same(gib(q.VFBarMiB)), Effect: other(p.VFBarMiB == q.VFBarMiB),
			Note: i18n.F("La ventana es la parte de la VRAM que la VM alcanza de una vez. Con menos particiones activas cada una recibe más: con %[1]d, %[2]s ahora y %[3]s después.", "The window is the part of the VRAM the VM reaches at once. With fewer partitions on, each one gets more: with %[1]d, %[2]s now and %[3]s afterwards.", n, gib(share(p, n)), gib(share(q, n)))})
	}
	before, after := int64(p.VFs)*p.VFBarMiB, int64(q.VFs)*q.VFBarMiB
	o.change("loss-window", plan.Change{Label: i18n.T("Espacio para las ventanas de las particiones", "Space for the partitions' windows"), Before: i18n.Same(gib(before)), After: i18n.Same(gib(after)), Effect: effect(before, after),
		Note: i18n.F("Es espacio de direcciones que reserva la placa base, no VRAM: la tarjeta sigue teniendo %[1]d GB. Cuanto mayor, más particiones pueden ver toda su VRAM de una vez.", "It is address space set aside by the motherboard, not VRAM: the card still has %[1]d GB. The larger it is, the more partitions can see all their VRAM at once.", c.g.VRAMBytes>>30)})
	c.limits(o, p, q)
}

// other is the effect of a row that is neither good nor bad.
func other(alike bool) plan.Effect {
	if alike {
		return plan.Keep
	}
	return plan.Neutral
}

// limits compares the ranges for temperature and power. They are what the FWDATA declares,
// and hardly what can be set: the power can be lowered with any of them and never raised,
// and the temperature also takes a driver that is not the official one. So they are neither
// a gain nor a loss, unlike the brake that goes with them. With that driver in this machine,
// though, less room for the temperature is a loss like any other.
func (c *current) limits(o *opinion, p, q *model.Profile) {
	span := func(lo, hi float64, unit string) i18n.Text {
		if hi == 0 {
			return i18n.T("ninguno", "none")
		}
		return i18n.Same(fmt.Sprintf("%g–%g %s", lo, hi, unit))
	}
	temp := plan.Change{Label: i18n.T("Rango de temperatura declarado", "Declared temperature range"), Before: known(""), After: span(float64(q.TempMin), float64(q.TempMax), "°C"), Effect: plan.Neutral,
		Note: i18n.T("Es lo que declara el firmware. Para mover el límite de la tarjeta hace falta, además, un driver xe no oficial.", "It is what the firmware declares. Moving the card's limit also takes an unofficial xe driver.")}
	power := plan.Change{Label: i18n.T("Rango de consumo declarado", "Declared power range"), Before: known(""), After: span(q.PowerMinW, q.PowerMaxW, "W"), Effect: plan.Neutral,
		Note: i18n.T("Es lo que declara el firmware. Bajar el consumo se puede con cualquiera, a partir de Linux 6.17, y nunca subirlo por encima del valor de arranque.", "It is what the firmware declares. The power can be lowered with any of them, from Linux 6.17 on, and never raised above its value at boot.")}
	limits := p != nil && p.LimitsKnown
	if limits {
		temp.Before, temp.Effect = span(float64(p.TempMin), float64(p.TempMax), "°C"), other(p.TempMin == q.TempMin && p.TempMax == q.TempMax)
		power.Before, power.Effect = span(p.PowerMinW, p.PowerMaxW, "W"), other(p.PowerMinW == q.PowerMinW && p.PowerMaxW == q.PowerMaxW)
		if c.moves && p.TempMax > 0 && (q.TempMax == 0 || q.TempMin > p.TempMin || q.TempMax < p.TempMax) {
			temp.Effect = plan.Loss
			temp.Note = i18n.T("El driver xe de este equipo deja mover el límite de temperatura de la tarjeta, en Rendimiento. Con la nueva solo se podría dentro de su rango y, si no declara ninguno, no se podría.", "This machine's xe driver lets the card's temperature limit be moved, on Performance. With the new one that would only work within its range and, if it declares none, it would not work.")
		}
	}
	o.change("loss-temp", temp)
	o.change("", power)
	if !limits || c.g.Device != b50 {
		return
	}
	yes, no := i18n.T("posible", "possible"), i18n.T("no se ha visto", "not seen")
	switch {
	case p.TempMax > 0 && q.TempMax == 0:
		o.change("loss-throttle", plan.Change{Label: throttleLabel, Before: no, After: yes, Effect: plan.Loss, Note: throttleNote})
	case p.TempMax == 0 && q.TempMax > 0:
		o.change("", plan.Change{Label: throttleLabel, Before: yes, After: no, Effect: plan.Gain, Note: throttleNote})
	}
	if q.Golden != p.Golden && p.VFs >= 0 {
		before, after := i18n.T("correcto", "right"), i18n.T("marca de más", "reads too high")
		if p.Golden {
			before, after = after, before
		}
		o.change("", plan.Change{Label: i18n.T("Sensor de potencia del chip", "Chip power sensor"), Before: before, After: after, Effect: plan.Neutral,
			Note: i18n.T("Con la FWDATA de 24 particiones el sensor del chip dice más que la tarjeta entera. El de la tarjeta completa sigue bien, y es el que Cefiro enseña.", "With the 24 partition FWDATA the chip's sensor says more than the whole card. The one for the whole card is still right, and it is the one Cefiro shows.")})
	}
}

// oneWay adds the row of the anti-rollback number, the only change that no other
// image can undo.
func (o *opinion) oneWay(now, next int) {
	if next <= now {
		return
	}
	o.change("one-way", plan.Change{Label: i18n.T("Número antirretroceso (ARB SVN)", "Anti-rollback number (ARB SVN)"), Before: i18n.Same(fmt.Sprint(now)), After: i18n.Same(fmt.Sprint(next)), Effect: plan.Loss,
		Note: i18n.F("Es un camino sin vuelta: con el número en %[1]d, igsc rechazará todas las FWDATA con uno menor, incluida la que llevas ahora.", "There is no way back: with the number at %[1]d, igsc will reject every FWDATA with a lower one, including the one you have now.", next)})
}

// hop suggests a stepping stone for the board whose images are known to clash.
func hop(g *model.GPU) string {
	if g.Device == b50 {
		return " (203.39, 203.41)"
	}
	return ""
}

// untested tells the changes nobody has reported. Known to work: any update of
// the public ones, 203.41 to 203.31, 203.31 to 203.30 and 203.31 to the 24 VF one.
func (c *current) untested(p *model.Profile, next int, now *version, q *model.Profile) bool {
	if now == nil || p == nil {
		return false
	}
	pair := [2]int{now.Minor, next}
	if c.g.Device == b50 {
		if q.Golden {
			return now.Minor != 31
		}
		if pair == [2]int{41, 31} || pair == [2]int{31, 30} {
			return false
		}
	}
	return p.Golden || next < now.Minor
}
