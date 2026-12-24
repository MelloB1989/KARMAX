package slack

import (
	"context"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/slack-go/slack"
)

// rosterTTL is how long a conversation's members are trusted before Slack is
// asked again.
const rosterTTL = 10 * time.Minute

// rosterPages bounds how many pages of members are read; a bigger room is
// unknown rather than half known.
const rosterPages = 5

var (
	rostersMu sync.Mutex
	rosters   = map[*Channel]*comms.CachedRoster{}
)

// Members is who is in a conversation now (comms.Roster). Slack names no
// per-conversation admins, so Admins stays empty: who may delete there is
// Slack's own rule, and its events carry only what it allowed.
func (c *Channel) Members(ctx context.Context, chat string) (comms.Members, bool, error) {
	rostersMu.Lock()
	r, ok := rosters[c]
	if !ok {
		r = &comms.CachedRoster{Roster: slackRoster{c}, TTL: rosterTTL}
		rosters[c] = r
	}
	rostersMu.Unlock()
	return r.Members(ctx, chat)
}

type slackRoster struct{ c *Channel }

func (r slackRoster) Members(ctx context.Context, chat string) (comms.Members, bool, error) {
	if r.c.api == nil {
		return comms.Members{}, false, nil
	}
	channel, _ := splitTarget(chat)
	var m comms.Members
	cursor := ""
	for page := 0; page < rosterPages; page++ {
		ids, next, err := r.c.api.GetUsersInConversationContext(ctx, &slack.GetUsersInConversationParameters{
			ChannelID: channel, Cursor: cursor, Limit: 1000})
		if err != nil {
			return comms.Members{}, false, err
		}
		m.People = append(m.People, ids...)
		if next == "" {
			return m, true, nil
		}
		cursor = next
	}
	return comms.Members{}, false, nil
}
