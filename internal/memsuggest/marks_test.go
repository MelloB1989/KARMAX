package memsuggest

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

// A suggestion falls under every mark a source can carry, whether it was there
// before the note was listed or came after.
func TestASuggestionRespectsTheMarksOfASource(t *testing.T) {
	const text = "The Fennel project ships on Monday."
	with := func(change func(*memory.Source)) memory.Source {
		s := group()
		change(&s)
		return s
	}
	for name, c := range map[string]struct {
		src  memory.Source
		open bool
	}{
		"a group":              {group(), true},
		"part of a direct one": {with(func(s *memory.Source) { s.Apart, s.Mixed = true, true }), false},
		"partly not known":     {with(func(s *memory.Source) { s.Unsure = true }), false},
		"typed":                {memory.Correction(), true},
		"typed, partly unsure": {with(func(s *memory.Source) { *s = memory.Correction(); s.Unsure = true }), false},
		"not known as several": {with(func(s *memory.Source) { s.Several = false }), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.keep(text, c.src)
			r.decided(text, forAll)
			if c.open {
				r.list("Fennel")
			} else {
				r.list()
			}
			r = newRig(t)
			r.keep(text, group())
			r.decided(text, forAll)
			s := r.list("Fennel")[0]
			r.heard(s.line.ID, text, c.src)
			_, err := r.Answer(r.ctx, s.Number, true, "ram")
			if (err == nil) != c.open || (len(r.shared()) == 1) != c.open {
				t.Errorf("heard after it was listed: %v, shared %+v", err, r.shared())
			}
		})
	}
}
