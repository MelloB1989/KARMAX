package harness

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
)

// The operator's session of a resident kind stays up and has the kind's name.
// Another chat's of the same kind is closed when idle, counted in MaxLive, not
// brought back by itself, and has no name a peer could write to.
func TestAnotherChatsSessionIsNeverResident(t *testing.T) {
	heard := t.TempDir() + "/args"
	script := `#!/bin/sh
echo "$*" >> "$HEARD"
while read -r line; do
  echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.1,"usage":{"input_tokens":1,"output_tokens":1}}'
done
`
	st := newMemStore()
	sup := New(Config{Binary: writeScript(t, script), WorkdirRoot: t.TempDir(), MaxLive: 2, Env: append(os.Environ(), "HEARD="+heard),
		Policies: map[string]Policy{"agent": {TurnTimeout: 5 * time.Second, Resident: true, Name: "the-orchestrator"}},
	}, st, NewBreaker(0.95, nil), testLog{t}, nil)
	t.Cleanup(sup.Shutdown)
	key := func(chat string) string {
		return circle.SessionKeyFor("agent:a", memory.ChatSource("whatsapp", "main", chat, "dana", "m", time.Now()).Asker())
	}
	send := func(k string) {
		t.Helper()
		if _, err := sup.Send(t.Context(), k, "agent", "hello"); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"agent:a", key("1@g.us"), key("2@g.us"), key("3@g.us"), key("4@g.us")} {
		send(k)
	}
	if n := len(sup.Live()); n != 3 {
		t.Errorf("%d sessions are up, want the operator's and MaxLive others", n)
	}
	if raw, _ := os.ReadFile(heard); strings.Count(string(raw), "the-orchestrator") != 1 {
		t.Errorf("another chat's session has the resident one's name:\n%s", raw)
	}
	sup.Reap(time.Now().Add(24 * time.Hour))
	if live := sup.Live(); len(live) != 1 || live[0] != "agent:a" {
		t.Errorf("up after a day: %q", live)
	}
	send(key("1@g.us"))
	sup.Shutdown()
	sup.ReviveResident(t.Context())
	if live := sup.Live(); len(live) != 1 || live[0] != "agent:a" {
		t.Errorf("brought back: %q", live)
	}
}
