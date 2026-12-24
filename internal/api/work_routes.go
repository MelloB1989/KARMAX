package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/internal/workroute"
)

// Checking which piece of work events were put on:
//
//	GET  /api/work/routes        ?unmarked=1 &joins=1 &words=1 &limit= &days=
//	     newest first, and how the events of the last days (7) were decided,
//	     with those that were not routed and why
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
	what := workroute.ReviewQuery{Unmarked: q.Get("unmarked") == "1", Joins: q.Get("joins") == "1", Limit: limit, Filter: s.work.filter}
	if q.Get("words") == "1" {
		what.Words = s.work.words
	}
	routes, err := workroute.Review(r.Context(), s.work.svc, s.store, what)
	if err != nil {
		workAnswer(w, nil, err)
		return
	}
	days, _ := strconv.Atoi(q.Get("days"))
	if days <= 0 || days > 90 {
		days = 7
	}
	counts, err := workroute.Counts(s.store, time.Now().AddDate(0, 0, -days))
	workAnswer(w, map[string]any{"routes": routes, "counts": counts, "days": days}, err)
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
