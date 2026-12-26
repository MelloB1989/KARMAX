package memory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// fakeCheck is a GitLoom that answers checks with status and body.
// seen is written under seenMu, which a test holds to read it.
var seenMu sync.Mutex

func fakeCheck(t *testing.T, status int, body any, seen *checkRequest, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		seenMu.Lock()
		defer seenMu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/facts/check" || r.URL.Query().Get("namespace") != "ns" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields() // as GitLoom does
		if err := dec.Decode(seen); err != nil {
			t.Errorf("GitLoom would refuse the body: %v", err)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFactCheckVerdicts(t *testing.T) {
	rec := FactRecord{Subject: "person:ram-kumar", Kind: "fact", Field: "employer", Text: "works at Acme", Said: "2026-03-04", Aud: "operator", Boundary: "work"}
	for _, v := range []string{CheckSame, CheckUpdate, CheckContradicts, CheckUndecided, CheckNew} {
		var seen checkRequest
		var calls atomic.Int32
		srv := fakeCheck(t, 200, FactCheck{Verdict: v, Of: "f1", Version: "c1", Candidates: []FactCandidate{{ID: "f1", Path: "p.md#a", Relation: "same_field"}}}, &seen, &calls)
		c := newFactChecker(GitLoomConfig{BaseURL: srv.URL + "/", APIKey: "k", Namespace: "ns"})
		got, err := c.check(context.Background(), rec, true)
		if err != nil || got.Verdict != v || got.Of != "f1" || len(got.Candidates) != 1 {
			t.Errorf("%s: got %+v, %v", v, got, err)
		}
		seenMu.Lock()
		if seen.Subject != rec.Subject || seen.Field != "employer" || seen.Aud != "operator" || seen.Boundary != "work" || !seen.SourceAsGood {
			t.Errorf("%s: GitLoom was asked %+v", v, seen)
		}
		seenMu.Unlock()
	}
}

func TestFactCheckAbsentIsNotAskedAgain(t *testing.T) {
	for status, body := range map[int]any{
		http.StatusNotFound: map[string]string{"error": "x"},
		http.StatusConflict: map[string]any{"error": map[string]string{"code": "facts_not_built"}},
	} {
		var seen checkRequest
		var calls atomic.Int32
		srv := fakeCheck(t, status, body, &seen, &calls)
		c := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		c.now = func() time.Time { return now }
		rec := FactRecord{Subject: "topic:x", Kind: "fact", Text: "x"}
		for range 3 {
			if _, err := c.check(context.Background(), rec, false); !errors.Is(err, errFactsAbsent) {
				t.Fatalf("HTTP %d: %v, want errFactsAbsent", status, err)
			}
		}
		if calls.Load() != 1 {
			t.Errorf("HTTP %d: asked %d times in 10 minutes, want 1", status, calls.Load())
		}
		now = now.Add(factsAbsentFor + time.Second)
		_, _ = c.check(context.Background(), rec, false)
		if calls.Load() != 2 {
			t.Errorf("HTTP %d: not asked again after %v", status, factsAbsentFor)
		}
	}
}

func TestFactCheckErrorsAndRefusals(t *testing.T) {
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 500, map[string]string{"error": "internal"}, &seen, &calls)
	c := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
	if _, err := c.check(context.Background(), FactRecord{Subject: "topic:x", Kind: "fact", Text: "x"}, false); err == nil || errors.Is(err, errFactsAbsent) {
		t.Errorf("HTTP 500: %v, want an error that is not absence", err)
	}
	if _, err := c.check(context.Background(), FactRecord{Subject: "topic:x", Kind: "joke", Text: "x"}, false); err == nil {
		t.Error("a kind GitLoom refuses was sent")
	}
	if calls.Load() != 1 {
		t.Errorf("asked %d times, want 1", calls.Load())
	}
}

func TestFactCheckTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	c := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.check(ctx, FactRecord{Subject: "topic:x", Kind: "fact", Text: "x"}, false)
	if err == nil || !(errors.Is(err, context.DeadlineExceeded) || isTimeout(err)) {
		t.Errorf("a stalled GitLoom: %v, want a timeout", err)
	}
}

func TestFactShadowCounts(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	sh := newFactShadow(GitLoomConfig{}, zap.New(core))
	day1 := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	known := FactRecord{Subject: "person:ram-kumar", Kind: "fact", Known: true, Type: "person"}
	topic := FactRecord{Subject: "topic:door-code", Kind: "rule", Unresolved: "door code"}
	sh.observe(day1, known, Saved{State: SaveStored}, true, FactCheck{Verdict: CheckSame}, nil)             // kept, check drops: a loss
	sh.observe(day1, known, Saved{State: SaveStored, Of: "a.md"}, true, FactCheck{Verdict: CheckSame}, nil) // linked: a loss
	sh.observe(day1, topic, Saved{State: SaveSame}, true, FactCheck{Verdict: CheckSame}, nil)
	sh.observe(day1, topic, Saved{State: SaveReplaced}, true, FactCheck{Verdict: CheckUpdate}, nil)
	sh.observe(day1, FactRecord{Subject: "topic:other", Kind: "fact"}, Saved{}, false, FactCheck{}, errFactsAbsent)
	sh.observe(day1, known, Saved{}, true, FactCheck{}, context.DeadlineExceeded)
	sh.count(day1, "skipped=busy")
	if logs.Len() != 0 {
		t.Fatalf("logged before the day was over: %v", logs.All())
	}
	sh.count(day1.Add(24*time.Hour), "skipped=busy")
	if logs.Len() != 1 {
		t.Fatalf("%d day lines, want 1", logs.Len())
	}
	got := logs.All()[0].ContextMap()
	want := map[string]any{
		"day": "2026-01-01", "topics": int64(2),
		"pair=new/same": int64(1), "pair=linked/same": int64(1), "pair=same/same": int64(1), "pair=replaced/update": int64(1),
		"lost_if_on": int64(2), "check=absent": int64(1), "check=timeout": int64(1), "skipped=busy": int64(1),
		"kind=fact": int64(4), "kind=rule": int64(2), "subject=known": int64(3), "known=person": int64(3), "subject=topic": int64(3), "unresolved": int64(2),
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("day line has %d fields, want %d: %v", len(got), len(want), got)
	}
	for k, v := range got {
		if s, ok := v.(string); ok && k != "day" {
			t.Errorf("a text in the day line: %s=%q", k, s)
		}
	}
}

func TestFactShadowBesideASave(t *testing.T) {
	var seen checkRequest
	var calls atomic.Int32
	srv := fakeCheck(t, 200, FactCheck{Verdict: CheckSame, Of: "f1"}, &seen, &calls)
	sh := newFactShadow(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"}, zap.NewNop())
	m := &Manager{factShadow: sh, subjects: fakeSubjects{"person|Ram Kumar": "ram-kumar"}}

	if done := m.shadowStart(MemoryEntry{Content: "a log", Category: CategoryLog}); done != nil {
		t.Error("a loop log was checked")
	}
	done := m.shadowStart(MemoryEntry{Content: "Ram Kumar works at Acme", Category: "people", Tags: []string{"Ram Kumar"}})
	if done == nil {
		t.Fatal("no check beside a save")
	}
	done(Saved{State: SaveStored}, nil)
	waitIdle(t, sh)
	seenMu.Lock()
	if seen.Subject != "person:ram-kumar" || seen.Kind != "profile" {
		t.Errorf("GitLoom was asked %+v", seen)
	}
	seenMu.Unlock()
	sh.mu.Lock()
	lost, pair := sh.counts["lost_if_on"], sh.counts["pair=new/same"]
	sh.mu.Unlock()
	if lost != 1 || pair != 1 {
		t.Errorf("lost_if_on=%d pair=new/same=%d, want 1 and 1", lost, pair)
	}

	// A failed save is counted as failed, not as kept.
	done = m.shadowStart(MemoryEntry{Content: "x", Tags: []string{"y"}})
	done(Saved{}, errors.New("store down"))
	waitIdle(t, sh)
	sh.mu.Lock()
	failed := sh.counts["pair=failed/same"]
	sh.mu.Unlock()
	if failed != 1 {
		t.Errorf("pair=failed/same=%d, want 1", failed)
	}

	// Past shadowChecks waiting, a save is not checked.
	for range shadowChecks {
		sh.slots <- struct{}{}
	}
	if done := m.shadowStart(MemoryEntry{Content: "x", Tags: []string{"y"}}); done != nil {
		t.Error("checked beyond the bound")
	}
	for range shadowChecks {
		<-sh.slots
	}
}

// waitIdle waits until no shadow check is running.
func waitIdle(t *testing.T, sh *factShadow) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if len(sh.slots) == 0 {
			return
		}
	}
	t.Fatal("a shadow check did not end")
}
