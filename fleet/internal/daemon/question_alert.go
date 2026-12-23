package daemon

import (
	"cmp"
	"context"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// questionLook is how often the desk is looked at for open questions.
const questionLook = 15 * time.Second

// questionDesk is a desk that says what its sessions wait for (*desk.Manager).
type questionDesk interface {
	List(ctx context.Context, lines int) (fleetapi.DeskList, error)
}

// WatchQuestions tells the operator of each desk session's question left open for desk.question_alert, until ctx ends.
func (f *Fleet) WatchQuestions(ctx context.Context, d questionDesk) {
	if f.notify == nil || f.cfg.Desk.AlertAfter() <= 0 {
		return
	}
	t := time.NewTicker(questionLook)
	defer t.Stop()
	for {
		f.alertQuestions(ctx, d, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (f *Fleet) alertQuestions(ctx context.Context, d questionDesk, now time.Time) {
	after := f.cfg.Desk.AlertAfter()
	if f.notify == nil || after <= 0 {
		return
	}
	l, err := d.List(ctx, 0)
	if err != nil {
		if ctx.Err() == nil {
			f.Log("questions: the desk: %v", err)
		}
		return
	}
	for _, s := range l.Sessions {
		if s.AskedAt.IsZero() || now.Sub(s.AskedAt) < after {
			continue
		}
		fresh, err := f.db.ClaimQuestion(s.Name, s.AskedAt)
		if err != nil {
			f.Log("ledger: question of %s: %v", s.Name, err)
			continue
		}
		if !fresh {
			continue
		}
		text := fmt.Sprintf("%s has waited %s for your answer — fleetctl ssh desk:%s", cmp.Or(s.Label, s.Name), Dur(now.Sub(s.AskedAt)), s.Name)
		if err := f.notify.Notify(ctx, text); err != nil {
			f.Log("question of %s: %v", s.Name, err)
			if err := f.db.UnclaimQuestion(s.Name, s.AskedAt); err != nil {
				f.Log("ledger: question of %s: %v", s.Name, err)
			}
		}
	}
}
