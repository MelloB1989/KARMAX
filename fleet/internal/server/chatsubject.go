package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The subject of a chat with an agent, and how many chats a person may have on one.

func chatSubjectRoute(handle func(string, func(http.ResponseWriter, *http.Request, chatRights) (any, error))) {
	handle("PATCH "+fleetapi.PathChat+"/{id}", func(http.ResponseWriter, *http.Request, chatRights) (any, error) {
		return nil, badRequest{errors.New("only a chat with an agent has a subject")}
	})
}

// starts are the entries by which a caller starts a chat of a profile. An
// admin has an admin's counts, but the per_subject of the entries that name
// them, if there are any.
func (a agentChats) starts(c *Caller, m *agentchat.Manager, profile string) []profileRight {
	all := a.rights(c, m)
	if c.Role != string(fleetapi.RoleAdmin) || c.Own {
		return slices.DeleteFunc(all, func(p profileRight) bool { return !slices.Contains(p.names, profile) })
	}
	var own []profileRight
	for _, r := range c.rules(allow.AgentsChat) {
		if p := all[0]; allow.Has(r.Profiles, profile) && slices.Contains(p.names, profile) {
			p.PerSubject = r.PerSubject
			p.names = slices.DeleteFunc(slices.Clone(p.names), func(n string) bool { return !allow.Has(r.Profiles, n) })
			own = append(own, p)
		}
	}
	if len(own) == 0 && slices.Contains(all[0].names, profile) {
		return all
	}
	return own
}

// on are those of the chats that the entry counts for a subject.
func (p profileRight) on(subject string, held []agentchat.Chat) (out []agentchat.Chat) {
	for _, x := range held {
		if x.About() == subject && slices.Contains(p.names, x.Profile) {
			out = append(out, x)
		}
	}
	return out
}

// full says the entry lets no further chat on the subject be.
func (p profileRight) full(subject string, held []agentchat.Chat) bool {
	return p.PerSubject > 0 && len(p.on(subject, held)) >= p.PerSubject
}

// taken is nil when one of the entries has room on the subject; else the most
// generous one's chats on it. Of a count of 1, a start joins the chat there is.
func taken(ps []profileRight, profile, subject string, held []agentchat.Chat) *agentchat.TakenError {
	most := -1
	for i, p := range ps {
		if !p.full(subject, held) {
			return nil
		}
		if most < 0 || p.PerSubject > ps[most].PerSubject {
			most = i
		}
	}
	if most < 0 {
		return nil
	}
	there := ps[most].on(subject, held)
	slices.SortFunc(there, func(a, b agentchat.Chat) int {
		if x, y := a.Profile == profile, b.Profile == profile; x != y {
			if x {
				return -1
			}
			return 1
		}
		return b.Last.Compare(a.Last)
	})
	return &agentchat.TakenError{Subject: subject, Chats: there, Join: ps[most].PerSubject == 1}
}

// joins is the chat of the same profile that a start goes on in as things are
// now, "" for none: files that were uploaded for that chat may come with it.
func (a agentChats) joins(c *Caller, m *agentchat.Manager, start agentchat.Chat) string {
	held := slices.DeleteFunc(m.All(), func(x agentchat.Chat) bool {
		return !x.Ended.IsZero() || !strings.EqualFold(x.Owner, start.Owner)
	})
	t := taken(a.starts(c, m, start.Profile), start.Profile, start.About(), held)
	if t == nil || !t.Join || t.Chats[0].Profile != start.Profile {
		return ""
	}
	return t.Chats[0].ID
}

// withSubject is the list of the chats on one subject.
func (a agentChats) withSubject(r *http.Request, m *agentchat.Manager) (any, error) {
	subject := r.URL.Query().Get("subject")
	if err := agentchat.CheckSubject(subject); err != nil {
		return nil, badRequest{err}
	}
	out := fleetapi.ChatList{Sessions: []fleetapi.ChatSession{}}
	for _, x := range m.All() {
		if x.About() == subject && a.may(callerOf(r), m, x) {
			out.Sessions = append(out.Sessions, a.kind(callerOf(r), m, x))
		}
	}
	return out, nil
}

// setSubject is PATCH of a chat.
func (a agentChats) setSubject(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, x agentchat.Chat) (any, error) {
	leave, err := agentWrites.enter(callerOf(r).Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	var in fleetapi.ChatPatch
	if err := chatBody(w, r, &in); err != nil {
		return nil, err
	}
	if err := agentchat.CheckSubject(in.Subject); err != nil {
		return nil, badRequest{err}
	}
	c, err := a.now(r) // the body took its time
	if err != nil {
		return nil, err
	}
	x, err = m.SetSubject(x.ID, in.Subject, func(held []agentchat.Chat) error {
		switch {
		case !a.may(c, m, x):
			return noChat(x.ID)
		case !strings.EqualFold(x.Owner, c.Login):
			return forbidden{errors.New("only its owner gives a chat its subject")}
		}
		if t := taken(a.starts(c, m, x.Profile), x.Profile, in.Subject, held); t != nil {
			return t
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	chatLog("chat: %q gave %s the subject %s", c.Login, x.ID, x.Subject)
	return a.view(m, x), nil
}

// awake are the chats that are open: a sleeping one is not.
func awake(held []agentchat.Chat) []agentchat.Chat {
	return slices.DeleteFunc(slices.Clone(held), agentchat.Chat.Sleeps)
}
