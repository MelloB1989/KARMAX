package api

import (
	"errors"
	"net/http"

	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/store"
)

// Messages to one person in their one-to-one chat (opsask.People), for fleetd.
//
//	POST /api/people/send   opsask.PersonMessage; 200 sent or closed, 202 queued
//	                        (it goes out by itself), 422 no_chat, 409 a key used
//	                        for another address. The same key never sends twice.
//	POST /api/people/close  {"key","text"}; 200, also for a key never seen
//
// Like asks, only the operator's full token reaches these.

// SetPeople wires the service; without it the routes answer 503.
func (s *Server) SetPeople(p *opsask.People) { s.people = p }

func (s *Server) registerPeopleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/people/send", s.auth(s.peopleAuth(s.handlePeopleSend)))
	mux.HandleFunc("POST /api/people/close", s.auth(s.peopleAuth(s.handlePeopleClose)))
}

func (s *Server) peopleAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scopeFromContext(r.Context()) != scopeFull {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "messages to people need the operator's token"})
			return
		}
		if s.people == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "messages to people are off (opsask.people_account)"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handlePeopleSend(w http.ResponseWriter, r *http.Request) {
	var req opsask.PersonMessage
	if !decodeAsk(w, r, &req) {
		return
	}
	st, err := s.people.Send(r.Context(), req)
	switch {
	case errors.Is(err, opsask.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, opsask.ErrKeyTaken):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "message store error"})
	case st.State == store.PeopleAskNoChat:
		writeJSON(w, http.StatusUnprocessableEntity, st)
	case st.State == store.PeopleAskQueued:
		writeJSON(w, http.StatusAccepted, st)
	default:
		writeJSON(w, http.StatusOK, st)
	}
}

func (s *Server) handlePeopleClose(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key  string `json:"key"`
		Text string `json:"text"`
	}
	if !decodeAsk(w, r, &req) {
		return
	}
	st, err := s.people.Close(req.Key, req.Text)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "message store error"})
		return
	}
	writeJSON(w, http.StatusOK, st)
}
