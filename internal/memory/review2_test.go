package memory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

type decideFunc func(MemoryEntry, []Candidate) (Decision, error)

func (f decideFunc) Reconcile(_ context.Context, e MemoryEntry, h []Candidate) (Decision, error) {
	return f(e, h)
}

func updatesFirst(_ MemoryEntry, h []Candidate) (Decision, error) {
	return Decision{Verdict: VerdictUpdates, Of: h[0].ID, P: 0.95}, nil
}

// endedTexts are the plain memories marked as no longer so.
func endedTexts(t *testing.T, m *Manager) (out []string) {
	t.Helper()
	rows, err := m.db.FactNames(m.namespace)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range rows {
		if n.Kind == nameEnded {
			out = append(out, n.Means)
		}
	}
	return out
}

// ---- probes ----

func markRig(t *testing.T) (factsRig, func(id, text string, at time.Time) Saved) {
	r := newFactsRig(t)
	r.m.facts.Mode = FactsMark
	r.m.reconcile = decideFunc(func(e MemoryEntry, held []Candidate) (Decision, error) {
		for _, h := range held { // a model that goes by the value only
			if strings.Contains(h.Text, "Kite") && strings.Contains(e.Content, "Kite") && strings.Contains(h.Text, "birch") != strings.Contains(e.Content, "birch") {
				return Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.95}, nil
			}
		}
		return Decision{Verdict: VerdictNew}, nil
	})
	return r, func(id, text string, at time.Time) Saved {
		return r.keep(MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: at,
			Source: ChatSource("chat", "acct", "team", "ana", id, at)})
	}
}

func TestReviewProbes(t *testing.T) {
	const alder, birch = "Kite stages its release candidates on alder.", "From now on Kite stages on birch."
	const q = "Where does Kite stage?"
	t.Run("late", func(t *testing.T) {
		r, keep := markRig(t)
		now := r.clock.now()
		keep("m1", birch, now)
		keep("m2", alder, now.Add(-20*day))
		t.Logf("ended %q\n%s", endedTexts(t, r.m), r.recall(q, TheOperator))
	})
	t.Run("back to the old value", func(t *testing.T) {
		r, keep := markRig(t)
		for i, s := range []string{alder, birch, alder} {
			t.Logf("%+v", keep(fmt.Sprint("m", i), s, r.clock.now()))
			r.clock.advance(5 * day)
		}
		t.Logf("ended %q\n%s", endedTexts(t, r.m), r.recall(q, TheOperator))
	})
	t.Run("away then settled", func(t *testing.T) {
		r, keep := markRig(t)
		good := r.m.reconcile
		keep("m0", "Kite is a small project of the platform group.", r.clock.now())
		r.m.reconcile = decideFunc(func(MemoryEntry, []Candidate) (Decision, error) { return Decision{}, errors.New("down") })
		keep("m1", alder, r.clock.now())
		r.clock.advance(day)
		keep("m2", birch, r.clock.now())
		r.m.reconcile = good
		for range 5 {
			r.clock.advance(2 * time.Hour)
			if err := r.m.SettleFacts(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("ended %q\n%s", endedTexts(t, r.m), r.recall(q, TheOperator))
	})
	t.Run("several facts in one note", func(t *testing.T) {
		r, keep := markRig(t)
		keep("m1", "Kite stages on alder. The Kite door code list is with Omar. Kite invoices are paid in 30 days.", r.clock.now())
		r.clock.advance(day)
		keep("m2", birch, r.clock.now())
		t.Logf("ended %q\n%s", endedTexts(t, r.m), r.recall("Who has the Kite door code list?", TheOperator))
	})
	t.Run("until Friday", func(t *testing.T) {
		r, _ := markRig(t)
		_, keep := r, func(e MemoryEntry) { r.keep(e) }
		src := func(id string) Source { return ChatSource("chat", "acct", "team", "ana", id, r.clock.now()) }
		keep(MemoryEntry{Role: "system", Content: alder, Category: "context", OccurredAt: r.clock.now(), Source: src("a")})
		r.clock.advance(day)
		exp := r.clock.now().Add(3 * day)
		keep(MemoryEntry{Role: "system", Content: "Until Friday Kite stages on birch.", Category: "context", OccurredAt: r.clock.now(), ExpiresAt: &exp, EndsApart: true, Source: src("b")})
		r.clock.advance(30 * day)
		t.Logf("30 days later: ended %q\n%s", endedTexts(t, r.m), r.recall(q, TheOperator))
	})
	t.Run("undo", func(t *testing.T) {
		r, keep := markRig(t)
		keep("m1", alder, r.clock.now())
		r.clock.advance(day)
		keep("m2", birch, r.clock.now())
		p, _ := r.holding("birch")
		for _, h := range p {
			ok, err := r.m.ForgetFact(context.Background(), h)
			t.Logf("forget %s: %v %v", h, ok, err)
		}
		r.settle()
		t.Logf("after forgetting the newer note: ended %q\n%s", endedTexts(t, r.m), r.recall(q, TheOperator))
	})
	t.Run("near same", func(t *testing.T) {
		r, keep := markRig(t)
		keep("m1", "Kite stages its weekly release candidates for the shop on alder in the north rack.", r.clock.now())
		r.clock.advance(day)
		for _, s := range []string{
			"Kite stages its weekly release candidates for the shop on birch in the north rack.",
			"Kite stages its weekly release candidates for the shop not on alder in the north rack.",
		} {
			t.Logf("%s -> %+v", s, keep(s[20:40]+s[50:60], s, r.clock.now()))
		}
	})
}

// Which chat's note may mark which chat's, with a model that always says so.
func TestReviewReach(t *testing.T) {
	w := loadNotes60(t, "notes60/testdata/open.json")
	by := map[string]string{"op": "op", "a-team": "ilse", "a-leads": "ilse", "b-team": "mina", "dm-tomas": "tomas", "suppliers": "gus"}
	chats := []string{"a-team", "a-leads", "b-team", "dm-tomas", "suppliers", "op"}
	for _, held := range chats {
		for _, fresh := range chats {
			r := newNotes60(t, w, FactsMark)
			r.m.reconcile = decideFunc(updatesFirst)
			at := w.Notes[0].At
			save := func(chat, text, id string) {
				r.clock.t = at
				if _, err := r.m.Save(context.Background(), MemoryEntry{Role: "system", Content: text, Category: "context", OccurredAt: at, Source: r.source(chat, by[chat], id, at)}); err != nil {
					t.Fatal(err)
				}
				r.sent()
				at = at.Add(24 * time.Hour)
			}
			save(held, "The Kestrel spare key is with Marlow.", "x1")
			save(fresh, "The Kestrel spare key now hangs in the blue cabinet.", "x2")
			if n := len(endedTexts(t, r.m)); n > 0 {
				t.Logf("held in %-10s marked by a note in %s", held, fresh)
			}
		}
	}
}

// ---- a reader and a judge that are wrong ----

type wrong struct {
	*n60Run
	p float64
	r *rand.Rand
}

func (w *wrong) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	d, err := w.n60Run.Reconcile(ctx, e, held)
	if len(held) == 0 || w.r.Float64() >= w.p {
		return d, err
	}
	switch {
	case d.Verdict == VerdictUpdates && w.r.Intn(2) == 0:
		return Decision{Verdict: VerdictNew}, nil // missed
	case d.Verdict == VerdictSame:
		return Decision{Verdict: VerdictUpdates, Of: d.Of, P: 0.9}, nil // "changed"
	}
	return Decision{Verdict: VerdictUpdates, Of: held[w.r.Intn(len(held))].ID, P: 0.9}, nil // wrong link
}

func (w *wrong) read(ctx context.Context, e MemoryEntry) (Reading, error) {
	out, err := w.n60Run.read(ctx, e)
	if err != nil || w.r.Float64() >= w.p {
		return out, err
	}
	switch w.r.Intn(4) {
	case 0:
		return Reading{}, errors.New("timeout")
	case 1: // half an answer
		out.Claims = out.Claims[:len(out.Claims)/2]
	case 2:
		for i := range out.Claims {
			out.Claims[i].Kind = KindChanged
		}
	default: // the wrong subject and question
		for range 50 {
			if n := w.w.Notes[w.r.Intn(len(w.w.Notes))]; len(n.Read.Facts) > 0 && len(out.Claims) > 0 {
				out.Claims[0].About, out.Claims[0].What = n.Read.Facts[0].About, n.Read.Facts[0].Matter
				break
			}
		}
	}
	return out, nil
}

func TestReviewWrong(t *testing.T) {
	want := os.Getenv("REVIEW_MODE")
	if want == "" {
		t.Skip()
	}
	modes := map[string]FactsMode{"today": FactsOff, "told": FactsTold, "here": FactsHere, "mark": FactsMark}
	for _, name := range strings.Split(want, ",") {
		for _, pc := range []int{0, 5, 10, 20} {
			seeds := 4
			if pc == 0 {
				seeds = 1
			}
			var right, old, bad, useful, ended, runs float64
			for _, file := range []string{"open.json", "sealed/sealed.json"} {
				w := loadNotes60(t, "notes60/testdata/"+file)
				last := map[string]string{}
				for _, n := range w.Notes {
					for _, s := range n.Sentences {
						if s.Slot != "" {
							last[s.Slot] = s.Value
						}
					}
				}
				for seed := range seeds {
					r := newNotes60(t, w, modes[name])
					x := &wrong{r, float64(pc) / 100, rand.New(rand.NewSource(int64(100*pc + seed)))}
					r.m.reconcile = x
					if r.m.facts != nil {
						r.m.facts.Read = x.read
					}
					got, _ := r.play()
					for _, q := range w.Questions {
						right += b2i64(len(q.Must) > 0 && got[q.ID].right)
						old += b2i64(len(q.Old) > 0 && got[q.ID].old)
					}
					count := func(text string) {
						ended++
						s, ok := r.slotOf(text)
						bad += b2i64(!ok || last[s.slot] == s.value)
						useful += b2i64(ok && last[s.slot] == s.value)
					}
					if modes[name] == FactsOff {
						docs := map[string]string{}
						for _, o := range r.st.ops {
							if o, ok := o.(replayOp); ok && o.Op == "write" {
								if o.Supersedes != "" {
									count(docs[o.Supersedes])
								}
								docs[o.Path] = o.Content
							}
						}
					} else {
						for _, s := range endedTexts(t, r.m) {
							count(s)
						}
						for _, q := range r.m.facts.spaces[r.m.namespace].questions {
							for _, v := range q.values {
								if v.ender != nil && len(v.said) > 0 {
									count(v.said[0].Text)
								}
							}
						}
					}
					runs++
				}
			}
			t.Logf("RESULT %-5s wrong %2d%%: right %.1f of 56, outdated %.1f of 16, ended %.1f, wrongly %.1f, of them asked-for facts %.1f (mean of %.0f runs)", name, pc, right/runs, old/runs, ended/runs, bad/runs, useful/runs, runs)
		}
	}
}

func b2i64(b bool) float64 { return float64(b2i(b)) }

// ---- growth ----

func TestReviewGrowth(t *testing.T) {
	w := loadNotes60(t, "notes60/testdata/open.json")
	for _, n := range []int{0, 5000, 25000} {
		r := newNotes60(t, w, FactsMark)
		var rows []store.NameRow
		for i := range n {
			rows = append(rows, r.m.facts.endedRow(r.m, "facts/context/x"+strconv.Itoa(i)+".md", "An invented note number "+strconv.Itoa(i)+" about where a thing is kept.", r.clock.now(), ""))
		}
		if err := r.m.facts.note(r.m, rows); err != nil {
			t.Fatal(err)
		}
		var save, find time.Duration
		for i := range 10 {
			s := w.Notes[i]
			t0 := time.Now()
			if _, err := r.m.Save(context.Background(), MemoryEntry{Role: "system", Content: s.Text, Category: "context", OccurredAt: s.At, Source: r.source(s.Chat, s.By, s.ID, s.At)}); err != nil {
				t.Fatal(err)
			}
			save += time.Since(t0)
			if err := r.m.facts.note(r.m, []store.NameRow{r.m.facts.endedRow(r.m, "y"+strconv.Itoa(i), "y", s.At, "")}); err != nil { // a mark: the next look reads all again
				t.Fatal(err)
			}
			t0 = time.Now()
			if _, err := r.m.Recall(context.Background(), Query{Text: "Where is the printer?", TopK: 5}, TheOperator); err != nil {
				t.Fatal(err)
			}
			find += time.Since(t0)
		}
		t.Logf("GROWTH %d marks: save %v, search after a mark %v", n, save/10, find/10)
	}
}

// ---- unset ----

func TestReviewUnset(t *testing.T) {
	for _, file := range []string{"open.json", "sealed/sealed.json"} {
		r := newNotes60(t, loadNotes60(t, "notes60/testdata/"+file), FactsOff)
		got, size := r.play()
		var docs []string
		for p, d := range r.st.docs {
			docs = append(docs, p+"\x00"+d.Content)
		}
		slices.SortFunc(docs, cmp.Compare[string])
		a, _ := json.Marshal(docs)
		shown := map[string][]string{}
		for k, v := range got {
			shown[k] = v.shown
		}
		b, _ := json.Marshal(shown)
		t.Logf("UNSET %s docs %d %x shown %x writes %d", file, len(docs), sha256.Sum256(a), sha256.Sum256(b), size.written)
	}
}
