package desk

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Who wrote a transcript's message is known from what fleetd sent, once each, and still after a restart.
func TestAWriterIsKnownFromWhatWasSent(t *testing.T) {
	t.Parallel()
	r := newWhoRig(t)
	ada := who.Of(nil, "ada@example.com", "Ada Example", who.Admin, who.App)
	text, now := ada.Sign("hi\nthere"), time.Now()
	name := func(m *Manager, id, text string, at time.Time) string {
		if p := m.Wrote(id, text, at); p != nil {
			return p.Name
		}
		return ""
	}
	if got := name(r.Manager, "typed", text, now); got != "" {
		t.Errorf("typed, with nothing sent: %q", got)
	}
	r.sends(text)
	if got := name(r.Manager, "old", text, now.Add(-time.Hour)); got != "" {
		t.Errorf("a message of before: %q", got)
	}
	as := strings.ReplaceAll(text, "\n", " \n") // as the transcript has it
	again := &Manager{State: r.State}
	for _, m := range []*Manager{r.Manager, r.Manager, again} {
		if got := name(m, "sent", as, now); got != "Ada Example" {
			t.Errorf("sent: %q", got)
		}
		if got := name(m, "typed", text, now); got != "" {
			t.Errorf("typed again with the same words: %q", got)
		}
	}
	r.sends(text)() // it did not go
	if got := name(r.Manager, "typed", text, now); got != "" {
		t.Errorf("one that did not go: %q", got)
	}
	b, err := os.ReadFile(r.sentFile())
	if err != nil || strings.Contains(string(b), "there") {
		t.Errorf("the record: %v %s", err, b)
	}
	if fi, err := os.Stat(r.sentFile()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("its mode: %v %v", fi.Mode(), err)
	}
}
