// Package i18n carries every user-facing message in both languages at once, so
// that a plan or a warning is written, reviewed and shipped as a single value.
package i18n

import (
	"fmt"
	"strings"
)

// Text is a message in Spanish and English. The UI picks one.
type Text struct {
	ES string `json:"es"`
	EN string `json:"en"`
}

// T builds a Text from its Spanish and English versions.
func T(es, en string) Text { return Text{ES: es, EN: en} }

// F builds a Text applying the same arguments to both versions.
func F(es, en string, args ...any) Text {
	return Text{ES: fmt.Sprintf(es, args...), EN: fmt.Sprintf(en, args...)}
}

// Same builds a Text that reads the same in both languages (versions, paths).
func Same(s string) Text { return Text{ES: s, EN: s} }

// And joins the parts of a list: "a, b y c". The caller gives the conjunction.
func And(s []string, and string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + and + s[len(s)-1]
}

// Partitions counts them: "1 partición", "3 particiones".
func Partitions(n int) Text {
	if n == 1 {
		return T("1 partición", "1 partition")
	}
	return F("%[1]d particiones", "%[1]d partitions", n)
}

// Empty reports whether there is nothing to show.
func (t Text) Empty() bool { return t.ES == "" && t.EN == "" }

// Error lets a Text travel as an error without losing its translations.
type Error struct{ Text }

func (e *Error) Error() string { return e.EN }

// Err builds a translated error.
func Err(es, en string, args ...any) error { return &Error{F(es, en, args...)} }

// Because says what an error got in the way of. The error can still be told by errors.Is.
func Because(es, en string, err error) error {
	t := FromError(err)
	return &because{&Error{T(es+": "+t.ES, en+": "+t.EN)}, err}
}

type because struct{ said, cause error }

func (b *because) Error() string   { return b.said.Error() }
func (b *because) Unwrap() []error { return []error{b.said, b.cause} }

// FromError recovers the translated text of an error, or shows it as is.
func FromError(err error) Text {
	if err == nil {
		return Text{}
	}
	var te *Error
	if as(err, &te) {
		return te.Text
	}
	return Same(err.Error())
}
