package workfold

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Through the real memory manager, writing at once and through the outbox: an
// item reopened and done again leaves one fact, the new one, whether its
// memory is a document of its own or one that holds other facts.
func TestDoneAgainTakesThePlaceOfTheOldFold(t *testing.T) {
	for _, outbox := range []string{"", "1"} {
		for _, shared := range []bool{false, true} {
			t.Run("outbox="+outbox+map[bool]string{true: " shared", false: " own"}[shared], func(t *testing.T) {
				t.Setenv("KARMAX_MEMORY_OUTBOX", outbox)
				l := &loom{docs: map[string]loomDoc{}}
				srv := httptest.NewServer(l)
				t.Cleanup(srv.Close)
				db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
				t.Cleanup(f.StopAll)
				f.UseGitLoom(memory.GitLoomConfig{APIKey: "test-key", BaseURL: srv.URL, Namespace: "ns"})
				if shared {
					f.UseReconciler(updatesQueue{}, memory.ReconcileConfig{Merge: true})
				}
				m := f.For("test", "ns")
				flush := func() {
					if err := f.FlushOutbox(ctx); err != nil {
						t.Fatal(err)
					}
				}
				r := newRig(t)
				it := r.done("e1", "pick the queue")
				others := []string{"Asha runs the retry service.", "The retry limit is five."}
				if shared {
					src := memory.Source{Channel: "chat", Boundary: it.Boundary, Audience: it.Audience, Operator: true}
					for _, s := range append([]string{"The retries go through one queue."}, others...) {
						if _, err := m.Save(ctx, memory.MemoryEntry{Content: s, Tags: []string{"retries"}, Category: "context", Source: src}); err != nil {
							t.Fatal(err)
						}
					}
				}
				r.f = New(Config{Now: r.c.Now}, r.e, r.j, ManagerMemory{M: m}, nil)
				fold := func(fact string) {
					t.Helper()
					r.j.lasts["pick the queue"] = fact
					r.c.Add(11 * time.Minute)
					for range 3 {
						r.step()
						flush()
						r.c.Add(2 * time.Minute)
					}
					if got := r.status(it.ID); got != work.Folded {
						t.Fatalf("status %s, want folded", got)
					}
				}
				fold("The retries go through two queues.")
				r.again(it, "e2")
				fold("The retries go through three queues.")
				r.again(it, "e3")
				fold("The retries go through no queue at all.")

				var all []string
				for _, d := range l.docs {
					all = append(all, d.Content)
				}
				text := strings.Join(all, "\n")
				if strings.Count(text, "The retries go through") != 1 || !strings.Contains(text, "no queue at all") {
					t.Errorf("memory says:\n%s", text)
				}
				if shared {
					for _, s := range others {
						if !strings.Contains(text, s) {
							t.Errorf("lost: %q", s)
						}
					}
				}
				want := []string{"", "The retries go through two queues.", "The retries go through three queues."}
				if strings.Join(r.j.earlier, "|") != strings.Join(want, "|") {
					t.Errorf("the judge was shown %q, want %q", r.j.earlier, want)
				}
			})
		}
	}
}

// Done again with nothing to change leaves what memory says.
func TestDoneAgainWithNothingNewKeepsTheMemory(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	r.c.Add(11 * time.Minute)
	r.step()
	r.again(it, "e2")
	delete(r.j.lasts, "pick the queue")
	res := r.step()
	if r.status(it.ID) != work.Folded || res.Remembered != 1 || r.mem.count() != 1 || len(r.mem.updates) != 0 {
		t.Fatalf("%s %+v, %d memories, updates %v", r.status(it.ID), res, r.mem.count(), r.mem.updates)
	}
}

// One item memory refuses does not keep the others from being folded, and is
// not judged every minute.
func TestARefusedItemHoldsUpNoOther(t *testing.T) {
	r := newRig(t)
	bad := r.done("e1", "refused")
	r.c.Add(time.Minute)
	good := r.done("e2", "a build")
	r.j.lasts["refused"] = "The team chose a single queue for retries."
	r.mem.failSave = errors.New("memory is full")
	r.c.Add(11 * time.Minute)
	failed := 0
	for range 24 * 60 {
		if _, err := r.f.Step(ctx); err != nil {
			failed++
		}
		if _, err := r.e.Sweep(ctx, work.Sweep{}); err != nil {
			t.Fatal(err)
		}
		r.c.Add(time.Minute)
	}
	if r.status(good.ID) != work.Folded {
		t.Errorf("the other item is %s", r.status(good.ID))
	}
	if r.status(bad.ID) == work.Folded || failed == 0 || failed > 12 || r.j.calls > 14 {
		t.Errorf("refused item %s, %d failures and %d judgements in a day", r.status(bad.ID), failed, r.j.calls)
	}
	r.mem.failSave = nil
	for range 7 * 60 {
		r.step()
		r.c.Add(time.Minute)
	}
	if r.status(bad.ID) != work.Folded || r.mem.count() != 1 {
		t.Errorf("once memory takes it: %s with %d memories", r.status(bad.ID), r.mem.count())
	}
}

func TestLiveJudge(t *testing.T) {
	choice, reply := lasts, "The team chose one queue."
	var asked []string
	decided := 0
	ask := func(_ context.Context, p string) (string, error) { asked = append(asked, p); return reply, nil }
	decide := func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		decided++
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{"lasts": {Choice: choice, Probabilities: map[string]float64{choice: 0.9}}}}, nil
	}
	if NewJudge(nil, decide) != nil || NewJudge(ask, nil) != nil {
		t.Fatal("a judge without a model")
	}
	j := NewJudge(ask, decide)
	it := work.Item{Title: "pick the queue"}
	it.Outcome = "one queue"

	v, err := j.Lasts(ctx, it, nil, "")
	if err != nil || !v.Lasts || v.Fact != reply || !strings.Contains(asked[0], "one queue") {
		t.Fatalf("%+v %v", v, err)
	}
	choice = nothing
	if v, err := j.Lasts(ctx, it, nil, ""); err != nil || v.Lasts || len(asked) != 1 {
		t.Fatalf("%+v %v, %d asked", v, err, len(asked))
	}
	// An item with a memory is always worded again, whatever would be decided.
	if v, err := j.Lasts(ctx, it, nil, "The team chose two queues."); err != nil || !v.Lasts || decided != 2 || !strings.Contains(asked[1], "two queues") {
		t.Fatalf("%+v %v, %d decided", v, err, decided)
	}
	reply = "NOTHING."
	if v, err := j.Lasts(ctx, it, nil, "x"); err != nil || v.Lasts {
		t.Fatalf("%+v %v", v, err)
	}
	for _, bad := range []string{"", strings.Repeat("a long answer ", 100)} {
		reply = bad
		if _, err := j.Lasts(ctx, it, nil, "x"); err == nil {
			t.Errorf("%.20q was taken as a fact", bad)
		}
	}
}
