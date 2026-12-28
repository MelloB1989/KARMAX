package googleacct

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/comms"
)

// ErrNoDirect is an address Google has no one-to-one chat for and will open none.
var ErrNoDirect = errors.New("no one-to-one Google Chat with this address")

// errNeedsGws: gog gives a sender's display name, which proves nobody.
var errNeedsGws = errors.New("one-to-one messages to people need a gws login: gog does not say which user wrote a message")

// Direct is the one-to-one chat an account has with a person.
type Direct struct {
	Space string // spaces/AAAA
	User  string // users/123: who the address is, as Google says
}

// Direct finds the one-to-one chat with the person at an address, opening it
// when there is none yet, and which Chat user that address is in it. Nothing
// is written to the person. ErrNoDirect when Google says there is none.
func (c *Client) Direct(ctx context.Context, account, email string) (Direct, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == strings.ToLower(strings.TrimSpace(account)) {
		return Direct{}, fmt.Errorf("%w: %s is the account that writes", ErrNoDirect, email)
	}
	var out Direct
	err := c.with(ctx, account, "chat", func(l Login) error {
		if l.Path != Gws {
			return errNeedsGws
		}
		var sp struct {
			Name      string `json:"name"`
			SpaceType string `json:"spaceType"`
		}
		var ce *cliError
		err := c.gws(ctx, l, "chat find dm", &sp, "chat", "spaces", "findDirectMessage",
			"--params", jsonArg(map[string]any{"name": "users/" + email}))
		if err != nil && errors.As(err, &ce) && ce.gone {
			err = c.gws(ctx, l, "chat setup dm", &sp, "chat", "spaces", "setup", "--json", jsonArg(map[string]any{
				"space":       map[string]any{"spaceType": "DIRECT_MESSAGE"},
				"memberships": []any{map[string]any{"member": map[string]any{"name": "users/" + email, "type": "HUMAN"}}},
			}))
			if errors.As(err, &ce) && !ce.auth && noSuchPersonRE.MatchString(ce.detail) {
				return fmt.Errorf("%w: %s", ErrNoDirect, ce.detail)
			}
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(sp.Name, "spaces/") || sp.SpaceType != "DIRECT_MESSAGE" {
			return fmt.Errorf("Google named %q (%s) as the chat with %s, which is not one-to-one", sp.Name, sp.SpaceType, email)
		}
		var m struct {
			Member struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"member"`
		}
		if err := c.gws(ctx, l, "chat members get", &m, "chat", "spaces", "members", "get",
			"--params", jsonArg(map[string]any{"name": sp.Name + "/members/" + email})); err != nil {
			return err
		}
		if !strings.HasPrefix(m.Member.Name, "users/") || strings.Contains(m.Member.Name, "@") || m.Member.Type != "HUMAN" {
			return fmt.Errorf("Google did not say which user %s is", email)
		}
		out = Direct{Space: sp.Name, User: m.Member.Name}
		return nil
	})
	return out, err
}

// SendOnce posts text to a space under a request ID (a UUID): the same ID again
// is the same message.
func (c *Client) SendOnce(ctx context.Context, account, space, thread, text, requestID string) (Sent, error) {
	var out Sent
	err := comms.Guarded(ctx, comms.Outgoing{Service: "gchat", Account: account, Target: space, Thread: thread, Text: text,
		Producer: comms.ProducerNotice, Check: c.said(account, space, text)},
		func(ctx context.Context) error {
			return c.with(ctx, account, "chat", func(l Login) error {
				if l.Path != Gws {
					return comms.NotSent(errNeedsGws)
				}
				m, err := c.gwsSend(ctx, l, space, thread, text, requestID)
				out = sentOf(m, space)
				return err
			})
		})
	return out, err
}
