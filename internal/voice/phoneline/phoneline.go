// Package phoneline is the voice integration for a telephone line.
//
// A line daemon on this machine holds the line: it registers with the
// carrier, places and answers calls, and carries their audio to a voice
// server, which holds each call's conversation with the brain over the
// standard websocket. Nothing of a call passes through this package. It is
// only how KARMAX asks the daemon to ring somebody:
//
//	POST <api_url>/calls   {"to", "peer", "peer_name", "brief", "language", "voice", "ring_for_seconds"}
//
// answered 2xx when the call is ringing, or with {"error": "..."}.
//
// A telephone line dials numbers and nothing else, so who to call is turned
// into a number here: a number is used as it is, a chat address that carries
// one gives it up, and a name is looked up where the instance keeps its
// contacts. Whoever has no number is refused with a reason, never guessed at.
package phoneline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/voice"
)

// Kind is what a config names to get a telephone line.
const Kind = "phoneline"

// phoneChat is the chat address a telephone number has: the form the rest of
// the instance knows a person by, so the brain sees the same peer whether a
// call came by this line or by chat.
const phoneChat = "@s.whatsapp.net"

func init() { voice.RegisterKind(Kind, build) }

type line struct {
	name string
	// apiURL is the line daemon's API.
	apiURL string
	// contactsURL is where names are looked up; empty looks none up.
	contactsURL string
	// country is the country code of numbers written without one.
	country string
	client  *http.Client
	log     *zap.Logger
}

func build(s voice.Setup) (voice.Provider, error) {
	api := strings.TrimRight(strings.TrimSpace(s.Settings["api_url"]), "/")
	if api == "" {
		return nil, fmt.Errorf("a %s integration needs settings.api_url: where its line daemon listens", Kind)
	}
	contacts, set := s.Settings["contacts_url"]
	if !set {
		contacts = hostpaths.WacliAPIURL()
	}
	country := strings.TrimLeft(strings.TrimSpace(s.Settings["country_code"]), "+")
	for _, r := range country {
		if r < '0' || r > '9' {
			return nil, fmt.Errorf("settings.country_code %q is not a country code", s.Settings["country_code"])
		}
	}
	return &line{
		name: s.Name, apiURL: api, contactsURL: strings.TrimRight(strings.TrimSpace(contacts), "/"),
		country: country, client: &http.Client{Timeout: 30 * time.Second}, log: s.Log,
	}, nil
}

func (l *line) Name() string { return l.name }

// Place asks the line daemon to ring to.
func (l *line) Place(ctx context.Context, to string, opts voice.CallOptions) error {
	t, err := l.target(ctx, to)
	if err != nil {
		return comms.NotSent(err)
	}
	body := map[string]any{"to": t.dial, "peer": t.peer}
	if t.name != "" {
		body["peer_name"] = t.name
	}
	if opts.Brief != "" {
		body["brief"] = opts.Brief
	}
	if opts.Language != "" {
		body["language"] = opts.Language
	}
	if opts.Voice != "" {
		body["voice"] = opts.Voice
	}
	if opts.RingFor > 0 {
		body["ring_for_seconds"] = opts.RingFor
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.apiURL+"/calls", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.client.Do(req)
	if err != nil {
		return fmt.Errorf("the %s line is not reachable (%w): is its daemon running?", l.name, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		err := fmt.Errorf("the %s line could not place the call (%s): %.300s", l.name, resp.Status, raw)
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			err = fmt.Errorf("the %s line could not place the call: %s", l.name, e.Error)
		}
		if comms.RefusedStatus(resp.StatusCode) {
			return comms.NotSent(err)
		}
		return err
	}
	return nil
}

// target is who a call is to: what the line dials, and who the brain is told is on it.
type target struct {
	dial, peer, name string
}

// target turns who to call into a number.
func (l *line) target(ctx context.Context, to string) (target, error) {
	to = strings.TrimSpace(to)
	if to == "" {
		return target{}, fmt.Errorf("say who to call")
	}
	if user, server, isChat := strings.Cut(to, "@"); isChat {
		if "@"+strings.ToLower(server) != phoneChat {
			// An address with no number in it may still belong to a contact that has one.
			if l.contactsURL == "" || strings.EqualFold(server, "g.us") {
				return target{}, l.noNumber(to)
			}
			t, err := l.lookUp(ctx, to)
			if err != nil {
				return target{}, l.noNumber(to)
			}
			return t, nil
		}
		digits, ok := addressNumber(user)
		if !ok {
			return target{}, l.noNumber(to)
		}
		return target{dial: "+" + digits, peer: digits + phoneChat}, nil
	}
	if digits, ok := numberDigits(to); ok {
		return l.number(to, digits), nil
	}
	return l.lookUp(ctx, to)
}

// number is the target for a number as somebody wrote it.
func (l *line) number(written, digits string) target {
	switch {
	case strings.HasPrefix(written, "+"):
		return target{dial: "+" + digits, peer: digits + phoneChat}
	case strings.HasPrefix(digits, "00"):
		return target{dial: "+" + digits[2:], peer: digits[2:] + phoneChat}
	case l.country == "":
		return target{dial: digits, peer: digits + phoneChat}
	case strings.HasPrefix(digits, l.country) && len(digits) > 10:
		return target{dial: "+" + digits, peer: digits + phoneChat}
	}
	// A national number: the line dials it as written, and the brain knows the person by the full one.
	return target{dial: digits, peer: l.country + strings.TrimPrefix(digits, "0") + phoneChat}
}

// numberDigits is the digits of s when s is a telephone number as people write one.
func numberDigits(s string) (string, bool) {
	var b strings.Builder
	for i, r := range strings.TrimSpace(s) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '+' && i == 0, r == ' ', r == '-', r == '(', r == ')':
		default:
			return "", false
		}
	}
	return b.String(), b.Len() >= 7 && b.Len() <= 15
}

func (l *line) noNumber(who string) error {
	return fmt.Errorf("%s has no telephone number here, so the %s line cannot ring them: call through another voice integration, or give a number", who, l.name)
}

// contact is one answer of the contact store to a lookup.
type contact struct {
	JID     string `json:"jid"`
	Name    string `json:"name"`
	Phone   string `json:"phone"`
	IsGroup bool   `json:"is_group"`
	Score   int    `json:"score"`
	Contact struct {
		Phone string `json:"phone"`
	} `json:"contact"`
}

// number is the telephone number the store holds for the contact.
func (c contact) number() (string, bool) {
	user, server, _ := strings.Cut(c.JID, "@")
	if "@"+strings.ToLower(server) == phoneChat {
		return addressNumber(user)
	}
	// A contact known by a private id has that id, or another, where a number
	// would be. Only what is written as a number (+ and country code) is one.
	for _, p := range []string{c.Contact.Phone, c.Phone} {
		p = strings.TrimSpace(p)
		if digits, ok := addressNumber(p); ok && strings.HasPrefix(p, "+") && digits != user {
			return digits, true
		}
	}
	return "", false
}

// longestStoredNumber is the most digits a number taken from an address or the
// contact store may have. Private ids sit in the same fields and run longer
// than telephone numbers do.
const longestStoredNumber = 13

// addressNumber is the telephone number in the user part of a chat address.
func addressNumber(user string) (string, bool) {
	digits, ok := numberDigits(user)
	if !ok || len(digits) > longestStoredNumber {
		return "", false
	}
	return digits, true
}

// exactMatch is the score from which the store counts a match as exact: the
// whole name or the whole address, not a part of one.
const exactMatch = 940

// choose is the one contact a list of matches (best first) means, or the
// several it could be. One person is often in the store twice, as a chat known
// by a private id and as a contact with a number: exact matches that come to
// one number between them are that person.
func choose(matches []contact) (contact, []contact) {
	var exact []contact
	for _, c := range matches {
		if c.Score >= exactMatch {
			exact = append(exact, c)
		}
	}
	if len(exact) == 0 {
		// Only partial matches: a single one is taken, as the store itself would.
		if len(matches) == 1 {
			return matches[0], nil
		}
		return contact{}, matches
	}
	var numbered []contact
	numbers := map[string]bool{}
	for _, c := range exact {
		if c.IsGroup {
			continue
		}
		if digits, ok := c.number(); ok {
			if !numbers[digits] {
				numbered = append(numbered, c)
			}
			numbers[digits] = true
		}
	}
	switch len(numbered) {
	case 0:
		// Nobody to ring: the best match says why.
		return exact[0], nil
	case 1:
		return numbered[0], nil
	}
	return contact{}, numbered
}

// lookUp finds who is meant among the instance's contacts.
func (l *line) lookUp(ctx context.Context, who string) (target, error) {
	if l.contactsURL == "" {
		return target{}, fmt.Errorf("the %s line dials numbers, and %q is not one: give the number", l.name, who)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet,
		l.contactsURL+"/resolve?best=1&kind=chat&ref="+url.QueryEscape(who), nil)
	if err != nil {
		return target{}, err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return target{}, fmt.Errorf("could not look up %q to find a number (%v): give the number", who, err)
	}
	defer resp.Body.Close()
	// The store answers with its one choice, or with every match, best first.
	var body struct {
		Match      contact   `json:"match"`
		Matches    []contact `json:"matches"`
		Candidates []contact `json:"candidates"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body)
	m, several := body.Match, body.Candidates
	switch {
	case resp.StatusCode == http.StatusConflict:
	case resp.StatusCode != http.StatusOK:
		return target{}, fmt.Errorf("nobody called %q was found: give the number", who)
	case m.JID != "":
	case len(body.Matches) == 0:
		return target{}, fmt.Errorf("nobody called %q was found: give the number", who)
	default:
		m, several = choose(body.Matches)
	}
	if m.JID == "" {
		names := make([]string, 0, len(several))
		for i, c := range several {
			if i == 6 {
				break
			}
			label := strings.TrimSpace(c.Name)
			if digits, ok := c.number(); ok && len(digits) > 4 {
				label += " (number ending " + digits[len(digits)-4:] + ")"
			}
			names = append(names, label)
		}
		return target{}, fmt.Errorf("%q could be several people (%s): say which, or give the number", who, strings.Join(names, "; "))
	}
	if m.IsGroup {
		return target{}, fmt.Errorf("%q is a group, and a telephone line rings one person", who)
	}
	digits, ok := m.number()
	if !ok {
		return target{}, l.noNumber(who)
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = who
	}
	return target{dial: "+" + digits, peer: digits + phoneChat, name: name}, nil
}
