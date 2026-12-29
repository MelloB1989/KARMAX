package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

const frozen = "The Kestrel release is planned for Tuesday."

// freeze puts rows in the local tables, as they were left when GitLoom became
// the store.
func (r *outRig) freeze() {
	r.t.Helper()
	if err := r.db.InsertMemoryEntry(store.StoredMemoryEntry{ID: "old-row", AgentID: "test", Namespace: "test-ns", Role: "system",
		Content: frozen, Category: "context"}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.db.SavePageIndexNodes("test-ns", []store.PageIndexNode{{ID: "n1", NodeID: "n1", Title: "Kestrel", SearchText: "Kestrel release node text"}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *outRig) down(on bool) { r.st.set(func() { r.st.down = on }) }

func (r *outRig) recall(q string, who Asker) Recalled {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: q, TopK: 5}, who)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func TestADegradedRecallNeverHandsOutTheFrozenRows(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	r.freeze()
	r.save("osprey", "The Osprey release is on Friday.")
	r.settle()
	op := Asker{Operator: true}
	if got := r.recall("Osprey release", op); !got.DegradedSince.IsZero() || got.Notice() != "" || len(got.Results) != 1 {
		t.Fatalf("with GitLoom up: %+v", got)
	}

	went := r.clock.now()
	r.down(true)
	r.save("kestrel", kestrel) // queued: this process knows it
	first := r.recall("Kestrel release", op)
	r.clock.advance(12 * time.Minute)

	got := r.recall("Kestrel release", op)
	if s := texts(got); strings.Contains(s, "Tuesday") || strings.Contains(s, "node text") {
		t.Errorf("frozen rows as an answer: %q", s)
	}
	if s := texts(got); !strings.Contains(s, "Friday") || len(got.Results) != 1 {
		t.Errorf("what is queued is not there: %q", s)
	}
	if !got.DegradedSince.Equal(went) || !first.DegradedSince.Equal(went) {
		t.Errorf("degraded since %v, want %v", got.DegradedSince, went)
	}
	if n := got.Notice(); !strings.Contains(n, "degraded since") || !strings.Contains(n, went.In(OperatorLocation()).Format("2006-01-02 15:04")) {
		t.Errorf("notice = %q", n)
	}

	// The same question as before the outage: its answer then, with its age.
	var cached []SearchResult
	for _, x := range r.recall("  osprey RELEASE ", op).Results {
		if strings.Contains(x.Entry.Content, "Osprey") {
			cached = append(cached, x)
		}
	}
	if len(cached) != 1 || !cached[0].AsOf.Equal(went) || !strings.Contains(cached[0].Entry.Content, "12m") {
		t.Errorf("cached = %+v", cached)
	}
	// Another question has no cached answer, and says why it is empty.
	if other := r.recall("Osprey owner", op); len(other.Results) != 0 || other.Notice() == "" {
		t.Errorf("another question: %+v", other)
	}

	r.down(false)
	if got := r.recall("Osprey release", op); !got.DegradedSince.IsZero() || strings.Contains(texts(got), "as of") || !strings.Contains(texts(got), "Osprey") {
		t.Errorf("after it came back: %+v", got)
	}
}

func TestADegradedRecallStillAppliesTheRule(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	e := fact("kestrel", kestrel)
	e.Source = chatSource("A")
	if err := r.m.Write(e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	a, b := chatSource("A").Asker(), chatSource("B").Asker()
	r.recall("Kestrel release", a)
	r.recall("Kestrel release", b)
	r.down(true)
	if got := r.recall("Kestrel release", a); len(got.Results) != 1 {
		t.Errorf("its own chat: %+v", got)
	}
	if got := r.recall("Kestrel release", b); len(got.Results) != 0 || got.DegradedSince.IsZero() {
		t.Errorf("another chat: %+v", got)
	}
}

func TestACachedAnswerDoesNotOutliveAChangeToIt(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	op := Asker{Operator: true}
	r.st.files[kpath] = "Kestrel is the billing service.\n\n## Kestrel moved\n\n" + kestrel
	r.recall("Kestrel", op)
	if err := r.m.Forget(WithEveryMemory(context.Background()), kpath+"#kestrel-moved"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.down(true)
	if s := texts(r.recall("Kestrel", op)); strings.Contains(s, "Friday") {
		t.Errorf("a forgotten fact came back from the cache: %q", s)
	}
}

func TestWithTheDoorOffFrozenRowsCarryTheirDate(t *testing.T) {
	r := newOutRig(t)
	r.freeze()
	r.down(true)
	for name, scopes := range map[string]Scoping{"off": ScopesOff, "shadow": ScopesShadow} {
		r.m.scopes = scopes
		got := r.recall("Kestrel release", Asker{Operator: true})
		if len(got.Results) != 2 {
			t.Fatalf("%s: %d results, want today's two", name, len(got.Results))
		}
		today := time.Now().In(OperatorLocation()).Format("2006-01-02")
		for _, x := range got.Results {
			if !strings.Contains(x.Entry.Content, "old copy") || !strings.Contains(x.Excerpt, "old copy") || x.AsOf.IsZero() == (x.Entry.ID == "old-row") {
				t.Errorf("%s: not labelled: %+v", name, x)
			}
			if x.Entry.ID == "old-row" && !strings.Contains(x.Entry.Content, today) {
				t.Errorf("%s: no date: %q", name, x.Entry.Content)
			}
		}
	}
	local := localManager(t)
	if err := local.Write(fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	if res, _ := local.SearchSemantic("Kestrel release", 5); len(res) != 1 || res[0].Entry.Content != kestrel {
		t.Errorf("without GitLoom the local rows are the memory, and need no label: %+v", res)
	}
}

// A reader that lists results has nowhere but them to learn that memory is
// degraded.
func TestWithTheDoorOnASearchHasNoFrozenRowsAndSaysSo(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	r.freeze()
	r.down(true)
	for _, queued := range []bool{false, true} {
		want := 1
		if queued {
			r.save("kestrel", kestrel)
			want = 2
		}
		res, err := r.m.As(TheOperator).Search(context.Background(), Query{Text: "Kestrel release", TopK: 5})
		if err != nil || len(res) != want {
			t.Fatalf("%+v, %v; want %d", res, err, want)
		}
		if first := res[0]; first.Entry.ID != "" || !strings.Contains(first.Entry.Content, "degraded since") || !strings.Contains(first.Excerpt, "degraded since") {
			t.Errorf("the first result does not say so: %+v", first)
		}
		if queued && !strings.Contains(res[1].Entry.Content, "Friday") {
			t.Errorf("what is queued: %+v", res[1])
		}
	}
	r.down(false)
	if res, err := r.m.As(TheOperator).Search(context.Background(), Query{Text: "Kestrel release", TopK: 5}); err != nil || strings.Contains(res[0].Entry.Content, "degraded") {
		t.Errorf("after it came back: %+v, %v", res, err)
	}
}
