package worktest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// StateRow is one row of the fake. A nil time is never.
type StateRow struct {
	Key        string          `json:"key"`
	Version    int64           `json:"version"`
	Boundary   string          `json:"boundary"`
	Value      json.RawMessage `json:"value"`
	UpdatedAt  time.Time       `json:"updated_at"`
	ExpiresAt  *time.Time      `json:"expires_at"`
	PurgeAfter *time.Time      `json:"purge_after"`
}

// StateServer is a fake of GitLoom's /v1/state, built from section 1.1 of the
// design.
type StateServer struct {
	URL string
	now func() time.Time

	mu   sync.Mutex
	rows map[string]StateRow
	puts int
	// refuse answers a write before it is stored; 0 lets it through.
	refuse func(key, value string) (status int, code string)
	// lose stores a write and then breaks the answer.
	lose   func(key string) bool
	down   bool
	noList bool
	old    bool
}

const (
	StateNamespace = "root-state"
	StateKey       = "test-key"
)

func NewStateServer(t testing.TB, now func() time.Time) *StateServer {
	s := &StateServer{now: now, rows: map[string]StateRow{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

func (s *StateServer) set(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }

// Down makes every call fail with 503 while on.
func (s *StateServer) Down(on bool) { s.set(func() { s.down = on }) }

// NoList makes only the list call fail, with 500, while on.
func (s *StateServer) NoList(on bool) { s.set(func() { s.noList = on }) }

// Old makes it a GitLoom without /v1/state while on.
func (s *StateServer) Old(on bool) { s.set(func() { s.old = on }) }

func (s *StateServer) Refuse(f func(key, value string) (int, string)) { s.set(func() { s.refuse = f }) }
func (s *StateServer) Lose(f func(key string) bool)                   { s.set(func() { s.lose = f }) }

// Rows are a copy of what is stored, expired rows included.
func (s *StateServer) Rows() map[string]StateRow {
	out := map[string]StateRow{}
	s.set(func() {
		for k, v := range s.rows {
			out[k] = v
		}
	})
	return out
}

// SetRows replaces what is stored, as restoring a backup does.
func (s *StateServer) SetRows(rows map[string]StateRow) {
	s.set(func() {
		s.rows = map[string]StateRow{}
		for k, v := range rows {
			s.rows[k] = v
		}
	})
}

// Puts counts the writes that were stored.
func (s *StateServer) Puts() (n int) { s.set(func() { n = s.puts }); return }

func (s *StateServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(status int, code string, more ...any) {
		m := map[string]any{"error": map[string]any{"code": code, "message": code}}
		if len(more) == 1 {
			m["current"] = more[0]
		}
		answer(status, m)
	}
	q, now := r.URL.Query(), s.now().UTC()
	switch {
	case s.down:
		fail(http.StatusServiceUnavailable, "unavailable")
		return
	case r.Header.Get("Authorization") != "Bearer "+StateKey:
		fail(http.StatusUnauthorized, "unauthorized")
		return
	case s.old || !strings.HasPrefix(r.URL.Path, "/v1/state"):
		fail(http.StatusNotFound, "not_found")
		return
	case q.Get("namespace") != StateNamespace:
		fail(http.StatusBadRequest, "invalid_namespace")
		return
	}
	live := func(row StateRow) bool { return row.ExpiresAt == nil || row.ExpiresAt.After(now) }

	if r.URL.Path == "/v1/state" {
		if s.noList {
			fail(http.StatusInternalServerError, "internal")
			return
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 {
			limit = 100
		}
		var keys []string
		for k, row := range s.rows {
			if live(row) && strings.HasPrefix(k, q.Get("prefix")) && k > q.Get("after") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		next := ""
		if limit = min(limit, 1000); len(keys) > limit {
			keys, next = keys[:limit], keys[limit-1]
		}
		items := []StateRow{}
		for _, k := range keys {
			items = append(items, s.rows[k])
		}
		answer(http.StatusOK, map[string]any{"items": items, "next": next})
		return
	}

	key, err := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/v1/state/"))
	if err != nil || key == "" || len(key) > 256 {
		fail(http.StatusBadRequest, "invalid_key")
		return
	}
	cur, ok := s.rows[key]
	if r.Method == http.MethodGet {
		if !ok || !live(cur) {
			fail(http.StatusNotFound, "state_not_found")
			return
		}
		answer(http.StatusOK, cur)
		return
	}
	version, err := strconv.ParseInt(q.Get("if_version"), 10, 64)
	if err != nil {
		fail(http.StatusPreconditionRequired, "version_required")
		return
	}
	var body map[string]json.RawMessage
	var in StateRow
	raw := json.NewDecoder(r.Body)
	if err := raw.Decode(&body); err != nil {
		fail(http.StatusBadRequest, "invalid_body")
		return
	}
	b, _ := json.Marshal(body)
	_, hasExpiry := body["expires_at"]
	if err := json.Unmarshal(b, &in); err != nil || !hasExpiry || len(in.Value) == 0 || in.Value[0] != '{' {
		fail(http.StatusBadRequest, "invalid_body")
		return
	}
	if len(in.Value) > 32<<10 {
		fail(http.StatusRequestEntityTooLarge, "value_too_large")
		return
	}
	var v struct {
		Boundary *string `json:"boundary"`
	}
	_ = json.Unmarshal(in.Value, &v)
	first, _, _ := strings.Cut(key, "/")
	if first != in.Boundary || ok && cur.Boundary != in.Boundary || v.Boundary != nil && first != "shared" && *v.Boundary != first {
		fail(http.StatusConflict, "boundary_mismatch")
		return
	}
	if s.refuse != nil {
		if status, code := s.refuse(key, string(in.Value)); status != 0 {
			fail(status, code)
			return
		}
	}
	// An expired row counts as gone, but its version goes on from where it was.
	switch gone := !ok || !live(cur); {
	case gone && version != 0:
		fail(http.StatusConflict, "conflict", nil)
		return
	case !gone && version != cur.Version:
		fail(http.StatusConflict, "conflict", cur)
		return
	}
	in.Key, in.Version, in.UpdatedAt = key, cur.Version+1, now
	s.rows[key] = in
	s.puts++
	if s.lose != nil && s.lose(key) {
		fail(http.StatusServiceUnavailable, "unavailable")
		return
	}
	answer(http.StatusOK, in)
}
