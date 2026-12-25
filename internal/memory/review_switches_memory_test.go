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
	if _, err := m.Correct(ctx, got[0].Entry.ID, got[0].Entry.Content+" Asha reviews it."); err != nil {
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
