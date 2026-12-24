package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// DiffOps is a task's diff and its timeline (snapshots and diffs).
type DiffOps interface {
	Diff(ctx context.Context, q fleetapi.DiffQuery) (*fleetapi.TaskDiff, error)
	Timeline(ctx context.Context, task string) (*fleetapi.Timeline, error)
}

var _ DiffOps = (*daemon.Fleet)(nil)

// diffRoutes registers GET /v1/diff and GET /v1/diff/timeline, for the full and console scopes; never a
// guest's, even for its own task, as a diff is the shared repo's code.
func diffRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathDiff, func(w http.ResponseWriter, r *http.Request) (any, error) {
		d, err := opsAs[DiffOps](ops)
		if err != nil {
			return nil, err
		}
		v := r.URL.Query()
		if err := maySee(r, ops, subject{Task: v.Get("task")}); err != nil {
			return nil, err
		}
		q := fleetapi.DiffQuery{Task: v.Get("task"), Commit: v.Get("commit"), Path: v.Get("path"), Stat: v.Get("stat") == "1"}
		if s := v.Get("snapshot"); s != "" {
			if q.Snapshot, err = strconv.Atoi(s); err != nil {
				return nil, fmt.Errorf("%w: snapshot %q", daemon.ErrBadInput, s)
			}
		}
		return d.Diff(r.Context(), q)
	}, readers...)
	route("GET "+fleetapi.PathTimeline, func(w http.ResponseWriter, r *http.Request) (any, error) {
		d, err := opsAs[DiffOps](ops)
		if err != nil {
			return nil, err
		}
		if err := maySee(r, ops, subject{Task: r.URL.Query().Get("task")}); err != nil {
			return nil, err
		}
		return d.Timeline(r.Context(), r.URL.Query().Get("task"))
	}, readers...)
}
