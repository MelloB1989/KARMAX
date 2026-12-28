package api

import (
	"encoding/json"
	"errors"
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
		Read     int               `json:"read"` // open: how many of the lines a person has read, which is all
		MaxCalls int               `json:"max_calls"`
		Dry      bool              `json:"dry"`
		// Of notes with no recorded source: propose them, open those of the lines, or close all.
		WithUnknown bool `json:"with_unknown"`
		UnknownRead bool `json:"unknown_read"`
		Unknown     bool `json:"unknown"`
		All         bool `json:"all"` // close all of the boundary
		// Groups are the conversations that whoever asks knows to be groups.
		Groups []string `json:"groups"`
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
		out, err = scopes.ProposeOf(r.Context(), in.Boundary, s.shareJudge, memory.ProposeOptions{MaxCalls: in.MaxCalls, Dry: in.Dry, WithUnknown: in.WithUnknown, Only: in.IDs, Groups: in.Groups})
	case "open":
		if in.Read != len(in.Lines) {
			err = errors.New("memory: nothing was opened: read has to say how many notes of the list a person has read, and it is not the number of them")
			break
		}
		out, err = scopes.OpenWith(r.Context(), in.Boundary, in.List, in.By, in.Lines, memory.OpenOptions{UnknownRead: in.UnknownRead, Groups: in.Groups})
	case "close":
		var n int
		switch every := in.All || in.Unknown; {
		case !every:
			n, err = scopes.Close(r.Context(), in.Boundary, in.List, in.IDs)
		case in.All && in.Unknown || in.List != "" || len(in.IDs) > 0:
			err = errors.New("memory: close takes ids, a list, unknown or all, and only one of them")
		default:
			n, err = scopes.CloseEvery(r.Context(), in.Boundary, in.Unknown)
		}
		still, serr := scopes.StillOpen(in.Boundary)
		out, err = map[string]any{"closed": n, "still": still}, errors.Join(err, serr)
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
