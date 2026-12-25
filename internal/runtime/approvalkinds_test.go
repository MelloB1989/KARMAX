package runtime

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
)

// Only a kind named in askedInChat is asked again by the looks: a kind that
// is new waits in the app until it is named there.
func TestOnlyTheKindsNamedAreAskedAgainInTheChat(t *testing.T) {
	kinds := slices.Collect(maps.Keys(askedInChat))
	for _, kind := range append(kinds, "a.kind.not.named", api.HowtoProposal, "role:finance") {
		c := newChat(t)
		p := c.pending("p", "pay 5", time.Hour)
		if _, err := c.db.DB().Exec("UPDATE proposals SET kind = ? WHERE id = ?", kind, p.ID); err != nil {
			t.Fatal(err)
		}
		c.m.showWaiting()
		if told, named := len(c.sent) > 0, askedInChat[kind]; told != named {
			t.Errorf("kind %q: named %v, told %v: %q", kind, named, told, c.sent)
		}
	}
	if askedInChat[api.HowtoProposal] || askedInChat["role:finance"] {
		t.Error("how-tos and questions to a role are answered in the app, not in the chat")
	}
}
