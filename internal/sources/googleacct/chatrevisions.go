package googleacct

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
)

// revisedMessage is a Chat message with what the API says of its changes.
type revisedMessage struct {
	apiMessage
	LastUpdateTime   string `json:"lastUpdateTime"`
	DeleteTime       string `json:"deleteTime"`
	DeletionMetadata struct {
		DeletionType string `json:"deletionType"`
	} `json:"deletionMetadata"`
}

// ChatRevisions lists a space's messages since a moment as they are now,
// deleted ones included (gchat.RevisionAPI). Only the API login (gws) gives
// an edit time and shows deletions; through gog it is unknown. The newest
// come first, so a busy space's recent edits are within max.
func (c *Client) ChatRevisions(ctx context.Context, account, space string, since time.Time, max int) ([]gchat.Revision, bool, error) {
	var out []gchat.Revision
	known := false
	err := c.with(ctx, account, "chat", func(l Login) error {
		out, known = nil, false
		if l.Path != Gws {
			return nil
		}
		params := map[string]any{"parent": space, "pageSize": max, "showDeleted": true, "orderBy": "createTime desc",
			"filter": fmt.Sprintf("createTime > %q", since.UTC().Format(time.RFC3339Nano))}
		var raw struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := c.gws(ctx, l, "chat messages list", &raw, "chat", "spaces", "messages", "list",
			"--params", jsonArg(params)); err != nil {
			return err
		}
		for _, b := range raw.Messages {
			var m revisedMessage
			if json.Unmarshal(b, &m) != nil || m.Name == "" {
				continue
			}
			out = append(out, m.revision())
		}
		known = true
		return nil
	})
	return out, known, err
}

func (m revisedMessage) revision() gchat.Revision {
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339Nano, s); return t }
	r := gchat.Revision{Name: m.Name, Sender: m.Sender.Name, Text: m.Text, Created: at(m.CreateTime), Updated: at(m.LastUpdateTime)}
	if m.DeleteTime != "" || m.DeletionMetadata.DeletionType != "" {
		r.Deleted, r.DeletedBy = true, m.DeletionMetadata.DeletionType
		if t := at(m.DeleteTime); !t.IsZero() {
			r.Updated = t
		}
	}
	return r
}

// chatRosterPages bounds how many pages of members are read; a bigger space
// is unknown rather than half known.
const chatRosterPages = 5

// ChatRoster is who is in the account's Chat spaces, and who manages them,
// cached for ten minutes (comms.Roster). Through gog it is unknown.
func (c *Client) ChatRoster(account string) *comms.CachedRoster {
	return &comms.CachedRoster{Roster: chatRoster{c, account}, TTL: 10 * time.Minute}
}

type chatRoster struct {
	c       *Client
	account string
}

func (r chatRoster) Members(ctx context.Context, space string) (comms.Members, bool, error) {
	var m comms.Members
	known := false
	err := r.c.with(ctx, r.account, "chat", func(l Login) error {
		m, known = comms.Members{}, false
		if l.Path != Gws {
			return nil
		}
		token := ""
		for page := 0; page < chatRosterPages; page++ {
			params := map[string]any{"parent": space, "pageSize": 1000}
			if token != "" {
				params["pageToken"] = token
			}
			var p struct {
				Memberships []struct {
					Role   string `json:"role"`
					State  string `json:"state"`
					Member struct {
						Name string `json:"name"`
						Type string `json:"type"`
					} `json:"member"`
				} `json:"memberships"`
				NextPageToken string `json:"nextPageToken"`
			}
			if err := r.c.gws(ctx, l, "chat members list", &p, "chat", "spaces", "members", "list",
				"--params", jsonArg(params)); err != nil {
				return err
			}
			for _, ms := range p.Memberships {
				if ms.Member.Name == "" || (ms.State != "" && ms.State != "JOINED") {
					continue
				}
				m.People = append(m.People, ms.Member.Name)
				if ms.Member.Type == "BOT" {
					m.Apps = append(m.Apps, ms.Member.Name)
				}
				if ms.Role == "ROLE_MANAGER" {
					m.Admins = append(m.Admins, ms.Member.Name)
				}
			}
			if token = p.NextPageToken; token == "" {
				known = true
				return nil
			}
		}
		return nil // too big to know whole
	})
	return m, known, err
}
