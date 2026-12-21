package daemon

import (
	"context"
	"time"
)

// snapState is the snapshots and diffs part's state; that track fills it in.
type snapState struct{}

// tickSnapshots is the snapshots and diffs part's work each tick; a stub until that track lands.
func (f *Fleet) tickSnapshots(ctx context.Context, now time.Time) {}
