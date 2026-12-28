package api

import (
	"encoding/json"
	"net/http"

	"github.com/MelloB1989/karmax/internal/memory"
)

// handleOpenMemory proposes notes for a boundary's shared section, opens a
// list of them, or closes some again.
func (s *Server) handleOpenMemory(w http.ResponseWriter, r *http.Request) {
	if scopeFromContext(r.Context()) != scopeFull {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "only the operator's own token may open memory"})
		return
	}
	var in struct {
		Do       string            `json:"do"` // propose, open or close
		Boundary string            `json:"boundary"`
		List     string            `json:"list"`
		By       string            `json:"by"`
		Lines    []memory.OpenLine `json:"lines"`
		IDs      []string          `json:"ids"`
		MaxCalls int               `json:"max_calls"`
		Dry      bool              `json:"dry"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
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
	var out any
	var err error
	switch in.Do {
	case "propose":
		out, err = scopes.Propose(r.Context(), in.Boundary, s.shareJudge, in.MaxCalls, in.Dry)
	case "open":
		out, err = scopes.Open(r.Context(), in.Boundary, in.List, in.By, in.Lines)
	case "close":
		var n int
		n, err = scopes.Close(r.Context(), in.Boundary, in.List, in.IDs)
		out = map[string]int{"closed": n}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "do: want propose, open or close"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "result": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": out})
}
