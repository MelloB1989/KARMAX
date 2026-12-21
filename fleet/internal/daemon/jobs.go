package daemon

import (
	"context"
	"time"
)

// schedState is the scheduler wiring part's state; that track fills it in.
type schedState struct{}

// tickJobs is the scheduler wiring part's work each tick; a stub until that track lands.
func (f *Fleet) tickJobs(ctx context.Context, now time.Time) {}
