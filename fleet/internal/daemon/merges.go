package daemon

import (
	"context"
	"time"
)

// mergeState is the merge pipeline part's state; that track fills it in.
type mergeState struct{}

// tickMerges is the merge pipeline part's work each tick; a stub until that track lands.
func (f *Fleet) tickMerges(ctx context.Context, now time.Time) {}
