package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// An answer from the app to a question that expired before the operator got
// to it is kept, not dropped as "already resolved".
func TestTheAppTakesALateAnswerToAnExpiredQuestion(t *testing.T) {
	srv := newTaskTestServer(t)
	if err := srv.store.CreateReview(store.StoredReview{ID: "rv-1", Namespace: "nexus", TargetKind: "reminder",
		DedupKey: "k1", Question: "Is the parcel still on its way?", CreatedAt: time.Now().Add(-10 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.store.ExpireReviews("nexus", time.Now().Add(-7*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/reviews/rv-1/answer",
		strings.NewReader(`{"answer":"it came yesterday","resolution":"done"}`))
	r.SetPathValue("id", "rv-1")
	w := httptest.NewRecorder()
	srv.handleAnswerReview(w, operatorsOwn(r))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	rev, _ := srv.store.GetReview("rv-1")
	if rev.Answer != "it came yesterday" || rev.Resolution != "done" {
		t.Errorf("the late answer was dropped: status %q, resolution %q, answer %q", rev.Status, rev.Resolution, rev.Answer)
	}
}

// An answer about a fact that was just replaced does not say the new one is
// gone.
func TestAnAnswerAboutAReplacedFactIsNotASuccess(t *testing.T) {
	srv := newScopeTestServer(t, "", "")
	srv.mem = memory.NewFactory(t.TempDir(), srv.store, zap.NewNop())
	t.Cleanup(srv.mem.StopAll)
	mgr := srv.memManager()
	save := func(text string) memory.Saved {
		got, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: text, Category: "context", Source: memory.Internal("app")})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	save("The lamp order ships on Friday.")
	srv.mem.UseReconciler(updates{}, memory.ReconcileConfig{Merge: true})
	was := save("The lamp order ships on Monday.")
	if was.State != memory.SaveReplaced {
		t.Fatalf("%+v", was)
	}
	if err := srv.store.CreateReview(store.StoredReview{ID: "rv-2", Namespace: "nexus", TargetKind: "memory", TargetID: was.Of,
		DedupKey: "k2", Question: "Does the lamp still ship on Friday?", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	answer := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/reviews/rv-2/answer", strings.NewReader(`{"answer":"no","resolution":"forgotten"}`))
		r.SetPathValue("id", "rv-2")
		w := httptest.NewRecorder()
		srv.handleAnswerReview(w, operatorsOwn(r))
		return w
	}
	if w := answer(); w.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if rev, _ := srv.store.GetReview("rv-2"); rev == nil || !rev.Answerable() {
		t.Fatalf("the question was closed: %+v", rev)
	}
	if !mgr.Shown(t.Context(), was.Of) {
		t.Fatal("the newer fact is gone")
	}
	if w := answer(); w.Code != http.StatusOK || mgr.Shown(t.Context(), was.Of) {
		t.Errorf("asked again: %d, still there %v", w.Code, mgr.Shown(t.Context(), was.Of))
	}
}

type updates struct{}

func (updates) Reconcile(_ context.Context, _ memory.MemoryEntry, held []memory.Candidate) (memory.Decision, error) {
	return memory.Decision{Verdict: memory.VerdictUpdates, Of: held[0].ID, P: 1}, nil
}
