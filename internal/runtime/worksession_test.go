package runtime

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// karmaxOnPath builds the karmax command into dir, before a test takes PATH away.
func karmaxOnPath(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "karmax")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "github.com/MelloB1989/karmax/cmd/karmax").CombinedOutput(); err != nil {
		t.Fatalf("building karmax: %v\n%s", err, out)
	}
	return bin
}

// What a sweep tells the orchestrator to do about an item without an owner, a
// session does: with its own environment, the real command and the real API.
func TestASessionDoesWhatTheSweepAsks(t *testing.T) {
	karmax := karmaxOnPath(t)
	rt := sessionRuntime(t)
	// The stand-in for claude reads the item out of its prompt and runs what
	// the prompt says.
	script := `#!/bin/bash
while IFS= read -r line; do
  [[ $line =~ (w_[0-9A-Za-z]+) ]] && id=${BASH_REMATCH[1]}
  if [[ $line == *"karmax work show "* ]]; then
    for args in "show $id" "claim $id" "note $id picked_up" "--as operator done $id x" "--as task:t9 done $id x" "routes" "done $id answered"; do
      echo "== $args"
      '` + karmax + `' work $args 2>&1; echo "exit $?"
    done > "$PWD/out"
  elif [[ $line == *"look at"* ]]; then
    '` + karmax + `' work show "$id" > "$PWD/chat" 2>&1; echo "exit $?" >> "$PWD/chat"
  fi
  echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	e := work.New(rt.store, work.Options{Mode: work.On, Claims: true})
	srv := api.New("127.0.0.1:0", 0, madeUpFull, madeUpSession, nil, rt.store, nil, rt.memory, rt.cfg, zap.NewNop())
	srv.SetWorkerToken(madeUpWorker)
	srv.SetWork(e)
	srv.SetSessionSource(rt.turnSource, false)
	srv.SetSessionActor(rt.runActor)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	rt.apiBaseURL = ts.URL
	sup := rt.startHarness()
	t.Cleanup(sup.Shutdown)
	rt.harness = sup

	p, err := e.Create(t.Context(), work.Event{ID: "e1", Title: "the lift", What: "it is stuck", Arrival: work.Arrival{Chats: []string{"chat:a"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var prompt string
	hands := &workHands{told: e.MarkTold, wake: func(_, _, p, about string) error { prompt = p + "\n\n" + about; return nil }}
	if err := hands.giveTurn(t.Context(), []work.Item{p.Item}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	send := func(from memory.Source, text string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(memory.WithSource(context.Background(), from), time.Minute)
		defer cancel()
		if _, err := sup.SendWith(ctx, "agent:main", "orchestrator", text, harness.Options{Workdir: dir}); err != nil {
			t.Fatal(err)
		}
	}
	send(memory.Internal("work-ownerless"), prompt)
	out, _ := os.ReadFile(filepath.Join(dir, "out"))
	var exits []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "exit ") {
			exits = append(exits, l)
		}
	}
	if want := []string{"exit 0", "exit 0", "exit 0", "exit 1", "exit 1", "exit 1", "exit 0"}; !slices.Equal(exits, want) || !strings.Contains(string(out), "the lift") {
		t.Fatalf("%v, want %v:\n%s", exits, want, out)
	}
	it, err := e.Get(t.Context(), p.Item.ID)
	if err != nil || it.Status != work.Done || it.Outcome != "answered" || !it.Owner.Names(work.Actor{Kind: work.Orchestrator, Session: "agent:main"}) {
		t.Errorf("%+v %v", it, err)
	}
	if notes, _ := e.Notes(t.Context(), work.NoteQuery{Item: it.ID}); len(notes) != 1 || notes[0].By != "orchestrator:agent:main" {
		t.Errorf("%+v", notes)
	}

	// The same session on a stranger's turn does not see it.
	send(memory.ChatSource("whatsapp", "", "dana@example", "dana", "m1", time.Now()), "look at "+it.ID)
	if seen, _ := os.ReadFile(filepath.Join(dir, "chat")); strings.Contains(string(seen), "the lift") || !strings.Contains(string(seen), "exit 1") {
		t.Errorf("a chat was shown the operator's item:\n%s", seen)
	}
	// A run that is over, or never was, has no name.
	if _, ok := rt.runActor("run-gone"); ok {
		t.Error("a run that is over still has a name")
	}
}
