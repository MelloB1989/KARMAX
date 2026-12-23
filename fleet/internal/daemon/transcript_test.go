package daemon

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestParseTranscriptKeepsWordsAndToolNames(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-01T11:00:00Z","message":{"role":"user","content":"Plan m1 for shop."}}`,
		`{"type":"assistant","timestamp":"2026-12-01T11:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"Reading the plan."},{"type":"tool_use","name":"Bash","input":{"command":"fleetctl project show shop"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`not json`,
		`{"type":"summary","summary":"x"}`,
	}, "\n")
	turns, cut := parseTranscript([]byte(in), 10)
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }
	want := []fleetapi.ConversationTurn{
		{Role: "user", Text: "Plan m1 for shop.", At: at("2026-12-01T11:00:00Z")},
		{Role: "assistant", Text: "Reading the plan.", At: at("2026-12-01T11:00:05Z")},
		{Role: "tool", Text: "Bash", At: at("2026-12-01T11:00:05Z")},
	}
	if cut || !reflect.DeepEqual(turns, want) {
		t.Fatalf("%+v %v", turns, cut)
	}
}

func TestParseTranscriptKeepsTheNewestTurns(t *testing.T) {
	var lines []string
	for i := 1; i <= 5; i++ {
		lines = append(lines, fmt.Sprintf(`{"type":"user","message":{"role":"user","content":"%d"}}`, i))
	}
	turns, cut := parseTranscript([]byte(strings.Join(lines, "\n")), 2)
	if !cut || len(turns) != 2 || turns[0].Text != "4" || turns[1].Text != "5" {
		t.Fatalf("%+v %v", turns, cut)
	}
	long := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":"%s"}}`, strings.Repeat("x", 9000))
	turns, _ = parseTranscript([]byte(long), 2)
	if len(turns) != 1 || turns[0].Text != strings.Repeat("x", 8000)+"…" {
		t.Fatalf("%d", len([]rune(turns[0].Text)))
	}
}

func TestLastLineIsTheLeadsLastWords(t *testing.T) {
	for name, c := range map[string]struct {
		turns  []fleetapi.ConversationTurn
		screen string
		want   string
	}{
		"its last words": {[]fleetapi.ConversationTurn{{Role: "assistant", Text: "a\n\nDone here.\n"}, {Role: "user", Text: "ok"}}, "x", "Done here."},
		"the screen":     {[]fleetapi.ConversationTurn{{Role: "user", Text: "hi"}}, "\x1b[1m> \x1b[0m\n\n", ">"},
		"clipped":        {[]fleetapi.ConversationTurn{{Role: "assistant", Text: strings.Repeat("é", 300)}}, "", strings.Repeat("é", 200)},
	} {
		if got := lastLine(c.turns, c.screen); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}
