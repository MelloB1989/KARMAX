package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
)

// maxRecallFor is how many memories one read for a person returns.
const maxRecallFor = 20

// personMemory is one memory as it goes to a person's session. Where it is
// kept is not told: a path can name somebody.
type personMemory struct {
	Content string    `json:"content"`
	Score   float64   `json:"score,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// handleRecallFor reads memory for the person a fleet's session answers. Only
// the full token may say who asks. asker_applied is there for the caller: an
// answer without it was not cut to what the asker may read.
func (s *Server) handleRecallFor(w http.ResponseWriter, r *http.Request) {
	if scopeFromContext(r.Context()) != scopeFull {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only the operator's own token may read memory for somebody"})
		return
	}
	var in struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
		Asker struct {
			Login string       `json:"login"`
			Email string       `json:"email"`
			Reach memory.Reach `json:"reach"`
			// WithoutOwn: others read along, so what is theirs alone stays out.
			WithoutOwn bool `json:"without_own"`
			// For reach shared: whose section, or else who else reads the answer.
			Boundary string   `json:"boundary"`
			Readers  []string `json:"readers"`
		} `json:"asker"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(in.Query) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "query is required"})
		return
	}
	if in.Limit <= 0 || in.Limit > maxRecallFor {
		in.Limit = maxRecallFor
	}
	ag := s.defaultAgent()
	if ag == nil || s.mem == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "memory is not configured"})
		return
	}
	scopes := memory.NewScopes(s.mem, s.store, ag.Def().ID, s.defaultNamespace(), s.log)
	scopes.UsePeople(s.cfg.Memory.People)
	if err := scopes.UseShared(s.cfg.Memory.Shared); err != nil {
		s.log.Error("api: memory for people is off", zap.Error(err))
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error()})
		return
	}
	got, err := scopes.RecallFor(r.Context(), memory.Query{Text: in.Query, TopK: in.Limit},
		memory.PersonAsker{Login: in.Asker.Login, Email: in.Asker.Email, Reach: in.Asker.Reach, WithoutOwn: in.Asker.WithoutOwn,
			Boundary: in.Asker.Boundary, Readers: in.Asker.Readers})
	if errors.Is(err, memory.ErrBadAsker) || errors.Is(err, memory.ErrNoSection) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		s.log.Warn("api: could not read memory for a person", zap.Error(err))
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "memory could not be read"})
		return
	}
	out := make([]personMemory, 0, len(got.Results))
	for _, x := range got.Results {
		at := x.Entry.OccurredAt
		if at.IsZero() {
			at = x.Entry.CreatedAt
		}
		out = append(out, personMemory{Content: x.Entry.Content, Score: x.Score, At: at})
	}
	writeJSON(w, http.StatusOK, map[string]any{"asker_applied": true, "memories": out, "own": got.Own, "why": got.Why, "degraded": got.Degraded})
}

// handleKeepFor files what a person said to keep in their own memory.
func (s *Server) handleKeepFor(w http.ResponseWriter, r *http.Request) {
	if scopeFromContext(r.Context()) != scopeFull {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only the operator's own token may keep something for somebody"})
		return
	}
	var in struct {
		Text    string `json:"text"`
		Session string `json:"session"`
		Asker   struct {
			Login string `json:"login"`
			Email string `json:"email"`
		} `json:"asker"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	ag := s.defaultAgent()
	if ag == nil || s.mem == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "memory is not configured"})
		return
	}
	scopes := memory.NewScopes(s.mem, s.store, ag.Def().ID, s.defaultNamespace(), s.log)
	scopes.UsePeople(s.cfg.Memory.People)
	err := scopes.UseShared(s.cfg.Memory.Shared)
	if err == nil {
		err = scopes.KeepFor(r.Context(), memory.PersonAsker{Login: in.Asker.Login, Email: in.Asker.Email}, in.Text, in.Session)
	}
	switch {
	case errors.Is(err, memory.ErrBadAsker):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "asker.login and text are required"})
	case errors.Is(err, memory.ErrNotKept):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case err != nil:
		s.log.Warn("api: could not keep something for a person", zap.Error(err))
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "it was not kept"})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"kept": true})
	}
}
