package builtin

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// The text of an approval has a limit, and what is stored, told and agreed to
// is one text: the cut one, which says that it is cut.
func TestTheTextOfAnApprovalHasALimit(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "p.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	told := make(chan MirrorEvent, 10)
	SetMirrorHook(func(ev MirrorEvent) { told <- ev })
	t.Cleanup(func() { SetMirrorHook(nil) })
	key := "sk-abcdefghijklmnopqrstuvwxyz123456"
	for name, p := range map[string]store.StoredProposal{
		"a long reason": {Title: "One", Summary: strings.Repeat("é b ", 30000), ProposedAction: "pay 5"},
		"a long action": {Title: "Two", Summary: "why", ProposedAction: strings.Repeat("do it ", 9000)},
		"a long title":  {Title: strings.Repeat("title ", 9000), Summary: "why", ProposedAction: "pay 5"},
		"all of them":   {Title: strings.Repeat("title ", 9000), Summary: strings.Repeat("why ", 9000), ProposedAction: strings.Repeat("do ", 9000)},
		"half a secret": {Title: "Five", ProposedAction: strings.Repeat("a", 19850) + " " + strings.Repeat(key+" ", 20)},
		"no gap in it":  {Title: "Six", ProposedAction: strings.Repeat("ü", 30000)},
	} {
		id, err := raise(s, p, "high")
		if err != nil || id == "" {
			t.Fatal(name, id, err)
		}
		got, err := s.GetProposal(id)
		if err != nil || got == nil {
			t.Fatal(name, err)
		}
		all := got.Title + got.Summary + got.ProposedAction
		if n := utf8.RuneCountInString(all); n > store.ProposalTextMost || name != "a long title" && n < store.ProposalTextMost-100 || !utf8.ValidString(all) {
			t.Errorf("%s: %d characters", name, n)
		}
		if !strings.Contains(all, store.ProposalCut) || got.RaisedHash != got.Hash() {
			t.Errorf("%s: it does not say that it is cut, or was judged as another", name)
		}
		if p.ProposedAction == "pay 5" && got.ProposedAction != "pay 5" {
			t.Errorf("%s: the short action is cut too", name)
		}
		if strings.Count(all, "sk-") != strings.Count(all, key) {
			t.Errorf("%s: a piece of a secret is left", name)
		}
		if ev := <-told; ev.Title != got.Title || ev.Summary != got.Summary || ev.Action != got.ProposedAction {
			t.Errorf("%s: the operator is told another text", name)
		}
	}
	short := store.StoredProposal{ID: "short", Title: "Pay", Summary: strings.Repeat("a", 15000), ProposedAction: strings.Repeat("b", 4997)}
	if err := s.CreateProposal(short); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetProposal("short"); err != nil || got.Summary != short.Summary || got.ProposedAction != short.ProposedAction {
		t.Errorf("one within the limit is cut: %v", err)
	}
}
