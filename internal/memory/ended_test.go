package memory

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
)

const stall = "The stall in the yard is open."

// endRig is memory over a store that ends documents.
type endRig struct {
	t      *testing.T
	st     *endStore
	db     *store.Store
	f      *ManagerFactory
	m      *Manager
	outbox bool
}

func newEndRig(t *testing.T, outbox bool, on string) *endRig {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_OUTBOX", map[bool]string{true: "1"}[outbox])
	for _, sw := range []string{"RECONCILE", "CAPTURE"} {
		t.Setenv("KARMAX_MEMORY_"+sw, map[bool]string{true: "1"}[sw == on])
	}
	r := &endRig{t: t, st: &endStore{docs: map[string]endDoc{}}, outbox: outbox}
	srv := httptest.NewServer(r.st)
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r.db, r.f = db, NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(r.f.StopAll)
	r.f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	r.m = r.f.For("agent", "agent")
	return r
}

// bothWays runs a test with the outbox and without it.
func bothWays(t *testing.T, on string, run func(t *testing.T, r *endRig)) {
	for _, outbox := range []bool{false, true} {
		t.Run(fmt.Sprintf("outbox=%v", outbox), func(t *testing.T) { run(t, newEndRig(t, outbox, on)) })
	}
}

func withEnd(text string, told, end time.Time) MemoryEntry {
	return MemoryEntry{Content: text, Category: "context", Tags: []string{"stall"}, OccurredAt: told, ExpiresAt: &end, EndsApart: true, Source: Internal("t")}
}

func lasting(text string, told time.Time) MemoryEntry {
	return MemoryEntry{Content: text, Category: "context", Tags: []string{"stall"}, OccurredAt: told, Source: Internal("t")}
}

func (r *endRig) save(e MemoryEntry) Saved {
	r.t.Helper()
	got, err := r.m.Save(context.Background(), e)
	if err != nil {
		r.t.Fatal(err)
	}
	r.flush()
	return got
}

func (r *endRig) flush() {
	r.t.Helper()
	if err := r.f.FlushOutbox(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// hold puts a document in the store that KARMAX wrote earlier.
func (r *endRig) hold(path, doc string, told, end time.Time) {
	r.t.Helper()
	r.st.mu.Lock()
	r.st.docs[path] = endDoc{content: doc, from: told, end: end}
	r.st.mu.Unlock()
	if err := r.db.AddMemorySources(sourceRows("agent", path, doc, Internal("t"), time.Now())); err != nil {
		r.t.Fatal(err)
	}
}

func (r *endRig) takesWrites(yes bool) {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	r.st.down = !yes
}

// live are the documents that say a text and have not ended, by path.
func (r *endRig) live(text string) map[string]time.Time {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	out := map[string]time.Time{}
	for p, d := range r.st.docs {
		if strings.Contains(d.content, text) && (d.end.IsZero() || d.end.After(time.Now())) {
			out[p] = d.end
		}
	}
	return out
}

// until waits for the store to come to a state, as the outbox sends when it
// likes.
func (r *endRig) until(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.st.mu.Lock()
			defer r.st.mu.Unlock()
			r.t.Fatalf("%s: the store holds %+v", what, r.st.docs)
		}
	}
}

// ends wants one document to say a text, and to end at a time (zero: never).
func (r *endRig) ends(what, text string, end time.Time) {
	r.t.Helper()
	r.until(what, func() bool {
		got := r.live(text)
		if len(got) != 1 {
			return false
		}
		for _, at := range got {
			if end.IsZero() {
				return at.IsZero() || at.After(time.Now().AddDate(50, 0, 0))
			}
			return at.Sub(end).Abs() < 3*time.Second
		}
		return false
	})
}

func (r *endRig) recalled(text string) bool {
	r.t.Helper()
	res, err := r.m.SearchSemantic(text, 10)
	if err != nil {
		r.t.Fatal(err)
	}
	return slices.ContainsFunc(res, func(x SearchResult) bool { return strings.Contains(x.Entry.Content, text) })
}

// A fact that is over when it is written is not kept, and the caller is told.
func TestAFactThatIsOverIsNotStored(t *testing.T) {
	for _, on := range []string{"RECONCILE", "CAPTURE"} {
		bothWays(t, on, func(t *testing.T, r *endRig) {
			now := time.Now()
			for _, apart := range []bool{true, false} {
				e := withEnd(stall, now.Add(-70*time.Hour), now.Add(-time.Hour))
				e.EndsApart = apart
				if got := r.save(e); got.State != SaveOver || got.ExpiryLost {
					t.Errorf("%+v", got)
				}
			}
			if len(r.st.docs) != 0 || len(r.st.log) != 0 {
				t.Errorf("stored: %+v, %q", r.st.docs, r.st.log)
			}
		})
	}
	// Without a switch it is kept, as ever.
	bothWays(t, "", func(t *testing.T, r *endRig) {
		if got := r.save(withEnd(stall, time.Now(), time.Now().Add(-time.Hour))); got.State == SaveOver {
			t.Errorf("%+v", got)
		}
		r.ends("no switch", stall, time.Time{})
	})
}

// One that ended while it waited for the store is not delivered, not recalled
// meanwhile, and counted.
func TestAFactThatEndedOnItsWayIsDropped(t *testing.T) {
	r := newEndRig(t, true, "CAPTURE")
	r.takesWrites(false)
	if _, err := r.m.Save(context.Background(), withEnd(stall, time.Now(), time.Now().Add(700*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	if !r.recalled(stall) {
		t.Error("not recalled while it holds")
	}
	time.Sleep(time.Second)
	if r.recalled(stall) {
		t.Error("recalled although it is over")
	}
	r.takesWrites(true)
	r.flush()
	r.until("settled", func() bool { st, err := r.f.OutboxStatus(); return err == nil && st.Unsaved == 0 })
	if len(r.st.docs) != 0 {
		t.Errorf("stored: %+v", r.st.docs)
	}
	if st, err := r.f.OutboxStatus(); err != nil || st.Ended != 1 || !strings.Contains(st.Line(time.Now()), "1 over before") {
		t.Errorf("%+v, %q, %v", st, st.Line(time.Now()), err)
	}
}

// What a fact that is over corrects is corrected all the same: the old one
// leaves its document, the others there stay, and history has it.
func TestAFactThatIsOverStillCorrects(t *testing.T) {
	const (
		moved = "The stall in the yard closed on Monday."
		other = "Asha has the key."
	)
	now := time.Now()
	for _, late := range []bool{false, true} {
		for name, c := range map[string]struct {
			merge bool
			doc   string
			d     decider
		}{
			"updates":              {false, stall, decider{verdict: VerdictUpdates, of: "open", p: 1}},
			"updates beside other": {false, other + "\n\n## Stall\n\n" + stall, decider{verdict: VerdictUpdates, of: "open", p: 1}},
			"merge":                {true, stall, decider{verdict: VerdictContradicts, of: "open", p: 1}},
			"merge beside other":   {true, other + "\n\n## Stall\n\n" + stall, decider{verdict: VerdictUpdates, of: "open", p: 1}},
		} {
			for _, outbox := range []bool{false, true} {
				if late && (!outbox || strings.Contains(name, "beside") && !c.merge) {
					continue // sent at once; or only linked, as it was live when it was judged
				}
				t.Run(fmt.Sprintf("%s/outbox=%v/late=%v", name, outbox, late), func(t *testing.T) {
					// The clock that ends are counted by stands still until the fact
					// is saved: a computer that stalls does not end it before that.
					var still atomic.Pointer[time.Time]
					was := wallNow
					wallNow = func() time.Time {
						if at := still.Load(); at != nil {
							return *at
						}
						return time.Now()
					}
					t.Cleanup(func() { wallNow = was }) // after what newEndRig starts has stopped
					r := newEndRig(t, outbox, "RECONCILE")
					held := "incidents/2026/12/other-until-2026-12-28.md"
					r.hold(held, c.doc, now.Add(-90*time.Hour), now.Add(90*time.Hour))
					r.m.reconcile, r.m.reconcileCfg.Merge = &c.d, c.merge
					end := now.Add(-time.Hour)
					if late {
						at := time.Now()
						still.Store(&at)
						end = at.Add(700 * time.Millisecond)
						r.takesWrites(false)
					}
					got, err := r.m.Save(context.Background(), withEnd(moved, now.Add(-2*time.Hour), end))
					if err != nil || (got.State == SaveOver) == late {
						t.Fatalf("%+v, %v", got, err)
					}
					if late {
						still.Store(nil)
						time.Sleep(time.Until(end.Add(300 * time.Millisecond)))
						r.takesWrites(true)
					}
					r.flush()
					r.until("corrected", func() bool { return len(r.live(stall)) == 0 && len(r.live(moved)) == 0 })
					if strings.Contains(name, "beside") {
						r.ends("the other", other, now.Add(90*time.Hour))
					}
					if past, err := r.m.history(held); err != nil || len(past) != 1 || past[0].Was != stall {
						t.Errorf("history %+v, %v", past, err)
					}
				})
			}
		}
	}
}

// Told again with an end that is past, a fact held longer ends.
func TestAnEndThatIsPastEndsWhatIsHeld(t *testing.T) {
	bothWays(t, "CAPTURE", func(t *testing.T, r *endRig) {
		now := time.Now()
		r.save(withEnd(stall, now.Add(-50*time.Hour), now.Add(90*time.Hour)))
		r.ends("held", stall, now.Add(90*time.Hour))
		// An older telling is not the last word.
		if got := r.save(withEnd(stall, now.Add(-60*time.Hour), now.Add(-time.Hour))); got.State != SaveOver {
			t.Errorf("%+v", got)
		}
		time.Sleep(50 * time.Millisecond)
		r.ends("an older telling", stall, now.Add(90*time.Hour))
		if got := r.save(withEnd(stall, now.Add(-40*time.Hour), now.Add(-time.Hour))); got.State != SaveOver || !r.outbox && got.Was != stall {
			t.Errorf("%+v", got)
		}
		r.until("ended", func() bool { return len(r.live(stall)) == 0 })
	})
}

// A document that ended and is still there gives nothing to what is written
// in its place: neither its words nor its end.
func TestADocumentThatEndedIsNotRevived(t *testing.T) {
	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprintf("own end %v", own), func(t *testing.T) {
			bothWays(t, "RECONCILE", func(t *testing.T, r *endRig) {
				now := time.Now()
				e := MemoryEntry{Content: "Call the owner.", Category: "task", Tags: []string{"stall"}, OccurredAt: now, Source: Internal("t")}
				end := time.Time{}
				if own {
					end = now.Add(30 * time.Hour)
					e.ExpiresAt = &end
				}
				r.hold(PathFor(e, nil), stall, now.Add(-50*time.Hour), now.Add(-2*time.Hour))
				r.save(e)
				r.ends("the new fact", "Call the owner.", end)
				if len(r.live(stall)) != 0 {
					t.Error("what was over is back")
				}
				// And the next one does not end with it either.
				e.Content, e.ExpiresAt = "Bring the key.", nil
				r.save(e)
				r.ends("one more", "Bring the key.", end)
			})
		})
	}
}

// The words of a document that is over, saved anew for good, are not taken for
// said already because the store still has them.
func TestTheSameWordsAfterTheirEnd(t *testing.T) {
	bothWays(t, "CAPTURE", func(t *testing.T, r *endRig) {
		now := time.Now()
		e := MemoryEntry{Content: stall, Category: "task", Tags: []string{"stall"}, OccurredAt: now, Source: Internal("t")}
		path := PathFor(e, nil)
		if !endsAsAWhole(path) {
			t.Fatalf("%s does not end", path)
		}
		r.hold(path, stall, now.Add(-50*time.Hour), now.Add(-2*time.Hour))
		r.save(e)
		r.ends("said again", stall, time.Time{})
	})
}

// A memory about a day to come ends when it was told to, also when that is
// before the day: then the day is wrong.
func TestAWrongDayToComeDoesNotDelayTheEnd(t *testing.T) {
	bothWays(t, "CAPTURE", func(t *testing.T, r *endRig) {
		now := time.Now()
		for name, told := range map[string]time.Time{"a year ahead": now.AddDate(1, 0, 0), "a minute ahead": now.Add(time.Minute),
			"a day ahead": now.Add(24 * time.Hour), "just now": now, "long ago": now.AddDate(-40, 0, 0), "no day": {}} {
			text := "Seen " + name + "."
			end := now.Add(5 * time.Hour)
			e := withEnd(text, told, end)
			e.Tags = []string{name} // a document each: every write of one may move its end by a second
			r.save(e)
			r.ends(name, text, end)
		}
	})
}

// The same fact with another end is one memory, with the new end, wherever the
// first was filed; an older telling changes nothing.
func TestAChangedEndMovesTheEnd(t *testing.T) {
	bothWays(t, "CAPTURE", func(t *testing.T, r *endRig) {
		now := time.Now()
		at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
		r.save(withEnd(stall, at(-60), at(200)))
		r.ends("first", stall, at(200))
		r.save(withEnd(stall, at(-50), at(60)))
		r.ends("earlier", stall, at(60))
		r.save(withEnd(stall, at(-40), at(300)))
		r.ends("later", stall, at(300))
		r.save(withEnd(stall, at(-45), at(100)))
		time.Sleep(50 * time.Millisecond)
		r.ends("an older telling", stall, at(300))
		n := len(r.st.log)
		r.save(withEnd(stall, at(-39), at(300)))
		time.Sleep(50 * time.Millisecond)
		if len(r.st.log) != n {
			t.Errorf("the same end was written again: %q", r.st.log)
		}
		// Told by another subject, in another month.
		e := withEnd(stall, now.AddDate(0, 0, 40), now.AddDate(0, 0, 60))
		e.Tags = []string{"yard"}
		r.save(e)
		r.ends("another month", stall, now.AddDate(0, 0, 60))
	})
}

// An end a day later is another end. One within the hour is the same, and
// writes nothing.
func TestAnEndADayLaterIsAnotherEnd(t *testing.T) {
	for _, on := range []string{"CAPTURE", "RECONCILE"} {
		bothWays(t, on, func(t *testing.T, r *endRig) {
			if on == "RECONCILE" {
				r.m.reconcile = &decider{verdict: VerdictSame, of: "is open", p: 1}
			}
			now := time.Now()
			at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
			r.save(withEnd(stall, at(-60), at(100)))
			r.ends("first", stall, at(100))
			n := len(r.st.log)
			r.save(withEnd(stall, at(-50), at(100).Add(30*time.Minute)))
			time.Sleep(50 * time.Millisecond)
			if len(r.st.log) != n {
				t.Errorf("half an hour later was written: %q", r.st.log)
			}
			r.save(withEnd(stall, at(-40), at(124)))
			r.ends("a day later", stall, at(124))
			r.save(withEnd(stall, at(-30), at(100)))
			r.ends("and back", stall, at(100))
		})
	}
}

// In other words, or held in a document of several, the new one is written
// first and the old one removed after; also when only the writing was done
// the last time.
func TestAChangedEndInOtherWords(t *testing.T) {
	const words = "Until then the stall in the yard is open."
	now := time.Now()
	for name, c := range map[string]struct {
		text, doc string
		twin      bool
	}{
		"other words":           {words, stall, false},
		"beside another":        {stall, "Asha has the key.\n\n## Stall\n\n" + stall, false},
		"other words beside":    {words, "Asha has the key.\n\n## Stall\n\n" + stall, false},
		"a twin from last time": {stall, stall, true},
	} {
		t.Run(name, func(t *testing.T) {
			bothWays(t, "RECONCILE", func(t *testing.T, r *endRig) {
				const old = "incidents/2026/12/stall.md"
				r.hold(old, c.doc, now.Add(-90*time.Hour), now.Add(90*time.Hour))
				r.m.reconcile = &decider{verdict: VerdictSame, of: "is open", p: 1}
				e := withEnd(c.text, now.Add(-time.Hour), now.Add(200*time.Hour))
				if c.twin {
					r.hold(PathFor(e, nil), c.text, e.OccurredAt, *e.ExpiresAt)
				}
				r.save(e)
				r.until("the old one is gone", func() bool { return len(r.live(stall)) == map[bool]int{true: 1}[c.text == stall] })
				r.ends("the new end", c.text, *e.ExpiresAt)
				if strings.Contains(c.doc, "Asha") {
					r.ends("the other fact", "Asha has the key.", now.Add(90*time.Hour))
				}
				r.st.mu.Lock()
				defer r.st.mu.Unlock()
				if i, j := slices.Index(r.st.log, PathFor(e, nil)), slices.IndexFunc(r.st.log, func(p string) bool { return strings.TrimPrefix(p, "-") == old }); !c.twin && (i < 0 || j < i) {
					t.Errorf("removed before the new one was written: %q", r.st.log)
				}
			})
		})
	}
}

// Notes hold a fact once too, with its last told end.
func TestAChangedEndMovesANote(t *testing.T) {
	for _, on := range []string{"", "RECONCILE"} {
		t.Run(on, func(t *testing.T) {
			r := newEndRig(t, true, on)
			e, clock := worktest.New(t)
			r.m.notes = e
			now := clock.Now()
			ends := func() (out []string) {
				got, err := r.m.liveNotes(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, n := range got {
					out = append(out, time.Unix(n.ExpiresAt, 0).Sub(now).Round(time.Hour).String())
				}
				slices.Sort(out)
				return out
			}
			add := func(message string, told, end int) {
				t.Helper()
				in := withEnd(stall, now.Add(time.Duration(told)*time.Hour), now.Add(time.Duration(end)*time.Hour))
				in.Source.MessageID = message
				if _, err := r.m.AddNote(context.Background(), in); err != nil {
					t.Fatal(err)
				}
			}
			add("m1", -20, 200)
			add("m2", -10, 60)
			want := "60h0m0s"
			if on == "" {
				want = "200h0m0s 60h0m0s"
			}
			if got := strings.Join(ends(), " "); got != want {
				t.Fatalf("ends %q, want %q", got, want)
			}
			if on == "" {
				return
			}
			add("m0", -30, 500) // an older telling, read later
			add("m2", -10, 60)  // and one read twice
			if got := strings.Join(ends(), " "); got != want {
				t.Errorf("ends %q, want %q", got, want)
			}
			if err := r.m.sweepSources(context.Background(), r.m.remote); err != nil {
				t.Fatal(err)
			}
			add("m0", -30, 500)
			if got := strings.Join(ends(), " "); got != want {
				t.Errorf("after a sweep: ends %q, want %q", got, want)
			}
			if got := r.save(withEnd(stall, now.Add(-time.Hour), time.Now().Add(-time.Minute))); got.State != SaveOver || len(ends()) != 0 {
				t.Errorf("an end that is past: %+v, notes %q", got, ends())
			}
		})
	}
}
