// Package gmeet is the Google Meet voice integration.
//
// A meeting is held by two processes outside KARMAX (a meet helper; none ships with KARMAX): a
// browser extension in the assistant's own signed-in profile, which joins the meeting, reads Meet's live
// captions and gives the assistant a camera and a microphone, and a local server, which turns
// what it hears into the conversation standard over the brain's websocket and speaks the brain's
// replies (ElevenLabs speech, lip-synced by Simli when the avatar is on).
//
// KARMAX's part is what any integration's is: the conversation, which arrives on /voice with
// provider "gmeet" on its start, and one request, to ask the server to join a meeting:
//
//	POST <api_url>/meet/join   {"url", "brief"}
//
// A meeting is a line many people share, none of whom the integration can vouch for, so its start
// is always unverified and nobody in it is ever the operator.
package gmeet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/voice"
)

// Kind is the kind a config names to get Google Meet.
const Kind = "gmeet"

// DefaultAPI is where the meet server is expected unless settings.api_url says otherwise.
const DefaultAPI = "http://127.0.0.1:8791"

// DefaultMaxCall bounds one meeting's conversation.
const DefaultMaxCall = 3 * time.Hour

func init() {
	voice.RegisterKind(Kind, func(s voice.Setup) (voice.Provider, error) {
		api := strings.TrimRight(strings.TrimSpace(s.Settings["api_url"]), "/")
		if api == "" {
			api = DefaultAPI
		}
		u, err := url.Parse(api)
		if err != nil || u.Scheme != "http" || !loopback(u.Hostname()) {
			return nil, fmt.Errorf("gmeet: api_url must be an http address on this machine, not %q", api)
		}
		max := DefaultMaxCall
		if m, err := strconv.Atoi(strings.TrimSpace(s.Settings["max_call_minutes"])); err == nil && m > 0 {
			max = time.Duration(m) * time.Minute
		}
		// The server names the integration "gmeet" on start, and the configured name too.
		voice.SetMaxCall(Kind, max)
		voice.SetMaxCall(s.Name, max)
		return &Provider{name: s.Name, api: api, client: &http.Client{Timeout: 15 * time.Second}}, nil
	})
}

// Provider asks the local meet server to join meetings.
type Provider struct {
	name   string
	api    string
	client *http.Client
}

func (p *Provider) Name() string { return p.name }

// API is the meet server's address.
func (p *Provider) API() string { return p.api }

var codeRE = regexp.MustCompile(`^[a-z]{3}-[a-z]{4}-[a-z]{3}$`)

// MeetURL is the meeting a "to" names: a meet.google.com link, or a bare meeting code. Anything
// else is refused, so a call placed through this integration never opens an arbitrary page.
func MeetURL(to string) (string, error) {
	to = strings.TrimSpace(to)
	if codeRE.MatchString(strings.ToLower(to)) {
		return "https://meet.google.com/" + strings.ToLower(to), nil
	}
	if !strings.Contains(to, "://") {
		to = "https://" + to
	}
	u, err := url.Parse(to)
	if err != nil || u.Scheme != "https" || u.Hostname() != "meet.google.com" {
		return "", fmt.Errorf("not a Google Meet link: %q", to)
	}
	code := strings.Trim(u.Path, "/")
	if !codeRE.MatchString(code) && !strings.HasPrefix(code, "lookup/") {
		return "", fmt.Errorf("not a Google Meet meeting link: %q", to)
	}
	return "https://meet.google.com/" + code, nil
}

// Place joins the meeting "to" names; the brief is what the assistant knows of it.
func (p *Provider) Place(ctx context.Context, to string, opts voice.CallOptions) error {
	link, err := MeetURL(to)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"url": link, "brief": opts.Brief})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.api+"/meet/join", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("the meet server is not running: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the meet server refused (%s): %.300s", resp.Status, raw)
	}
	return nil
}

// Chat posts text into the meeting's chat.
func (p *Provider) Chat(ctx context.Context, text string) error {
	return Chat(ctx, p.client, p.api, text)
}

// Chat posts text into the chat of the meeting the server at api is in.
func Chat(ctx context.Context, client *http.Client, api, text string) error {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(api, "/")+"/meet/chat", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("meet chat refused (%s): %.200s", resp.Status, raw)
	}
	return nil
}

func loopback(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}
