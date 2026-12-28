package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// moveRig is KARMAX with scopes on, a GitLoom that keeps documents, and the
// command that moves.
type moveRig struct {
	t    *testing.T
	s    *store.Store
	loom *loomFake
	f    *memory.ManagerFactory
	m    *memory.Manager
	cmd  *memory.Manager
	dir  string
	out  bytes.Buffer
}

func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	for k, v := range map[string]string{"OUTBOX": "1", "RECONCILE": "", "CAPTURE": "", "FACTS": "", "SCOPES": "on"} {
		t.Setenv("KARMAX_MEMORY_"+k, v)
	}
	r := &moveRig{t: t, s: planStore(t), loom: &loomFake{docs: map[string]loomDoc{}}, dir: t.TempDir()}
	srv := httptest.NewServer(r.loom)
	t.Cleanup(srv.Close)
	cfg := memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"}
	r.f = memory.NewFactory(t.TempDir(), r.s, zap.NewNop())
	t.Cleanup(r.f.StopAll)
	r.f.UseGitLoom(cfg)
	r.f.UseScopes(memory.ScopesOn)
	r.f.UsePeopleDirs(memory.PeopleDirsOn, memory.StoreRegister{DB: r.s})
	r.m = r.f.For("agent", "agent")
	r.cmd = memory.NewManager("memory-move", "agent", t.TempDir(), r.s, zap.NewNop())
	t.Cleanup(r.cmd.Stop)
	r.cmd.UseGitLoom(cfg)
	if err := r.cmd.QueueOnly(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *moveRig) flush() {
	r.t.Helper()
	if err := r.f.FlushOutbox(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// tell saves a note as somebody told it. part is a file of Omar Haddad's
// folder, or empty for the flat file of the tag.
func (r *moveRig) tell(text, tag, part string, src memory.Source) {
	r.t.Helper()
	e := memory.MemoryEntry{Content: text, Category: "relationship", Tags: []string{tag}, Importance: 2, Source: src}
	if part != "" {
		e.Person, e.Part = "omar-haddad", part
	} else {
		r.f.UsePeopleDirs(memory.PeopleDirsOff, nil)
		defer r.f.UsePeopleDirs(memory.PeopleDirsOn, memory.StoreRegister{DB: r.s})
	}
	if _, err := r.m.Save(context.Background(), e); err != nil {
		r.t.Fatal(err)
	}
	r.flush()
}

// run does a plan until nothing is under way, with each look at every step.
func (r *moveRig) run(plan, undo string, look func(at string)) map[memory.MoveStep]int {
	r.t.Helper()
	for i := range 12 {
		p, err := readPlan(plan, r.s)
		if err != nil || len(p.bad) > 0 {
			r.t.Fatal(p.bad, err)
		}
		u, done, err := openUndo(filepath.Join(r.dir, undo))
		if err != nil {
			r.t.Fatal(err)
		}
		counts, err := applyPlan(context.Background(), p, r.s, r.cmd, u, &r.out)
		done()
		if err != nil {
			r.t.Fatal(err)
		}
		look(fmt.Sprintf("%s, run %d, queued", filepath.Base(plan), i))
		r.flush()
		look(fmt.Sprintf("%s, run %d, sent", filepath.Base(plan), i))
		if counts[memory.MoveQueued]+counts[memory.MoveRemoving] == 0 {
			return counts
		}
	}
	r.t.Fatalf("never done: %q", r.loom.contents())
	return nil
}

func (r *moveRig) tags(path string) string {
	r.loom.mu.Lock()
	defer r.loom.mu.Unlock()
	return strings.Join(slices.Sorted(slices.Values(r.loom.docs[path].Tags)), " ")
}

func chat(id, person, msg string) memory.Source {
	return memory.ChatSource("whatsapp", "", id, person, msg, time.Now())
}

const (
	omarChat, priyaChat, zoyaChat, team = "omar@chat.example", "priya@chat.example", "zoya@chat.example", "team@g.example"
	flat, page, rulesPage               = "facts/people/omar.md", "facts/people/omar-haddad/profile.md", "facts/people/omar-haddad/rules.md"
)

// Whoever could read a fact before a move can read it at every step of it,
// after it and after its undo, and nobody else can, whatever else its page
// holds and for whom.
func TestAMoveKeepsWhoMayReadEachFact(t *testing.T) {
	readers := map[string]memory.Asker{
		"the operator": memory.TheOperator, "Omar": chat(omarChat, omarChat, "q").Asker(), "Priya": chat(priyaChat, priyaChat, "q").Asker(),
		"Zoya": chat(zoyaChat, zoyaChat, "q").Asker(), "the team": chat(team, zoyaChat, "q").Asker(),
	}
	notes := map[string]memory.Source{
		"Omar told that he likes tea.":              chat(omarChat, omarChat, "m1"),
		"The team knows that Omar is in Pune.":      chat(team, priyaChat, "m2"),
		"Only the operator knows of Omar's review.": memory.Internal("test"),
		"Omar speaks Tamil and Kannada.":            chat(omarChat, omarChat, "m3"),
		"Omar has a red bicycle.":                   chat(team, omarChat, "m4"),
	}
	for name, held := range map[string]map[string]memory.Source{
		"no page":                  nil,
		"a page of Priya's":        {"Omar owes Priya a lunch.": chat(priyaChat, priyaChat, "p1")},
		"a page of the operator's": {"The operator pays Omar well.": memory.Internal("test")},
		"a page of the team's":     {"Omar runs the standup.": chat(team, omarChat, "p2")},
		"a page that says the same to others": {
			"Omar speaks Tamil and Kannada.": chat(priyaChat, priyaChat, "p3"), // told to Priya too
			"Omar has a red bicycle.":        chat(team, zoyaChat, "p4"),       // to the same team, by somebody else
			"Omar told that he likes tea.":   memory.Internal("test"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMoveRig(t)
			for _, text := range slices.Sorted(maps.Keys(notes)) {
				r.tell(text, "Omar", "", notes[text])
			}
			for _, text := range slices.Sorted(maps.Keys(held)) {
				r.tell(text, "Omar Haddad", "profile", held[text])
			}
			// who reads what, in any document and in each.
			who := func() (any, each map[string]bool) {
				t.Helper()
				any, each = map[string]bool{}, map[string]bool{}
				for reader, a := range readers {
					for _, path := range []string{flat, page} {
						e, err := r.m.As(a).Load(context.Background(), path)
						if err != nil || e == nil {
							continue
						}
						for _, text := range slices.Concat(slices.Collect(maps.Keys(notes)), slices.Collect(maps.Keys(held))) {
							if strings.Contains(e.Content, text) {
								any[reader+": "+text], each[reader+" in "+path+": "+text] = true, true
							}
						}
					}
				}
				return any, each
			}
			began, inEach := who()
			for _, c := range []struct {
				is   bool
				read string
			}{
				{true, "Omar: Omar told that he likes tea."}, {false, "Priya: Omar told that he likes tea."},
				{true, "the team: The team knows that Omar is in Pune."}, {false, "Omar: The team knows that Omar is in Pune."},
				{true, "the operator: Only the operator knows of Omar's review."}, {false, "Omar: Only the operator knows of Omar's review."},
			} {
				if began[c.read] != c.is {
					t.Fatalf("setup: %q is %v: %v", c.read, !c.is, began)
				}
			}
			same := func(at string) {
				t.Helper()
				if got, _ := who(); !maps.Equal(got, began) {
					t.Fatalf("%s: they read\n%v, and before\n%v", at, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(began)))
				}
			}
			tags := r.tags(page)
			plan := writePlan(t, `{"from":"`+flat+`","person":"omar-haddad","file":"profile","sure":true}`)
			for range 2 {
				r.run(plan, "undo.jsonl", same)
				if docs := r.loom.contents(); len(docs) != 1 || docs[page] == "" {
					t.Fatalf("not moved: %q", docs)
				}
				if held["Omar has a red bicycle."].Person != "" {
					// Both who told the team are known, as either may decide.
					st, err := r.cmd.Finds(context.Background(), page, flat, []string{"Omar has a red bicycle."})
					if err != nil {
						t.Fatal(err)
					}
					told := map[string]bool{}
					for _, of := range st.Sources {
						for _, s := range of {
							told[s.Person] = true
						}
					}
					if !told[omarChat] || !told[zoyaChat] {
						t.Fatalf("who told the team: %v", told)
					}
				}
				r.run(filepath.Join(r.dir, "undo.jsonl"), "redo.jsonl", same)
				if _, got := who(); !maps.Equal(got, inEach) {
					t.Fatalf("after the undo they read\n%v, and before\n%v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(inEach)))
				}
				if got := r.tags(page); got != tags {
					t.Fatalf("the page's tags are %q, and were %q", got, tags)
				}
			}
		})
	}
}

// Only a rules.md is read by its place: what others may read does not go in,
// and no rule comes out, but by the undo of what went in.
func TestAMoveIntoOrOutOfTheRulesIsRefused(t *testing.T) {
	r := newMoveRig(t)
	const told, own, rule = "Omar told that he likes tea.", "Omar gets no advance.", "Omar is never called on Sundays."
	r.tell(told, "Omar", "", chat(omarChat, omarChat, "m1"))
	r.tell(own, "Haddad", "", memory.Internal("test"))
	r.tell(rule, "Omar Haddad", "rule", memory.Internal("test"))
	began := r.loom.contents()
	if len(began) != 3 || began[rulesPage] == "" {
		t.Fatalf("setup: %q", began)
	}
	plan := writePlan(t, `{"from":"`+flat+`","person":"omar-haddad","file":"rules","sure":true}`,
		`{"from":"facts/people/haddad.md","person":"omar-haddad","file":"rules","sure":true}`,
		`{"from":"`+rulesPage+`","person":"omar-haddad","file":"profile","sure":true}`)
	look := func(at string) {
		t.Helper()
		docs := r.loom.contents()
		if docs[flat] != began[flat] || !strings.Contains(docs[rulesPage], rule) || docs[page] != "" {
			t.Fatalf("%s: %q", at, docs)
		}
	}
	if counts := r.run(plan, "undo.jsonl", look); counts[moveRefused] != 2 || counts[memory.MoveDone] != 1 {
		t.Fatalf("%v", counts)
	}
	if out := r.out.String(); !strings.Contains(out, "line 1: refused") || !strings.Contains(out, "line 3: refused") {
		t.Fatalf("not reported: %s", out)
	}
	if docs := r.loom.contents(); !strings.Contains(docs[rulesPage], own) {
		t.Fatalf("the operator's own note was not moved: %q", docs)
	}
	raw, err := os.ReadFile(filepath.Join(r.dir, "undo.jsonl"))
	if err != nil || strings.Count(string(raw), "\n") != 1 {
		t.Fatalf("the undo file: %q %v", raw, err)
	}
	r.run(filepath.Join(r.dir, "undo.jsonl"), "redo.jsonl", look)
	if docs := r.loom.contents(); !maps.Equal(docs, began) {
		t.Fatalf("after the undo %q, and before %q", docs, began)
	}
}

// What somebody else writes to the page between a move and its undo stays: a
// new note, the tags it gave, and a fact that was moved, told by them as well.
func TestAnUndoKeepsWhatOthersWroteToThePage(t *testing.T) {
	r := newMoveRig(t)
	const moved, both, there, later = "Omar told that he likes tea.", "Omar speaks Tamil and Kannada.", "Omar runs the standup.", "Omar has a new laptop."
	r.tell(moved, "Omar", "", chat(omarChat, omarChat, "m1"))
	r.tell(both, "cricket", "", chat(omarChat, omarChat, "m2"))
	r.tell("Omar plays on Sundays.", "cricket", "", chat(omarChat, omarChat, "m6")) // goes back, unlike the other
	r.tell(there, "standup", "profile", chat(team, omarChat, "m3"))
	docs := r.loom.contents()
	if len(docs) != 3 {
		t.Fatalf("setup: %q", docs)
	}
	plan := writePlan(t, `{"from":"`+flat+`","person":"omar-haddad","file":"profile","sure":true}`,
		`{"from":"facts/people/cricket.md","person":"omar-haddad","file":"profile","sure":true}`)
	none := func(string) {}
	r.run(plan, "undo.jsonl", none)
	if got := r.tags(page); !strings.Contains(got, "cricket") || !strings.Contains(got, "omar") {
		t.Fatalf("setup: the page's tags are %q", got)
	}
	r.tell(later, "cricket", "profile", chat(priyaChat, priyaChat, "m4")) // a tag the move gave the page too
	r.tell(both, "languages", "profile", chat(priyaChat, priyaChat, "m5"))
	r.run(filepath.Join(r.dir, "undo.jsonl"), "redo.jsonl", none)
	got := r.loom.contents()
	if got[flat] != docs[flat] || got["facts/people/cricket.md"] != docs["facts/people/cricket.md"] {
		t.Fatalf("the documents are not as they were: %q, and were %q", got, docs)
	}
	for text, want := range map[string]bool{there: true, later: true, both: true, moved: false, "Omar plays on Sundays.": false} {
		if strings.Contains(got[page], text) != want {
			t.Errorf("the page has %q: %v: %q", text, !want, got[page])
		}
	}
	tags := strings.Fields(r.tags(page))
	for tag, want := range map[string]bool{"standup": true, "cricket": true, "languages": true, "omar": false} {
		if slices.Contains(tags, tag) != want {
			t.Errorf("the page has the tag %s: %v: %v", tag, !want, tags)
		}
	}
	for text, readers := range map[string]map[string]bool{both: {priyaChat: true, omarChat: false}, later: {priyaChat: true, omarChat: false}} {
		for id, want := range readers {
			e, err := r.m.As(chat(id, id, "q").Asker()).Load(context.Background(), page)
			if is := err == nil && e != nil && strings.Contains(e.Content, text); is != want {
				t.Errorf("%s reads %q on the page: %v", id, text, is)
			}
		}
	}
}
