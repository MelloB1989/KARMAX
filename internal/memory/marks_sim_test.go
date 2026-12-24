package memory

import (
	"context"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// wrongJudge answers wrongly with probability p: it misses a change, takes a
// repeat for one or links a note to a fact it has nothing to do with. The
// second question goes wrong as often, by itself, or if blind always says that
// only one of the two can be true.
type wrongJudge struct {
	*n60Run
	p     float64
	blind bool
	r     *rand.Rand
}

func (w *wrongJudge) spoil(all []Decision, held []Candidate) []Decision {
	if len(held) == 0 || w.r.Float64() >= w.p {
		return all
	}
	if len(all) > 0 {
		switch d := &all[0]; {
		case d.Verdict == VerdictUpdates && w.r.Intn(2) == 0:
			return all[1:]
		case d.Verdict == VerdictSame:
			d.Verdict = VerdictUpdates
			return all
		}
	}
	return []Decision{{Verdict: VerdictUpdates, Of: held[w.r.Intn(len(held))].ID, P: 0.95}}
}

func (w *wrongJudge) Judge(ctx context.Context, e MemoryEntry, held []Candidate) ([]Decision, error) {
	all, err := w.n60Run.Judge(ctx, e, held)
	if err != nil {
		return nil, err
	}
	return w.spoil(all, held), nil
}

func (w *wrongJudge) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	all, err := w.Judge(ctx, e, held)
	if err != nil || len(all) == 0 {
		return Decision{Verdict: VerdictNew}, err
	}
	return all[0], nil
}

func (w *wrongJudge) BothTrue(ctx context.Context, a, b Candidate) (bool, float64, error) {
	both, p, err := w.n60Run.BothTrue(ctx, a, b)
	if w.blind {
		return false, p, err
	}
	return both != (w.r.Float64() < w.p), p, err
}

// TestWrongJudge is the table of a model that is wrong, for today and mark:
// NOTES_WRONG=today,mark,blind, NOTES_FILES=notes80/testdata/open.json,…
// and NOTES_RATE=5 for one rate only.
func TestWrongJudge(t *testing.T) {
	names, files := os.Getenv("NOTES_WRONG"), os.Getenv("NOTES_FILES")
	if names == "" || files == "" {
		t.Skip("NOTES_WRONG and NOTES_FILES are not set")
	}
	for _, name := range strings.Split(names, ",") {
		mode := FactsMark
		if name == "today" {
			mode = FactsOff
		}
		for _, file := range strings.Split(files, ",") {
			w := loadNotes60(t, file)
			for _, pc := range []int{0, 5, 10, 20} {
				if only := os.Getenv("NOTES_RATE"); only != "" && only != strconv.Itoa(pc) {
					continue
				}
				seeds := 6
				if pc == 0 {
					seeds = 1
				}
				var right, asked, old, olds, over, kept, first, pair float64
				for seed := range seeds {
					r := newNotes60(t, w, mode)
					r.m.reconcile = &wrongJudge{r, float64(pc) / 100, name == "blind", rand.New(rand.NewSource(int64(100*pc + seed)))}
					got, _ := r.play()
					for _, q := range w.Questions {
						g := got[q.ID]
						asked += float64(b2i(len(q.Must) > 0))
						right += float64(b2i(len(q.Must) > 0 && g.right))
						olds += float64(b2i(len(q.Old) > 0))
						old += float64(b2i(len(q.Old) > 0 && g.old))
						over += float64(b2i(g.over))
					}
					kept += float64(len(w.Notes) - r.saved[string(SaveSame)])
					first, pair = first+float64(r.calls.decide), pair+float64(r.calls.pair)
				}
				n, per := float64(seeds), 100/float64(seeds*len(w.Notes))
				t.Logf("RESULT %-5s %-36s wrong %2d%%: right %.1f of %.0f, outdated %.1f of %.0f, told over %.1f; per 100 notes: %.0f entries, %.0f + %.0f calls",
					name, file, pc, right/n, asked/n, old/n, olds/n, over/n, kept*per, first*per, pair*per)
			}
		}
	}
}

// TestNotes80 holds the marks to the open half of what notes60 lacks, with a
// model that makes no mistake: nothing outdated is told as current, and nothing
// that holds is told to be over.
func TestNotes80(t *testing.T) {
	w := loadNotes60(t, "notes80/testdata/open.json")
	got, _ := newNotes60(t, w, FactsMark).play()
	for _, q := range w.Questions {
		if g := got[q.ID]; len(q.Must) > 0 && !g.right || g.old || g.over {
			t.Errorf("%s: %s: right %v, outdated as current %v, told to be over %v", q.Kind, q.Text, g.right, g.old, g.over)
		}
	}
}
