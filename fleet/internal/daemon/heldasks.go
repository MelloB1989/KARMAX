package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// askAgain is after how long an approval that got neither to a chat nor out as a notice is tried again.
const askAgain = 5 * time.Minute

// chatAsks is KARMAX's asks API for what may go to the operator's chats: nil without one, and when requests.chat_to
// leaves out the login these chats belong to. An approval then goes out as a notice, as without karmax.asks.
func (f *Fleet) chatAsks() Asks {
	asks := f.operatorAsks()
	if asks == nil || !f.cfg.Requests.InChat(f.cfg.Karmax.Asks.Login, "") {
		return nil
	}
	return asks
}

// askDue is when a project approval goes to the operator's chats, by requests.chat_group as what is asked of all
// operators does; false for never. Its own inbox item is there at once.
func (f *Fleet) askDue(now time.Time) (time.Time, bool) {
	clock := f.cfg.Requests.Filled()
	switch {
	case clock.ChatGroup == config.ChatGroupNever:
		return now, false
	case clock.ChatGroup == config.ChatGroupNow || f.oneOperator():
		return now, true
	}
	return clock.After(now, clock.NextAfter, false), true
}

// oneOperator says that no more than one login is an operator: what is asked of the operators waits for them alone.
func (f *Fleet) oneOperator() bool {
	l, err := f.db.Devices()
	if err != nil {
		f.Log("operators: %v", err)
		return false
	}
	logins := map[string]bool{}
	for _, d := range l {
		if d.Role == fleetapi.RoleAdmin {
			logins[strings.ToLower(d.Login)] = true
		}
	}
	return len(logins) <= 1
}

// putOrNotify asks for an approval in the operator's chats, else tells them by a notice.
func (f *Fleet) putOrNotify(ctx context.Context, asks Asks, a *ledger.Approval, title, body string) error {
	if asks != nil {
		err := f.putAsk(ctx, asks, a, title, body)
		if err == nil {
			return nil
		}
		f.Log("approval %d: karmax ask: %v", a.ID, err)
	}
	if f.notify == nil {
		return nil
	}
	how := fmt.Sprintf("Decide in the KARMAX chat: approve or deny approval %d there. "+
		"Or, on the fleet host with the operator's token: fleetctl approve %d (while leads run as fleetd's user, it then sends a code here "+
		"for echo <code> | fleetctl approve %d --code -) — or fleetctl deny %d --reason \"<why>\".", a.ID, a.ID, a.ID, a.ID)
	return f.notify.Notify(ctx, fmt.Sprintf("Approval %d (%s): %s\n%s\n%s", a.ID, a.Kind, title, body, how))
}

// sendHeldAsks puts the approvals that nobody decided in time to the operator's chats.
func (f *Fleet) sendHeldAsks(ctx context.Context, now time.Time) {
	due, err := f.db.DueAsks(now)
	if err != nil {
		f.Log("held approvals: %v", err)
		return
	}
	for _, h := range due {
		a, err := f.approval(h.Approval)
		if err != nil {
			f.Log("approval %d: %v", h.Approval, err)
			continue
		}
		if a.State == ledger.Pending && a.Expires.After(now) {
			if err := f.putOrNotify(ctx, f.chatAsks(), &a, h.Title, h.Body); err != nil {
				f.Log("approval %d: not told: %v", a.ID, err)
				h.Due = now.Add(askAgain)
				if err := f.db.HoldAsk(h); err != nil {
					f.Log("approval %d: %v", a.ID, err)
				}
				return // the others would wait for the same
			}
		}
		if err := f.db.DropAsk(h.Approval); err != nil {
			f.Log("approval %d: %v", h.Approval, err)
		}
		// Decided while it went out: the decision found no ask to close.
		if cur, err := f.approval(a.ID); err == nil && a.State == ledger.Pending && cur.State != ledger.Pending && cur.AskID != "" {
			f.closeAsk(cur)
		}
	}
}
