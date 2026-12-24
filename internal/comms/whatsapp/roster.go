package whatsapp

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// rosterTTL is how long a group's members are trusted before wacli is asked
// again.
const rosterTTL = 10 * time.Minute

var (
	rostersMu sync.Mutex
	rosters   = map[*WhatsAppChannel]*comms.CachedRoster{}
)

// Members is who is in a group now, and its admins, from wacli's group info
// (comms.Roster). A direct chat, or a group wacli cannot describe, is unknown.
func (w *WhatsAppChannel) Members(ctx context.Context, chat string) (comms.Members, bool, error) {
	rostersMu.Lock()
	c, ok := rosters[w]
	if !ok {
		c = &comms.CachedRoster{Roster: wacliRoster{w}, TTL: rosterTTL}
		rosters[w] = c
	}
	rostersMu.Unlock()
	return c.Members(ctx, chat)
}

type wacliRoster struct{ w *WhatsAppChannel }

func (r wacliRoster) Members(ctx context.Context, chat string) (comms.Members, bool, error) {
	if !IsGroupJID(chat) {
		return comms.Members{}, false, nil
	}
	out, err := r.w.wacli(ctx, "groups", "info", chat)
	if err != nil {
		return comms.Members{}, false, err
	}
	var got struct {
		Group struct {
			Participants []struct {
				JID          string `json:"jid"`
				IsAdmin      bool   `json:"is_admin"`
				IsSuperAdmin bool   `json:"is_super_admin"`
			} `json:"participants"`
		} `json:"group"`
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got.Group.Participants) == 0 {
		return comms.Members{}, false, nil
	}
	var m comms.Members
	for _, p := range got.Group.Participants {
		id := normalizeJID(p.JID)
		m.People = append(m.People, id)
		if p.IsAdmin || p.IsSuperAdmin {
			m.Admins = append(m.Admins, id)
		}
	}
	return m, true, nil
}
