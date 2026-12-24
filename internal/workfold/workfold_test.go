package workfold

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

var ctx = context.Background()

// fakeMem is memory with an outbox: a save is queued, and shown by an exact
// read only once published.
type fakeMem struct {
	mu        sync.Mutex
	saves     []memory.MemoryEntry
	updates   []string
	shown     map[string]bool
	publish   bool // a save is shown at once
	failSave  error
	failFind  error
	afterSave func()
}

func newMem() *fakeMem {
	return &fakeMem{shown: map[string]bool{}, publish: true}
}

func (f *fakeMem) Save(_ context.Context, e memory.MemoryEntry) (memory.Saved, error) {
	f.mu.Lock()
	if f.failSave != nil {
		f.mu.Unlock()
		return memory.Saved{}, f.failSave
	}
	f.saves = append(f.saves, e)
	h := "h" + string(rune('0'+len(f.saves)))
	f.shown[h] = f.publish
	after := f.afterSave
	f.mu.Unlock()
	if after != nil {
		after()
	}
	return memory.Saved{State: memory.SaveQueued, ID: h}, nil
}

func (f *fakeMem) Tagged(_ context.Context, tag string) ([]Held, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failFind != nil {
		return nil, f.failFind
	}
	var out []Held
	for i, e := range f.saves {
		h := "h" + string(rune('0'+i+1))
		if has(e.Tags, tag) {
			out = append(out, Held{Handle: h, Tags: e.Tags, Shown: f.shown[h]})
		}
	}
	return out, nil
}

func (f *fakeMem) Said(_ context.Context, handle, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.saves[handle[1]-'1'].Content, nil
}

func (f *fakeMem) Replace(_ context.Context, handle, was string, e memory.MemoryEntry) (memory.Saved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := &f.saves[handle[1]-'1']
	if at.Content != was {
		return memory.Saved{}, errors.New("it does not say that")
	}
	f.updates = append(f.updates, was+" => "+e.Content)
	*at = e
	return memory.Saved{State: memory.SaveReplaced, ID: handle, Was: was}, nil
}

func (f *fakeMem) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.saves) }

// judge is a recorded decision: lasting or not, by the item's title.
type judge struct {
	lasts map[string]string // title → fact; absent means nothing lasts
	calls int
	err   error
	// earlier is what each call was shown of the last fold.
	earlier []string
}

func (j *judge) Lasts(_ context.Context, it work.Item, _ []work.EventLine, earlier string) (Verdict, error) {
	j.calls++
	j.earlier = append(j.earlier, earlier)
	if j.err != nil {
		return Verdict{}, j.err
	}
	if f, ok := j.lasts[it.Title]; ok {
		return Verdict{Lasts: true, Fact: f, Why: "a decision"}, nil
	}
	return Verdict{Why: "progress only"}, nil
}

type rig struct {
	t   *testing.T
	e   *work.Engine
	c   *worktest.Clock
	mem *fakeMem
	j   *judge
	f   *Folder
}

func newRig(t *testing.T) *rig {
	e, c := worktest.New(t)
	r := &rig{t: t, e: e, c: c, mem: newMem(), j: &judge{lasts: map[string]string{}}}
	r.f = New(Config{Now: c.Now}, e, r.j, r.mem, nil)
	return r
}

func (r *rig) done(id, title string) work.Item {
	r.t.Helper()
	p, err := r.e.Create(ctx, work.Event{ID: id, Title: title, What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:test:" + id)}, Accounts: []string{work.AccountKey("test", "bot")}}}, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	by := work.Actor{Kind: work.Orchestrator, Session: "s"}
	if _, err := r.e.Claim(ctx, work.Claim{Item: p.Item.ID, By: by}); err != nil {
		r.t.Fatal(err)
	}
	it, err := r.e.Finish(ctx, work.Finish{Item: p.Item.ID, By: by, Outcome: "shipped"})
	if err != nil {
		r.t.Fatal(err)
	}
	return it
}

func (r *rig) status(id string) work.State {
	r.t.Helper()
	it, err := r.e.Get(ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return it.Status
}

func (r *rig) step() Result {
	r.t.Helper()
	res, err := r.f.Step(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return res
}

func TestFoldWaitsTenQuietMinutes(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	r.c.Add(9 * time.Minute)
	r.step()
	if r.status(it.ID) != work.Done || r.j.calls != 0 {
		t.Fatalf("folded after 9 minutes: %s, %d calls", r.status(it.ID), r.j.calls)
	}
	r.c.Add(2 * time.Minute)
	r.step()
	if got := r.status(it.ID); got != work.Folded {
		t.Fatalf("status %s, want folded", got)
	}
	if r.mem.count() != 1 {
		t.Fatalf("%d memories, want 1", r.mem.count())
	}
	e := r.mem.saves[0]
	if !has(e.Tags, Tag(it.ID)) || e.Source.Item != it.ID {
		t.Fatalf("memory not tagged with its item: %+v", e)
	}
}

func TestNothingLastsFoldsWithoutMemory(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "rerun the build")
	r.c.Add(11 * time.Minute)
	r.step()
	if got := r.status(it.ID); got != work.Folded || r.mem.count() != 0 {
		t.Fatalf("status %s with %d memories, want folded with none", got, r.mem.count())
	}
}

func TestOneAMinute(t *testing.T) {
	r := newRig(t)
	a := r.done("e1", "one")
	b := r.done("e2", "two")
	r.c.Add(11 * time.Minute)
	r.step()
	r.step()
	folded := 0
	for _, id := range []string{a.ID, b.ID} {
		if r.status(id) == work.Folded {
			folded++
		}
	}
	if folded != 1 {
		t.Fatalf("%d folded within one minute, want 1", folded)
	}
	r.c.Add(time.Minute)
	r.step()
	if r.status(a.ID) != work.Folded || r.status(b.ID) != work.Folded {
		t.Fatal("the second was not folded a minute later")
	}
}

func TestNoModelFoldsNothing(t *testing.T) {
	r := newRig(t)
	r.f = New(Config{Now: r.c.Now}, r.e, nil, r.mem, nil)
	it := r.done("e1", "x")
	r.c.Add(11 * time.Minute)
	if _, err := r.f.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if r.status(it.ID) != work.Done {
		t.Fatal("folded without a model")
	}
	r.j.err = errors.New("model down")
	r.f = New(Config{Now: r.c.Now}, r.e, r.j, r.mem, nil)
	if _, err := r.f.Step(ctx); err == nil || r.status(it.ID) != work.Done {
		t.Fatalf("a failed judgement moved the item: %v %s", err, r.status(it.ID))
	}
}

func TestNotShownStaysFolding(t *testing.T) {
	r := newRig(t)
	r.mem.publish = false
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	r.c.Add(11 * time.Minute)
	r.step()
	if got := r.status(it.ID); got != work.Folding {
		t.Fatalf("status %s, want folding until the memory is read back", got)
	}
	// Later, the outbox delivers; the next step reads it and finishes,
	// writing nothing again.
	r.mem.mu.Lock()
	for h := range r.mem.shown {
		r.mem.shown[h] = true
	}
	r.mem.mu.Unlock()
	r.c.Add(time.Minute)
	r.step()
	if got := r.status(it.ID); got != work.Folded || r.mem.count() != 1 {
		t.Fatalf("status %s with %d memories, want folded with 1", got, r.mem.count())
	}
}

// A crash at every step gives one memory, never two.
func TestCrashAtEveryStepGivesOneMemory(t *testing.T) {
	for _, at := range []string{"after-claim", "after-save", "before-finish"} {
		t.Run(at, func(t *testing.T) {
			r := newRig(t)
			it := r.done("e1", "pick the queue")
			r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
			r.c.Add(11 * time.Minute)
			crash := errors.New("crash")
			r.f.crash = func(step string) error {
				if step == at {
					return crash
				}
				return nil
			}
			if _, err := r.f.Step(ctx); !errors.Is(err, crash) {
				t.Fatalf("no crash: %v", err)
			}
			// A restart: a new folder over the same record and memory. A fold
			// left in folding past 10 minutes goes back to done by the sweep.
			r.f = New(Config{Now: r.c.Now}, r.e, r.j, r.mem, nil)
			for i := 0; i < 3 && r.status(it.ID) != work.Folded; i++ {
				r.c.Add(11 * time.Minute)
				if _, err := r.e.Sweep(ctx, work.Sweep{}); err != nil {
					t.Fatal(err)
				}
				r.step()
			}
			if got := r.status(it.ID); got != work.Folded {
				t.Fatalf("status %s after restart, want folded", got)
			}
			if r.mem.count() != 1 {
				t.Fatalf("%d memories after a crash %s, want 1", r.mem.count(), at)
			}
		})
	}
}

func TestReopenedDuringFoldStops(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	r.c.Add(11 * time.Minute)
	r.mem.afterSave = func() {
		if _, err := r.e.AttachTo(ctx, work.Event{ID: "e2", Title: "again", What: "message",
			Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:test:e1")}, Accounts: []string{work.AccountKey("test", "bot")}}}, it.ID, 1); err != nil {
			t.Error(err)
		}
	}
	res := r.step()
	if got := r.status(it.ID); got != work.Open {
		t.Fatalf("status %s, want open: an event reopened it", got)
	}
	if res.Stopped != 1 {
		t.Fatalf("result %+v, want one stopped fold", res)
	}
}

func TestSecretNeverWritten(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "rotate the key")
	r.j.lasts["rotate the key"] = "The deploy key is sk-ant-api03-Zx9Qw8Er7Ty6Ui5Op4As3Df2Gh1Jk0LzXcVbNm now."
	r.c.Add(11 * time.Minute)
	r.step()
	if r.mem.count() != 0 {
		t.Fatalf("a secret was written: %+v", r.mem.saves)
	}
	if got := r.status(it.ID); got != work.Folded {
		t.Fatalf("status %s, want folded with no memory", got)
	}
}

func has(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// Reopened and done again: the fold updates the one memory, not a second.
func TestDoneAgainUpdatesTheMemory(t *testing.T) {
	r := newRig(t)
	it := r.done("e1", "pick the queue")
	r.j.lasts["pick the queue"] = "The team chose a single queue for retries."
	r.c.Add(11 * time.Minute)
	r.step()
	if _, err := r.e.AttachTo(ctx, work.Event{ID: "e2", Title: "again", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:test:e1")}, Accounts: []string{work.AccountKey("test", "bot")}}}, it.ID, 1); err != nil {
		t.Fatal(err)
	}
	by := work.Actor{Kind: work.Orchestrator, Session: "s"}
	if _, err := r.e.Claim(ctx, work.Claim{Item: it.ID, By: by}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Finish(ctx, work.Finish{Item: it.ID, By: by, Outcome: "shipped again"}); err != nil {
		t.Fatal(err)
	}
	r.j.lasts["pick the queue"] = "The team chose two queues for retries after all."
	r.c.Add(11 * time.Minute)
	r.step()
	if got := r.status(it.ID); got != work.Folded {
		t.Fatalf("status %s, want folded", got)
	}
	if r.mem.count() != 1 || len(r.mem.updates) != 1 || !strings.Contains(r.mem.updates[0], "two queues") {
		t.Fatalf("%d memories, updates %v: want the one memory updated", r.mem.count(), r.mem.updates)
	}
}
