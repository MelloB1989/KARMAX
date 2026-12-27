package agentwatch

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// tables blanks what a table says of a secret: the cell behind its name, and
// the column under it. A table is one of Markdown, of a database's client, of
// words in columns, or lines with commas.
func tables(s string) string {
	var found []span
	for _, k := range []kind{pipes, commas, columns} {
		var heads []int // how secret each column is
		var before []span
		for at := 0; at < len(s); {
			end := len(s)
			if n := strings.IndexByte(s[at:], '\n'); n >= 0 {
				end = at + n
			}
			next := end + 1
			cells, edge := k.cells(s, at, end)
			switch {
			case len(cells) == 0:
				if !rule(s[at:end]) { // a rule is within the table
					heads, before = nil, nil
				} else if k == pipes && before == nil && at > 0 { // a column alone: its name is over the rule
					from := strings.LastIndexByte(s[:at-1], '\n') + 1
					if name := (span{from, at - 1}); at-1-from < 60 {
						if how := called(s[from : at-1]); how == isSecret {
							heads, before = []int{how}, []span{name}
							for next < len(s) {
								to := len(s)
								if n := strings.IndexByte(s[next:], '\n'); n >= 0 {
									to = next + n
								}
								v := s[next:to]
								if strings.TrimSpace(v) == "" || v[0] == '(' {
									break
								}
								found = cell(s, span{next, to}, how, found)
								next = to + 1
							}
							heads, before = nil, nil
						}
					}
				}
			case heads != nil && len(cells) == len(heads):
				for i, c := range cells {
					found = cell(s, c, heads[i], found)
				}
				if k == pipes {
					found = behindName(s, cells, edge, found)
				}
			default:
				ruled := next < len(s) && rule(line(s, next))
				hows, any, names := make([]int, len(cells)), false, true
				for i, c := range cells {
					v := s[c.from:c.to]
					names = names && k.head(v, s[at:end])
					if edge || k != pipes || ruled || oneName.MatchString(v) {
						hows[i] = called(v)
					}
					any = any || hows[i] == isSecret
				}
				if ruled || any && names && len(before) != len(cells) { // the first row, or the one over the rule
					heads = hows
				} else {
					heads = nil
				}
				before = cells
				if k == pipes && !ruled {
					found = behindName(s, cells, edge, found)
				}
			}
			at = next
		}
	}
	return blankSpans(s, found)
}

type kind int

// head says that v may be a column's name. Lines of code have commas and
// columns too, so there a name has no other signs, no space is behind a comma,
// and between spaces a name is in capitals.
func (k kind) head(v, line string) bool {
	switch k {
	case commas:
		return listName.MatchString(v) && !strings.Contains(line, ", ") && !strings.Contains(line, "; ")
	case columns:
		return listName.MatchString(v) && (v == strings.ToUpper(v) || strings.Contains(line, "\t"))
	}
	return plainName.MatchString(v)
}

const (
	pipes kind = iota
	commas
	columns
)

var (
	plainName = regexp.MustCompile("^[\"*_`]*[A-Za-z][A-Za-z_ .()-]{0,38}[\"*_`]*$")
	listName  = regexp.MustCompile(`^"?[A-Za-z][A-Za-z_ -]{0,38}"?$`)
	cellName  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]*(?: [A-Za-z0-9_.-]+){0,3}$`)
	// setting is the name of a secret, in a list of them.
	setting = regexp.MustCompile(`^[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+$`)
	oneName = regexp.MustCompile("^[*_`]*[A-Za-z][A-Za-z0-9_.-]{0,38}[*_`]*:?$")
	// gap is between two words in columns.
	gap = regexp.MustCompile(`\t+| {2,}`)
)

// line is the line of s at at.
func line(s string, at int) string {
	if n := strings.IndexByte(s[at:], '\n'); n >= 0 {
		return s[at : at+n]
	}
	return s[at:]
}

// rule is a line drawn between a table's head and its rows.
func rule(l string) bool {
	l = strings.TrimSpace(l)
	return len(l) > 2 && len(l) < 4096 && strings.Trim(l, "-+|:= ─━┼├┤┌┬┐└┴┘│╞╪╡═") == "" && strings.ContainsAny(l, "-=─━═")
}

// mostCells is how many cells of a line are looked at.
const mostCells = 200

// cells are the cells of the line s[from:to], none if it is no row, and whether it begins with the table's edge.
func (k kind) cells(s string, from, to int) (cells []span, edge bool) {
	l := s[from:to]
	add := func(a, b int) {
		a += len(l[a:b]) - len(strings.TrimLeft(l[a:b], " \t\r"))
		cells = append(cells, span{from + a, from + max(a, a+len(strings.TrimRight(l[a:b], " \t\r")))})
	}
	switch k {
	case pipes:
		bar := "|"
		if strings.Contains(l, "│") {
			bar = "│"
		} else if !strings.Contains(l, bar) {
			return nil, false
		}
		if rule(l) {
			return nil, false
		}
		at := 0
		if t := strings.TrimLeft(l, " \t>"); strings.HasPrefix(t, bar) {
			at, edge = len(l)-len(t)+len(bar), true
		}
		for len(cells) < mostCells {
			n := strings.Index(l[at:], bar)
			if n < 0 {
				if strings.TrimSpace(l[at:]) != "" || !edge {
					add(at, len(l))
				}
				break
			}
			add(at, at+n)
			at += n + len(bar)
		}
	case commas:
		sign := ","
		if !strings.Contains(l, sign) {
			if sign = ";"; !strings.Contains(l, sign) {
				return nil, false
			}
		}
		for at, quoted, i := 0, false, 0; len(cells) < mostCells; i++ {
			if i >= len(l) {
				add(at, len(l))
				break
			}
			if l[i] == '"' {
				quoted = !quoted
			} else if l[i] == sign[0] && !quoted {
				add(at, i)
				at = i + 1
			}
		}
	case columns:
		if l == "" || l[0] == ' ' || l[0] == '\t' {
			return nil, false
		}
		at := len(l) - len(strings.TrimLeft(l, " \t"))
		for _, g := range gap.FindAllStringIndex(strings.TrimRight(l, " \t\r")[min(at, len(strings.TrimRight(l, " \t\r"))):], mostCells) {
			add(at, len(l)-len(strings.TrimLeft(l, " \t"))+g[0])
			at = len(l) - len(strings.TrimLeft(l, " \t")) + g[1]
		}
		if cells != nil {
			add(at, len(l))
		}
	}
	if len(cells) == 1 && !edge {
		return nil, false
	}
	return cells, edge
}

// called is how secret a cell says that its neighbours are.
func called(v string) int {
	v = strings.TrimRight(strings.Trim(strings.TrimSpace(v), "*_`\""), ":")
	if at := strings.Index(v, " ("); at > 0 { // password (prod)
		v = v[:at]
	}
	if len(v) > 48 || !cellName.MatchString(v) {
		return noSecret
	}
	words := strings.Fields(v)
	if len(words) < 2 {
		return sounds(v)
	}
	// "DB password" is a secret, "token check" is not
	end := sounds(words[len(words)-1])
	if end == noSecret {
		return noSecret
	}
	return max(end, sounds(strings.Join(words[len(words)-2:], "_")))
}

// behindName blanks the cell behind one that names a secret.
func behindName(s string, cells []span, edge bool, found []span) []span {
	if !edge && len(cells) != 2 { // a pipeline, or a type of several
		return found
	}
	for i, c := range cells[:len(cells)-1] {
		if v := s[c.from:c.to]; edge || oneName.MatchString(v) {
			found = cell(s, cells[i+1], called(v), found)
		}
	}
	return found
}

var noValue = []string{"text", "varchar", "uuid", "yes", "no", "required", "optional", "n/a", "password", "secret", "token", "description", "value", "type"}

// cell notes a cell under or behind a secret's name, if it says a value and no words about it.
func cell(s string, c span, how int, found []span) []span {
	v := s[c.from:c.to]
	t := strings.Trim(v, " \t\r*_`\"")
	switch {
	case how == noSecret, t == "", len(v) > 4096, !strings.ContainsFunc(t, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }):
		return found
	case how == maybeSecret:
		if !random(t) {
			return found
		}
	case slices.Contains(plainWords, lower(t)), slices.Contains(noValue, lower(t)):
		return found
	case setting.MatchString(t):
		return found
	case strings.Contains(t, " "):
		words := strings.Fields(t)
		if !slices.ContainsFunc(words, func(w string) bool {
			return random(w) || len(words) < 4 && strings.ContainsAny(w, "0123456789")
		}) {
			return found // what it is for
		}
	}
	for c.from < c.to && strings.IndexByte(" \t\r*_`\"", s[c.from]) >= 0 {
		c.from++
	}
	for c.to > c.from && strings.IndexByte(" \t\r*`\"", s[c.to-1]) >= 0 {
		c.to--
	}
	return append(found, c)
}
