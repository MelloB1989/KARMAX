package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// chatAnswerRoute answers what a session's Claude Code asks with
// AskUserQuestion. No other dialog is ever answered: a permission or a
// folder's trust is only told of, as the status "asking".
func chatAnswerRoute(handle func(string, func(http.ResponseWriter, *http.Request, chatRights) (any, error)), d ChatDesk, memory *DeskMemory, writes *held, queue *ChatQueue) {
	handle("POST "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatAnswer, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		if _, err := chatFind(r, d, c, chatAnswer); err != nil { // before anything is read
			return nil, err
		}
		leave, err := writes.enter(c.login, "writes")
		if err != nil {
			return nil, err
		}
		defer leave()
		var in fleetapi.ChatAnswer
		if err := chatBody(w, r, &in); err != nil {
			return nil, err
		}
		in.Answers = in.Parts()
		if in.Question == "" || len(in.Answers) == 0 {
			return nil, badRequest{errors.New("question and answers are required")}
		}
		for i, a := range in.Answers {
			if len(a.Text) > fleetapi.ChatAnswerText {
				return nil, badRequest{fmt.Errorf("question %d: text of %d bytes, the most is %d", i+1, len(a.Text), fleetapi.ChatAnswerText)}
			}
		}
		// As for a message: rights are read again after the body, and right before the first key.
		if c, err = chatNow(r); err != nil {
			return nil, err
		}
		s, err := chatFind(r, d, c, chatAnswer)
		if err != nil {
			return nil, err
		}
		still := func() error {
			c, err := chatNow(r)
			if err != nil {
				return err
			}
			if err := c.may(chatAnswer, s); err != nil {
				return err
			}
			memory.answers(r.Context(), s.Name) // now it is really theirs
			return nil
		}
		err = queue.answers(r.Context(), c, s, in.Question, answerWords(in.Answers), func(typing func()) error {
			return d.Answer(r.Context(), s.Name, in.Question, c.signedAnswers(in.Answers), func() error {
				err := still()
				if err == nil {
					typing()
				}
				return err
			})
		})
		if err != nil {
			return nil, err
		}
		chatLog("chat: %q answered question %q of session %s", c.login, in.Question, s.Name)
		return map[string]bool{"ok": true}, nil
	})
}
