package pack

import (
	"fmt"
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
	return cut(strings.Join(strings.Fields(safety.Mask(strings.ToValidUTF8(s, ""))), " "), max)
}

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

// Diff is what a session that was given was has to be told to know now.
// Empty when nothing it was told has changed.
func Diff(was, now Pack) string {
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
	var gone []string
	for _, id := range itemIDs(was) {
		if !strings.Contains(now.Text, id) {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		b.WriteString("No longer listed: " + strings.Join(gone, ", ") + "\n")
	}
	if b.Len() == 0 {
		return ""
	}
	if t := "KARMAX memory, changed since you were last told:\n" + b.String(); size(t) <= maxDiff {
		return t
	}
	return now.Text
}

// itemIDs are the items a pack lists, in its order.
func itemIDs(p Pack) []string {
	var out []string
	for _, part := range p.Parts {
		if part.Name != PartItem && part.Name != PartOthers {
			continue
		}
		for _, l := range strings.Split(part.Text, "\n") {
			if rest, ok := strings.CutPrefix(l, "- w_"); ok {
				id, _, _ := strings.Cut(rest, " ")
				out = append(out, "w_"+id)
			}
		}
	}
	return out
}
