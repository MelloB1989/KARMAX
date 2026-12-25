package selfcare

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
)

// The daemon's side of packaging/ship/karmax-ship.

// ShipApproval is the kind of the proposal that asks for a ship. Its action
// names the whole revision.
const ShipApproval = "karmax-ship"

// operators are who the record names for a decision of the operator: nobody,
// from the app or with the full API token, or the operator's own chat. Anyone
// else's is none, the operating policy's (api.ByPolicy) included.
var operators = []string{"", "operator (whatsapp)"}

// approvalLasts is how long a yes to a revision counts.
const approvalLasts = 7 * 24 * time.Hour

// ShipApproved is when the operator approved shipping a revision. ok is false
// when they did not, or too long ago.
func ShipApproved(st *store.Store, revision string, now time.Time) (at time.Time, ok bool, err error) {
	if len(revision) != 40 || strings.Trim(revision, "0123456789abcdef") != "" {
		return at, false, nil
	}
	decided, err := st.ApprovedProposals(ShipApproval, now.Add(-approvalLasts))
	if err != nil {
		return at, false, err
	}
	for _, p := range decided {
		if slices.Contains(operators, p.DecidedBy) && p.DecidedAt != nil && strings.Contains(p.ProposedAction, revision) && p.DecidedAt.After(at) {
			at, ok = *p.DecidedAt, true
		}
	}
	return at, ok, nil
}

// ShipsAllowed reports whether KARMAX_SELFSHIP is on.
func ShipsAllowed() bool { return switches.On("KARMAX_SELFSHIP") }

// longestPause is the most a ship may hold the daemon's events back, whatever
// its file says.
const longestPause = time.Hour

// ShipPauses reports whether a ship asked, in the self-care directory, that no
// new turn begin. The file says until when, so a ship that died does not leave
// KARMAX deaf.
func ShipPauses(dir string, now time.Time) bool {
	b, err := os.ReadFile(filepath.Join(dir, "ship-paused"))
	if err != nil {
		return false
	}
	until, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return err == nil && now.Unix() < until && until <= now.Add(longestPause).Unix()
}
