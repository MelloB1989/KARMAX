package daemon

import (
	"context"
	"time"
)

// projState is the projects core and threads part's state; that track fills it in.
type projState struct{}

// tickPlans is the projects core and threads part's work each tick; a stub until that track lands.
func (f *Fleet) tickPlans(ctx context.Context, now time.Time) {}
