package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// PersonMessage is one message to one person's own chat (KARMAX's POST /api/people/send). The same Key is never sent twice.
type PersonMessage struct {
	Email         string         `json:"email"`
	Text          string         `json:"text"`
	Link          string         `json:"link,omitempty"`
	Choices       []PersonChoice `json:"choices,omitempty"`
	Reply         bool           `json:"reply,omitempty"`    // an answer in their own words is wanted
	Harmless      bool           `json:"harmless,omitempty"` // a plain "yes" is an answer, without the message's code
	Key           string         `json:"key"`
	Request       string         `json:"request,omitempty"`
	CallbackURL   string         `json:"callback_url,omitempty"`
	CallbackToken string         `json:"callback_token,omitempty"`
}

// PersonChoice is one answer it offers.
type PersonChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	NeedsReason bool   `json:"needs_reason,omitempty"`
	Danger      bool   `json:"danger,omitempty"`
}

// ErrNoChat is a message that this person's chat never takes; any other error may pass.
var ErrNoChat = errors.New("it cannot go to their chat")

// ErrQueued is a message that KARMAX has and Google does not yet: the same Send again says how it went, and sends it once.
var ErrQueued = errors.New("it waits in KARMAX for their chat")

// KarmaxPeople is KARMAX's messages to people, called with the operator's token.
type KarmaxPeople struct {
	URL, Token string
	Client     *http.Client
}

// Send hands a message over; KARMAX tries again by itself what Google does not take now.
func (k KarmaxPeople) Send(ctx context.Context, m PersonMessage) error {
	return k.post(ctx, "/api/people/send", m)
}

// Close says in the chats that a message is done; a key that was never sent is no error.
func (k KarmaxPeople) Close(ctx context.Context, key, text string) error {
	return k.post(ctx, "/api/people/close", map[string]string{"key": key, "text": text})
}

func (k KarmaxPeople) post(ctx context.Context, path string, in any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(k.URL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Karmax-Client", "fleet")
	req.Header.Set("Authorization", "Bearer "+k.Token)
	c := k.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted {
		return ErrQueued
	}
	if resp.StatusCode < 300 {
		return nil
	}
	var said struct{ Error string }
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	_ = json.Unmarshal(body, &said)
	err = fmt.Errorf("karmax %s: %s %s", path, resp.Status, said.Error)
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusConflict, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %w", ErrNoChat, err)
	}
	return err
}
