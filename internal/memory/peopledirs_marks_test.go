package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

const (
	flatOmar, pageOmar  = "facts/people/omar.md", "facts/people/omar-haddad/profile.md"
	fromPune, fromDelhi = "Omar works from the Pune office on weekdays.", "Omar works from the Delhi office on weekdays."
	likesTea            = "Omar likes ginger tea in the morning."
)

type carryRig struct {
	*peopleRig
	cmd  *Manager
	kind string
}

// newCarryRig has notes by Omar, the first of which is no longer so, or not
// settled, by the marks of a kind: "mark", "ended", "open", or "off" for none.
func newCarryRig(t *testing.T, kind string) *carryRig {
	t.Helper()
	r := &carryRig{newPeopleRig(t, PeopleDirsOff), nil, kind}
	r.f.UseScopes(ScopesOn)
	r.cmd = NewManager("memory-move", "agent", t.TempDir(), r.db, zap.NewNop())
	t.Cleanup(r.cmd.Stop)
	r.cmd.UseGitLoom(r.m.remote.cfg)
	if err := r.cmd.QueueOnly(); err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{fromPune, fromDelhi, likesTea} {
		e := about("Omar", text)
		e.Source = ChatSource("whatsapp", "", "omar@chat.example", "omar@chat.example", fmt.Sprint("m", i), time.Now())
		if got := r.save(e); got != flatOmar {
			t.Fatalf("%q was filed at %s", text, got)
		}
	}
	if kind != "off" {
		mode := FactsTold
		if kind == "mark" {
			mode = FactsMark
		}
		r.f.UseFacts(FactsConfig{Mode: mode})
		r.end(flatOmar, fromPune, flatOmar, fromDelhi)
	}
	return r
}

// end notes that one sentence is outdated by another.
func (r *carryRig) end(path, text, by, now string) {
	r.t.Helper()
	ns, at := r.m.namespace, time.Now().Add(-time.Hour)
	doc := docKey(ns, path)
	c := store.NoteChange{Namespace: ns, Seen: -1, At: at.UnixMilli()}
	ended := store.NameRow{ID: shortHash(nameEnded, doc, factHash(text)), Namespace: ns, Kind: nameEnded, Name: doc, Means: text, Boundary: "m1", At: c.At}
	switch r.kind {
	case "mark":
		c.Said = append(r.m.saidRows(path, text, at.Add(-48*time.Hour), 0, 0), r.m.saidRows(by, now, at, 0, 0)...)
		m := store.MarkRow{Namespace: ns, Kind: store.MarkOutdated, At: c.At,
			Old: store.MarkSide{Doc: doc, Path: path, Fact: factHash(text), Text: text, At: c.Said[0].At},
			New: store.MarkSide{Doc: docKey(ns, by), Path: by, Fact: factHash(now), Text: now, At: c.At}}
		m.ID = markID(m)
		c.Marks = []store.MarkRow{m}
	case "open":
		c.Names = []store.NameRow{{ID: shortHash(nameOpen, ended.ID), Namespace: ns, Kind: nameOpen, Name: doc, Means: text, Boundary: path, At: c.At}}
	default:
		c.Names = []store.NameRow{ended}
	}
	if err := r.db.SaveNoteChange(c); err != nil {
		r.t.Fatal(err)
	}
}

func (r *carryRig) flush() {
	r.t.Helper()
	if err := r.f.FlushOutbox(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// reads is how each kind of reader is told a sentence, in an answer and in
// each document: not at all, as it is, or marked.
func (r *carryRig) reads(text string, paths ...string) map[string]string {
	r.t.Helper()
	dm := func(id string) Asker { return ChatSource("whatsapp", "", id, id, "q", time.Now()).Asker() }
	out := map[string]string{}
	for name, who := range map[string]Asker{"operator": TheOperator, "Omar": dm("omar@chat.example"), "Priya": dm("priya@chat.example"),
		"a group": ChatSource("whatsapp", "", "team@g.example", "omar@chat.example", "q", time.Now()).Asker()} {
		say := func(where, got string) {
			for _, l := range strings.Split(got, "\n") {
				if !strings.Contains(l, text) {
					continue
				}
				how := "as it is"
				if strings.Contains(l, earlierUntil) || strings.Contains(l, noLonger) || strings.Contains(l, unsettled) {
					how = "marked"
				}
				if was := out[name+where]; was != "" && was != how {
					how = "both ways"
				}
				out[name+where] = how
			}
		}
		got, err := r.m.Recall(context.Background(), Query{Text: "Where is the office Omar works from on weekdays?", TopK: 9}, who)
		if err != nil {
			r.t.Fatal(err)
		}
		say(" asks", texts(got))
		for _, p := range paths {
			if e, err := r.m.As(who).Load(context.Background(), p); err == nil && e != nil {
				say(" opens", e.Content)
			}
		}
	}
	return out
}

// rows is all that is kept by document about the facts of two of them.
func (r *carryRig) rows() []string {
	r.t.Helper()
	var out []string
	docs := []string{docKey(r.m.namespace, flatOmar), docKey(r.m.namespace, pageOmar)}
	said, err := r.db.SaidIn(docs)
	marks, err2 := r.db.MarksOn(docs)
	names, err3 := r.db.FactNames(r.m.namespace)
	if err := errors.Join(err, err2, err3); err != nil {
		r.t.Fatal(err)
	}
	for _, x := range said {
		out = append(out, fmt.Sprint("said ", x.Path, x.Fact, x.At, x.Until))
	}
	for _, x := range marks {
		out = append(out, fmt.Sprint("mark ", x.ID, x.Old.Path, x.New.Path, x.Undone != 0))
	}
	for _, x := range names {
		out = append(out, fmt.Sprint("name ", x.ID, x.Kind, x.Name, x.Boundary, x.At))
	}
	for _, d := range docs {
		past, err := r.db.MemoryHistory(d, 100)
		if err != nil {
			r.t.Fatal(err)
		}
		for _, x := range past {
			out = append(out, fmt.Sprint("history ", d, x.Old, x.New))
		}
	}
	slices.Sort(out)
	return out
}

// all moves until it is done, with a look after every step and every send.
func (r *carryRig) all(step func() (Moved, error), look func(at string)) {
	r.t.Helper()
	for i := range 8 {
		got, err := step()
		if err != nil {
			r.t.Fatal(err)
		}
		look(fmt.Sprintf("step %d (%v), queued", i, got.Step))
		r.flush()
		look(fmt.Sprintf("step %d (%v), sent", i, got.Step))
		if got.Step == MoveDone {
			return
		}
	}
	r.t.Fatalf("never done: %q", r.docs())
}

// What is no longer so, or not settled, reads so to everybody before a move,
// at every step of it, after it and after its undo; and the undo leaves the
// rows as they were. With nothing noted, nothing is written.
func TestAMoveCarriesWhatIsNoLongerSo(t *testing.T) {
	for _, kind := range []string{"mark", "ended", "open", "off"} {
		for name, c := range map[string]struct {
			only []string
			held string
		}{
			"the whole note": {}, "one fact": {only: []string{fromPune}}, "all but what ended it": {only: []string{fromPune, likesTea}},
			"what ended it": {only: []string{fromDelhi}}, "a page that says it too": {held: fromPune}, "a page of its own": {held: "Omar plays chess on Sundays."},
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				r, ctx := newCarryRig(t, kind), context.Background()
				if c.held != "" {
					r.f.UsePeopleDirs(PeopleDirsOn, StoreRegister{DB: r.db})
					r.f.UseFacts(FactsConfig{})
					e := about("Omar Haddad", c.held)
					e.Person, e.Part = "omar-haddad", PartProfile
					e.Source = ChatSource("whatsapp", "", "omar@chat.example", "omar@chat.example", "p1", time.Now())
					if _, err := r.m.Save(ctx, e); err != nil {
						t.Fatal(err)
					}
					r.flush()
					if !strings.Contains(r.docs()[pageOmar], c.held) {
						t.Fatalf("setup: %q", r.docs())
					}
					if kind != "off" {
						mode := FactsTold
						if kind == "mark" {
							mode = FactsMark
						}
						r.f.UseFacts(FactsConfig{Mode: mode})
						if c.held == fromPune {
							r.end(pageOmar, fromPune, flatOmar, fromDelhi)
						}
					}
				}
				paths := []string{flatOmar, pageOmar}
				began, tea, rows := r.reads(fromPune, paths...), r.reads(likesTea, paths...), r.rows()
				want := "marked"
				if kind == "off" {
					want = "as it is"
				}
				if began["operator asks"] != want || began["Omar opens"] != want || began["Priya asks"] != "" {
					t.Fatalf("setup: %v", began)
				}
				same := func(at string) {
					t.Helper()
					if got := r.reads(fromPune, paths...); fmt.Sprint(got) != fmt.Sprint(began) {
						t.Fatalf("%s: read as\n%v, and before\n%v\nrows %q", at, got, began, r.rows())
					}
					if got := r.reads(likesTea, paths...); fmt.Sprint(got) != fmt.Sprint(tea) {
						t.Fatalf("%s: the other is read as\n%v, and before\n%v", at, got, tea)
					}
					if kind == "off" && fmt.Sprint(r.rows()) != fmt.Sprint(rows) {
						t.Fatalf("%s: rows were written: %q", at, r.rows())
					}
				}
				facts := c.only
				if facts == nil {
					facts = []string{fromPune, fromDelhi, likesTea}
				}
				for round := range 2 {
					was, err := r.cmd.Finds(ctx, flatOmar, pageOmar, facts)
					if err != nil || was.Refused != nil {
						t.Fatal(err, was.Refused)
					}
					r.all(func() (Moved, error) { return r.cmd.Move(ctx, flatOmar, pageOmar, c.only) }, func(at string) { same(fmt.Sprint("move ", round, " ", at)) })
					if d := r.docs()[flatOmar]; strings.Contains(d, facts[0]) {
						t.Fatalf("not moved: %q", d)
					}
					for _, x := range r.rows() {
						if kind != "off" && c.only == nil && strings.Contains(x, flatOmar) && !strings.HasPrefix(x, "history") {
							t.Fatalf("left at the old place: %s", x)
						}
					}
					r.all(func() (Moved, error) { return r.cmd.MoveBack(ctx, pageOmar, flatOmar, facts, was) }, func(at string) { same(fmt.Sprint("undo ", round, " ", at)) })
					if got := r.rows(); !slices.Equal(got, rows) {
						t.Fatalf("after the undo the rows are\n%s\nand were\n%s", strings.Join(got, "\n"), strings.Join(rows, "\n"))
					}
				}
			})
		}
	}
}

// Where only one of two places says that a sentence is no longer so, the undo
// gives each its own back.
func TestAnUndoGivesEachPlaceItsOwnMarks(t *testing.T) {
	for _, kind := range []string{"mark", "ended", "open"} {
		for _, at := range []string{flatOmar, pageOmar} {
			t.Run(kind+"/"+at, func(t *testing.T) {
				r, ctx := newCarryRig(t, "off"), context.Background()
				r.st.mu.Lock()
				r.st.docs[pageOmar] = endDoc{content: fromPune, from: time.Now()}
				r.st.mu.Unlock()
				r.kind = kind
				mode := FactsTold
				if kind == "mark" {
					mode = FactsMark
				}
				r.f.UseFacts(FactsConfig{Mode: mode})
				r.end(at, fromPune, flatOmar, fromDelhi)
				rows, only := r.rows(), []string{fromPune}
				was, err := r.cmd.Finds(ctx, flatOmar, pageOmar, only)
				if err != nil {
					t.Fatal(err)
				}
				r.all(func() (Moved, error) { return r.cmd.Move(ctx, flatOmar, pageOmar, only) }, func(string) {})
				if got := r.reads(fromPune, pageOmar)["operator asks"]; got != "marked" {
					t.Errorf("after the move it reads %q", got)
				}
				r.all(func() (Moved, error) { return r.cmd.MoveBack(ctx, pageOmar, flatOmar, only, was) }, func(string) {})
				if got := r.rows(); !slices.Equal(got, rows) {
					t.Errorf("after the undo the rows are\n%s\nand were\n%s", strings.Join(got, "\n"), strings.Join(rows, "\n"))
				}
			})
		}
	}
}

// What is corrected or forgotten at the old place while its move is under way
// does not live on at the new one.
func TestACorrectionDuringAMoveGoesAlong(t *testing.T) {
	const now = "Omar works from the Chennai office on weekdays."
	for _, sent := range []bool{false, true} {
		for _, forget := range []bool{false, true} {
			t.Run(fmt.Sprintf("sent=%v forget=%v", sent, forget), func(t *testing.T) {
				r, ctx := newCarryRig(t, "off"), context.Background()
				move := func() (Moved, error) { return r.cmd.Move(ctx, flatOmar, pageOmar, nil) }
				if _, err := move(); err != nil {
					t.Fatal(err)
				}
				if sent {
					r.flush()
				}
				var err error
				if forget {
					_, err = r.m.remote.outboxed().queue(r.m.namespace, r.m.agentID, rowFact, flatOmar, MemoryEntry{ID: flatOmar}, []string{fromPune}, nil)
				} else {
					e := about("Omar", now)
					e.ID, e.Source = flatOmar, ChatSource("whatsapp", "", "omar@chat.example", "omar@chat.example", "m9", time.Now())
					_, err = r.m.remote.outboxed().queue(r.m.namespace, r.m.agentID, rowFact, flatOmar, e, []string{fromPune}, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				r.flush()
				r.all(move, func(string) {})
				page := r.docs()[pageOmar]
				if strings.Contains(page, fromPune) || strings.Contains(page, now) == forget || !strings.Contains(page, likesTea) || !strings.Contains(page, fromDelhi) {
					t.Fatalf("the page is %q", page)
				}
				if d := r.docs()[flatOmar]; d != "" {
					t.Fatalf("the old place has %q", d)
				}
			})
		}
	}
}

// A note keeps its end where the new place can end, and is not moved where it
// cannot, or where something else ends on another day.
func TestAMoveKeepsWhenANoteEnds(t *testing.T) {
	r, ctx := newCarryRig(t, "off"), context.Background()
	const from, to = "incidents/2026/outage.md", "incidents/2026/kite-outage.md"
	end := time.Now().Add(20 * 24 * time.Hour).Truncate(time.Second)
	put := func(path, text string, ends time.Time) {
		r.st.mu.Lock()
		defer r.st.mu.Unlock()
		r.st.docs[path] = endDoc{content: text, from: time.Now(), end: ends}
	}
	put(from, "The outage of Kite is watched.", end)
	if _, err := r.cmd.Move(ctx, from, pageOmar, nil); !errors.Is(err, ErrEnds) {
		t.Fatalf("to a page that stays: %v", err)
	}
	put(to, "Kite was down twice.", end.Add(9*24*time.Hour))
	if _, err := r.cmd.Move(ctx, from, to, nil); !errors.Is(err, ErrEnds) {
		t.Fatalf("to a page that ends later: %v", err)
	}
	if was, err := r.cmd.Finds(ctx, from, to, []string{"The outage of Kite is watched."}); err != nil || !errors.Is(was.Refused, ErrEnds) {
		t.Fatalf("the dry run says %v, %v", was.Refused, err)
	}
	r.st.mu.Lock()
	delete(r.st.docs, to)
	r.st.mu.Unlock()
	r.all(func() (Moved, error) { return r.cmd.Move(ctx, from, to, nil) }, func(string) {})
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	if d := r.st.docs[to]; !strings.Contains(d.content, "watched") || d.end.Sub(end).Abs() > 25*time.Hour {
		t.Fatalf("it ends %v, and ended %v: %q", d.end, end, d.content)
	}
}

// A merge leaves alone what is no longer so or not settled, and what the merged
// notes had outdated stays outdated.
func TestAMergeKeepsWhatIsNoLongerSo(t *testing.T) {
	for _, kind := range []string{"mark", "ended", "open", "off"} {
		r := newCarryRig(t, kind)
		got, err := r.m.HeldFromMerge([]string{flatOmar, flatOmar, flatOmar}, []string{fromPune, fromDelhi, likesTea})
		if want := []bool{kind != "off", false, false}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: held %v, want %v (%v)", kind, got, want, err)
		}
	}
	r, ctx := newCarryRig(t, "off"), context.Background()
	const one, two, old = "facts/context/omar-desk.md", "facts/context/omar-seat.md", "facts/context/omar-place.md"
	r.st.mu.Lock()
	r.st.docs[one] = endDoc{content: fromDelhi, from: time.Now()}
	r.st.docs[two] = endDoc{content: "Omar sits in Delhi.", from: time.Now()}
	r.st.docs[old] = endDoc{content: fromPune, from: time.Now()}
	r.st.mu.Unlock()
	r.kind = "mark"
	r.f.UseFacts(FactsConfig{Mode: FactsMark})
	r.end(old, fromPune, one, fromDelhi)
	ended := func(at string) {
		t.Helper()
		rows, err := r.m.inForce([]string{docKey(r.m.namespace, old)})
		if err != nil || !slices.ContainsFunc(rows, func(x store.MarkRow) bool { return x.Old.Fact == factHash(fromPune) }) {
			t.Fatalf("%s it is no longer outdated: %+v, %v", at, rows, err)
		}
	}
	ended("before")
	e := MemoryEntry{Content: "Omar sits in the Delhi office on weekdays.", Category: "context", Tags: []string{"omar-both"}, Importance: 2, Source: Internal("merge")}
	_, kept, err := r.m.SaveInPlaceOf(WithEveryMemory(ctx), e, one, two)
	if err := errors.Join(append(kept, err)...); err != nil {
		t.Fatal(err)
	}
	ended("queued")
	for range 3 {
		r.flush()
	}
	ended("sent")
	if d := r.docs(); d[one] != "" || d[two] != "" {
		t.Fatalf("not merged: %q", d)
	}
}
