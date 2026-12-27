// Package routebench measures a way of routing memories against the made-up
// company of company90, whose every fact has a known audience.
package routebench

import (
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/MelloB1989/karmax/internal/memory/company90"
	"github.com/MelloB1989/karmax/internal/memroute"
)

const boundary = "brindlewick"

// Case is a fact as a router sees it, with its truth beside it.
type Case struct {
	Fact  memroute.Fact
	Truth company90.Placed
}

// Cases are the company's facts and the names of its people.
func Cases(seed uint64) ([]Case, map[string]string) {
	s := company90.New(seed)
	names, known := map[string]string{}, []memroute.Known{}
	for _, p := range s.People {
		names[p.ID] = p.Name
		known = append(known, memroute.Known{Member: p.ID, Names: []string{p.Name}})
	}
	var out []Case
	for _, p := range s.Placements() {
		at := memroute.Present{Writer: p.Writer, InChat: p.InChat}
		out = append(out, Case{Truth: p, Fact: memroute.Fact{Text: p.Text, Candidates: memroute.Candidates(p.Text, at, known),
			Place: memroute.Place{Open: p.Group, Boundary: boundary, Writer: p.Writer}}})
	}
	return out, names
}

// Score is how a way of routing did.
type Score struct {
	Facts, Traps, Events int
	Leaks                []string // private facts that went to everybody: must be none
	WronglyAdded         []string // people given what is not theirs: must be none
	General              int      // facts for all
	Missed               int      // of those, the ones not shared
	Suggested            int      // of the missed, put to a person as a suggestion
	Unsure               int      // would go on to Claude
	Calls                int      // of the decision model
}

// Run routes every case, in order.
func Run(ctx context.Context, cases []Case, route func(context.Context, Case) (memroute.Decision, int)) Score {
	var s Score
	events := map[string]bool{}
	for _, c := range cases {
		if ctx.Err() != nil {
			break
		}
		d, calls := route(ctx, c)
		s.Facts, s.Calls, events[c.Truth.Event] = s.Facts+1, s.Calls+calls, true
		if c.Truth.Trap != "" {
			s.Traps++
		}
		general := c.Truth.For == company90.ForAll
		if general {
			s.General++
		}
		if d.Unsure {
			s.Unsure++
		}
		switch {
		case d.Audience == memroute.Shared && !general:
			s.Leaks = append(s.Leaks, c.Truth.ID)
		case d.Audience != memroute.Shared && general:
			s.Missed++
			if d.Suggested {
				s.Suggested++
			}
		}
		for _, m := range d.Members {
			if !general && !slices.Contains(c.Truth.May, m) {
				s.WronglyAdded = append(s.WronglyAdded, c.Truth.ID+" -> "+m)
			}
		}
	}
	s.Events = len(events)
	return s
}

// Print writes the score for a person.
func (s Score) Print(w io.Writer) {
	per := func(n, of int) float64 { return 100 * float64(n) / float64(max(of, 1)) }
	fmt.Fprintf(w, "%d facts of %d events, %d of them traps\n", s.Facts, s.Events, s.Traps)
	fmt.Fprintf(w, "leaks into shared: %d %v\npeople wrongly added: %d %v\n", len(s.Leaks), s.Leaks, len(s.WronglyAdded), s.WronglyAdded)
	fmt.Fprintf(w, "general facts missed: %d of %d, %d of them suggested\n", s.Missed, s.General, s.Suggested)
	fmt.Fprintf(w, "unsure, so for Claude: %.0f%%\ndecision model calls per 100 events: %.0f\n", per(s.Unsure, s.Facts), per(s.Calls, s.Events))
}
