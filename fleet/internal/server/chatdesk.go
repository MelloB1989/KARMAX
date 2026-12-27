package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The desk's own sessions in the chat API: a group sees and uses the ones its
// desk.* entries name, beside the chat sessions its access: is about.

// chatAnswer is to answer a session's question: chat.send for a chat session, desk.answer for a named one.
const chatAnswer custom.Access = allow.DeskAnswer

// deskAPI is the API of the desk that gives a for the sessions an entry names.
var deskAPI = map[custom.Access]string{
	custom.ChatView: allow.DeskView,
	custom.ChatSend: allow.DeskSend,
	chatAnswer:      allow.DeskAnswer,
}

// ledProject is the project a session is the lead of, "" for any other: as
// fleetd starts one (daemon.leadSession), and never one a member started.
func ledProject(s fleetapi.DeskSession) string {
	p, ok := strings.CutPrefix(s.Label, "lead ")
	if !ok || s.Owner != "" || !strings.HasPrefix(s.Name, "lead-") {
		return ""
	}
	return strings.TrimSpace(p)
}

// names says an entry for one of apis names s.
func (c chatRights) names(s fleetapi.DeskSession, apis ...string) bool {
	return slices.ContainsFunc(c.groups, func(g Grant) bool {
		return slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return slices.Contains(apis, r.API) && r.Names(s.Name, ledProject(s)) })
	})
}

// by is may, with the API that gives it. It is the one place that decides
// about a session: every route, a long poll and a stream ask it.
func (c chatRights) by(a custom.Access, s fleetapi.DeskSession) (api string, err error) {
	if c.admin {
		return string(a), nil
	}
	if api := deskAPI[a]; api != "" && c.names(s, api) {
		return api, nil
	}
	own := a
	if a == chatAnswer {
		own = custom.ChatSend
	}
	err = c.chats(own, s)
	if _, away := err.(notFound); away && c.names(s, allow.DeskView, allow.DeskSend, allow.DeskAnswer) {
		if api := deskAPI[a]; api != "" {
			a = custom.Access(api)
		}
		return "", c.refuse(a) // it is there for them, and this is not theirs to do
	}
	return string(own), err
}

// lists says the caller may ask for the list of sessions.
func (c chatRights) lists() bool {
	return c.has(custom.ChatView) || slices.ContainsFunc(c.groups, func(g Grant) bool {
		return slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == allow.DeskView })
	})
}

// signed is text as it is said in s: one of the desk's own sessions has many
// who write to it, and is told which member of a group does.
func (c chatRights) signed(s fleetapi.DeskSession, text string) string {
	if api, err := c.by(custom.ChatSend, s); err != nil || api != allow.DeskSend {
		return text
	}
	return "[" + strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '[' || r == ']' {
			return -1
		}
		return r
	}, c.login) + "] " + text
}

// chatQuestion is the question s asks now, nil when it asks none.
func chatQuestion(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) (*fleetapi.ChatQuestion, error) {
	if s.Claude == "" || chatStatus(s) != fleetapi.ChatAsking {
		return nil, nil
	}
	q, err := d.Question(ctx, s.User, s.Claude)
	if err != nil {
		return nil, fmt.Errorf("question of %s: %w", s.Name, err)
	}
	return q, nil
}
