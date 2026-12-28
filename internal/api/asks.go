package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/internal/opsask"
)

// Operator asks (internal/opsask): one decision put to the operator on every
// chat channel at once. fleetd creates them and answers for the TUI.
//
//	POST /api/asks                 create; 201 with the ask
//	GET  /api/asks?state=pending   list, newest first
//	GET  /api/asks/{id}?wait=60s   one ask by id or code; wait long-polls while pending
//	POST /api/asks/{id}/decide     {"decision","reason"}; 409 once decided
//
// Only the operator's full token reaches these: a scoped token deciding an
// ask would be an agent approving itself. Who decided and where are the
// server's to say, never the caller's: by is the token's holder, via is
// "fleet" for fleetd (X-Karmax-Client: fleet) and "api" otherwise.

// SetAsks wires the operator ask service; without it the routes answer 503.
func (s *Server) SetAsks(svc *opsask.Service) { s.asks = svc }

func (s *Server) registerAskRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/asks", s.auth(s.askAuth(s.handleCreateAsk)))
	mux.HandleFunc("GET /api/asks", s.auth(s.askAuth(s.handleListAsks)))
	mux.HandleFunc("GET /api/asks/{id}", s.auth(s.askAuth(s.handleGetAsk)))
	mux.HandleFunc("POST /api/asks/{id}/decide", s.auth(s.askAuth(s.handleDecideAsk)))
	s.registerPeopleRoutes(mux)
}

func (s *Server) askAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scopeFromContext(r.Context()) != scopeFull {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "asks need the operator's token"})
			return
		}
		if s.asks == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "operator asks are not available"})
			return
		}
		next(w, r)
	}
}

type createAskRequest struct {
	Kind    opsask.Kind `json:"kind"`
	Title   string      `json:"title"`
	Body    string      `json:"body"`
	Options []string    `json:"options"`
	From    string      `json:"from"`
	Ref     string      `json:"ref"`
	// Expires is RFC 3339; TTLSeconds is the alternative. Neither: 24h.
	Expires       time.Time `json:"expires"`
	TTLSeconds    int       `json:"ttl_seconds"`
	CallbackURL   string    `json:"callback_url"`
	CallbackToken string    `json:"callback_token"`
}

func (s *Server) handleCreateAsk(w http.ResponseWriter, r *http.Request) {
	var req createAskRequest
	if !decodeAsk(w, r, &req) {
		return
	}
	if req.TTLSeconds < 0 || (req.TTLSeconds > 0 && !req.Expires.IsZero()) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "give expires or a positive ttl_seconds, not both"})
		return
	}
	if req.TTLSeconds > 0 {
		req.Expires = time.Now().Add(time.Duration(req.TTLSeconds) * time.Second)
	}
	a, err := s.asks.Create(r.Context(), opsask.Ask{
		Kind: req.Kind, Title: req.Title, Body: req.Body, Options: req.Options, From: req.From, Ref: req.Ref,
		Expires: req.Expires, CallbackURL: req.CallbackURL, CallbackToken: req.CallbackToken,
	})
	if err != nil {
		writeAskError(w, err, a)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) handleListAsks(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	switch state {
	case "", opsask.StatePending, opsask.StateDecided, opsask.StateExpired:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "state is pending, decided or expired"})
		return
	}
	asks, err := s.asks.List(state)
	if err != nil {
		writeAskError(w, err, opsask.Ask{})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"asks": asks})
}

func (s *Server) handleGetAsk(w http.ResponseWriter, r *http.Request) {
	wait, err := parseWait(r.URL.Query().Get("wait"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "wait is a duration (60s) or a number of seconds"})
		return
	}
	a, err := s.asks.Wait(r.Context(), r.PathValue("id"), wait)
	if err != nil {
		writeAskError(w, err, a)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

type decideAskRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func (s *Server) handleDecideAsk(w http.ResponseWriter, r *http.Request) {
	var req decideAskRequest
	if !decodeAsk(w, r, &req) {
		return
	}
	via := "api"
	if r.Header.Get("X-Karmax-Client") == "fleet" {
		via = "fleet"
	}
	// askAuth admits only the operator's full token, so its holder decided.
	a, err := s.asks.Decide(r.PathValue("id"), req.Decision, req.Reason, "operator", via)
	if err != nil {
		writeAskError(w, err, a)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func decodeAsk(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
		return false
	}
	return true
}

func parseWait(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, errors.New("bad wait")
	}
	return d, nil
}

func writeAskError(w http.ResponseWriter, err error, a opsask.Ask) {
	switch {
	case errors.Is(err, opsask.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, opsask.ErrInvalid), errors.Is(err, opsask.ErrBadOption):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, opsask.ErrAlreadyClosed):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "ask": a})
	case errors.Is(err, context.Canceled):
		writeJSON(w, http.StatusRequestTimeout, map[string]any{"error": "request ended"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "ask store error"})
	}
}
