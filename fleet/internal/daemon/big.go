package daemon

import (
	"context"
	"time"
)

// tickProjects runs each big-project part once a tick; each part owns its file and its state type.
func (f *Fleet) tickProjects(ctx context.Context, now time.Time) {
	if !f.cfg.Projects.On() {
		return
	}
	f.tickPlans(ctx, now)     // projects.go: plan import, dependency release, parking, loops
	f.tickJobs(ctx, now)      // jobs.go: scheduler wiring
	f.tickSnapshots(ctx, now) // snapshots.go
	f.tickMerges(ctx, now)    // merges.go
}
