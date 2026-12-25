package memory

import (
	"context"
	"testing"

	"go.uber.org/zap"
)

// Mark leaves who may read what to KARMAX_MEMORY_SCOPES as it is set: with it
// off or in shadow a note without a source is shown as without mark.
func TestMarkWithholdsNothingUnlessScopesAreOn(t *testing.T) {
	for _, sc := range []Scoping{ScopesOff, ScopesShadow, ScopesOn} {
		for _, mode := range []FactsMode{FactsOff, FactsMark} {
			f := NewFactory(t.TempDir(), newOutRig(t).db, zap.NewNop())
			f.UseScopes(sc)
			f.UseFacts(FactsConfig{Mode: mode})
			m := f.For("a", "ns")
			t.Cleanup(m.Stop)
			if err := m.Write(MemoryEntry{Role: "system", Category: "context", Content: "Kestrel deploys on Friday."}); err != nil {
				t.Fatal(err)
			}
			got, err := m.Recall(context.Background(), Query{Text: "Kestrel deploys", TopK: 3}, Asker{Conversation: "gchat:spaces/AAA"})
			if err != nil {
				t.Fatal(err)
			}
			if shown := len(got.Results) > 0; shown != (sc != ScopesOn) {
				t.Errorf("scopes=%v facts=%v: shown %v, withheld %d", sc, mode, shown, len(got.Withheld))
			}
			if sc == ScopesOff && len(got.Withheld) > 0 {
				t.Errorf("facts=%v: scopes are off and say they withhold %v", mode, got.Withheld)
			}
		}
	}
}
