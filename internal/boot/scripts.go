package boot

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"cefiro-gpu-manager/internal/model"
	"cefiro-gpu-manager/internal/pci"
)

// What the scripts of others do to a card. They are only read, never run. Being sure of it
// ends with somebody's script disabled, so that takes a write that can be followed whole: it
// runs for certain, and names the card. Everything else is a doubt, which is only shown.

var (
	goesOn = regexp.MustCompile(`\\\r?\n[ \t]*`)

	// assign finds NAME=value. One that is the answer of a command takes the rest of the line.
	assign = regexp.MustCompile("(?m)(?:^|[\\s;&|(])([A-Za-z_]\\w*)=(\"?\\$\\(.*|\"?`.*|\"[^\"\n]*\"|'[^'\n]*'|[^\\s;&|\"'()]*)")
	loop   = regexp.MustCompile(`\bfor\s+([A-Za-z_]\w*)\s+in\s+([^;\n]*)`)
	use    = regexp.MustCompile(`\$(?:([A-Za-z_]\w*)|\{([A-Za-z_]\w*)(?::?-([^}]*))?\})`)

	// put is a command that writes one word in a file.
	put = regexp.MustCompile(`(?:echo|printf)(?:\s+-\w+)*\s+("[^"]*"|'[^']*'|[^\s;|&<>"']+)\s*(?:1?>\|?|\|\s*(?:sudo\s+)?tee(?:\s+-\S+)*\s)\s*((?:"[^"]*"|'[^']*'|\$\([^()]*\)|[^\s;|&<>()"'])+)`)
	// exists is a condition about a file.
	exists = regexp.MustCompile(`(?:\bif\s+)?(?:\[\[?\s+-[edfrw]\s+("[^"]*"|[^\s"]+)\s+\]\]?|\btest\s+-[edfrw]\s+("[^"]*"|[^\s";&|]+))\s*(?:&&|;\s*then\b|$)`)
	// unless finds what may keep the rest of a line from running, or make it something else.
	unless = regexp.MustCompile(`&&|\|\||["'<\x60]|\$\(|\b(?:if|elif|else|while|until|case|exit|return)\b`)
	// message is a text with nothing to work out.
	message = regexp.MustCompile("\"[^\"$`]*\"|'[^']*'")
	number  = regexp.MustCompile(`\$\{?[\d@*]`)
	alone0  = regexp.MustCompile(`(?:^|\s)0+(?:\s|$)`)

	turns = regexp.MustCompile(`^\s*(?:elif|else)\b`)
	here  = regexp.MustCompile(`(?:^|[^<])<<-?\s*["'\\]?(\w+)`)
	// jumps leave what comes next without running. A module that cannot be loaded is not a choice.
	jumps = regexp.MustCompile(`(?:^|[\s;&|{(])(?:exit|return|break|continue|exec)\b`)
	fails = regexp.MustCompile(`^\s*modprobe\s[^;&|]*\|\|\s*(?:exit|return)\s+[1-9]\d*\s*$`)
	// hangs is a condition that goes on in the next line.
	hangs = regexp.MustCompile(`(?:&&|\|\|)\s*[{(]?\s*$`)
	// oneRun is what may come before a script in a command that runs it, just like that.
	oneRun = regexp.MustCompile(`^\s*(?:Exec\w+\s*=\s*[-@:+!]*)?(?:(?:sleep\s+\w+\s*(?:&&|;)|(?:/usr)?(?:/bin/)?(?:nohup|sudo|env|bash|sh)(?:\s+-c)?)\s+["']?)*(?:(?:/usr)?/bin)?["']?$`)
	// depend finds what makes a unit run or not, or changes what its commands get.
	depend = regexp.MustCompile(`(?m)^\s*(?:(?:Condition|Assert)\w+\s*=\s*[^/\s]|(?:Condition|Assert)\w+\s*=\s*/(?:[^s]|s[^y])|Environment)|^\s*Exec(?:Condition\s*=|\w+\s*=\s*$)`)
	// found is what a script does to find a device that it does not name.
	found  = regexp.MustCompile("\\$\\(|`|/drivers/|/sys/class/|(?m)^\\s*cd\\s")
	shellC = regexp.MustCompile(`(?:^|[\s/])(?:ba|da|z|k|a)?sh\s+-\w*c\s+(["'])`)

	function = regexp.MustCompile(`^\s*(?:function\s+([\w-]+)\s*(?:\(\s*\))?|([\w-]+)\s*\(\s*\))\s*\{?(.*)$`)
	caseOf   = regexp.MustCompile(`^\s*case\s+(.+?)\s+in\b(.*)$`)
	argument = regexp.MustCompile(`^"?\$(?:1|\{1(?::?-([^}"]*))?\})"?$`)
	arm      = regexp.MustCompile(`^\s*\(?\s*([^()\s][^()]*?)\s*\)(.*)$`)
	shifts   = regexp.MustCompile(`(?m)(?:^|[\s;&|])(?:(?:shift|getopts)\b|set\s+(?:--(?:\s|$)|[^-+\s]))`)
	// itself is a script that runs itself again, with other arguments.
	itself = regexp.MustCompile(`(?m)(?:^|[;&|)]|\b(?:then|do|else|exec)\b)\s*(?:ba|da)?(?:sh\s+)?"?\$(?:0\b|\{0\})`)
	// looks finds the ways to read an attribute, and names one that is kept in a variable.
	looks     = regexp.MustCompile(`(?:\b(?:cat|ls|stat|test\s+(?:!\s+)?-\w|grep\s+\S+)|\[\[?\s+(?:!\s+)?-\w|<)\s*["']?[^\s;|&<>"']*sriov_numvfs`)
	names     = regexp.MustCompile(`^\s*(?:(?:export|local|readonly)\s+)?\w+=\S*sriov_numvfs["']?\s*$`)
	redirects = regexp.MustCompile(`^\s*(?:(?:[12&]?>>?|2>&1)\s*[^\s;|&]*\s*)*&?\s*$`)
	// gone is leaving because something failed.
	gone = regexp.MustCompile(`\bexit\s+[1-9]\d*\b`)
	// setting is a variable compared with a word, as a switch would be.
	setting = regexp.MustCompile(`(?:\[|\btest)\s+(?:!\s+)?"?\$\{?\w[^\s("]*"?\s+(?:=|==|!=)\s`)
	// flow finds the words that open or close a block, in their order.
	flow      = regexp.MustCompile(`(?:^|[;&|{(]|\b(?:then|do|else)\b)\s*(if|case|while|until|for|select|fi|esac|done)\b([^;]*)`)
	innerCase = regexp.MustCompile(`\bcase\s+\S.*\sin\b`)
	hasElse   = regexp.MustCompile(`;\s*else\s*$`)
	// starts is a function with more on the line where it begins.
	starts = regexp.MustCompile(`(?m)^(\s*(?:function\s+[\w-]+\s*(?:\(\s*\))?|[\w-]+\s*\(\s*\))\s*\{)[ \t]+(\S.*[^}\s])[ \t]*$`)
	// strict makes a script end with the first command that fails, and tests are made to fail.
	strict = regexp.MustCompile(`(?m)^\s*set\s+-\w*e`)
	tests  = regexp.MustCompile(`^\s*(?:\[|test\s|grep\s)`)
	// sources finds what may change the variables of a script from outside.
	sources = regexp.MustCompile(`(?m)(?:^|[\s;&|])(?:\.|source)\s+\S|(?:^|[\s;&|])read\s`)
	leaves  = regexp.MustCompile(`(?:^|;)\s*exit(?:\s+[^\s;]+)?\s*;*\s*$`)
)

// quotes reads a line of a script knowing the quote it begins inside of, if any. It returns
// the one it ends inside of, and where a comment starts, or -1.
func quotes(l string, in byte) (out byte, note int) {
	for i := 0; i < len(l); i++ {
		switch c := l[i]; {
		case in == 0 && c == '#' && (i == 0 || strings.IndexByte(" \t;&|(", l[i-1]) >= 0):
			return 0, i
		case c == '\\' && in != '\'':
			i++
		case in == 0 && (c == '"' || c == '\''):
			in = c
		case c == in:
			in = 0
		}
	}
	return in, -1
}

// braces tells how many blocks a line opens, less those it closes.
func braces(l string, in byte) (n int) {
	at := func(i int, set string) bool { return i < 0 || i >= len(l) || strings.IndexByte(set, l[i]) >= 0 }
	for i := 0; i < len(l); i++ {
		switch c := l[i]; {
		case c == '\\' && in != '\'':
			i++
		case in == 0 && (c == '"' || c == '\''):
			in = c
		case c == in:
			in = 0
		case in == 0 && c == '{' && at(i-1, " \t;&|()") && at(i+1, " \t"):
			n++
		case in == 0 && c == '}' && at(i-1, " \t;") && at(i+1, " \t;&|)<>"):
			n--
		}
	}
	// A pair of parentheses only counts when it takes several lines.
	if t := strings.TrimSpace(l); in == 0 && strings.HasSuffix(t, "(") {
		n++
	} else if in == 0 && strings.HasPrefix(t, ")") {
		n--
	}
	return n
}

// uncommented takes the comments out of a script, and joins the lines that go on.
func uncommented(t string) string {
	var (
		out   []string
		in    byte
		until string
	)
	for l := range strings.Lines(t) {
		l = strings.TrimRight(l, "\r\n")
		if until != "" {
			if strings.TrimSpace(l) == until {
				until = ""
			}
			out = append(out, l)
			continue
		}
		end, note := quotes(l, in)
		if in = end; note >= 0 {
			l = l[:note]
		}
		if h := here.FindStringSubmatch(l); h != nil && !strings.Contains(l, "$((") {
			until = h[1]
		}
		out = append(out, l)
	}
	return goesOn.ReplaceAllString(strings.Join(out, "\n"), " ")
}

// met takes out of a line the conditions that the card meets by being there. Any other file
// may be a switch of its owner.
func met(l string, vars map[string][]string) string {
	return exists.ReplaceAllStringFunc(l, func(c string) string {
		f := exists.FindStringSubmatch(c)
		if p := strings.Trim(expand(f[1]+f[2], vars), `"`); strings.HasPrefix(p, "/sys/bus/pci/devices/") || strings.HasPrefix(p, "/sys/class/drm/") {
			return ""
		}
		return c
	})
}

// step is a line of a script that may run. sure tells that it does.
type step struct {
	line string
	sure bool
}

// steps leaves out of a script what never runs: the functions that nobody calls and what
// comes after leaving.
func steps(script string, vars map[string][]string) []step {
	type entry struct {
		step
		in string // the function it is part of
	}
	var (
		all    []entry
		conds  []bool // the blocks it is inside of, and whether they run for certain
		fn     string
		deep   int  // the braces that are open
		opened bool // the function has begun
		quote  byte
		until  string // the end of a text
	)
	shaky := map[string]bool{} // what comes next, in each function, may not run
	script = starts.ReplaceAllString(script, "$1\n$2")
	// The functions that may end the script: 1 when it is because something has failed, as in
	// "|| die ...", and 2 when it may be a choice.
	quits, now := map[string]int{}, ""
	for l := range strings.SplitSeq(script, "\n") {
		if f := function.FindStringSubmatch(l); f != nil {
			now = f[1] + f[2]
		}
		if now == "" {
			continue
		}
		if x := gone.ReplaceAllString(l, ""); jumps.MatchString(x) && (strings.Contains(x, "exit") || strings.Contains(x, "exec")) {
			quits[now] = 2
		} else if x != l {
			quits[now] = max(quits[now], 1)
		}
	}
	ends := func(l string) bool {
		if len(quits) == 0 {
			return false
		}
		return slices.ContainsFunc(strings.FieldsFunc(l, func(r rune) bool { return strings.ContainsRune(" \t;&|(){}", r) }), func(w string) bool {
			// What depends on an argument or on a setting is a choice, however it ends.
			return quits[w] == 2 || quits[w] == 1 && (number.MatchString(l) || setting.MatchString(l))
		})
	}
	stops := strict.MatchString(script)
	calls := map[string]int{} // of each function: 1 when it may be called, 2 when it is
	for l := range strings.SplitSeq(script, "\n") {
		t := strings.TrimSpace(l)
		if until != "" {
			if t == until {
				until = ""
			}
			all = append(all, entry{step{l, false}, fn})
			continue
		}
		was, block := quote, braces(l, quote)
		quote, _ = quotes(l, quote)
		if was != 0 {
			deep += block
			if all = append(all, entry{step{l, false}, fn}); fn != "" && deep <= 0 {
				fn, deep, conds = "", 0, nil
			}
			continue
		}
		if h := here.FindStringSubmatch(l); h != nil && !strings.Contains(l, "$((") {
			until = h[1]
		}
		if f := function.FindStringSubmatch(l); f != nil && fn == "" && deep == 0 {
			name, body := f[1]+f[2], strings.TrimSpace(f[3])
			calls[name] = max(calls[name], 0)
			if block == 0 && strings.HasSuffix(body, "}") {
				all = append(all, entry{step{strings.TrimSuffix(body, "}"), len(conds) == 0}, name})
				continue
			}
			fn, deep, opened = name, block, block > 0
			all = append(all, entry{step{strings.TrimPrefix(body, "("), true}, fn})
			continue
		}
		deep = max(deep+block, 0)
		opened = opened || deep > 0
		if fn != "" && opened && deep == 0 { // here it ends
			all = append(all, entry{step{strings.TrimSuffix(strings.TrimLeft(t, "})"), "}"), !slices.Contains(conds, false) && !shaky[fn]}, fn})
			fn, conds = "", nil
			continue
		}
		if turns.MatchString(l) && len(conds) > 0 {
			conds[len(conds)-1] = false
		}
		sure := !slices.Contains(conds, false) && !shaky[fn]
		if jumps.MatchString(l) && !fails.MatchString(l) || hangs.MatchString(l) || ends(l) || fn != "" && function.MatchString(l) || stops && tests.MatchString(met(l, vars)) && !strings.Contains(l, "||") && !strings.Contains(l, "&&") {
			shaky[fn] = true
		}
		if len(conds) == 0 && (fn == "" && deep == 0 || fn != "" && deep == 1) && leaves.MatchString(l) && !unless.MatchString(leaves.ReplaceAllString(l, "")) {
			all = append(all, entry{step{l, sure}, fn})
			if fn == "" {
				break
			}
			conds = append(conds, false) // the rest of the function
			continue
		}
		all = append(all, entry{step{l, sure}, fn})
		bare := message.ReplaceAllString(l, "''")
		for _, o := range flow.FindAllStringSubmatch(bare, -1) {
			switch o[1] {
			case "fi", "esac", "done":
				if len(conds) > 0 {
					conds = conds[:len(conds)-1]
				}
			default:
				conds = append(conds, o[1] == "for" || o[1] == "if" && strings.TrimSpace(met("if"+o[2], vars)) == "")
			}
		}
		if hasElse.MatchString(bare) && len(conds) > 0 {
			conds[len(conds)-1] = false
		}
		if fn == "" && len(conds) > 64 {
			break
		}
	}
	if fn != "" { // it was not understood where it ends
		for i := range all {
			if all[i].in == fn {
				all[i] = entry{step{all[i].line, false}, ""}
			}
		}
	}
	if len(calls) > 0 {
		n := 0
		for again := true; again; n++ {
			if again = false; n == 20 { // nobody nests them that much
				for f := range calls {
					calls[f] = min(calls[f]+1, 1)
				}
				break
			}
			for _, e := range all {
				from := 2
				if e.in != "" {
					from = calls[e.in]
				}
				if from == 0 {
					continue
				}
				for i, w := range strings.FieldsFunc(e.line, func(r rune) bool {
					return !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
				}) {
					was, is := calls[w]
					if !is || w == e.in || strings.HasPrefix(strings.TrimSpace(e.line), w+"=") {
						continue
					}
					now := 1
					if i == 0 && from == 2 && e.sure && strings.HasPrefix(strings.TrimSpace(e.line), w) {
						now = 2
					}
					if now > was {
						calls[w], again = now, true
					}
				}
			}
		}
	}
	var out []step
	for _, e := range all {
		if e.in == "" {
			out = append(out, e.step)
		} else if n := calls[e.in]; n > 0 {
			out = append(out, step{e.line, e.sure && n == 2})
		}
	}
	return out
}

// part is what a script does when it is given a first argument: many do one thing or
// another depending on it. known is false when the argument, or the script, cannot be
// followed; then it is the whole script.
func part(script, arg string, known bool) (string, bool) {
	arguments := map[string]string{} // the variables that hold it, with what they have without it
	twice := map[string]bool{}
	for _, a := range assign.FindAllStringSubmatch(script, -1) {
		if v := argument.FindStringSubmatch(a[2]); v != nil && !twice[a[1]] {
			arguments[a[1]] = v[1]
		} else {
			delete(arguments, a[1])
		}
		twice[a[1]] = true
	}
	var (
		out     []string
		depends bool // on the argument
		inside  bool // of a function, where $1 is something else
		lines   = strings.Split(script, "\n")
	)
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if f := function.FindStringSubmatch(l); f != nil {
			inside = !strings.HasSuffix(strings.TrimSpace(f[3]), "}")
		} else if strings.HasPrefix(l, "}") {
			inside = false
		}
		k := caseOf.FindStringSubmatch(l)
		if k == nil || inside {
			out = append(out, l)
			continue
		}
		value, on, without := arg, false, ""
		if v := argument.FindStringSubmatch(k[1]); v != nil {
			on, without = true, v[1]
		} else if u := use.FindStringSubmatch(k[1]); u != nil && u[0] == strings.Trim(k[1], `"`) {
			without, on = arguments[u[1]+u[2]]
		}
		if !on {
			out = append(out, l)
			continue
		}
		if value == "" {
			value = without
		}
		if strings.ContainsAny(value, "$`") || strings.Contains(script, "nocasematch") {
			return script, false
		}
		depends = true
		end, chosen, ok := choose(lines, i, k[2], value)
		if !ok {
			return script, false
		}
		out = append(out, chosen...)
		if len(chosen) > 0 && leaves.MatchString(chosen[len(chosen)-1]) {
			break
		}
		i = end
	}
	if depends && (!known || shifts.MatchString(script) || itself.MatchString(strings.Join(out, "\n"))) {
		return script, false
	}
	return strings.Join(out, "\n"), true
}

// choose returns the lines of a "case" that run for a value, and the line where it ends.
func choose(lines []string, start int, rest, value string) (end int, chosen []string, ok bool) {
	depth, open, taken, done := 0, false, false, false
	for i := start; i < len(lines); i++ {
		l := lines[i]
		if i == start {
			l = rest
		}
		for strings.TrimSpace(l) != "" {
			t := strings.TrimSpace(l)
			if !open {
				if t == "esac" || strings.HasPrefix(t, "esac;") {
					if tail := strings.TrimLeft(t[4:], "; "); tail != "" {
						chosen = append(chosen, tail)
					}
					return i, chosen, !strings.Contains(t[4:], "case ")
				}
				a := arm.FindStringSubmatch(l)
				if a == nil {
					return 0, nil, false
				}
				open, taken = true, false
				for w := range strings.SplitSeq(a[1], "|") {
					w = strings.TrimSpace(w)
					if strings.ContainsAny(w, "$`") {
						return 0, nil, false
					}
					if hit, err := path.Match(strings.NewReplacer("/", "_", "[!", "[^").Replace(strings.Trim(w, `"'`)), strings.ReplaceAll(value, "/", "_")); err != nil {
						return 0, nil, false
					} else if hit && !done {
						taken = true
					}
				}
				done = done || taken
				l = a[2]
				continue
			}
			if !caseOf.MatchString(l) && innerCase.MatchString(l) {
				return 0, nil, false
			}
			if caseOf.MatchString(l) {
				depth++
			}
			body, after, closes := l, "", false
			nested := depth > 0
			if nested {
				if t == "esac" || strings.HasPrefix(t, "esac;") || strings.HasSuffix(t, " esac") {
					depth--
					// The arm of the outer one may end on this same line.
					if _, tail, found := strings.Cut(t, "esac"); found && depth == 0 {
						_, after, closes = strings.Cut(tail, ";;")
					}
				}
			} else if strings.Contains(l, ";&") || strings.Contains(l, ";;&") {
				return 0, nil, false
			} else {
				body, after, closes = strings.Cut(l, ";;")
			}
			if taken && strings.TrimSpace(body) != "" {
				chosen = append(chosen, body)
			}
			if !closes {
				if !nested && t == "esac" { // the last arm needs no ";;"
					if taken {
						chosen = chosen[:len(chosen)-1]
					}
					return i, chosen, true
				}
				break
			}
			open, l = false, after
		}
	}
	return 0, nil, false
}

// given finds the first argument that a command line gives to each run of a script.
func given(command, file string) (args []string, known bool) {
	words := strings.Fields(command)
	for i, w := range words {
		p := strings.Trim(w, `"';&|()`)
		if _, does, found := strings.Cut(p, "="); found { // of a unit
			p = does
		}
		if path.Clean(strings.TrimLeft(p, `-@:+!"'`)) != file {
			continue
		}
		a := ""
		if ends := strings.TrimRight(w, `"'`); !strings.ContainsAny(ends[len(ends)-1:], ";&|)") && i+1 < len(words) {
			a = words[i+1]
			if strings.ContainsAny(a[:1], ";&|<>)") || len(a) > 1 && a[0] >= '0' && a[0] <= '9' && a[1] == '>' {
				a = ""
			}
			a = strings.Trim(strings.TrimRight(a, ";&|)"), `"';`)
		}
		if i := strings.IndexAny(a, ";&|<>)"); i >= 0 {
			a = strings.Trim(a[:i], `"'`)
		}
		if strings.ContainsAny(a, "$`%") {
			return nil, false
		}
		args = append(args, a)
	}
	return args, len(args) > 0
}

// variables are what a script gives to each of its variables, in every place.
func variables(script string) map[string][]string {
	vars := map[string][]string{}
	for _, re := range []*regexp.Regexp{assign, loop} {
		for _, a := range re.FindAllStringSubmatch(script, -1) {
			v, had := strings.Trim(a[2], `"'`), vars[a[1]]
			if len(had) == 16 {
				had[0] = "$(...)" // too many to follow
			} else if !slices.Contains(had, v) {
				vars[a[1]] = append(had, v)
			}
		}
	}
	return vars
}

// expand puts in a line what its variables hold: everything that they ever do.
func expand(l string, vars map[string][]string) string {
	for range 6 { // some are made out of others
		next := use.ReplaceAllStringFunc(l, func(u string) string {
			m := use.FindStringSubmatch(u)
			if v, ok := vars[m[1]+m[2]]; ok && !slices.ContainsFunc(v, func(v string) bool { return strings.Contains(v, u) }) {
				return strings.Join(v, " ")
			}
			if m[3] != "" {
				return m[3]
			}
			return u
		})
		if next == l || len(next) > 1<<14 {
			break
		}
		l = next
	}
	return l
}

// write is something that a script puts in an attribute that decides about a card.
type write struct {
	attr   string
	value  string // what it writes, or "" when that cannot be told
	target string // where, or the whole line
	sure   bool   // it happens, just like that
	hint   bool   // it is only named, in a way that was not understood
}

// deciding tells which attribute that decides about a card a file is, or "".
func deciding(file string) string {
	switch file = strings.Trim(file, `"'`); {
	case strings.HasSuffix(file, "sriov_numvfs"):
		return "sriov_numvfs"
	case strings.HasSuffix(file, "driver_override"):
		return "driver_override"
	case strings.HasSuffix(file, "vfio-pci/new_id"), strings.HasSuffix(file, "vfio-pci/bind"):
		return "bind"
	}
	return ""
}

// changes lists what a script writes in those attributes.
func changes(script string) []write {
	if !strings.Contains(script, "sriov_numvfs") && !strings.Contains(script, "driver_override") && !vfioName.MatchString(script) {
		return nil
	}
	vars := variables(script)
	var out []write
	one := func(t string, unset bool) bool { // each variable holds one thing, whoever calls
		for range 6 {
			for _, u := range use.FindAllStringSubmatch(t, -1) {
				if n := len(vars[u[1]+u[2]]); u[3] != "" || n > 1 || n == 0 && !unset {
					return false
				}
			}
			t = expand(t, vars)
		}
		return !strings.Contains(t, "${1")
	}
	undo := func(attr string) {
		for i := range out {
			out[i].sure = out[i].sure && out[i].attr != attr
		}
	}
	for _, s := range steps(script, vars) {
		if len(s.line) > 4096 { // nobody writes them by hand
			for _, a := range []string{"sriov_numvfs", "driver_override"} {
				if strings.Contains(s.line, a) {
					out = append(out, write{a, "", s.line, false, false})
				}
			}
			continue
		}
		rest, last := "", 0
		for _, p := range put.FindAllStringSubmatchIndex(s.line, -1) {
			before, value, file := s.line[:p[0]], s.line[p[2]:p[3]], expand(s.line[p[4]:p[5]], vars)
			attr := deciding(file)
			if attr == "" {
				continue
			}
			rest, last = rest+s.line[last:p[0]]+":", p[1]
			clean := strings.TrimSpace(strings.Trim(value, `"'`))
			if attr == "sriov_numvfs" && clean != "" && strings.Trim(clean, "0") == "" {
				undo(attr)
				continue // it takes them away
			}
			clean = expand(clean, vars)
			known := !number.MatchString(clean) && clean != ""
			if attr == "sriov_numvfs" {
				known = known && !alone0.MatchString(clean)
			}
			if attr == "driver_override" && !vfioName.MatchString(clean) {
				undo(attr)
			}
			if !known {
				clean = ""
			}
			known = known && one(s.line[p[4]:p[5]], true) && (strings.Contains(clean, "${#") || one(value, false)) && !strings.ContainsAny(clean, "`(")
			if f := strings.Trim(file, `"'`); f[0] == '/' && !strings.HasPrefix(f, "/sys/") || sources.MatchString(script) && strings.Contains(value, "$") && !strings.Contains(clean, "${#") {
				known = false
			}
			before = message.ReplaceAllString(met(before, vars), "")
			before = put.ReplaceAllString(before, ":") // the ones that come first
			out = append(out, write{attr, clean, file, s.sure && known && !unless.MatchString(before), false})
		}
		rest += s.line[last:]
		x := expand(rest, vars)
		for _, w := range append(writes(rest), writes(x)...) {
			if w == "bind" && !vfioName.MatchString(x) {
				continue
			}
			if w == "new_id" {
				w = "bind"
			}
			if w == "sriov_numvfs" || w == "driver_override" || w == "bind" {
				out = append(out, write{w, "", x, false, false})
				break
			}
		}
	}
	some := len(out) > 0
	// Missing one would let two of them split the card at once: whatever is not understood
	// is a doubt, also in the parts that seem not to run.
	for l := range strings.Lines(script) {
		if !strings.Contains(l, "$") && !strings.Contains(l, "sriov_numvfs") || names.MatchString(l) {
			continue
		}
		x := expand(l, vars)
		if some && (put.MatchString(x) || len(writes(x)) > 0) {
			continue
		}
		rest := put.ReplaceAllStringFunc(x, func(p string) string {
			if v := put.FindStringSubmatch(p); strings.Trim(v[1], `"'0 `) == "" {
				return ":"
			}
			return p
		})
		if strings.Contains(looks.ReplaceAllString(rest, ""), "sriov_numvfs") {
			out = append(out, write{attr: "sriov_numvfs", target: x, hint: true})
		}
	}
	return out
}

const (
	anotherOne = iota
	thisOne
	unclear
)

// whose tells whether a text names a card. told is false when it names nothing. exact
// leaves out the partitions of the card.
func (m *machine) whose(t string, g *model.GPU, exact bool) (who int, told bool) {
	t = strings.ToLower(t)
	asks := strings.Contains(t, "$(") || strings.Contains(t, "`") // what a command answers is not known
	if as := loneBDF.FindAllString(t, -1); len(as) > 0 {
		mine, others := false, false
		for _, a := range as {
			if strings.Count(a, ":") == 1 {
				a = "0000:" + a
			}
			same := a == g.BDF || !exact && strings.HasPrefix(a, g.BDF[:len(g.BDF)-1])
			mine = mine || same
			// Those of the other cards count as such: each of them has its own say.
			others = others || !same && a != g.Audio && !slices.ContainsFunc(m.gpus, func(o *model.GPU) bool { return pci.IsBDF(o.BDF) && o.BDF[:len(o.BDF)-1] == a[:len(a)-1] })
		}
		switch {
		case mine && !others && !asks && (!exact || !strings.Contains(t, "virtfn")):
			return thisOne, true
		case mine:
			return unclear, true
		}
		return anotherOne, true
	}
	net := strings.Contains(t, "class/net/")
	foreign := slices.ContainsFunc(pciID.FindAllString(t, -1), func(id string) bool {
		return !slices.ContainsFunc(m.gpus, func(g *model.GPU) bool { return strings.HasSuffix(id, ":"+g.Device) })
	})
	switch {
	case namesModel(t, g):
		if net || foreign || asks && len(m.gpus) > 1 {
			return unclear, true
		}
		return thisOne, true
	case strings.Contains(t, "drm/card"):
		yes, sure := m.about(t, g)
		if !yes {
			return anotherOne, true
		} else if sure && !net && !foreign && !asks {
			return thisOne, true
		}
		return unclear, true
	case net || foreign:
		return anotherOne, true
	}
	return unclear, false
}

// does tells what a rival does to a card at boot: ModeSRIOV when it splits it, ModeVFIO
// when it hands it over to vfio-pci, or "". Unless it is sure, it is only shown.
func (m *machine) does(r rival, g *model.GPU) (makes model.Mode, sure bool) {
	var splits, takes []int
	for _, p := range r.parts {
		vars := variables(p)
		whole := func(exact bool) (int, bool) { return m.whose(expand(p, vars)+"\n"+r.text, g, exact) }
		for _, w := range changes(p) {
			names := w.target
			if w.attr == "bind" {
				names = w.value // the address goes there
			}
			if w.attr == "sriov_numvfs" {
				who, told := m.whose(names, g, false)
				if !told {
					who, told = whole(false)
					if w.hint && !told {
						continue
					}
					if who == unclear && w.sure && len(m.gpus) == 1 && !found.MatchString(names+"\n"+p) && strings.HasPrefix(path.Base(r.path), "arc-") && !loneBDF.MatchString(strings.ToLower(p)) {
						who = thisOne // its name says it
					} else if who == thisOne {
						who = unclear
					}
				}
				if who == thisOne && (!w.sure || r.vague) {
					who = unclear
				}
				splits = append(splits, who)
				continue
			}
			if w.value != "" && w.attr == "driver_override" && !vfioName.MatchString(w.value) {
				continue // it gives it to another driver
			}
			who, told := m.whose(names, g, true)
			switch {
			case strings.Contains(names, "virtfn"):
				who = anotherOne
			case !told:
				if who, told = whole(true); told && who != anotherOne && vfioName.MatchString(p) && !partitions(p) {
					who = unclear
				} else {
					who = anotherOne // most of the times
				}
			case who == thisOne && (!w.sure || r.vague):
				who = unclear
			}
			takes = append(takes, who)
		}
	}
	for _, l := range []struct {
		mode model.Mode
		who  []int
	}{{model.ModeSRIOV, splits}, {model.ModeVFIO, takes}} {
		mine, maybe, other := slices.Contains(l.who, thisOne), slices.Contains(l.who, unclear), slices.Contains(l.who, anotherOne)
		if mine || maybe {
			// What it does for another device would be lost with it.
			return l.mode, mine && !maybe && !other
		}
	}
	return "", false
}

// partitions reports whether a script gives partitions to vfio-pci, and not the card.
func partitions(script string) bool {
	return slices.ContainsFunc(strings.Split(script, "\n"), func(l string) bool { return vfioName.MatchString(l) && strings.Contains(l, "virtfn") })
}
