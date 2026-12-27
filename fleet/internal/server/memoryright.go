package server

import (
	"slices"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// How far memory reaches for the person who writes a message: the most that
// their groups' memory.recall entries give for the session, and never "all"
// when somebody who may read the session does not have it there. "" is no
// memory. It is asked for every message, never kept.

const reachAll, reachOrganisation = "all", "organisation"

// more is the further of two reaches.
func more(a, b string) string {
	if slices.Index(allow.Reaches, b) > slices.Index(allow.Reaches, a) {
		return b
	}
	return a
}

// reachOf is the most that the entries of some groups give, of those that are about it.
func reachOf(groups []Grant, about func(allow.Rule) bool) (reach string) {
	for _, g := range groups {
		for _, r := range g.Allow {
			if r.API == allow.MemoryRecall && about(r) {
				reach = more(reach, r.Reach)
			}
		}
	}
	return reach
}

// shared cuts "all" where a group whose people may read along does not have it.
// It goes by groups: one person in two of them can cut it without need, and
// nobody can read more than they may.
func (g *Groups) shared(reach string, reads func(Grant) bool, about func(allow.Rule) bool) string {
	if reach != reachAll {
		return reach
	}
	for name, gr := range g.now() {
		if one := (Grant{name, gr}); reads(one) && reachOf([]Grant{one}, about) != reachAll {
			return reachOrganisation
		}
	}
	return reach
}

// DeskReach is how far memory reaches for w in a session of the desk. An
// admin's is all, unless others read the session.
func (g *Groups) DeskReach(w tailnet.Who, admin bool, s fleetapi.DeskSession) string {
	about := func(r allow.Rule) bool { return aboutDesk(r, s) }
	reach := reachAll
	if !admin {
		reach = reachOf(g.Of(w), about)
	}
	return g.shared(reach, func(gr Grant) bool {
		if slices.Contains(gr.Access, custom.ChatView) && slices.Contains(s.Groups, gr.Name) {
			return true // all its sessions, or its owner's own: who is in it too
		}
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return slices.Contains([]string{allow.DeskView, allow.DeskSend, allow.DeskAnswer}, r.API) && aboutDesk(r, s)
		})
	}, about)
}

func aboutDesk(r allow.Rule, s fleetapi.DeskSession) bool { return r.Names(s.Name, ledProject(s)) }

// ChatReach is how far memory reaches for w in a chat with an agent.
func (g *Groups) ChatReach(w tailnet.Who, admin bool, x agentchat.Chat) string {
	about := func(r allow.Rule) bool { return r.Profiles != nil && allow.Has(r.Profiles, x.Profile) }
	reach := reachAll
	if !admin {
		reach = reachOf(g.Of(w), about)
	}
	return g.shared(reach, func(gr Grant) bool {
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return r.API == allow.AgentsChat && allow.Has(r.Profiles, x.Profile) && r.All()
		})
	}, about)
}
