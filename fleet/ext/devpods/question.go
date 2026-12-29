package devpods

import (
	"context"
	"net/http"
)

// EventQuestion: Question, when the chat asks one, at the start of a stream
// while it is open, and when it is over.
const EventQuestion = "question"

// Question is one dialog of the chat's, of one question or several.
type Question struct {
	ID        string `json:"id"`
	Questions []struct {
		Header  string `json:"header,omitempty"`
		Text    string `json:"text"`
		Multi   bool   `json:"multi,omitempty"`
		Options []struct {
			Label string `json:"label"`
			About string `json:"about,omitempty"`
		} `json:"options"`
	} `json:"questions,omitempty"`

	// Of one that is over.
	Answered bool `json:"answered,omitempty"`
	Closed   bool `json:"closed,omitempty"`
	By       *struct {
		Name string `json:"name"`
	} `json:"by,omitempty"`
	Answer string `json:"answer,omitempty"`
}

// Choice answers one question of a dialog: labels of its options, or the person's own words.
type Choice struct {
	Choices []string `json:"choices,omitempty"`
	Text    string   `json:"text,omitempty"`
}

// Reply answers a dialog, with one Choice for each of its questions. The first
// answer counts: a StatusError with 409 says who was before.
func (h *Chat) Reply(ctx context.Context, question string, answers []Choice) error {
	tries := 0
	err := until(ctx, func() error {
		tries++
		return h.c.call(ctx, "POST", h.path("/answer"), map[string]any{"question": question, "answers": answers}, nil)
	})
	if tries > 1 && is(err, http.StatusConflict) {
		return nil // the first try may have been the answer; the stream says whose it was
	}
	return err
}
