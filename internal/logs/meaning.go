package logs

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"regexp/syntax"
	"strings"

	"cefiro-gpu-manager/internal/i18n"
	"cefiro-gpu-manager/internal/model"
)

// catalogue says what the messages mean. Each pattern was taken from the source of the
// kernel (6.17 to 7.4), of QEMU, of Proxmox or of fwupd. The first that fits is the one.
//
//go:embed catalogue.json
var catalogue []byte

// known is a message that somebody has explained.
type known struct {
	id, level string
	model.LogMeaning
	// unsure is its text for a line that does not say whose it is, when it needs another.
	unsure i18n.Text
	re     *regexp.Regexp
	// minor: only the lines that the kernel itself does not take for an error. From 7.3
	// it writes the same words for a small notice and for a real fault.
	minor bool
	// needs are texts of which one at least is in any line that fits: looking for them
	// is much quicker than trying two hundred patterns.
	needs []string
}

// meaning is what it says of the card, or of one that may be another. id is its key.
func (k *known) meaning(unsure bool) (id string, m model.LogMeaning) {
	if !unsure || k.unsure.Empty() {
		return k.id, k.LogMeaning
	}
	m = k.LogMeaning
	m.Text = k.unsure
	return k.id + "?", m
}

// topic groups the messages by what they are about.
func (k *known) topic() string { t, _, _ := strings.Cut(k.id, "."); return t }

var messages = func() []*known {
	var list []struct {
		ID       string    `json:"id"`
		Level    string    `json:"level"`
		Harmless bool      `json:"harmless"`
		RE       string    `json:"re"`
		Text     i18n.Text `json:"text"`
		Unsure   i18n.Text `json:"unsure"`
		Do       i18n.Text `json:"do"`
		Page     string    `json:"page"`
		Minor    bool      `json:"minor"`
	}
	if err := json.Unmarshal(catalogue, &list); err != nil {
		panic(err)
	}
	var out []*known
	for _, x := range list {
		k := &known{id: x.ID, level: x.Level, minor: x.Minor, unsure: x.Unsure, re: regexp.MustCompile(x.RE),
			LogMeaning: model.LogMeaning{Text: x.Text, Do: x.Do, Harmless: x.Harmless, Page: x.Page}}
		if t, err := syntax.Parse(x.RE, syntax.Perl); err == nil {
			k.needs = needs(t)
		}
		out = append(out, k)
	}
	return out
}()

// needs finds texts of which any line that fits has one, or nil if there are none.
func needs(t *syntax.Regexp) []string {
	switch t.Op {
	case syntax.OpLiteral:
		if t.Flags&syntax.FoldCase == 0 {
			return []string{string(t.Rune)}
		}
	case syntax.OpCapture, syntax.OpPlus:
		return needs(t.Sub[0])
	case syntax.OpConcat: // the one that rules out the most
		var best []string
		for _, s := range t.Sub {
			if n := needs(s); n != nil && (best == nil || shortest(n) > shortest(best)) {
				best = n
			}
		}
		return best
	case syntax.OpAlternate:
		var all []string
		for _, s := range t.Sub {
			n := needs(s)
			if n == nil {
				return nil
			}
			all = append(all, n...)
		}
		return all
	}
	return nil
}

func shortest(l []string) int {
	n := len(l[0])
	for _, s := range l {
		n = min(n, len(s))
	}
	return n
}

// explain finds what is known about a message, nil when nothing is. prio is that of
// syslog: 3 is an error, 4 a warning.
func explain(text string, prio int) *known {
	for _, k := range messages {
		if (!k.minor || prio > 3) && k.fits(text) {
			return k
		}
	}
	return nil
}

func (k *known) fits(text string) bool {
	if k.needs != nil {
		found := false
		for _, n := range k.needs {
			if found = strings.Contains(text, n); found {
				break
			}
		}
		if !found {
			return false
		}
	}
	return k.re.MatchString(text)
}
