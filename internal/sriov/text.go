package sriov

import (
	"fmt"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// msg is i18n.F for arguments that may themselves be translated.
func msg(es, en string, args ...any) i18n.Text {
	a, b := slices.Clone(args), slices.Clone(args)
	for i, x := range args {
		if t, ok := x.(i18n.Text); ok {
			a[i], b[i] = t.ES, t.EN
		}
	}
	return i18n.Text{ES: fmt.Sprintf(es, a...), EN: fmt.Sprintf(en, b...)}
}

// decimal writes a number with one decimal at most, or two, with each language's mark.
func decimal(f float64, most int) i18n.Text {
	s := strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.*f", most, f), "0"), ".")
	return i18n.T(strings.Replace(s, ".", ",", 1), s)
}

// Size writes an amount of memory, with the same decimals as the page: see mib in format.ts.
func Size(n int64) i18n.Text {
	if n < 0 {
		return i18n.T("una cantidad desconocida", "an unknown amount")
	}
	if n < 1024*mib {
		return i18n.F("%d MiB", "%d MiB", n/mib)
	}
	most := 1
	if n < 10*1024*mib {
		most = 2
	}
	return msg("%s GiB", "%s GiB", decimal(float64(n)/float64(1024*mib), most))
}

// span writes a time given in milliseconds.
func span(ms float64) i18n.Text {
	if ms < 1 {
		return i18n.F("%.0f µs", "%.0f µs", ms*1000)
	}
	if ms < 1000 {
		return msg("%s ms", "%s ms", decimal(ms, 1))
	}
	return msg("%s s", "%s s", decimal(ms/1000, 1))
}

// function names the host or a VF at the start of a sentence.
func function(fn int) i18n.Text {
	if fn == 0 {
		return i18n.T("El host", "The host")
	}
	return i18n.F("La partición %d", "Partition %d", fn)
}

// turnText describes a quantum and a timeout, or tells that they have no limit.
func turnText(eq, pt int) i18n.Text {
	if eq < 0 || pt < 0 {
		return i18n.T("un turno desconocido", "an unknown turn")
	}
	turn, stop := i18n.T("turno sin límite", "endless turn"), i18n.T("sin tope", "no cutoff")
	if eq > 0 {
		turn = msg("turno de %s", "%s turn", span(float64(eq)))
	}
	if pt > 0 {
		stop = msg("tope de %s", "%s cutoff", span(float64(pt)/1000))
	}
	return msg("%s y %s", "%s and %s", turn, stop)
}

// TurnsText lists the turns of a split.
func TurnsText(c model.SRIOVConfig) i18n.Text {
	return together(c, func(fn int) i18n.Text { return turnText(turns(c, fn)) })
}

// Sizes sums a split up: how many partitions and how much VRAM each one has.
func Sizes(c model.SRIOVConfig) i18n.Text {
	n, first := len(c.VFs), int64(0)
	if n > 0 {
		first = c.VFs[0].VRAMMiB
	}
	if first == 0 {
		return i18n.F("%d", "%d", n)
	}
	size := func(v model.VFConfig) i18n.Text { return Size(v.VRAMMiB * mib) }
	if n == 1 {
		return msg("1 de %s", "1 of %s", size(c.VFs[0]))
	}
	if !slices.ContainsFunc(c.VFs, func(v model.VFConfig) bool { return v.VRAMMiB != first }) {
		return msg("%d de %s", "%d of %s", n, size(c.VFs[0]))
	}
	var es, en []string
	for _, v := range c.VFs {
		es, en = append(es, size(v).ES), append(en, size(v).EN)
	}
	return msg("%d: %s", "%d: %s", n, i18n.T(i18n.And(es, " y "), i18n.And(en, " and ")))
}

// SplitText lists the turns and the VRAM of a split, as exactly as it takes to make it
// again by hand.
func SplitText(c model.SRIOVConfig) i18n.Text {
	return together(c, func(fn int) i18n.Text {
		t := turnText(turns(c, fn))
		if fn == 0 {
			return t
		}
		vram := i18n.F("%d MiB", "%d MiB", c.VFs[fn-1].VRAMMiB)
		if c.VFs[fn-1].VRAMMiB%1024 == 0 {
			vram = Size(c.VFs[fn-1].VRAMMiB * mib)
		}
		return msg("%s de VRAM, %s", "%s of VRAM, %s", vram, t)
	})
}

// together writes a sentence for the host and one for each group of VFs of which the
// same is said.
func together(c model.SRIOVConfig, say func(fn int) i18n.Text) i18n.Text {
	out := msg("El host: %s.", "The host: %s.", say(0))
	for fn := 1; fn <= len(c.VFs); fn++ {
		t := say(fn)
		var ns []int
		for k := 1; k <= len(c.VFs); k++ {
			if say(k) == t {
				ns = append(ns, k)
			}
		}
		if ns[0] == fn {
			out = msg("%s %s: %s.", "%s %s: %s.", out, vfs(ns), t)
		}
	}
	return out
}

// purpose says what a VF is for, given its driver.
func purpose(driver string) i18n.Text {
	switch use(driver) {
	case "vfio-pci":
		return i18n.T("reservada para una VM", "reserved for a VM")
	case "none":
		return i18n.T("sin asignar", "unassigned")
	}
	return i18n.T("disponible para el host y sus contenedores", "available to the host and its containers")
}

// vfs writes "Partición 2" or "Particiones 1, 2 y 3".
func vfs(ns []int) i18n.Text {
	var s []string
	for _, n := range ns {
		s = append(s, fmt.Sprint(n))
	}
	t := i18n.T("Particiones ", "Partitions ")
	if len(ns) == 1 {
		t = i18n.T("Partición ", "Partition ")
	}
	return i18n.T(t.ES+i18n.And(s, " y "), t.EN+i18n.And(s, " and "))
}
