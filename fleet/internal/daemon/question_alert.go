package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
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
	type claim struct {
		s   fleetapi.DeskSession
		try int
	}
	var due []claim
	var texts []string
	for _, s := range l.Sessions {
		if s.AskedAt.IsZero() || now.Sub(s.AskedAt) < after {
			continue
		}
		try, err := f.db.ClaimQuestion(s.Name, s.AskedAt, now)
		if err != nil {
			f.Log("ledger: question of %s: %v", s.Name, err)
			continue
		}
		if try > 0 {
			due = append(due, claim{s, try})
			texts = append(texts, fmt.Sprintf("%s has waited %s for your answer — fleetctl ssh desk:%s", cmp.Or(s.Label, s.Name), Dur(now.Sub(s.AskedAt)), s.Name))
		}
	}
	if len(due) == 0 {
		return
	}
	err = f.notify.Notify(ctx, strings.Join(texts, "\n"))
	if err == nil {
		return
	}
	for _, c := range due {
		if mayHaveArrived(err) || c.try > len(questionRetries) {
			f.Log("question of %s: %v; not sent again", c.s.Name, err)
			continue
		}
		wait := questionRetries[c.try-1]
		f.Log("question of %s: %v; again in %s", c.s.Name, err, Dur(wait))
		if err := f.db.RetryQuestion(c.s.Name, c.s.AskedAt, now.Add(wait)); err != nil {
			f.Log("ledger: question of %s: %v", c.s.Name, err)
		}
	}
}

// questionRetries is how long after each failed push of a question the next one goes out; then no more.
var questionRetries = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// mayHaveArrived says a push failed only in that its answer never came.
func mayHaveArrived(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return false
	}
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &ne) && ne.Timeout()
}
