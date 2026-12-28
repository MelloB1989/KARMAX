package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

// wordJudge judges by a word in the note.
type wordJudge struct{ calls int }

func (j *wordJudge) Kinds(_ context.Context, notes []string) (out []NoteKind, err error) {
	j.calls++
	for _, n := range notes {
		switch {
		case strings.Contains(n, "deploys"):
			out = append(out, KindOrganisation)
		case strings.Contains(n, "pay"):
			out = append(out, KindPrivate)
		default:
			out = append(out, "whatever")
		}
	}
	return out, nil
}

func TestNotesAreOpenedByAListSomebodyRead(t *testing.T) {
	p, ctx, j := somePeople(t), context.Background(), &wordJudge{}
	g := p.Global()
	p.write(g, "Merlin deploys on Friday, SHARED.", Internal(CorrectionChannel))
	p.write(g, "Merlin deploys, BOB said in a direct chat.", ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	p.write(g, "Merlin pay of BOB.", Internal(CorrectionChannel))
	p.write(g, "Merlin of nobody knows what, PRIVATE.", Internal(CorrectionChannel))
	if got, err := p.Propose(ctx, "acme", nil, 0, true); err != nil || got.Calls != 1 || len(got.Lines) != 0 {
		t.Fatalf("a dry run: %+v %v", got, err)
	}
	got, err := p.Propose(ctx, "acme", j, 0, false)
	if err != nil || j.calls != 1 || len(got.Lines) != 1 || !strings.Contains(got.Lines[0].Text, "Friday") || got.Unsure != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	p.sees("Merlin", map[string]string{"op": "PRIVATE SHARED BOB"}) // it opened nothing
	l := got.Lines[0]
	changed := l
	changed.Sum = "0"
	if o, err := p.Open(ctx, "acme", "list-0", "op@example.com", []OpenLine{changed, {ID: "none"}}); err != nil || o.Opened != 0 || len(o.Not) != 2 {
		t.Errorf("a changed note and none: %+v %v", o, err)
	}
	for range 2 {
		if o, err := p.Open(ctx, "acme", "list-1", "op@example.com", got.Lines); err != nil || o.Opened != 1 {
			t.Fatalf("%+v %v", o, err)
		}
	}
	if _, r := p.told("Merlin", ada); len(r.Results) != 1 || !strings.Contains(r.Results[0].Entry.Content, "Friday") {
		t.Errorf("ada: %+v", r.Results)
	}
	c, err := p.db.MemoryCopies(openTrail("acme", l.ID))
	if err != nil || len(c) != 1 || c[0].By != "person:op@example.com" || c[0].List != ListID("list-1", got.Lines) || c[0].Origin != l.ID {
		t.Errorf("the record: %+v %v", c, err)
	}
	if got, err := p.Propose(ctx, "acme", j, 0, false); err != nil || got.Open != 1 || len(got.Lines) != 0 {
		t.Errorf("proposed again: %+v %v", got, err)
	}
	if n, err := p.Close(ctx, "other", "list-1", nil); n != 0 || err == nil || !strings.Contains(err.Error(), "still: nothing") {
		t.Errorf("another boundary's: %d %v", n, err)
	}
	if n, err := p.Close(ctx, "acme", "list-1", nil); n != 1 || err != nil {
		t.Errorf("closed %d, %v", n, err)
	}
	p.sees("Merlin", map[string]string{"op": "PRIVATE SHARED BOB"})
}
