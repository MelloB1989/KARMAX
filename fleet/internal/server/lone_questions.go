package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
)

// LoneQuestions is where the agents' questions come from that no session is left for, in a fleet without an
// orchestrator, and where people's answers to them go (daemon.Fleet).
type LoneQuestions interface {
	QuestionsForPeople(ctx context.Context, now time.Time) (ask []ledger.Question, open map[int64]bool, err error)
	AnswerFor(ctx context.Context, question int64, by, text string, now time.Time) error
}

// questionKeys begins the key of a request that stands for an agent's question: "q:<its id>".
const questionKeys = "q:"

// questionOf is the question that a request's key names.
func questionOf(key string) (int64, bool) {
	s, ok := strings.CutPrefix(key, questionKeys)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil
}

// loneQuestions makes each question that no session is left for one request to the operators, in the app alone, and
// withdraws those that were answered elsewhere or whose task is closed.
func (q *Requests) loneQuestions(ctx context.Context) error {
	if q.Questions == nil {
		return nil
	}
	now := q.now()
	ask, open, err := q.Questions.QuestionsForPeople(ctx, now)
	if err != nil {
		return err
	}
	filed, err := q.db().OpenRequestsKeyed(questionKeys)
	if err != nil {
		return err
	}
	for _, r := range filed {
		if id, ok := questionOf(r.Key); ok && !open[id] {
			_, e := q.db().CloseRequest(r.ID, ledger.RequestWithdrawn, ledger.RequestAnswer{}, false, now)
			err = errors.Join(err, e)
		}
	}
	var all map[string]known
	for _, a := range ask {
		key := fmt.Sprint(questionKeys, a.ID)
		if _, e := q.db().RequestByKey(key); e == nil {
			continue
		} else if !errors.Is(e, ledger.ErrNoRequest) {
			err = errors.Join(err, e)
			continue
		}
		if all == nil {
			var e error
			if all, e = q.N.people(); e != nil {
				return errors.Join(err, e)
			}
		}
		people := operators(all)
		if len(people) == 0 {
			return errors.Join(err, errors.New("the fleet knows no operator to ask an agent's question"))
		}
		text := notify.Text(a.Text)
		r, e := q.ready(fleetapi.RequestAdd{Kind: fleetapi.RequestQuestion, Title: cut(a.Agent+" asks: "+notify.Line(text), 100),
			Body: cut(fmt.Sprintf("Task %s, given by %s, who is not there to answer. Your answer goes to %s.\n\n%s", a.Task, cmp.Or(a.Assigner, ledger.Operator), a.Agent, text), 2000)}, a.Agent, key, now)
		if e == nil {
			r.Role, r.Quiet = operatorRole, true
			_, _, e = q.file(r, 0, people, all, now)
		}
		if e != nil {
			err = errors.Join(err, fmt.Errorf("question %d of %s: %w", a.ID, a.Agent, e))
		}
	}
	return err
}

// answerQuestion brings an agent the answer to the request r about its question. One that ended without an answer, or
// did not reach everybody, tells the agent nothing: it goes on without.
func (q *Requests) answerQuestion(ctx context.Context, question int64, r ledger.Request, now time.Time) error {
	if q.Questions == nil || r.Tell != ledger.TellEnd || r.State != ledger.RequestAnswered {
		return nil
	}
	return q.Questions.AnswerFor(ctx, question, r.Answer.By, cmp.Or(r.Answer.Words, r.Answer.Choice), now)
}
