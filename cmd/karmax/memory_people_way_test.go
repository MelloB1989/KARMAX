package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		file, section, _ := strings.Cut(path, "#")
		d, ok := l.docs[file]
		title := ""
		if section != "" && ok { // a section is answered without its header
			ok = false
			for _, sec := range strings.Split("\n"+d.Content, "\n## ")[1:] {
				header, body, _ := strings.Cut(sec, "\n")
				if strings.ReplaceAll(header, " ", "-") == section {
					title, d.Content, ok = header, strings.TrimSpace(body), true
				}
			}
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
			return
		}
		reply(map[string]any{"path": path, "title": title, "content": d.Content, "occurred_at": d.OccurredAt, "updated_at": time.Now().Unix(),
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

// stoppedMover is a run that ends after so many moves.
type stoppedMover struct {
	mover
	moves int
}

func (m *stoppedMover) Move(ctx context.Context, from, to string, only []string) (memory.Moved, error) {
	if m.moves--; m.moves < 0 {
		return memory.Moved{}, errors.New("stopped")
	}
	return m.mover.Move(ctx, from, to, only)
}

func (m *stoppedMover) MoveBack(ctx context.Context, from, to string, only []string, was memory.Standing) (memory.Moved, error) {
	if m.moves--; m.moves < 0 {
		return memory.Moved{}, errors.New("stopped")
	}
	return m.mover.MoveBack(ctx, from, to, only, was)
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
	if _, err := run("the first run", plan, "undo.jsonl", &stoppedMover{mover: cmd, moves: 1}); err == nil {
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

// An apply and its undo leave every document as it was: its notes in their
// order, their headers and metadata, their sources, and the tags of what was
// moved from. Two documents and, in one case, the page itself say the same, and
// the undo stops after any of its moves, is sent, and goes on.
func TestAnUndoEndsWhereItBegan(t *testing.T) {
	const a, b, c, page = "facts/people/omar.md", "facts/people/omar-bhai.md", "facts/people/haddad.md", "facts/people/omar-haddad/profile.md"
	const shared = "Omar speaks Tamil and Kannada."
	docs := map[string]string{
		a: "Omar heads delivery at Fabrikam.\n\n## 2026-02-03 tamil\n\n" + shared + "\n\n## 2026-02-04 calls\n<!-- fact kind=preference -->\n\nOmar prefers calls after ten.",
		b: "## 2026-01-05 first\n\nOmar has a red bicycle.\n\n## 2026-03-01 languages\n\n" + shared + "\n\n## 2026-01-09 tea\n\nOmar drinks tea.",
		c: "Omar sits in Pune.\n\n## 2026-04-01 one\n\nOmar has a cat.\n\n## 2026-04-02 two\n\nOmar has a dog.\n\n## 2026-04-03 three\n\nOmar has a boat.",
	}
	for _, held := range []bool{false, true} {
		for _, stop := range []int{0, 1, 2, 3, 4, 6, 8, 9} {
			t.Run(fmt.Sprintf("held %v, stopped after %d", held, stop), func(t *testing.T) {
				t.Parallel()
				ctx, s := context.Background(), planStore(t)
				loom := &loomFake{docs: map[string]loomDoc{}}
				srv := httptest.NewServer(loom)
				t.Cleanup(srv.Close)
				cfg := memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"}
				f := memory.NewFactory(t.TempDir(), s, zap.NewNop())
				f.UseGitLoom(cfg)
				m := f.For("agent", "agent")
				flush := func() {
					t.Helper()
					if err := f.FlushOutbox(ctx); err != nil {
						t.Fatal(err)
					}
				}
				want := maps.Clone(docs)
				want[page] = "Omar is a colleague.\n\n## 2026-01-02 berlin\n\nOmar was in Berlin."
				if held {
					want[page] = "Omar is a colleague.\n\n## 2026-01-01 speaks\n\n" + shared + "\n\n## 2026-01-02 berlin\n\nOmar was in Berlin."
				}
				// Every note is told in a chat of its own document.
				tags := map[string]string{a: "Omar", b: "Omar bhai", c: "Haddad", page: "Omar Haddad"}
				for path, text := range want {
					for i, sec := range strings.Split(text, "\n\n") {
						if strings.HasPrefix(sec, "## ") {
							continue
						}
						e := memory.MemoryEntry{Content: sec, Category: "relationship", Tags: []string{tags[path]}, Importance: 2,
							Source: memory.ChatSource("whatsapp", "", path+"@chat.example", path+"@chat.example", fmt.Sprint(path, i), time.Now())}
						if path == page {
							e.Person, e.Part = "omar-haddad", "profile"
						}
						if _, err := m.Save(ctx, e); err != nil {
							t.Fatal(err)
						}
						flush()
					}
				}
				loom.mu.Lock()
				for path, text := range want {
					d, ok := loom.docs[path]
					if !ok {
						t.Errorf("setup: no %s", path)
					}
					d.Content = text
					loom.docs[path] = d
				}
				loom.mu.Unlock()
				// Another run of KARMAX, which does not remember its writes.
				f.StopAll()
				f = memory.NewFactory(t.TempDir(), s, zap.NewNop())
				t.Cleanup(f.StopAll)
				f.UseGitLoom(cfg)
				f.UsePeopleDirs(memory.PeopleDirsOn, memory.StoreRegister{DB: s})
				f.For("agent", "agent")
				cmd := memory.NewManager("memory-move", "agent", t.TempDir(), s, zap.NewNop())
				t.Cleanup(cmd.Stop)
				cmd.UseGitLoom(cfg)
				if err := cmd.QueueOnly(); err != nil {
					t.Fatal(err)
				}
				state := func() map[string]string {
					t.Helper()
					out := loom.contents()
					for _, path := range slices.Collect(maps.Keys(out)) {
						// One fact at a time, so that its sources are its own.
						for _, sec := range strings.Split(out[path], "\n\n") {
							if strings.HasPrefix(sec, "## ") {
								continue
							}
							st, err := cmd.Finds(ctx, path, "facts/people/nobody.md", []string{sec})
							if err != nil {
								t.Fatal(err)
							}
							var told []string
							for _, of := range st.Sources {
								for _, src := range of {
									told = append(told, src.MessageID+"/"+src.Audience)
								}
							}
							slices.Sort(told)
							out[path+" | "+sec] = strings.Join(told, " ")
						}
						if path != page {
							loom.mu.Lock()
							out[path+" | tags"] = strings.Join(slices.Sorted(slices.Values(loom.docs[path].Tags)), " ")
							loom.mu.Unlock()
						}
					}
					return out
				}
				dir := t.TempDir()
				run := func(plan, undo string, mv mover) (map[memory.MoveStep]int, error) {
					t.Helper()
					p, err := readPlan(plan, s)
					if err != nil || len(p.bad) > 0 {
						t.Fatal(p.bad, err)
					}
					u, done, err := openUndo(filepath.Join(dir, undo))
					if err != nil {
						t.Fatal(err)
					}
					defer done()
					counts, err := applyPlan(ctx, p, s, mv, u, io.Discard)
					flush()
					all := strings.Join(slices.Collect(maps.Values(loom.contents())), "\n")
					for _, text := range want {
						for _, sec := range strings.Split(text, "\n\n") {
							if !strings.HasPrefix(sec, "## ") && !strings.Contains(all, sec) {
								t.Fatalf("%q is nowhere", sec)
							}
						}
					}
					return counts, err
				}
				all := func(plan, undo string) {
					t.Helper()
					for range 12 {
						counts, err := run(plan, undo, cmd)
						if err != nil {
							t.Fatal(err)
						}
						if counts[memory.MoveQueued]+counts[memory.MoveRemoving] == 0 {
							return
						}
					}
					t.Fatalf("never done: %q", loom.contents())
				}
				began := state()
				plan := writePlan(t, `{"from":"`+a+`","person":"omar-haddad","file":"profile","sure":true}`,
					`{"from":"`+b+`","person":"omar-haddad","file":"profile","sure":true}`,
					`{"from":"`+c+`","section":"2026-04-01-one","person":"omar-haddad","file":"profile","sure":true}`,
					`{"from":"`+c+`","section":"2026-04-02-two","person":"omar-haddad","file":"profile","sure":true}`)
				undo := filepath.Join(dir, "undo.jsonl")
				for _, again := range []string{"", " again"} {
					all(plan, "undo.jsonl")
					if got := loom.contents(); len(got) != 2 || strings.Count(got[page], shared) != 1 || !strings.Contains(got[page], "cat") || !strings.Contains(got[page], "dog") {
						t.Fatalf("applied%s: %q", again, got)
					}
					mv, stopped := &stoppedMover{mover: cmd, moves: stop}, false
					for i := 0; i < 12 && !stopped; i++ {
						_, err := run(undo, "redo.jsonl", mv)
						stopped = err != nil
					}
					if !stopped {
						t.Fatalf("the undo%s was not stopped after %d moves", again, stop)
					}
					all(undo, "redo.jsonl")
					got := state()
					for _, k := range slices.Sorted(maps.Keys(began)) {
						if got[k] != began[k] {
							t.Errorf("undone%s: %s is\n%q, and was\n%q", again, k, got[k], began[k])
						}
					}
					if len(got) != len(began) {
						t.Errorf("undone%s: %q", again, got)
					}
				}
			})
		}
	}
}

// The undo file is never the plan itself, by whatever name.
func TestTheUndoFileIsNotThePlan(t *testing.T) {
	plan := writePlan(t, `{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`)
	before, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "undo.jsonl")
	if err := os.Symlink(plan, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "on")
	for _, undo := range []string{plan, filepath.Dir(plan) + "/./" + filepath.Base(plan), link} {
		cmd := memoryPeopleMoveCmd()
		cmd.SetArgs([]string{"--plan", plan, "--apply", "--undo", undo})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "names the plan itself") {
			t.Fatalf("%s: %v", undo, err)
		}
	}
	if after, _ := os.ReadFile(plan); string(after) != string(before) {
		t.Fatalf("the plan was written to: %q", after)
	}
}
