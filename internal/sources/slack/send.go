package slack

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Sent is a message KARMAX posted as the operator.
type Sent struct {
	Workspace string
	Channel   string
	// Where is the conversation as the operator would name it: "#eng" for a
	// channel, the person for a DM; the channel id when the source has not
	// listed it.
	Where string
	TS    string
	URL   string
}

// Send posts text as the operator — their own account, not a bot — to a
// channel or DM, inside threadTS when it is a thread reply. workspace is an
// account the source publishes under ("northwind-labs"), a team id, or the
// integration id; it may be left empty when only one workspace is connected.
func (s *Source) Send(ctx context.Context, wss []Workspace, workspace, channel, threadTS, text string) (Sent, error) {
	channel, text = strings.TrimSpace(channel), strings.TrimSpace(text)
	if channel == "" || text == "" {
		return Sent{}, fmt.Errorf("slack: a channel and the text are required")
	}
	t, err := s.teamFor(ctx, wss, strings.TrimSpace(workspace))
	if err != nil {
		return Sent{}, err
	}
	form := url.Values{"channel": {channel}, "text": {text}}
	if threadTS = strings.TrimSpace(threadTS); threadTS != "" {
		form.Set("thread_ts", threadTS)
	}
	var out struct {
		Channel string `json:"channel"`
		TS      string `json:"ts"`
	}
	o := comms.Outgoing{Service: "slack", Account: t.account, Target: channel, Thread: threadTS, Text: text}
	if threadTS == "" {
		o.Check = s.said(t, channel, text)
	}
	if err := comms.Guarded(ctx, o,
		func(ctx context.Context) error { return s.call(ctx, t.token, "chat.postMessage", form, &out) }); err != nil {
		return Sent{}, err
	}
	ch := firstNonEmpty(out.Channel, channel)
	where := s.where(ctx, t, ch)
	s.mu.Lock()
	defer s.mu.Unlock()
	return Sent{Workspace: t.account, Channel: ch, Where: where, TS: out.TS, URL: permalink(t.base, ch, out.TS, threadTS)}, nil
}

// said asks Slack whether the operator posted text in a channel since a
// moment. A thread's replies are not in the channel's history, so only a
// message outside a thread is looked up.
func (s *Source) said(t *team, channel, text string) func(context.Context, time.Time) (bool, error) {
	return func(ctx context.Context, since time.Time) (bool, error) {
		var out struct {
			Messages []message `json:"messages"`
			HasMore  bool      `json:"has_more"`
		}
		form := url.Values{"channel": {channel}, "oldest": {timeTS(since)}, "limit": {"200"}}
		if err := s.call(ctx, t.token, "conversations.history", form, &out); err != nil {
			return false, err
		}
		var own []string
		for _, m := range out.Messages {
			if m.User == t.self || m.User == "" {
				own = append(own, m.Text)
			}
		}
		found, err := comms.SaidIn(own, text)
		if !found && err == nil && out.HasMore {
			err = comms.ErrCannotTell
		}
		return found, err
	}
}

// where names a conversation as the operator would: its channel name, the
// other person in a DM, or its id when the source has not listed it.
func (s *Source) where(ctx context.Context, t *team, channel string) string {
	s.mu.Lock()
	c := t.convs[channel]
	var name, kind, other string
	if c != nil {
		name, kind, other = c.name, c.kind, c.other
	}
	s.mu.Unlock()
	switch {
	case c == nil:
		return channel
	case kind == "dm" && other != "":
		return s.userName(ctx, t, other)
	case name != "":
		return "#" + name
	}
	return channel
}

// teamFor finds the workspace a send goes through.
func (s *Source) teamFor(ctx context.Context, wss []Workspace, name string) (*team, error) {
	good, off := usable(wss)
	if len(good) == 0 {
		return nil, fmt.Errorf("%s", strings.Join(off, "\n"))
	}
	var teams []*team
	for _, w := range good {
		t := s.team(w)
		if err := s.identify(ctx, t); err != nil {
			return nil, err
		}
		teams = append(teams, t)
	}
	if name == "" {
		if len(teams) == 1 {
			return teams[0], nil
		}
		return nil, fmt.Errorf("slack: %d workspaces are connected; say which (%s)", len(teams), accounts(teams))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range teams {
		for _, n := range []string{t.account, t.id, t.integration, t.name} {
			if n != "" && strings.EqualFold(n, name) {
				return t, nil
			}
		}
	}
	return nil, fmt.Errorf("slack: no connected workspace is called %q (connected: %s)", name, accounts(teams))
}

func accounts(teams []*team) string {
	var names []string
	for _, t := range teams {
		names = append(names, t.label())
	}
	return strings.Join(names, ", ")
}
