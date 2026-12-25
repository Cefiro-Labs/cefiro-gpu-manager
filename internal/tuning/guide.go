package tuning

import (
	"math"
	"strings"

	"cefiro-gpu-manager/internal/config"
	"cefiro-gpu-manager/internal/host"
	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
	"cefiro-gpu-manager/internal/platform"
	"cefiro-gpu-manager/internal/telemetry"
)

// patchURL is the project that publishes the modified driver.
const patchURL = "https://github.com/exzile/intel-arc-pro-fan-control"

// foreign reports whether the running xe did not come with the kernel.
func foreign(h host.Host) bool {
	s, _ := host.ReadString(h, "/sys/module/xe/taint")
	return strings.ContainsAny(s, "OE")
}

// signedOnly reports whether this kernel refuses drivers without a known signature.
func signedOnly(h host.Host) bool {
	enforce, _ := host.ReadString(h, "/sys/module/module/parameters/sig_enforce")
	lock, err := host.ReadString(h, "/sys/kernel/security/lockdown")
	if err != nil || lock == "" {
		lock, _ = host.ReadString(h, "/proc/1/root/sys/kernel/security/lockdown")
	}
	return enforce == "Y" || strings.Contains(lock, "[integrity]") || strings.Contains(lock, "[confidentiality]")
}

// Guide tells what may be wanted from a card and what each control takes on this
// machine. st is the state of the card, and saved what there is for it, or nil.
func Guide(h host.Host, g *model.GPU, profile *model.Profile, st *model.TuningState, saved *config.Card) *model.TuningGuide {
	out := &model.TuningGuide{Goals: []model.Goal{}, Needs: map[string][]model.Need{}}
	if !st.Available {
		out.Needs["card"] = cardNeeds(h, g)
		return out
	}
	boot := 0.0
	if saved != nil {
		boot = saved.BootPower
	}
	out.Goals = goals(g, profile, st, boot)
	power := powerNeeds(h, g, st)
	out.Needs["power"] = power
	out.Needs["hold"] = []model.Need{sensorNeed(h, g), {ID: "power", Status: status(st.PowerCap.Supported), Title: i18n.T("Que se pueda ajustar el consumo", "Power that can be adjusted"),
		Detail: i18n.T("Es lo que Cefiro baja para que la tarjeta no se caliente. Si falta, en «Consumo» pone cómo conseguirlo.", "It is what Cefiro lowers to keep the card from getting hot. If it is missing, \"Power\" tells how to get it.")}}
	out.Needs["temp"] = tempNeeds(h, g, profile, st)
	out.Needs["fan"] = fanNeeds(h, g, st)
	out.Needs["profile"] = []model.Need{kernelNeed(h, 6, 18, st.PowerProfile.Supported)}
	out.Needs["clock"] = []model.Need{{ID: "clocks", Status: status(st.ClockMax.Supported), Page: page(!st.ClockMax.Supported, "doctor"),
		Title: i18n.T("Que la tarjeta deje ajustar su frecuencia", "A card that lets its clock be adjusted"), Detail: st.ClockMax.Reason}}
	return out
}

func status(ok bool) model.NeedStatus {
	if ok {
		return model.NeedOK
	}
	return model.NeedMissing
}

func page(when bool, name string) string {
	if when {
		return name
	}
	return ""
}

// cardNeeds is what it takes for xe to drive a card that it does not.
func cardNeeds(h host.Host, g *model.GPU) (out []model.Need) {
	driver := pci.Driver(h, g.BDF)
	if driver == "xe" {
		return []model.Need{{ID: "healthy", Status: model.NeedMissing, Page: "doctor", Title: i18n.T("Una tarjeta que arranque bien", "A card that starts properly"),
			Detail: i18n.T("El diagnóstico dice qué le pasa y cómo recuperarla.", "The diagnosis tells what is wrong with it and how to recover it.")}}
	}
	major, minor, old := platform.TooOld(h, g.Device)
	if old {
		out = append(out, kernelNeed(h, major, minor, false))
	}
	switch {
	case driver != "":
		out = append(out, model.Need{ID: "driver", Status: model.NeedMissing, Page: "boot", Title: i18n.T("Que el host se quede con la tarjeta", "The host keeping the card"),
			Detail: i18n.T("Se elige en la página «Arranque», entera o repartida en particiones, y hace falta reiniciar.", "It is chosen on the \"Boot\" page, whole or split into partitions, and it takes a reboot.")})
	case !old:
		n := model.Need{ID: "driver", Status: model.NeedMissing, Page: "doctor", Title: i18n.T("Que el driver xe se haga cargo de la tarjeta", "The xe driver taking charge of the card"),
			Detail: i18n.T("Ahora no la lleva ningún driver. Si elegiste «Apartada», se cambia en la página «Arranque». Si no, mira el diagnóstico.",
				"No driver holds it now. If you chose \"Set aside\", that is changed on the \"Boot\" page. If not, see the diagnosis.")}
		if g.Override == "none" {
			n.Page = "boot"
		}
		out = append(out, n)
	}
	return out
}

// kernelNeed is a kernel of at least a version. there tells that what it brings is
// already on offer: distributions add things to older ones.
func kernelNeed(h host.Host, major, minor int, there bool) model.Need {
	release, enough := platform.Kernel(h, major, minor)
	n := model.Need{ID: "kernel", Status: status(enough || there), Title: i18n.F("Linux %d.%d o posterior", "Linux %d.%d or later", major, minor)}
	switch {
	case release == "":
		n.Detail = i18n.T("No se ha podido leer qué kernel tienes.", "Which kernel you have could not be read.")
		if !there {
			n.Status = model.NeedUnknown
		}
		return n
	case enough:
		n.Detail = i18n.F("Tienes el %s.", "You have %s.", release)
	case there:
		n.Detail = i18n.F("Tienes el %s, que ya lo trae.", "You have %s, which already brings it.", release)
	default:
		how, why, commands := platform.NewerKernel(h, major, minor)
		n.More = why
		n.Detail, n.Commands = join(i18n.F("Tienes el %s. ", "You have %s. ", release), how), commands
	}
	return n
}

func powerNeeds(h host.Host, g *model.GPU, st *model.TuningState) []model.Need {
	k := kernelNeed(h, 6, 17, st.PowerCap.Supported)
	n := model.Need{ID: "limit", Status: status(st.PowerCap.Supported), Title: i18n.T("Que la tarjeta deje ajustar su consumo", "A card that lets its power be adjusted")}
	switch {
	case st.PowerCap.Supported:
		n.Detail = i18n.F("Admite de %.0f a %.0f W.", "It takes %.0f to %.0f W.", st.PowerCap.Min, st.PowerCap.Max)
	case k.Status != model.NeedOK:
		n.Status, n.Detail = model.NeedUnknown, i18n.T("Se sabrá cuando tengas ese kernel.", "It will be known once you have that kernel.")
	default:
		n.Detail = st.PowerCap.Reason
		n.Page = page(powerFile(h, telemetry.Hwmon(h, g.BDF)) == "", "firmware")
	}
	out := []model.Need{k, n}
	for _, d := range []string{"/etc", "/usr/lib", "/lib"} {
		if h.Exists(d + "/systemd/system/multi-user.target.wants/lactd.service") {
			return append(out, model.Need{ID: "rival", Status: model.NeedWarn, Title: i18n.T("Que nadie más ajuste la tarjeta", "Nobody else adjusting the card"),
				Detail:   i18n.T("LACT está activado en este equipo y escribe los mismos valores: gana el último que llega. Quédate con uno de los dos.", "LACT is enabled on this machine and writes the same values: the last one to arrive wins. Keep only one of the two."),
				Commands: []string{"systemctl disable --now lactd"}})
		}
	}
	return out
}

func sensorNeed(h host.Host, g *model.GPU) model.Need {
	if read(h, g).sensor {
		return model.Need{ID: "sensor", Status: model.NeedOK, Title: i18n.T("Que se pueda leer la temperatura", "A temperature that can be read"), Detail: i18n.T("El kernel la publica.", "The kernel shows it.")}
	}
	n := kernelNeed(h, 6, 15, false)
	if n.Status == model.NeedOK {
		n = model.Need{ID: "sensor", Status: model.NeedMissing, Page: "doctor", Title: i18n.T("Que se pueda leer la temperatura", "A temperature that can be read"),
			Detail: i18n.T("Tu kernel debería publicarla y no lo hace. Mira el diagnóstico.", "Your kernel should show it and does not. See the diagnosis.")}
	}
	return n
}

// tempNeeds is about the limit that the card itself keeps.
func tempNeeds(h host.Host, g *model.GPU, p *model.Profile, st *model.TuningState) []model.Need {
	f := model.Need{ID: "fwdata", Status: model.NeedUnknown, Title: i18n.T("Un firmware que lo permita", "A firmware that allows it")}
	switch {
	case noRange(p) && g.Device == b50:
		f.Status, f.Page = model.NeedMissing, "firmware"
		f.Detail = i18n.T("Los datos de tu tarjeta no declaran ningún rango de temperatura. En la B50 solo lo hace la «golden» 203.37.", "The data of your card declares no temperature range. On the B50 only the \"golden\" 203.37 does.")
	case noRange(p):
		f.Status = model.NeedMissing
		f.Detail = i18n.T("Los datos de tu tarjeta no declaran ningún rango de temperatura, y no se conocen otros que lo hagan.", "The data of your card declares no temperature range, and none is known that does.")
	case p != nil && p.LimitsKnown:
		f.Status, f.Detail = model.NeedOK, i18n.F("El tuyo declara de %d a %d °C.", "Yours declares %d to %d °C.", p.TempMin, p.TempMax)
	default:
		f.Detail = i18n.T("No se sabe qué declara el tuyo: Cefiro no ha podido identificarlo, o su catálogo no lo tiene o tiene varios que no coinciden.", "What yours declares is not known: Cefiro could not identify it, or its catalogue does not have it or has several that disagree.")
	}
	d := model.Need{ID: "patch", Status: model.NeedOK, Title: i18n.T("Un driver xe modificado", "A modified xe driver"), Detail: i18n.T("Ya lo tienes.", "You already have it.")}
	if h.Exists(tempFile(g.BDF)) {
		return []model.Need{f, d}
	}
	d.Status, d.Link = model.NeedMissing, patchURL
	d.Detail = i18n.T("Ningún Linux oficial deja cambiarlo, tampoco el 7.5. Hay un parche de un usuario, sin respaldo de Intel ni de Linux, que Cefiro no instala: hay que compilar el driver, y cada actualización del kernel lo quita.",
		"No official Linux allows changing it, not even 7.5. There is a patch by a user, backed by neither Intel nor Linux, which Cefiro does not install: the driver has to be compiled, and every kernel update removes it.")
	switch {
	case g.Device == b50:
		d.Detail = join(d.Detail, i18n.T(" No hay constancia de que nadie lo haya probado en una B50.", " There is no record of anyone having tried it on a B50."))
	case g.Device == b70 && g.SubVendor == "8086":
		d.Detail = join(d.Detail, i18n.T(" Su autor cuenta que la B70 de Intel lo rechaza.", " Its author says that the Intel B70 refuses it."))
	}
	switch p, _ := platform.Detect(h); p {
	case model.TrueNAS, model.Unraid:
		d.Detail = join(d.Detail, i18n.T(" Además, tu sistema no está pensado para cambiarle el driver.", " Besides, your system is not meant to have its driver replaced."))
	case model.Proxmox:
		d.Detail = join(d.Detail, i18n.T(" Su instalador está hecho para Ubuntu 26.04: en Proxmox no funciona tal cual.", " Its installer is made for Ubuntu 26.04: on Proxmox it does not work as it is."))
	}
	out := []model.Need{f, d}
	if signedOnly(h) {
		out = append(out, model.Need{ID: "signature", Status: model.NeedMissing, Title: i18n.T("Un sistema que lo acepte", "A system that accepts it"),
			Detail: i18n.T("El tuyo solo carga drivers firmados, normalmente porque Secure Boot está activo, y ese no lo está. Tendrías que firmarlo tú.", "Yours only loads signed drivers, usually because Secure Boot is on, and that one is not signed. You would have to sign it yourself.")})
	}
	return out
}

func fanNeeds(h host.Host, g *model.GPU, st *model.TuningState) []model.Need {
	k := kernelNeed(h, 7, 5, st.Fan.Supported)
	if modifiedFan(h) && len(read(h, g).fans) > 0 {
		return []model.Need{k, {ID: "official", Status: model.NeedMissing, Title: i18n.T("El driver xe oficial", "The official xe driver"), Detail: st.Fan.Reason}}
	}
	t := model.Need{ID: "table", Status: status(st.Fan.Supported), Title: i18n.T("Que la tarjeta deje leer su curva de fábrica", "A card that lets its factory curve be read")}
	switch {
	case st.Fan.Supported:
		t.Detail = i18n.T("La tuya lo permite.", "Yours does.")
	case k.Status == model.NeedOK:
		t.Page, t.Detail = "firmware", i18n.T("La tuya no lo hace. Prueba a actualizar su programa interno (FW code).", "Yours does not. Try updating its internal program (FW code).")
	default:
		t.Status, t.Detail = model.NeedUnknown, i18n.T("Se sabrá cuando tengas ese kernel.", "It will be known once you have that kernel.")
	}
	return []model.Need{k, t}
}

const b60, b70 = "e211", "e223"

// known is what has been measured on a model with its usual limit.
type known struct {
	watts      float64 // its usual limit
	cool, save int     // W
	coolText   i18n.Text
	saveText   i18n.Text
}

var measured = map[string]known{
	b60: {200, 160, 140, i18n.T("En los juegos que se han medido, una B60 gasta entre 119 y 162 W, así que casi no se nota. Con otros trabajos no hay medidas publicadas.", "In the games that have been measured a B60 draws 119 to 162 W, so it is hardly noticeable. There are no published figures for other work."), i18n.Text{}},
	b70: {230, 180, 165, i18n.T("Un usuario de una B70 midió un 3 % menos de velocidad con modelos de IA y entre 6 y 9 °C menos.", "One B70 owner measured 3 % less speed with AI models, and 6 to 9 °C less."),
		i18n.T("Un usuario de una B70 midió un 16 % menos de velocidad con modelos de IA densos, y nada con los de tipo MoE.", "One B70 owner measured 16 % less speed with dense AI models, and none with MoE ones.")},
	b50: {70, 60, 45, i18n.Text{}, i18n.Text{}},
}

// goals are the ways of using a card that make sense for most people. What this
// card or kernel cannot do is left out. boot is the power limit that the card had
// before Cefiro lowered it, or 0.
func goals(g *model.GPU, profile *model.Profile, st *model.TuningState, boot float64) []model.Goal {
	out := []model.Goal{}
	if t := st.Hold.Advised; st.Hold.Supported {
		x := model.Goal{ID: "temp", Title: i18n.F("Mantenerla en unos %d °C como mucho", "Keep it at about %d °C at most", t), Config: model.TuningConfig{HoldTemp: &t},
			Text: i18n.T("Cefiro vigila la temperatura y baja el consumo solo cuando hace falta. Mientras no se caliente, rinde igual.", "Cefiro watches the temperature and lowers the power only when needed. While it is not hot, it is just as fast.")}
		if Brakes(g, profile) {
			x.Title = i18n.T("Alejarla del freno de los 60 °C", "Keep it away from the slowdown at 60 °C")
			x.Text = i18n.F("Con el firmware que tienes, la B50 puede caer a 400 MHz hacia los 60 °C, según varios usuarios. Cefiro baja el consumo, hasta la mitad si hace falta, para dejarla en unos %d °C. Al empezar un trabajo fuerte puede llegar a los 60 °C durante unos minutos.",
				"With the firmware you have, the B50 may drop to 400 MHz at about 60 °C, according to several owners. Cefiro lowers the power, down to half if needed, to leave it at about %d °C. When heavy work starts it may still reach 60 °C for a few minutes.", t)
		}
		out = append(out, x)
	}
	if st.PowerCap.Supported {
		usual := st.PowerCap.Default
		// A board may boot below what is usual for its model.
		if st.Desired == nil || st.Desired.PowerCap == nil {
			usual = min(usual, st.PowerCap.Value)
		} else if boot >= float64(*st.Desired.PowerCap) {
			usual = min(usual, boot)
		}
		k := measured[g.Device]
		if math.Abs(k.watts-usual) > 5 {
			round5 := func(w float64) int { return int(math.Round(w/5)) * 5 }
			k = known{usual, round5(usual * 0.8), round5(usual * 0.7), i18n.Text{}, i18n.Text{}}
		}
		unmeasured := i18n.T("No hay medidas publicadas de cuánta velocidad cuesta en tu tarjeta: pruébalo con lo que hagas.", "There are no published figures of what it costs in speed on your card: try it with your own work.")
		add := func(id string, watts int, title i18n.Text, about i18n.Text, profile string) {
			if float64(watts) < st.PowerCap.Min || float64(watts) >= usual {
				return
			}
			if about == (i18n.Text{}) {
				about = unmeasured
			}
			out = append(out, model.Goal{ID: id, Title: title, Text: join(i18n.F("Límite de %d W en vez de %.0f. ", "A limit of %d W instead of %.0f. ", watts, usual), about), Config: model.TuningConfig{PowerCap: &watts, PowerProfile: profile}})
		}
		saving := ""
		if st.PowerProfile.Supported {
			saving = "power_saving"
		}
		cooler := i18n.T("Menos calor", "Less heat")
		if k.coolText != (i18n.Text{}) {
			cooler = i18n.T("Más fresca y casi igual de rápida", "Cooler and almost as fast")
		}
		add("cool", k.cool, cooler, k.coolText, "")
		add("save", k.save, i18n.T("Gastar menos", "Use less power"), k.saveText, saving)
	}
	full := model.Goal{ID: "full", Title: i18n.T("Todo el rendimiento", "Full performance"), Text: i18n.T("Los valores de fábrica, sin ningún límite añadido", "The factory values, with no added limit")}
	if Brakes(g, profile) {
		full.Title = i18n.T("Valores de fábrica", "Factory values")
		full.Text = i18n.T("Sin ningún límite añadido. Con trabajos largos puede rendir menos, por el freno de los 60 °C.", "No added limit. With long work it may be slower, because of the slowdown at 60 °C.")
	}
	return append(out, full)
}
