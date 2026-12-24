package pack

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/safety"
)

// size is a text's length as Claude Code counts it: UTF-16 units.
func size(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xFFFF {
			n++
		}
	}
	return n
}

// cut is s in at most max characters, and says so when something went.
func cut(s string, max int) string {
	if size(s) <= max {
		return s
	}
	n, end := 0, 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if n+w > max-1 {
			break
		}
		n, end = n+w, i+utf8.RuneLen(r)
	}
	return strings.TrimRight(s[:end], " \n") + "…"
}

// line is free text on one line of at most max characters, without any
// credential. Masked first: half a credential is no longer recognised.
func line(s string, max int) string {
	return cut(strings.Join(strings.Fields(plain(s)), " "), max)
}

// plain is a text that holds no credential and no tag. Claude Code tells its
// own words from other people's by tags, a new one every few versions, so none
// is let through: a "<" that could begin one is written as another character.
func plain(s string) string {
	return reTag.ReplaceAllString(safety.Mask(strings.ToValidUTF8(s, "")), "‹$1")
}

var reTag = regexp.MustCompile(`<(\s*(?:[/!?]|\pL))`)

// fill is a part: its heading and as many of its n lines as fit in max
// characters. When some do not, the last line says how many and where they are.
func fill(name, heading string, max, n int, at func(int) string, where string) Part {
	if n == 0 {
		return Part{}
	}
	var b strings.Builder
	b.WriteString("## " + heading + "\n")
	used, done := size(b.String())+1, 0 // the blank line at its end
	for ; done < n; done++ {
		l := at(done) + "\n"
		room := max - used
		if done < n-1 {
			room -= size(more(n, where))
		}
		if size(l) > room {
			break
		}
		b.WriteString(l)
		used += size(l)
	}
	left := n - done
	if left > 0 {
		b.WriteString(more(left, where))
	}
	b.WriteString("\n")
	return Part{Name: name, Text: b.String(), Left: left}
}

func more(n int, where string) string {
	return fmt.Sprintf("%s%d more not shown%s\n", moreMark, n, where)
}

const moreMark = "- and "

// maxDiff is the longest list of changes. Past it the whole pack is given:
// a change that was cut off would never be told.
const maxDiff = 3000

// Diff is what a session that was given was has to be told to know now: what is
// new, and what no longer holds. Empty when nothing it was told has changed.
func Diff(was, now Pack) string {
	if was.Item != now.Item || len(was.Parts) == 0 {
		if was.Text != "" && now.Text == "" {
			return "KARMAX memory: the work you were told of is no longer known to be this session's. Do not rely on it.\n"
		}
		return replaces(was, now)
	}
	var b strings.Builder
	if was.State != now.State {
		for _, p := range now.Parts {
			if p.Name == PartHead {
				_, state, _ := strings.Cut(strings.TrimSpace(p.Text), "\n\n")
				b.WriteString(state + "\n")
			}
		}
	}
	if was.Hash == now.Hash {
		return b.String()
	}
	had := map[string]bool{}
	for _, l := range strings.Split(was.Text, "\n") {
		had[l] = true
	}
	for _, p := range now.Parts {
		if p.Name == PartHead {
			continue
		}
		heading, body, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
		var fresh []string
		for _, l := range strings.Split(body, "\n") {
			if l != "" && !had[l] && !strings.HasPrefix(l, moreMark) {
				fresh = append(fresh, l)
			}
		}
		if len(fresh) > 0 {
			b.WriteString(heading + "\n" + strings.Join(fresh, "\n") + "\n")
		}
	}
	if gone := withdrawn(was, now); len(gone) > 0 {
		b.WriteString("No longer listed; do not rely on:\n" + strings.Join(gone, "\n") + "\n")
	}
	if b.Len() == 0 {
		return ""
	}
	if t := "KARMAX memory, changed since you were last told:\n" + b.String(); size(t) <= maxDiff {
		return t
	}
	return replaces(was, now)
}

// replaces is the whole of now for a session that was told was.
func replaces(was, now Pack) string {
	if was.Text == "" || now.Text == "" {
		return now.Text
	}
	return "This replaces all that KARMAX memory told you before.\n\n" + now.Text
}

// withdrawn are the lines of was that now neither has nor says anew. An item
// or a memory that is still there under its id was changed, not withdrawn, and
// an event that scrolled off still happened.
func withdrawn(was, now Pack) []string {
	labels := map[string]bool{}
	have := map[string]bool{}
	for _, l := range strings.Split(now.Text, "\n") {
		have[l] = true
		if k := labelOf(l); k != "" {
			labels[k] = true
		}
	}
	var gone []string
	for _, p := range was.Parts {
		if p.Name == PartHead {
			continue
		}
		for i, l := range strings.Split(strings.TrimSpace(p.Text), "\n") {
			if i == 0 || l == "" || have[l] || strings.HasPrefix(l, moreMark) {
				continue
			}
			id := idIn(l)
			switch k := labelOf(l); {
			case id != "" && strings.Contains(now.Text, id):
			case p.Name == PartItem && id == "" && (k == "" || labels[k]):
			case id != "":
				gone = append(gone, "- "+id+": "+cut(strings.TrimPrefix(l, "- "), 120))
			default:
				gone = append(gone, "- "+cut(strings.TrimPrefix(l, "- "), 160))
			}
		}
	}
	return gone
}

// labels are what the lines about an item begin with.
var itemLabels = []string{"Owner: ", "Company: ", "Waiting for: ", "Next step: ", "Outcome: ", "About: ", "Summary: "}

func labelOf(l string) string {
	for _, k := range itemLabels {
		if strings.HasPrefix(l, k) {
			return k
		}
	}
	return ""
}

var reID = regexp.MustCompile(`^- (w_\S+)|\(id: ([^)\s]+)\)$`)

func idIn(l string) string {
	m := reID.FindStringSubmatch(l)
	if m == nil {
		return ""
	}
	return m[1] + m[2]
}
