package boot

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/host"
)

// param is a kernel parameter.
type param struct {
	key, val string
	// list: the key takes several values separated by commas, which other people
	// may be using too ("pci=realloc,noats").
	list bool
	// against are the values of a list that contradict this one.
	against []string
}

// String shows the parameter as it is written.
func (p param) String() string {
	if p.val == "" {
		return p.key
	}
	return p.key + "=" + p.val
}

// edit is a change in the kernel command line.
type edit struct {
	param
	on bool
}

var errQuotes = errors.New("unbalanced quotes")

// norm makes names comparable: the kernel takes "-" and "_" as the same.
func norm(key string) string { return strings.ReplaceAll(key, "-", "_") }

// token splits "key=a,b" into its name and its values, without the quotes.
func token(t string) (key string, vals []string) {
	key, v, ok := strings.Cut(t, "=")
	if ok {
		vals = strings.Split(strings.Trim(v, `\"`), ",")
	}
	return strings.Trim(key, `\"`), vals
}

// in reports whether a token carries the parameter.
func (p param) in(t string) bool {
	key, vals := token(t)
	if norm(key) != norm(p.key) {
		return false
	}
	if p.val == "" {
		return len(vals) == 0
	}
	for v := range strings.SplitSeq(p.val, ",") {
		if !slices.Contains(vals, v) {
			return false
		}
	}
	return true
}

// tokens finds the parameters of a command line: pairs of start and end. Double
// quotes protect spaces, as in the kernel.
func tokens(line string) ([][2]int, error) {
	var out [][2]int
	start, quoted := -1, false
	for i, c := range line {
		switch {
		case c == '"':
			quoted = !quoted
			if start < 0 {
				start = i
			}
		case !quoted && (c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			if start >= 0 {
				out = append(out, [2]int{start, i})
			}
			start = -1
		case start < 0:
			start = i
		}
	}
	if quoted {
		return nil, errQuotes
	}
	if start >= 0 {
		out = append(out, [2]int{start, len(line)})
	}
	return out, nil
}

// tokensLoose parses a command line even if a double quote is left unclosed,
// matching the Linux kernel's next_arg() behavior for read-only inspection.
func tokensLoose(line string) [][2]int {
	if ts, err := tokens(line); err == nil {
		return ts
	}
	var out [][2]int
	start, quoted := -1, false
	for i, c := range line {
		switch {
		case c == '"':
			quoted = !quoted
			if start < 0 {
				start = i
			}
		case !quoted && (c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			if start >= 0 {
				out = append(out, [2]int{start, i})
			}
			start = -1
		case start < 0:
			start = i
		}
	}
	if start >= 0 {
		out = append(out, [2]int{start, len(line)})
	}
	return out
}

// Recovery reports whether this boot asks Cefiro to skip automatic changes.
func Recovery(h host.Host) bool { return isOff(text(h, "/proc/cmdline")) }

// isOff reports whether cefiro-gpu-manager.off=1 (or underscore variant) is set on line,
// even when the command line has malformed quoting.
func isOff(line string) bool {
	if has(line, off) {
		return true
	}
	for _, f := range strings.Fields(line) {
		if off.in(strings.Trim(f, `"`)) {
			return true
		}
	}
	return false
}

// has reports whether a command line carries a parameter.
func has(line string, p param) bool {
	ts := tokensLoose(line)
	return slices.ContainsFunc(ts, func(t [2]int) bool { return p.in(line[t[0]:t[1]]) })
}

// values lists everything given to a key, in order.
func values(line, key string) []string {
	var out []string
	for _, t := range tokensLoose(line) {
		if k, v := token(line[t[0]:t[1]]); norm(k) == norm(key) {
			out = append(out, v...)
		}
	}
	return out
}

// apply edits a command line in place. Whatever is not being changed keeps its
// place, its spacing and its quotes.
func apply(line string, edits []edit) (string, error) {
	for _, e := range edits {
		var err error
		if e.on {
			line, err = add(line, e.param)
		} else {
			line, err = rewrite(line, func(t string) string { return drop(t, e.param) })
		}
		if err != nil {
			return "", err
		}
	}
	return line, nil
}

// rewrite passes every parameter to f. An empty answer removes it, together with
// the space before it.
func rewrite(line string, f func(string) string) (string, error) {
	ts, err := tokens(line)
	if err != nil || len(ts) == 0 {
		return line, err
	}
	var b strings.Builder
	b.WriteString(line[:ts[0][0]])
	first := true
	for i, t := range ts {
		now := f(line[t[0]:t[1]])
		if now == "" {
			continue
		}
		if !first {
			b.WriteString(line[ts[i-1][1]:t[0]])
		}
		b.WriteString(now)
		first = false
	}
	b.WriteString(line[ts[len(ts)-1][1]:])
	return b.String(), nil
}

func drop(t string, p param) string {
	if !p.in(t) {
		return t
	}
	key, vals := token(t)
	if p.list {
		gone := strings.Split(p.val, ",")
		if vals = slices.DeleteFunc(vals, func(v string) bool { return slices.Contains(gone, v) }); len(vals) > 0 {
			return key + "=" + strings.Join(vals, ",")
		}
	}
	return ""
}

func add(line string, p param) (string, error) {
	if _, err := tokens(line); err != nil || has(line, p) {
		return line, err
	}
	done := false
	line, err := rewrite(line, func(t string) string {
		key, vals := token(t)
		if norm(key) != norm(p.key) {
			return t
		}
		if p.list {
			vals = slices.DeleteFunc(vals, func(v string) bool { return v == "" || slices.Contains(p.against, v) })
			if done {
				if len(vals) == 0 {
					return ""
				}
				return key + "=" + strings.Join(vals, ",")
			}
			done = true
			for v := range strings.SplitSeq(p.val, ",") {
				if !slices.Contains(vals, v) {
					vals = append(vals, v)
				}
			}
			return key + "=" + strings.Join(vals, ",")
		}
		if done {
			return ""
		}
		done = true
		return p.String()
	})
	if err != nil || done {
		return line, err
	}
	// What follows "--" is for init, not for the kernel.
	ts, _ := tokens(line)
	at, sep := len(line), " "
	for i, t := range ts {
		if line[t[0]:t[1]] == "--" {
			return line[:t[0]] + p.String() + " " + line[t[0]:], nil
		}
		if i == len(ts)-1 {
			at = t[1]
		}
	}
	if len(ts) == 0 {
		at, sep = 0, ""
	}
	return line[:at] + sep + p.String() + line[at:], nil
}

// value is where a shell assignment keeps its text.
type value struct {
	from, to int  // without the quotes
	quote    byte // 0 when there are none
	// more: it adds to a previous value ("+=" or a reference to itself).
	more bool
}

// assignments finds every assignment of a variable in a shell file, such as
// /etc/default/grub. It understands what it can edit safely and refuses the rest.
func assignments(text, name string) ([]value, error) {
	var out []value
	self := regexp.MustCompile(`\$\{?` + name + `\b`)
	for i := 0; i < len(text); {
		j := i
		for j < len(text) && (text[j] == ' ' || text[j] == '\t') {
			j++
		}
		rest := text[j:]
		if r, ok := strings.CutPrefix(rest, "export "); ok {
			j += len(rest) - len(strings.TrimLeft(r, " \t"))
			rest = text[j:]
		}
		op := ""
		if r, ok := strings.CutPrefix(rest, name); ok {
			if strings.HasPrefix(r, "+=") {
				op = "+="
			} else if strings.HasPrefix(r, "=") {
				op = "="
			}
		}
		if op == "" {
			next, err := statement(text, i)
			if err != nil {
				return nil, err
			}
			i = next
			continue
		}
		v := value{from: j + len(name) + len(op)}
		end := v.from
		switch {
		case end < len(text) && (text[end] == '"' || text[end] == '\''):
			v.quote = text[end]
			v.from++
			for end++; end < len(text) && text[end] != v.quote; end++ {
				if text[end] == '\\' && v.quote == '"' {
					end++
				}
			}
			if end >= len(text) {
				return nil, errQuotes
			}
			v.to = end
			end++
			if end < len(text) && strings.IndexByte(" \t\r\n;", text[end]) < 0 {
				return nil, errors.New("unusual quoting")
			}
		default:
			for end < len(text) && strings.IndexByte(" \t\r\n;", text[end]) < 0 {
				if strings.IndexByte("\"'\\`", text[end]) >= 0 {
					return nil, errors.New("unusual quoting")
				}
				end++
			}
			v.to = end
		}
		v.more = op == "+=" || self.MatchString(text[v.from:v.to])
		out = append(out, v)
		next, err := statement(text, end)
		if err != nil {
			return nil, err
		}
		i = next
	}
	return out, nil
}

// statement returns where the next line begins, minding the quotes that span
// several lines.
func statement(text string, i int) (int, error) {
	quote := byte(0)
	for ; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'' || c == '`':
			quote = c
		case c == '\n':
			return i + 1, nil
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;", text[i-1]) >= 0):
			if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
				return i + n + 1, nil
			}
			return len(text), nil
		}
	}
	if quote != 0 {
		return 0, errQuotes
	}
	return len(text), nil
}

// replace puts a new text in an assignment, quoting it if it now needs to.
func (v value) replace(text, now string) string {
	if v.quote == 0 && strings.ContainsAny(now, " \t") {
		now = `"` + now + `"`
	}
	return text[:v.from] + now + text[v.to:]
}

// The variables of /etc/default/grub. The first one also reaches the recovery
// entries, so new parameters go to the second.
const (
	grubAll     = "GRUB_CMDLINE_LINUX"
	grubDefault = "GRUB_CMDLINE_LINUX_DEFAULT"
)

// source is a text file that holds kernel parameters.
type source struct{ path, text string }

// editGrub changes the files that GRUB's configuration is generated from: the
// first is /etc/default/grub, the others override it in order.
func editGrub(files []source, edits []edit) ([]source, error) {
	files = slices.Clone(files)
	each := func(f func(text string, v value) (string, error)) error {
		for i := range files {
			for _, name := range []string{grubAll, grubDefault} {
				vs, err := assignments(files[i].text, name)
				if err != nil {
					return err
				}
				for _, v := range slices.Backward(vs) {
					now, err := f(files[i].text, v)
					if err != nil {
						return err
					}
					files[i].text = now
				}
			}
		}
		return nil
	}
	for _, e := range edits {
		if !e.on {
			err := each(func(text string, v value) (string, error) {
				now, err := apply(text[v.from:v.to], []edit{e})
				return v.replace(text, now), err
			})
			if err != nil {
				return nil, err
			}
			continue
		}
		type slot struct {
			file    int
			at      value
			merge   bool
			present bool
		}
		state := map[string]*slot{grubAll: {file: -1}, grubDefault: {file: -1}}
		for i, f := range files {
			for _, name := range []string{grubAll, grubDefault} {
				vs, err := assignments(f.text, name)
				if err != nil {
					return nil, err
				}
				st := state[name]
				for _, v := range vs {
					body := f.text[v.from:v.to]
					if !v.more {
						st.present = false
						st.merge = false
						if name == grubDefault {
							st.file, st.at = i, v
						} else {
							st.file = -1
						}
					}
					st.present = st.present || has(body, e.param)
					if values(body, e.key) != nil {
						st.file, st.at, st.merge = i, v, true
					}
				}
			}
		}
		if state[grubAll].present || state[grubDefault].present {
			continue
		}
		file, at := -1, value{}
		switch {
		case state[grubDefault].merge:
			file, at = state[grubDefault].file, state[grubDefault].at
		case state[grubAll].merge:
			file, at = state[grubAll].file, state[grubAll].at
		case state[grubDefault].file >= 0:
			file, at = state[grubDefault].file, state[grubDefault].at
		}
		if file < 0 {
			t := files[0].text
			if t != "" && !strings.HasSuffix(t, "\n") {
				t += "\n"
			}
			files[0].text = t + grubDefault + `="` + e.String() + "\"\n"
			continue
		}
		t := files[file].text
		now, err := add(t[at.from:at.to], e.param)
		if err != nil {
			return nil, err
		}
		files[file].text = at.replace(t, now)
	}
	return files, nil
}

// editLines changes the parameters on the lines that pick chooses, which returns
// where they begin (or -1).
func editLines(text string, edits []edit, pick func(line string) int) (string, error) {
	var b strings.Builder
	for l := range strings.Lines(text) {
		at := pick(l)
		if at < 0 {
			b.WriteString(l)
			continue
		}
		now, err := apply(l[at:], edits)
		if err != nil {
			return "", err
		}
		b.WriteString(l[:at])
		if at > 0 && strings.TrimSpace(now) != "" && !strings.ContainsAny(l[at-1:at], " \t") && !strings.ContainsAny(now[:1], " \t") {
			b.WriteByte(' ')
		}
		b.WriteString(now)
	}
	return b.String(), nil
}
