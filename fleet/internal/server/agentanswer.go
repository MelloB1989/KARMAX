package server

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// openQuestion is what a chat with an agent asks now, nil for nothing.
func openQuestion(x agentchat.Chat) *fleetapi.ChatQuestion {
	if x.Asking == nil || !x.Ended.IsZero() {
		return nil
	}
	return &x.Asking.ChatQuestion
}

// answer is POST …/answer of a chat with an agent.
func (a agentChats) answer(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, x agentchat.Chat) (any, error) {
	leave, err := agentWrites.enter(callerOf(r).Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	var in fleetapi.ChatAnswer
	if err := chatBody(w, r, &in); err != nil {
		return nil, err
	}
	parts := in.Parts()
	if in.Question == "" || len(parts) == 0 {
		return nil, badRequest{errors.New("question, and a choice, a text or answers, are required")}
	}
	for _, p := range parts {
		if len(p.Text) > fleetapi.ChatAnswerText {
			return nil, badRequest{fmt.Errorf("text of %d bytes, the most is %d", len(p.Text), fleetapi.ChatAnswerText)}
		}
	}
	c, err := a.now(r) // the body took its time
	if err != nil {
		return nil, err
	}
	if err := m.Answer(x.ID, in.Question, parts, writer(r, c), time.Now(), func() error {
		c, err := a.now(r)
		if err == nil && !a.may(c, m, x) {
			err = noChat(x.ID)
		}
		if err == nil {
			err = a.maySteer(c, m, x)
		}
		return err
	}); err != nil {
		return nil, err
	}
	chatLog("chat: %q answered question %q of %s", c.Login, in.Question, x.ID)
	return map[string]bool{"ok": true}, nil
}
