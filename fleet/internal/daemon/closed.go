package daemon

import (
	"fmt"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ErrProjectClosed is a write to a project fleetd has closed.
var ErrProjectClosed = fmt.Errorf("%w: project closed", ErrConflict)

// ProjectWritable refuses a closed project; an unknown or open one is nil, so the operation itself answers.
func (f *Fleet) ProjectWritable(id string) error {
	if p, err := f.db.Project(id); err == nil && p != nil && p.State == ledger.ProjectClosed {
		return fmt.Errorf("%w: %s; fleetctl project reopen %s brings it back", ErrProjectClosed, id, id)
	}
	return nil
}
