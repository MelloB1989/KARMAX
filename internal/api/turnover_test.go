package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
)

// What was found for the operator's turn is not handed over once the session is
// on a group's, by whichever way it was asked for; within one turn it is.
func TestAnAnswerIsForTheTurnItWasAskedIn(t *testing.T) {
	srv := newWorkerServer(t)
	srv.mem.UseScopes(memory.ScopesOn)
	if _, err := srv.mem.For("", srv.defaultNamespace()).Save(t.Context(), memory.MemoryEntry{Content: "The zebra note oftheoperator.", Source: memory.Internal("app")}); err != nil {
		t.Fatal(err)
	}
	group := memory.ChatSource("whatsapp", "main", "1@g.us", "dana", "m1", time.Now())
	notes, asked, changes := [2]*memory.Turn{new(memory.Turn), new(memory.Turn)}, 0, 0
	turn := func() int {
		if changes > 0 && asked > changes {
			return 1
		}
		return 0
	}
	srv.SetSessionNotes(func(string) *memory.Turn { asked++; return notes[turn()] })
	srv.SetSessionSource(func(string) memory.Source { return []memory.Source{memory.Internal("app"), group}[turn()] }, false)
	cred := sessiontoken.ForSession(workerTok, "run")
	search := func() string {
		w, _ := do(t, srv, "GET", "/api/memory/entries?limit=25&q=zebra", cred, nil)
		if w.Code != http.StatusOK && w.Code != http.StatusConflict {
			t.Fatalf("search: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	recall := func() string {
		text, _ := overMCP(t, srv, cred, "recall_memory", map[string]any{"query": "zebra"})
		return text
	}
	for name, read := range map[string]func() string{"recall_memory": recall, "karmax memory search": search} {
		asked, changes = 0, 0
		if text := read(); !strings.Contains(text, "oftheoperator") {
			t.Errorf("%s within a turn: %q", name, text)
		}
		// asked once more than while it was judged is the check before the answer
		judged := asked - 1
		asked, changes = 0, judged
		if text := read(); strings.Contains(text, "oftheoperator") || !strings.Contains(text, "is over") {
			t.Errorf("%s after its turn: %q", name, text)
		}
	}
}
