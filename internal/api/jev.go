package api

import (
	"net/http"
	"strconv"

	"github.com/MelloB1989/karmax/internal/jevgate"
)

// SetJev wires what the paid calls to the decision model came to.
func (s *Server) SetJev(status func(days int) (jevgate.Status, error)) { s.jev = status }

// handleJev: GET /api/jev?days=7, the limits, an outage, and the spend by day
// and use, newest first.
func (s *Server) handleJev(w http.ResponseWriter, r *http.Request) {
	if s.jev == nil {
		http.Error(w, "the decision model is not wired", http.StatusServiceUnavailable)
		return
	}
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 || days > 90 {
		days = 7
	}
	st, err := s.jev(days)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, st)
}
