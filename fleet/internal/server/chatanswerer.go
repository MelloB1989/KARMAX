package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const (
	answerNamed = 15 * time.Second   // how long a stream looks for the name of who answered: the answer is known a moment before
	answerShort = 200                // characters of what is told of an answer
	answerKept  = 7 * 24 * time.Hour // how long it is known who did
)

// Who answered what a session asked. The first answer counts: internal/desk
// types one at a time, and only into a question that is open. These say to the
// others whose it was. All of them do nothing without a queue's ledger.

func answerKey(s fleetapi.DeskSession, question string) string { return s.Name + "\n" + question }

// answers runs give, which answers question of s for c with words, and notes
// that c did when it took. typing is to be called when c's answer is the one being typed.
func (q *ChatQueue) answers(ctx context.Context, c chatRights, s fleetapi.DeskSession, question, words string, give func(typing func()) error) error {
	if q == nil {
		return give(func() {})
	}
	key := answerKey(s, question)
	var mine chan struct{}
	defer func() {
		if mine != nil {
			q.mu.Lock()
			if q.typing[key] == mine {
				delete(q.typing, key)
			}
			q.mu.Unlock()
			close(mine)
		}
	}()
	err := give(func() {
		if mine != nil {
			return
		}
		mine = make(chan struct{})
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.typing == nil {
			q.typing = map[string]chan struct{}{}
		}
		q.typing[key] = mine
	})
	switch {
	case err == nil:
		if err := q.DB.Answered(s.Name, deskAt(s).Of, question, c.who, words, time.Now()); err != nil { // it is answered all the same
			q.logf("who answered in %s: %v", s.Name, err)
		}
		q.moved()
	case errors.Is(err, desk.ErrNotAsked) && c.may(custom.ChatView, s) == nil:
		q.answerNoted(ctx, key)
		if by, _ := q.answerer(s, question); by != nil {
			return fmt.Errorf("%w: %s answered it", err, by.Name)
		}
	}
	return err
}

// answerNoted waits for the answer that was typed just before, until it is noted whose it is.
func (q *ChatQueue) answerNoted(ctx context.Context, key string) {
	q.mu.Lock()
	typing := q.typing[key]
	q.mu.Unlock()
	if typing == nil {
		return
	}
	select {
	case <-typing:
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
}

// answerWords are the words of an answer, short, on one line: the choices and
// own words of each question, "; " between two questions.
func answerWords(all []fleetapi.ChatAnswerPart) string {
	var out []string
	for _, a := range all {
		parts := slices.Clone(a.Choices)
		if a.Text != "" {
			parts = append(parts, a.Text)
		}
		out = append(out, strings.Join(parts, ", "))
	}
	r := []rune(strings.Join(strings.Fields(desk.Plain(strings.Join(out, "; "))), " "))
	if len(r) > answerShort {
		r = append(r[:answerShort], '…')
	}
	return string(r)
}

// answerer is who answered question of s and with what words, nil when that is not known: at its terminal nobody has a name.
func (q *ChatQueue) answerer(s fleetapi.DeskSession, question string) (*fleetapi.ChatBy, string) {
	if q == nil {
		return nil, ""
	}
	p, words, err := q.DB.AnsweredBy(s.Name, deskAt(s).Of, question)
	if err != nil {
		q.logf("who answered in %s: %v", s.Name, err)
		return nil, ""
	}
	return chatBy(p), words
}

// streamNames tells a stream's client who answered, when that was not known yet as the question's end was told.
type streamNames struct {
	id    string
	until time.Time
}

func (n *streamNames) over(q *ChatQueue, s fleetapi.DeskSession, o *fleetapi.ChatQuestionOver) {
	*n = streamNames{}
	if !o.Answered || q == nil {
		return
	}
	if o.By, o.Answer = q.answerer(s, o.ID); o.By == nil {
		*n = streamNames{o.ID, time.Now().Add(answerNamed)}
	}
}

func (n *streamNames) tell(e *events, q *ChatQueue, s fleetapi.DeskSession) error {
	if n.id == "" {
		return nil
	}
	by, words := q.answerer(s, n.id)
	if by == nil {
		if time.Now().After(n.until) {
			*n = streamNames{}
		}
		return nil
	}
	id := n.id
	*n = streamNames{}
	return e.send(fleetapi.EventQuestion, "", fleetapi.ChatQuestionOver{ID: id, Answered: true, By: by, Answer: words})
}
