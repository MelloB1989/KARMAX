package memory

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTheLineOfOneNote(t *testing.T) {
	p, ctx := somePeople(t), context.Background()
	g := p.Global()
	p.write(g, "Merlin deploys on Friday, SHARED.", Internal(CorrectionChannel))
	p.write(g, "Osprey deploys, ADA said.", ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	listed := p.propose(&wordJudge{}, 0, false).Lines
	if len(listed) != 1 {
		t.Fatalf("%+v", listed)
	}
	l, why, err := p.LineOf(ctx, listed[0].ID)
	if err != nil || why != "" || !reflect.DeepEqual(l, listed[0]) {
		t.Errorf("%+v %q %v, want %+v", l, why, err, listed[0])
	}
	if o, err := p.Open(ctx, "acme", "one", "op@example.com", []OpenLine{l}); err != nil || o.Opened != 1 {
		t.Errorf("%+v %v", o, err)
	}
	all, err := g.As(TheOperator).Survey(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if strings.Contains(e.Content, "Osprey") {
			if _, why, err := p.LineOf(ctx, e.ID); err != nil || why == "" {
				t.Errorf("a direct chat's note: %q %v", why, err)
			}
		}
	}
	if l, why, err := p.LineOf(ctx, "none"); err != nil || why == "" || l.ID != "" {
		t.Errorf("no note: %+v %q %v", l, why, err)
	}
}
