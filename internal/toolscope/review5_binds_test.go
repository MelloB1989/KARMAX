package toolscope

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// With people on, a colleague's turn names an account of the operator's. binds
// calls these arguments "checked", but an Open tool's account is held to nothing.
func TestReview5AnAccountOfTheOperatorsIsRefusedToOthers(t *testing.T) {
	Set(Rules{People: true, Memory: true, Config: Config{SharedAccounts: []string{"office@example.com"}}})
	t.Cleanup(func() { Set(Rules{}) })
	theirs := memory.WithSource(t.Context(), memory.ChatSource("slack", "main", "D1", "U1", "m", time.Now()))
	for name, in := range map[string]map[string]any{
		"gchat.send":  {"account": "me@example.com", "to": "ana@example.com", "text": "x"},
		"gmail.send":  {"account": "me@example.com", "to": "ana@example.com", "text": "x"},
		"gcal.create": {"account": "me@example.com", "title": "x"},
	} {
		if RefuseCall(theirs, true, name, in) == "" {
			t.Errorf("%s: a colleague's turn may act as the operator's account", name)
		}
	}
}
