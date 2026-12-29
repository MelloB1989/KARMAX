package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/internal/views"
)

// The views, for the app: read only. Making one is a tool (views.save), which a
// paired phone cannot call. See docs/VIEWS.md.

const (
	maxViewWait = 25 * time.Second
	// maxViewWaits is how many requests may wait at once. One phone holds one.
	maxViewWaits = 32
)

// SetViews gives the server the views it hands to the app. Call it before the
// server starts.
func (s *Server) SetViews(v *views.Store) { s.views = v }

func (s *Server) registerViewRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/views", s.appAuth(s.withViews(s.handleViews)))
	mux.HandleFunc("GET /api/views/{id}", s.appAuth(s.withViews(s.handleView)))
	mux.HandleFunc("GET /api/views/design.css", s.appAuth(s.handleViewDesign))
}

func (s *Server) withViews(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.views == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "views are not available on this instance"})
			return
		}
		next(w, r)
	}
}

// handleViews lists the views. With ?since=<rev> of the list the caller has and
// ?wait=<seconds> it answers when the list is another one, or the time is up.
func (s *Server) handleViews(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var wait time.Duration
	if raw := q.Get("wait"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || time.Duration(n) > maxViewWait/time.Second {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "wait is a number of seconds from 0 to 25"})
			return
		}
		wait = time.Duration(n) * time.Second
	}
	if since := q.Get("since"); since != "" && wait > 0 {
		select {
		case s.viewWaits <- struct{}{}:
			ctx, cancel := context.WithTimeout(r.Context(), wait)
			go func() {
				select {
				case <-s.stopping:
					cancel()
				case <-ctx.Done():
				}
			}()
			s.views.Wait(ctx, since)
			cancel()
			<-s.viewWaits
		default:
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many requests wait for the views already"})
			return
		}
	}
	rev, all := s.views.List()
	writeJSON(w, http.StatusOK, map[string]any{"rev": rev, "design": views.DesignHash, "views": all})
}

func (s *Server) handleView(w http.ResponseWriter, r *http.Request) {
	p, err := s.views.Get(r.PathValue("id"))
	switch {
	case errors.Is(err, views.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
	default:
		writeJSON(w, http.StatusOK, p)
	}
}

func (s *Server) handleViewDesign(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(views.Design))
}

// callerName is what the server itself knows of who calls a tool: the session
// its token proves, else which token it was. Nothing in the request adds to it.
func callerName(ctx context.Context) string {
	if by := sessionOf(ctx).by; by.Session != "" {
		return "session " + by.Session
	}
	switch scopeFromContext(ctx) {
	case scopeFull:
		return "with the operator's key"
	case scopeWorker:
		return "a working session"
	}
	return "a session KARMAX started"
}
