package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/work"
)

// KARMAX_MEMORY_SCOPES=shadow only logs what it would withhold. With
// KARMAX_MEMORY_FACTS=mark beside it, it must still show everything.
func TestReviewSwitchesMarkLeavesScopesInShadow(t *testing.T) {
	for _, mode := range []FactsMode{FactsOff, FactsMark} {
		db := newOutRig(t).db
		f := NewFactory(t.TempDir(), db, zap.NewNop())
		f.UseScopes(ScopesShadow)
		f.UseFacts(FactsConfig{Mode: mode})
		m := f.For("a", "ns")
		t.Cleanup(m.Stop)
		// An old note: nothing says where it came from.
		if err := m.Write(MemoryEntry{Role: "system", Category: "context", Content: "Kestrel deploys on Friday."}); err != nil {
			t.Fatal(err)
		}
		got, err := m.Recall(context.Background(), Query{Text: "Kestrel deploys", TopK: 3}, Asker{Conversation: "slack:acme/G1", Boundary: "acme"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Results) == 0 {
			t.Errorf("facts mode %v: shadow withheld an old note from a group chat (scopes now %v)", mode, m.scopes)
		}
	}
}

// docs/switches.md: "The added lines are stripped before text is written back."
func TestReviewSwitchesALiveLineIsNotWrittenBack(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, time.Now().Add(time.Hour), work.AudienceOperator, nil)
	if err := m.Write(fact("api", "acme/api#12 is waiting for review.")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := m.As(TheOperator).Search(ctx, Query{Text: "acme/api#12 review", TopK: 1})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Entry.Content, liveNowMark) {
		t.Fatalf("no line to begin with: %+v %v", got, err)
	}
	// What a model does that corrects one detail of the text it was shown.
	if _, err := m.Correct(WithEveryMemory(ctx), got[0].Entry.ID, got[0].Entry.Content+" Asha reviews it."); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KARMAX_MEMORY_LIVE", "")
	now, err := m.As(TheOperator).Recent(ctx, 1)
	if err != nil || len(now) != 1 {
		t.Fatal(now, err)
	}
	if strings.Contains(now[0].Content, liveNowMark) {
		t.Errorf("the line of one read is stored for good: %q", now[0].Content)
	}
}

// However the lines come back, the memory's own words stay and they go.
func TestReviewSwitchesOnlyTheLiveLinesAreTaken(t *testing.T) {
	now := liveNowMark + ` acme/api#12 is closed since 2 Jan 2026 15:04, from event "merged (at last)" (ev-1).]`
	asOf := liveAsOfMark + " 2 Jan 2026; it may have changed. github.pr can look it up now.]"
	cut := liveNowMark + ` acme/api#12 is closed, from event "a long ti…`
	for _, c := range [][2]string{
		{now + "\nIt waits [see docs].\n" + asOf, "It waits [see docs]."},
		{now + " It waits (for Asha). " + asOf + " Ram too.", "It waits (for Asha). Ram too."},
		{cut + "\nIt waits.", "It waits."},
		{cut + " It waits.", "It waits."},
		{"One.\n" + now + "\nTwo.", "One.\nTwo."},
		{"[Now, it waits.] a (b).]", "[Now, it waits.] a (b).]"},
		{now, ""},
	} {
		if got := withoutLive(c[0]); got != c[1] {
			t.Errorf("%q\n  became %q, not %q", c[0], got, c[1])
		}
	}
	if err := localManager(t).Write(MemoryEntry{Role: "system", Content: now}); err == nil {
		t.Error("a line of one read is stored as a memory of its own")
	}
}
