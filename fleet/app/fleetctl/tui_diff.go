package fleetctl

import (
	"context"
	"net/url"
	"strconv"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The diff view's calls (fleetapi.DiffClient), over fleetd's diff routes.

var _ fleetapi.DiffClient = (*apiClient)(nil)

func (a *apiClient) Diff(ctx context.Context, q fleetapi.DiffQuery) (*fleetapi.Diff, error) {
	var out fleetapi.Diff
	if err := a.do(ctx, "GET", diffPath(q), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *apiClient) Timeline(ctx context.Context, task string) (*fleetapi.Timeline, error) {
	var out fleetapi.Timeline
	if err := a.do(ctx, "GET", fleetapi.PathTimeline+"?task="+url.QueryEscape(task), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// diffPath is GET /v1/diff with q's parameters.
func diffPath(q fleetapi.DiffQuery) string {
	v := url.Values{"task": {q.Task}}
	if q.Snapshot != 0 {
		v.Set("snapshot", strconv.Itoa(q.Snapshot))
	}
	if q.Commit != "" {
		v.Set("commit", q.Commit)
	}
	if q.Path != "" {
		v.Set("path", q.Path)
	}
	if q.Stat {
		v.Set("stat", "1")
	}
	return fleetapi.PathDiff + "?" + v.Encode()
}
