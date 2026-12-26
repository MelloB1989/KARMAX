package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The fixtures in testdata/factcheck are GitLoom's POST /v1/facts/check as
// its docs/openapi.yaml gives it (contract.json names the commit): every
// verdict, the errors it lists, and answers with fields this client does not
// know. GitLoom's own handler cannot run here, so they stand for it.

type factCheckContract struct {
	RequestProperties []string `json:"request_properties"`
	RequestRequired   []string `json:"request_required"`
	Kinds             []string `json:"kinds"`
	ResponseRequired  []string `json:"response_required"`
	Verdicts          []string `json:"verdicts"`
	Semantic          []string `json:"semantic"`
	CandidateRequired []string `json:"candidate_required"`
	Relations         []string `json:"relations"`
	MaxCandidates     int      `json:"max_candidates"`
	MaxBodyBytes      int      `json:"max_body_bytes"`
}

func checkFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "factcheck", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkContract(t *testing.T) factCheckContract {
	t.Helper()
	var c factCheckContract
	if err := json.Unmarshal(checkFixture(t, "contract.json"), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// checkReplay answers every check with status and body, and keeps the last request.
func checkReplay(t *testing.T, status int, body []byte) (*httptest.Server, *atomic.Pointer[[]byte]) {
	t.Helper()
	var last atomic.Pointer[[]byte]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		last.Store(&b)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/facts/check" || r.URL.Query().Get("namespace") == "" {
			http.Error(w, "wrong route", http.StatusTeapot)
			return
		}
		if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func ravi() FactRecord {
	return FactRecord{Subject: "person:ravi", Kind: "fact", Field: "employer", Value: "Initech", Text: "Ravi works at Initech.",
		Valid: "2026-01..", Said: "2026-01-05", Src: "whatsapp:acct/1", Aud: "operator", Boundary: "work"}
}

func TestFactCheckRequestKeepsToTheContract(t *testing.T) {
	c := checkContract(t)
	if !slices.Equal(c.Kinds, factKinds) {
		t.Errorf("kinds: client %v, GitLoom %v", factKinds, c.Kinds)
	}
	for _, rec := range []FactRecord{ravi(), {Subject: "topic:x", Kind: "event", Text: "x"}} {
		srv, last := checkReplay(t, 200, checkFixture(t, "new.json"))
		ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
		if _, err := ch.check(context.Background(), rec, true); err != nil {
			t.Fatal(err)
		}
		var sent map[string]json.RawMessage
		if err := json.Unmarshal(*last.Load(), &sent); err != nil {
			t.Fatal(err)
		}
		// GitLoom refuses unknown fields (additionalProperties: false).
		for k := range sent {
			if !slices.Contains(c.RequestProperties, k) {
				t.Errorf("sent %q, which GitLoom does not take", k)
			}
		}
		for _, k := range c.RequestRequired {
			if v, ok := sent[k]; !ok || string(v) == `""` {
				t.Errorf("did not send required %q", k)
			}
		}
	}
}

func TestFactCheckAnswersOfTheContract(t *testing.T) {
	c := checkContract(t)
	for _, v := range c.Verdicts {
		raw := checkFixture(t, v+".json")
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, k := range c.ResponseRequired {
			if _, ok := doc[k]; !ok {
				t.Fatalf("fixture %s.json lacks %q", v, k)
			}
		}
		srv, _ := checkReplay(t, 200, raw)
		ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
		got, err := ch.check(context.Background(), ravi(), true)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got.Verdict != v || !slices.Contains(c.Semantic, got.Semantic) || got.Place == "" || got.Commit == "" {
			t.Errorf("%s: read %+v", v, got)
		}
		if v != CheckNew && v != CheckUndecided && got.Of == "" {
			t.Errorf("%s: no record it is %s of", v, v)
		}
		if len(got.Candidates) > c.MaxCandidates {
			t.Errorf("%s: %d candidates", v, len(got.Candidates))
		}
		for _, cand := range got.Candidates {
			if cand.Path == "" || cand.Why == "" || cand.Text == "" || !slices.Contains(c.Relations, cand.Relation) {
				t.Errorf("%s: candidate read as %+v", v, cand)
			}
		}
	}
}

func TestFactCheckUnknownFieldsAreIgnored(t *testing.T) {
	raw := checkFixture(t, "undecided.json")
	if !bytes.Contains(raw, []byte(`"took_ms"`)) || !bytes.Contains(raw, []byte(`"colour"`)) {
		t.Fatal("the fixture lost its unknown fields")
	}
	srv, _ := checkReplay(t, 200, raw)
	ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
	got, err := ch.check(context.Background(), ravi(), false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Verdict != CheckUndecided || len(got.Candidates) != 8 || got.ToSplit == "" {
		t.Errorf("read %s with %d candidates, to_split %q", got.Verdict, len(got.Candidates), got.ToSplit)
	}
	untyped := slices.IndexFunc(got.Candidates, func(c FactCandidate) bool { return c.Relation == "same_text_untyped" })
	if untyped < 0 || got.Candidates[untyped].ID != "" {
		t.Error("a section without a record line should have no id")
	}

	// More than GitLoom promises is cut to what it promises.
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	cands := doc["candidates"].([]any)
	doc["candidates"] = append(cands, cands...)
	more, _ := json.Marshal(doc)
	srv, _ = checkReplay(t, 200, more)
	ch = newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
	if got, err := ch.check(context.Background(), ravi(), false); err != nil || len(got.Candidates) != factCandidates {
		t.Errorf("16 candidates: %d, %v", len(got.Candidates), err)
	}
}

func TestFactCheckErrorsOfTheContract(t *testing.T) {
	for _, c := range []struct {
		file   string
		status int
		absent bool
	}{
		{"409-facts_not_built.json", http.StatusConflict, true},
		{"404-plain.txt", http.StatusNotFound, true},
		{"413-too_large.json", http.StatusRequestEntityTooLarge, false},
		{"400-invalid_fact.json", http.StatusBadRequest, false},
		{"bad-unknown_verdict.json", http.StatusOK, false},
		{"bad-no_verdict.json", http.StatusOK, false},
		{"409-facts_not_built.json", http.StatusOK, false}, // an error body with 200 is not an answer
	} {
		srv, _ := checkReplay(t, c.status, checkFixture(t, c.file))
		ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
		_, err := ch.check(context.Background(), ravi(), false)
		switch {
		case err == nil:
			t.Errorf("%s (%d): no error", c.file, c.status)
		case errors.Is(err, errFactsAbsent) != c.absent:
			t.Errorf("%s (%d): %v, absent should be %v", c.file, c.status, err, c.absent)
		}
		// A 409 other than facts_not_built is not taken for a GitLoom without facts.
		if c.status == http.StatusConflict {
			srv, _ := checkReplay(t, c.status, []byte(`{"error":{"code":"conflict"}}`))
			ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
			if _, err := ch.check(context.Background(), ravi(), false); err == nil || errors.Is(err, errFactsAbsent) {
				t.Errorf("409 conflict: %v, want an error that is not absence", err)
			}
		}
	}
}

func TestFactCheckTooLargeIsNotSent(t *testing.T) {
	srv, last := checkReplay(t, 200, checkFixture(t, "new.json"))
	ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
	rec := ravi()
	rec.Text = strings.Repeat("x", checkContract(t).MaxBodyBytes)
	if _, err := ch.check(context.Background(), rec, false); err == nil {
		t.Error("a check past 64 KB was not refused")
	}
	if last.Load() != nil {
		t.Error("a check past 64 KB was sent")
	}
}

func TestFactCheckLateAnswer(t *testing.T) {
	raw := checkFixture(t, "same.json")
	for _, c := range []struct {
		delay time.Duration
		ok    bool
	}{{0, true}, {300 * time.Millisecond, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(c.delay):
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(raw)
		}))
		ch := newFactChecker(GitLoomConfig{BaseURL: srv.URL, APIKey: "k", Namespace: "ns"})
		ch.wait = 100 * time.Millisecond
		got, err := ch.check(context.Background(), ravi(), false)
		if c.ok && (err != nil || got.Verdict != CheckSame) {
			t.Errorf("in time: %+v %v", got, err)
		}
		if !c.ok && (err == nil || !isTimeout(err) && !errors.Is(err, context.DeadlineExceeded)) {
			t.Errorf("late by %v: %v, want a timeout", c.delay, err)
		}
		if !c.ok && errors.Is(err, errFactsAbsent) {
			t.Error("a late answer was taken for a GitLoom without facts")
		}
		srv.Close()
	}
}
