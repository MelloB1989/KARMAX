package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A thread and its space are read by the same people; another space is not.
func TestAThreadReadsAsItsSpace(t *testing.T) {
	of := func(id, wider string) Source {
		return SourceOf(bus.WithConversation(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"source": "gchat"}},
			bus.Conversation{Channel: "gchat", ID: id, Wider: wider}))
	}
	space, other := ChatSource("gchat", "work", "spaces/A", "", "", time.Now()), ChatSource("gchat", "work", "spaces/B", "", "", time.Now())
	one, two := of("work/spaces/A/threads/1", "work/spaces/A"), of("work/spaces/A/threads/2", "work/spaces/A")
	for _, c := range []struct {
		name       string
		asks, from Source
		want       bool
	}{
		{"its space's", one, space, true}, {"its own", one, one, true}, {"a sibling's", two, one, true}, {"the space, a thread's", space, one, true},
		{"another space's", one, other, false}, {"another space, a thread's", other, one, false},
		{"a thread of an older record, by its key", of("work/spaces/A/threads/1", ""), space, true},
	} {
		if got := c.asks.Asker().may(c.from); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	apart := space
	apart.Apart, apart.Audience = true, AudienceOperator
	if one.Asker().may(apart) {
		t.Error("a thread is told what the space may not hear")
	}
}

// Counting holds nothing back and logs numbers alone.
func TestScopesCountOnlyCounts(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	own := ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	stranger := ChatSource("whatsapp", "work", "2@g.us", "U1", "m", time.Now())
	for p, s := range map[string]*Source{"facts/a.md": &own, "facts/secretname.md": {Channel: "app", Operator: true}, "facts/c.md": nil} {
		r.st.mu.Lock()
		r.st.docs[p] = endDoc{content: "## 2026-12-01 — note\n\nThe launch, says " + p + ".\n\n", from: time.Now()}
		r.st.mu.Unlock()
		e, err := r.m.load(context.Background(), p)
		if err != nil || e == nil {
			t.Fatal(p, err)
		}
		if s != nil {
			r.m.recordSource(p, splitFacts(e.Content)[0].text(), *s)
		}
	}
	read := func(ctx context.Context, who Asker) []string {
		got, err := r.m.As(who).Search(ctx, Query{Text: "launch", TopK: 10})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, g := range got {
			ids = append(ids, g.Entry.ID)
		}
		slices.Sort(ids)
		return ids
	}
	before := read(context.Background(), own.Asker())
	r.f.UseScopes(ScopesCount)
	turn := InTurn(context.Background(), new(Turn))
	for _, who := range []Asker{own.Asker(), own.Asker()} { // two reads of one turn
		if got := read(turn, who); len(got) != 3 || !slices.Equal(got, before) {
			t.Errorf("counting changes a read: %v, was %v", got, before)
		}
	}
	read(context.Background(), stranger.Asker())
	read(context.Background(), TheOperator)
	read(context.Background(), Asker{})
	r.f.counter.log(r.f.log)
	r.f.counter.log(r.f.log) // nothing is left to log
	got := map[string]string{}
	for _, e := range r.log.All() {
		if !strings.HasPrefix(e.Message, "memory: scopes") {
			continue
		}
		f := e.ContextMap()
		of := fmt.Sprint(f["turns_of"])
		got[of] += fmt.Sprint(f["turns"], f["turns_told_nothing"], f["notes"], f["notes_cut"])
		if strings.Contains(fmt.Sprint(f), "secretname") || strings.Contains(fmt.Sprint(f), "g.us") {
			t.Errorf("a name is logged: %v", f)
		}
	}
	// The two groups are one kind: two turns, of which the stranger's got nothing.
	want := map[string]string{"whatsapp group": "2 1 9 7", "operator": "1 0 3 0", "nobody known": "1 1 3 3"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("counted %v, want %v", got, want)
	}
}
