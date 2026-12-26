package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
)

// loomFake is a GitLoom that keeps documents in memory.
type loomFake struct {
	mu   sync.Mutex
	docs map[string]loomDoc
}

type loomDoc struct {
	Path, Content       string
	OccurredAt          int64 `json:"occurred_at"`
	Tags, Cues, Related []string
}

func (l *loomFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	path := r.URL.Query().Get("path")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct{ Memories []loomDoc }
		_ = json.NewDecoder(r.Body).Decode(&b)
		for _, d := range b.Memories {
			l.docs[d.Path] = d
		}
		reply(map[string]any{"written": len(b.Memories)})
	case r.Method == http.MethodDelete:
		for _, p := range strings.Split(path, ",") {
			delete(l.docs, p)
		}
		reply(map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		d, ok := l.docs[path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
			return
		}
		reply(map[string]any{"path": path, "content": d.Content, "occurred_at": d.OccurredAt, "updated_at": time.Now().Unix(),
			"user_tags": d.Tags, "cues": d.Cues, "related": d.Related})
	default:
		reply(map[string]any{"status": "ok", "memories": []any{}})
	}
}

func (l *loomFake) contents() map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]string{}
	for p, d := range l.docs {
		out[p] = d.Content
	}
	return out
}

// stoppedMover is a run that ends before its second move.
type stoppedMover struct {
	mover
	moves int
}

func (m *stoppedMover) Move(ctx context.Context, from, to string, only []string) (memory.Moved, error) {
	if m.moves++; m.moves > 1 {
		return memory.Moved{}, errors.New("stopped")
	}
	return m.mover.Move(ctx, from, to, only)
}

// The whole way: two documents into one page, a stop in the middle, the rest,
// the undo, and both again. At every step each note is somewhere, with where it
// came from, its metadata line, and read by who may read it and nobody else.
func TestAMoveTheWholeWay(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	t.Setenv("KARMAX_MEMORY_RECONCILE", "")
	t.Setenv("KARMAX_MEMORY_CAPTURE", "")
	const omarID, priyaID = "omar@chat.example", "priya@chat.example"
	ctx, s := context.Background(), planStore(t)
	loom := &loomFake{docs: map[string]loomDoc{}}
	srv := httptest.NewServer(loom)
	t.Cleanup(srv.Close)
	cfg := memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"}
	f := memory.NewFactory(t.TempDir(), s, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseGitLoom(cfg)
	f.UseScopes(memory.ScopesOn)
	m := f.For("agent", "agent")
	flush := func() {
		t.Helper()
		if err := f.FlushOutbox(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Three notes in two documents, each told by Omar in a message of its own.
	const first, second, page = "facts/people/omar.md", "facts/people/omar-bhai.md", "facts/people/omar-haddad/profile.md"
	from := map[string]string{ // note -> message
		"Omar heads delivery at Fabrikam.":    "m1",
		"Omar prefers calls after ten.":       "m2",
		"Omar bhai speaks Tamil and Kannada.": "m3",
	}
	for _, text := range slices.Sorted(maps.Keys(from)) {
		tag := "Omar"
		if from[text] == "m3" {
			tag = "Omar bhai"
		}
		if _, err := m.Save(ctx, memory.MemoryEntry{Content: text, Category: "relationship", Tags: []string{tag}, Importance: 2,
			Source: memory.ChatSource("whatsapp", "", omarID, omarID, from[text], time.Now())}); err != nil {
			t.Fatal(err)
		}
		flush()
	}
	const meta = "<!-- fact kind=preference -->"
	loom.mu.Lock()
	d := loom.docs[first]
	head, rest, ok := strings.Cut(d.Content[strings.Index(d.Content, "## "):], "\n")
	d.Content = d.Content[:strings.Index(d.Content, "## ")] + head + "\n" + meta + "\n" + rest
	loom.docs[first] = d
	loom.mu.Unlock()
	if !ok || len(loom.contents()) != 2 {
		t.Fatalf("setup: %q", loom.contents())
	}
	f.UsePeopleDirs(memory.PeopleDirsOn, memory.StoreRegister{DB: s})
	omar := memory.ChatSource("whatsapp", "", omarID, omarID, "m9", time.Now()).Asker()
	priya := memory.ChatSource("whatsapp", "", priyaID, priyaID, "m9", time.Now()).Asker()

	// where is each document's notes, with the messages they came from.
	where := func() map[string][]string {
		t.Helper()
		out := map[string][]string{}
		for path, text := range loom.contents() {
			for note := range from {
				if !strings.Contains(text, note) {
					continue
				}
				told := map[string]bool{}
				_, err := m.FactsFrom(ctx, path, func(src memory.Source) bool { told[src.MessageID] = true; return true })
				if err != nil {
					t.Fatal(err)
				}
				if !told[from[note]] {
					t.Fatalf("%s holds %q and does not know it came from %s: %v", path, note, from[note], told)
				}
				out[path] = append(out[path], from[note])
			}
			slices.Sort(out[path])
		}
		return out
	}
	check := func(at string) {
		t.Helper()
		docs, notes := loom.contents(), where()
		seen := map[string]bool{}
		read := ""
		for path := range docs {
			for _, id := range notes[path] {
				seen[id] = true
			}
			if e, err := m.As(omar).Load(ctx, path); err == nil && e != nil {
				read += e.Content
			}
			if e, err := m.As(priya).Load(ctx, path); err == nil && e != nil && strings.TrimSpace(e.Content) != "" {
				t.Fatalf("%s: Priya may read %s: %q", at, path, e.Content)
			}
		}
		if len(seen) != len(from) {
			t.Fatalf("%s: a note is nowhere: %q", at, docs)
		}
		for note := range from {
			if !strings.Contains(read, note) {
				t.Fatalf("%s: Omar may not read %q", at, note)
			}
		}
		if !strings.Contains(strings.Join(slices.Collect(maps.Values(docs)), "\n"), meta) {
			t.Fatalf("%s: the metadata line is gone: %q", at, docs)
		}
	}

	// The command's own memory only queues; KARMAX sends.
	cmd := memory.NewManager("memory-move", "agent", t.TempDir(), s, zap.NewNop())
	t.Cleanup(cmd.Stop)
	cmd.UseGitLoom(cfg)
	if err := cmd.QueueOnly(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func(at, plan, undo string, mv mover) (map[memory.MoveStep]int, error) {
		t.Helper()
		p, err := readPlan(plan, s)
		if err != nil || len(p.bad) > 0 {
			t.Fatalf("%s: %v %v", at, p.bad, err)
		}
		u, done, err := openUndo(filepath.Join(dir, undo))
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		counts, err := applyPlan(ctx, p, s, mv, u, io.Discard)
		check(at)
		flush()
		check(at + ", sent")
		return counts, err
	}
	all := func(at, plan, undo string) {
		t.Helper()
		for range 6 {
			counts, err := run(at, plan, undo, cmd)
			if err != nil {
				t.Fatalf("%s: %v", at, err)
			}
			if counts[memory.MoveDone] == 2 {
				return
			}
		}
		t.Fatalf("%s: never done: %q", at, loom.contents())
	}
	same := func(at string, want map[string][]string) {
		t.Helper()
		if got := where(); !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Fatalf("%s: the notes are at %v, want %v", at, got, want)
		}
	}

	began := where()
	moved := map[string][]string{page: {"m1", "m2", "m3"}}
	plan := writePlan(t, `{"from":"`+first+`","person":"omar-haddad","file":"profile","sure":true}`,
		`{"from":"`+second+`","person":"omar-haddad","file":"profile","sure":true}`)
	if _, err := run("the first run", plan, "undo.jsonl", &stoppedMover{mover: cmd}); err == nil {
		t.Fatal("the run was not stopped")
	}
	all("the rest", plan, "undo.jsonl")
	same("moved", moved)
	undo := filepath.Join(dir, "undo.jsonl")
	for _, again := range []string{"", " again"} {
		all("the undo"+again, undo, "redo.jsonl")
		same("undone"+again, began)
		if raw, err := os.ReadFile(undo); err != nil || strings.Count(string(raw), "\n") != 2 {
			t.Fatalf("the undo file: %q %v", raw, err)
		}
		for _, old := range []string{first, second} {
			if to, _ := s.MovedMemoryPath(old); to != old {
				t.Fatalf("after the undo%s %s reads %s", again, old, to)
			}
		}
		if again == "" {
			all("the same plan again", plan, "undo.jsonl")
			same("moved again", moved)
		}
	}
}
