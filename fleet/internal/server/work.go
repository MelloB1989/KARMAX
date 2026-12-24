package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// WorkOps is fleetd's side of KARMAX's record of live work: *daemon.Fleet is one.
type WorkOps interface {
	WorkNote(ctx context.Context, agent, task, id, text string, now time.Time) error
	PackCount(since time.Time) (ledger.PackCount, error)
}

func workRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	// An agent notes only on its own current task's item.
	route("POST /v1/work/note", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := operatorWork(r, ops); err != nil {
			return nil, err
		}
		var in struct{ Task, ID, Text string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		agent := ""
		if scopeOf(r) == relay {
			agent, _ = verifiedAgent(r)
		} else if in.Task == "" {
			return nil, badRequest{fmt.Errorf("a note needs the task whose work item it goes on")}
		}
		o, err := opsAs[WorkOps](ops)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, o.WorkNote(r.Context(), agent, in.Task, in.ID, in.Text, time.Now())
	}, full, relay)
	route("GET /v1/memory/packs", func(w http.ResponseWriter, r *http.Request) (any, error) {
		since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		if err != nil {
			return nil, badRequest{fmt.Errorf("since: want a time like 2026-01-02T15:04:05Z")}
		}
		o, err := opsAs[WorkOps](ops)
		if err != nil {
			return nil, err
		}
		return o.PackCount(since)
	}, fullOnly...)
}
