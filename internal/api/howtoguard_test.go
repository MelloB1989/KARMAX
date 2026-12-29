package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestAnAnswerInPassingLeavesAHowtoAlone(t *testing.T) {
	var writes []string
	loom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method)
		}
		_, _ = w.Write([]byte(`{"path":"skills/howto/a.md","content":"# Deploy Kestrel\n\n1. Run make image"}`))
	}))
	defer loom.Close()
	srv := newScopeTestServer(t, "", "")
	srv.mem = memory.NewFactory(t.TempDir(), srv.store, zap.NewNop())
	t.Cleanup(srv.mem.StopAll)
	srv.mem.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: loom.URL, Namespace: "ns", PrimaryLocal: srv.defaultNamespace()})
	answer := func(id, resolution string) {
		if err := srv.store.CreateReview(store.StoredReview{ID: id, Namespace: "nexus", TargetKind: "memory", TargetID: "skills/howto/a.md",
			DedupKey: id, Question: "Is the deploy still open?", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"answer":"yes","new_content":"by hand now","resolution":"`+resolution+`"}`))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		if srv.handleAnswerReview(w, operatorsOwn(r)); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", resolution, w.Code, w.Body)
		}
	}
	for _, res := range []string{"done", "dropped", "updated"} {
		if answer("rv-"+res, res); len(writes) != 0 {
			t.Fatalf("%s wrote %v", res, writes)
		}
	}
	if answer("rv-forgotten", "forgotten"); len(writes) != 1 || writes[0] != http.MethodDelete {
		t.Errorf("forgotten on the operator's word: %v", writes)
	}
	w := httptest.NewRecorder()
	srv.handleCleanupAnswer(w, operatorsOwn(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"memory_id":"skills/howto/a.md","answer":"by hand now"}`))))
	if w.Code != http.StatusConflict || len(writes) != 1 {
		t.Errorf("a cleanup answer: %d, writes %v", w.Code, writes)
	}
}

// operatorsOwn is r with the operator's own token, as auth hands it on.
func operatorsOwn(r *http.Request) *http.Request {
	return r.WithContext(memory.WithEveryMemory(r.Context()))
}
