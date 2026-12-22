package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// KarmaxAsk is a question to the operator on every chat channel, as KARMAX's asks API takes it.
type KarmaxAsk struct {
	Kind          string   `json:"kind"`
	Title         string   `json:"title"`
	Body          string   `json:"body,omitempty"`
	Options       []string `json:"options,omitempty"`
	From          string   `json:"from,omitempty"`
	Ref           string   `json:"ref,omitempty"`
	TTLSeconds    int      `json:"ttl_seconds,omitempty"`
	CallbackURL   string   `json:"callback_url,omitempty"`
	CallbackToken string   `json:"callback_token,omitempty"`
}

// KarmaxAskState is an ask as KARMAX answers it, and as its callback posts it.
type KarmaxAskState struct {
	ID         string `json:"id"`
	Code       string `json:"code,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Ref        string `json:"ref,omitempty"`
	State      string `json:"state"` // pending decided expired
	Decision   string `json:"decision,omitempty"`
	Reason     string `json:"reason,omitempty"`
	DecidedBy  string `json:"decided_by,omitempty"`
	DecidedVia string `json:"decided_via,omitempty"`
}

// ErrAskDecided is an ask that was decided or expired already.
var ErrAskDecided = errors.New("ask already decided")

// KarmaxAsks is KARMAX's asks API, called with the operator's token.
type KarmaxAsks struct {
	URL    string
	Token  string
	Client *http.Client
}

// Create files an ask and returns it as KARMAX recorded it.
func (k KarmaxAsks) Create(ctx context.Context, a KarmaxAsk) (KarmaxAskState, error) {
	var out KarmaxAskState
	return out, k.do(ctx, "/api/asks", a, &out)
}

// Decide answers an ask from fleetd's side, so its chats say it was decided; KARMAX answers 409 once decided.
func (k KarmaxAsks) Decide(ctx context.Context, id, decision, reason string) error {
	return k.do(ctx, "/api/asks/"+url.PathEscape(id)+"/decide", map[string]string{"decision": decision, "reason": reason}, nil)
}

func (k KarmaxAsks) do(ctx context.Context, path string, in, out any) error {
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
	if k.Token != "" {
		req.Header.Set("Authorization", "Bearer "+k.Token)
	}
	c := k.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("karmax %s: %w", path, ErrAskDecided)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("karmax %s: %s: %s", path, resp.Status, strings.TrimSpace(string(body)))
	}
	if out != nil {
		return json.Unmarshal(body, out)
	}
	return nil
}
