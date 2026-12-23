package api

import (
	"net/http"
	"strconv"

	"github.com/MelloB1989/karmax/internal/workroute"
)

// Checking which piece of work events were put on:
//
//	GET  /api/work/routes        ?unmarked=1 &joins=1 &limit=   newest first
//	POST /api/work/routes/mark   {"id","verdict"}; right or wrong
func (s *Server) registerWorkReview(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/work/routes", s.auth(s.workAuth(s.workReview)))
	mux.HandleFunc("POST /api/work/routes/mark", s.auth(s.workAuth(s.workMark)))
}

func (s *Server) workReview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	routes, err := workroute.Review(r.Context(), s.work.svc, s.store, q.Get("unmarked") == "1", q.Get("joins") == "1", limit)
	workAnswer(w, map[string]any{"routes": routes}, err)
}

func (s *Server) workMark(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
	}
	if !workBody(w, r, &in) {
		return
	}
	err := s.work.svc.MarkRoute(r.Context(), in.ID, in.Verdict)
	workAnswer(w, map[string]any{"id": in.ID, "verdict": in.Verdict}, err)
}
