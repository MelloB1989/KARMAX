// Package quotaprobe reads an account's live 5-hour and 7-day windows. A
// status line has them only as of a session's last turn, so an idle agent's
// are old; the API tells them on every answer, so one token of Haiku asked
// of the account's own token (the cheapest call there is) reads them now.
package quotaprobe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Reading is an account's windows at a moment.
type Reading struct {
	FiveHour, SevenDay      float64   // used, percent
	FiveResets, SevenResets time.Time // zero when no window is open
	// NoFive and NoSeven: the answer did not say this window, so its use is
	// not known, rather than 0.
	NoFive, NoSeven bool
	// Status is the answer's, and Org the organization id it names, "" for none.
	Status int
	Org    string
}

// Prober asks the API.
type Prober struct {
	URL    string       // default https://api.anthropic.com/v1/messages
	Model  string       // default claude-haiku-4-5
	Client *http.Client // default one with a 20s timeout
}

// ErrDenied is the API itself refusing the token: HTTP 401 or 403 with its own
// JSON error of an authentication or permission type. A proxy's page is none.
var ErrDenied = errors.New("the login is refused")

// URL is where the API is asked.
const URL = "https://api.anthropic.com/v1/messages"

const body = `{"model":%q,"max_tokens":1,"system":"You are Claude Code, Anthropic's official CLI for Claude.","messages":[{"role":"user","content":"."}]}`

const haiku = "claude-haiku-4-5"

// Body is the cheapest request that shows whether a login works.
func Body() string { return fmt.Sprintf(body, haiku) }

// Verdict is what the API's answer to Body says of the login: nil, it works;
// ErrDenied, it is refused; any other error, the answer does not say.
func Verdict(status int, answer []byte) error {
	var a struct {
		Type  string
		Error struct{ Type string }
	}
	if json.Unmarshal(answer, &a) == nil {
		denied := a.Error.Type == "authentication_error" || a.Error.Type == "permission_error"
		switch {
		case status == http.StatusOK && a.Type == "message",
			status == http.StatusTooManyRequests && a.Type == "error" && a.Error.Type == "rate_limit_error":
			return nil
		case (status == http.StatusUnauthorized || status == http.StatusForbidden) && a.Type == "error" && denied:
			return fmt.Errorf("%w (HTTP %d)", ErrDenied, status)
		}
	}
	return fmt.Errorf("the answer does not say (HTTP %d)", status)
}

// Read is the account's windows, by its OAuth token. Neither the token nor
// the answer's body is ever in an error.
func (p Prober) Read(ctx context.Context, token string) (Reading, error) {
	url, model, cl := p.URL, p.Model, p.Client
	if url == "" {
		url = URL
	}
	if model == "" {
		model = haiku
	}
	if cl == nil {
		cl = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(fmt.Sprintf(body, model)))
	if err != nil {
		return Reading{}, errors.New("bad request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	resp, err := cl.Do(req)
	if err != nil {
		return Reading{}, errors.New("unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err := Verdict(resp.StatusCode, b); errors.Is(err, ErrDenied) {
			return Reading{}, err
		}
		return Reading{}, fmt.Errorf("HTTP %d, and not from the API", resp.StatusCode)
	}
	return parse(resp.Header, resp.StatusCode)
}

// parse reads the unified rate-limit headers; a 429 carries them too.
func parse(h http.Header, status int) (Reading, error) {
	r := Reading{Status: status, Org: h.Get("anthropic-organization-id")}
	var got int
	pct := func(k string) (float64, bool) {
		v, err := strconv.ParseFloat(h.Get("anthropic-ratelimit-unified-"+k+"-utilization"), 64)
		if err != nil {
			return 0, true
		}
		got++
		return v * 100, false
	}
	at := func(k string) time.Time {
		n, err := strconv.ParseInt(h.Get("anthropic-ratelimit-unified-"+k+"-reset"), 10, 64)
		if err != nil || n <= 0 {
			return time.Time{}
		}
		return time.Unix(n, 0)
	}
	r.FiveHour, r.NoFive = pct("5h")
	r.SevenDay, r.NoSeven = pct("7d")
	r.FiveResets, r.SevenResets = at("5h"), at("7d")
	if got == 0 {
		return Reading{}, fmt.Errorf("no rate limits in the answer (HTTP %d)", status)
	}
	return r, nil
}
