package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Packs do not change who may read what: that is KARMAX_MEMORY_SCOPES, as it
// is set, and KARMAX_PEOPLE.
func TestPacksLeaveTheMemoryRuleAsItIsSet(t *testing.T) {
	for _, c := range []struct {
		scopes        string
		people        bool
		strict, uncut bool
	}{
		{"", false, false, false}, {"shadow", false, false, false}, {"on", false, false, true},
		{"", true, true, true}, {"shadow", true, true, true}, {"on", true, true, true},
	} {
		for _, packs := range []string{"", "1"} {
			t.Setenv("KARMAX_MEMORY_SCOPES", c.scopes)
			t.Setenv("KARMAX_MEMORY_PACK", packs)
			if strict, uncut := memoryRules(c.people, memory.ScopesFromEnv()); strict != c.strict || uncut != c.uncut {
				t.Errorf("%+v, packs %q: strict %v, uncut %v", c, packs, strict, uncut)
			}
		}
	}
}

// What a pack carries to somebody else keeps the strict rule, whatever the
// scopes are: a note without a source is the operator's.
func TestAPackForSomebodyElseIsStrictWithScopesOff(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_PACK", "1")
	for _, scopes := range []memory.Scoping{memory.ScopesOff, memory.ScopesShadow, memory.ScopesOn} {
		st, f := packStore(t)
		f.UseScopes(scopes)
		m := f.For("a", "a")
		if err := m.Write(memory.MemoryEntry{ID: "m1", Role: "fact", Content: "The vault code is on the blue card.", Pinned: true, Tags: []string{pack.TagPinned}}); err != nil {
			t.Fatal(err)
		}
		b := pack.New(work.New(st, work.Options{Mode: work.On}), m, pack.Options{Parts: pack.Every, Log: zap.NewNop()})
		for operator, want := range map[bool]bool{true: true, false: false} {
			p, err := b.Build(context.Background(), pack.Session{ID: "s", Kind: work.Task, AllCompanies: true,
				Asker: memory.Asker{Operator: operator, Conversation: "whatsapp:acme/dana"}})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(p.Text, "blue card"); got != want {
				t.Errorf("scopes %v, operator %v: told %v\n%s", scopes, operator, got, p.Text)
			}
		}
	}
}
