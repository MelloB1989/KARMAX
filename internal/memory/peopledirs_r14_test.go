package memory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A one-word name out of the chat of somebody the directory does not know may
// be their own: StoreSubjects.Person says so, and the folder must not differ.
func TestR14AStrangersOneWordNameIsNobodysFolder(t *testing.T) {
	for name, src := range map[string]Source{
		"extracted": func() Source {
			s := ChatSource("whatsapp", "", "zed@s.whatsapp.net", "", "", time.Now())
			s.Writer = "zed@s.whatsapp.net"
			return s
		}(),
		"said": ChatSource("whatsapp", "", "zed@s.whatsapp.net", "zed@s.whatsapp.net", "m1", time.Now()),
	} {
		t.Run(name, func(t *testing.T) {
			r := newPeopleRig(t, PeopleDirsOn)
			r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
			r.alias("omar", "Omar")
			e := about("Omar", "Omar is moving to Delhi in May.")
			e.Source = src
			reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}}
			if s, ok := reg.Person(e, "Omar"); ok {
				t.Fatalf("the register says it is about %s", s)
			}
			if got := r.save(e); strings.HasPrefix(got, "facts/people/omar-haddad/") {
				t.Errorf("a stranger's note went to %s", got)
			}
		})
	}
}

// What an undo file holds, with KARMAX_MEMORY_FACTS off, for a page with a
// past: R14_UNDO=file writes it here and reads it in the version before.
func TestR14UndoFileOfAPageWithAPast(t *testing.T) {
	r, ctx := newCarryRig(t, "off"), context.Background()
	r.st.mu.Lock()
	r.st.docs[pageOmar] = endDoc{content: "Omar plays chess.", from: time.Now()}
	r.st.mu.Unlock()
	e := about("Omar", "Omar plays chess on Sundays.")
	e.ID, e.Source = pageOmar, Internal("t")
	was := &store.MemoryHistoryRow{ID: "h1", Doc: docKey(r.m.namespace, pageOmar), Old: "Omar plays chess.", New: e.Content, Why: "corrected", At: time.Now().UnixMilli()}
	if err := r.db.AddMemoryOutbox(store.MemoryOutboxRow{ID: "o1", Namespace: "none", Path: "x.md", Kind: "fact", Entry: "{}", Old: "[]", Status: store.OutboxSaved}, nil, nil, was, nil); err != nil {
		t.Fatal(err)
	}
	found, err := r.cmd.Finds(ctx, flatOmar, pageOmar, []string{fromPune})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(found)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", raw)
	if f := os.Getenv("R14_UNDO"); f != "" {
		if err := os.WriteFile(f, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// memory-merge comes between two steps of a move and merges the fact with its
// own copy at the new place, or with another note.
func TestR14AMergeDuringAMove(t *testing.T) {
	const merged = "Omar works from the Delhi office, on weekdays only."
	const flat = "facts/people/omar-h.md"
	for _, both := range []bool{true, false} {
		for _, back := range []bool{false, true} {
			r, ctx := newCarryRig(t, "off"), context.Background()
			facts := []string{fromDelhi}
			r.flush()
			r.st.mu.Lock()
			r.st.docs = map[string]endDoc{flat: {content: fromDelhi, from: time.Now().Add(-48 * time.Hour)}}
			r.st.mu.Unlock()
			was, err := r.cmd.Finds(ctx, flat, pageOmar, facts)
			if err != nil {
				t.Fatal(err)
			}
			move := func() (Moved, error) { return r.cmd.Move(ctx, flat, pageOmar, nil) }
			if _, err := move(); err != nil {
				t.Fatal(err)
			}
			r.flush()
			e := MemoryEntry{Content: merged, Category: "context", Tags: []string{"omar-both"}, Importance: 2, Source: Internal("merge")}
			from := []string{flat}
			if both {
				from = append(from, pageOmar)
			}
			_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(ctx), e, from...)
			if err := errors.Join(append(kept, err)...); err != nil {
				t.Logf("both=%v: kept: %v", both, err)
			}
			for range 3 {
				r.flush()
			}
			steps := func(what string, step func() (Moved, error)) {
				for range 6 {
					got, err := step()
					r.flush()
					if err != nil || got.Step == MoveDone {
						t.Logf("both=%v %s ends: %v, %v", both, what, got.Step, err)
						return
					}
				}
				t.Errorf("both=%v %s: never done", both, what)
			}
			steps("the move", move)
			if back {
				steps("the undo", func() (Moved, error) { return r.cmd.MoveBack(ctx, pageOmar, flat, facts, was) })
			}
			n := map[string]int{}
			for p, d := range r.docs() {
				t.Logf("both=%v back=%v %s: %q", both, back, p, d)
				for _, x := range []string{merged, fromDelhi} {
					n[x] += strings.Count(d, x)
				}
			}
			if n[merged] != 1 || n[fromDelhi] != 0 {
				t.Errorf("both=%v back=%v: %v", both, back, n)
			}
		}
	}
}

// A given alias out of a group is counted as a name that is nobody's.
func TestR14AGivenAliasIsNotListedAsNobodys(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	t.Setenv("KARMAX_MEMORY_FACTCHECK", "fields")
	t.Setenv("KARMAX_MEMORY_RECONCILE", "1")
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 200, FactCheck{Verdict: CheckNew}, &seen, &calls)
	r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
	r.alias("omar", "Haddu")
	r.f.UseSubjects(&StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}, Operator: []string{"Quinn"}})
	r.m.factShadow = newFactShadow(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"}, zap.NewNop())
	for _, name := range []string{"Haddu", "Quinn"} {
		for _, cat := range []string{"relationship", "context"} {
			r.save(MemoryEntry{Content: name + " likes tea " + cat, Category: cat, Tags: []string{name, "whatsapp"}, Source: ChatSource("whatsapp", "", "1@g.us", "", "", time.Now())})
			waitIdle(t, r.m.factShadow)
		}
	}
	got, err := r.db.UnresolvedNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got {
		t.Errorf("listed as nobody's: %q, seen %d", n.Name, n.Seen)
	}
}
