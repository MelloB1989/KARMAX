package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MemoryAsker is the person memory is read for: the login they were proven to
// have, what is said to be their email, and how far they may read.
type MemoryAsker struct {
	Login string `json:"login"`
	Email string `json:"email,omitempty"`
	Reach string `json:"reach"`
	// WithoutOwn leaves out what is theirs alone.
	WithoutOwn bool `json:"without_own,omitempty"`
	// Boundary is the company whose section reach shared is.
	Boundary string `json:"boundary,omitempty"`
}

// PersonNote is one memory that a person may be told.
type PersonNote struct {
	Content string    `json:"content"`
	Score   float64   `json:"score"`
	At      time.Time `json:"at"`
}

// PersonNotes are the memories for one person. Why says why their own were not read.
type PersonNotes struct {
	Applied  bool         `json:"asker_applied"`
	Notes    []PersonNote `json:"memories"`
	Why      string       `json:"why"`
	Degraded bool         `json:"degraded"`
}

var (
	// ErrNoAsker: nobody is sure who asks, so nothing is asked.
	ErrNoAsker = errors.New("it is not sure who asks, so memory is not read")
	// ErrOldKarmax: this KARMAX does not know who asks, so what it says is not used.
	ErrOldKarmax = errors.New("this KARMAX cannot read memory for one person; it needs an update")
)

// notReached is why KARMAX gave no answer. A session is told Error; the rest
// has addresses in it, and is for the log (Detail).
type notReached struct{ err error }

func (notReached) Error() string   { return "KARMAX cannot be reached now" }
func (e notReached) Unwrap() error { return e.err }

// Detail is err for the log.
func Detail(err error) string {
	var e notReached
	if errors.As(err, &e) {
		return e.Error() + ": " + e.err.Error()
	}
	return err.Error()
}

// RecallFor reads KARMAX's memory for one person. It never asks without one,
// and an answer that does not say it was cut for them is thrown away.
func (k Karmax) RecallFor(ctx context.Context, query string, limit int, who MemoryAsker) (PersonNotes, error) {
	if strings.TrimSpace(who.Login) == "" || who.Reach == "" {
		return PersonNotes{}, ErrNoAsker
	}
	body, err := json.Marshal(map[string]any{"query": query, "limit": limit, "asker": who})
	if err != nil {
		return PersonNotes{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(k.APIURL, "/")+"/api/memory/recall-for", strings.NewReader(string(body)))
	if err != nil {
		return PersonNotes{}, notReached{err}
	}
	req.Header.Set("Content-Type", "application/json")
	if k.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+k.APIToken)
	}
	c := k.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return PersonNotes{}, notReached{err}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return PersonNotes{}, ErrOldKarmax
	default: // its words may quote the query
		return PersonNotes{}, fmt.Errorf("KARMAX did not read memory: %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return PersonNotes{}, notReached{err}
	}
	var out PersonNotes
	if json.Unmarshal(b, &out) != nil || !out.Applied {
		return PersonNotes{}, ErrOldKarmax
	}
	return out, nil
}

// KeepFor files what a person said to keep in their own memory.
func (k Karmax) KeepFor(ctx context.Context, who MemoryAsker, text, session string) error {
	if strings.TrimSpace(who.Login) == "" {
		return ErrNoAsker
	}
	var out struct {
		Kept bool `json:"kept"`
	}
	in := map[string]any{"text": text, "session": session, "asker": map[string]string{"login": who.Login, "email": who.Email}}
	if err := k.api(ctx, http.MethodPost, "/api/memory/keep-for", in, &out, 30*time.Second); err != nil {
		return notReached{err}
	}
	if !out.Kept {
		return ErrOldKarmax
	}
	return nil
}
