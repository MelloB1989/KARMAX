package api

import (
	"encoding/json"
	"net/http"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memsuggest"
)

// handleMemorySuggestions lists the notes that could be told to everybody of
// a boundary, and takes the operator's yes or no to one of them.
func (s *Server) handleMemorySuggestions(w http.ResponseWriter, r *http.Request) {
	if scopeFromContext(r.Context()) != scopeFull {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only the operator's own token may answer suggestions"})
		return
	}
	var in struct {
		Do     string `json:"do"` // list, yes or no
		Number int    `json:"number"`
		By     string `json:"by"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if in.Do != "list" && in.Do != "yes" && in.Do != "no" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "do: want list, yes or no"})
		return
	}
	ag := s.defaultAgent()
	if ag == nil || s.mem == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "memory is not configured"})
		return
	}
	scopes := memory.NewScopes(s.mem, s.store, ag.Def().ID, s.defaultNamespace(), s.log)
	if err := scopes.UseShared(s.cfg.Memory.Shared); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	}
	book := memsuggest.Book{Store: s.store, Scopes: scopes, Namespace: s.defaultNamespace()}
	if in.Do == "list" {
		all, err := book.List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"result": all})
		return
	}
	list, err := book.Answer(r.Context(), in.Number, in.Do == "yes", in.By)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "list": list})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"list": list})
}
