package server

import (
	"slices"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// memoryReach is how far memory reaches for the person who writes a message:
// the most that their groups' memory.recall entries give for the session, and
// never "all" when somebody who may read the session does not have it there.
// It is asked for every message, never kept.
type memoryReach struct {
	Reach string // of allow.Reaches, "" for no memory
	// Along: others who are no operators may read the session, so what is the
	// writer's alone is not added to it unasked.
	Along bool
}

const reachAll, reachOrganisation = "all", "organisation"

// reachOf is the most that the entries of some groups give, of those that are about it.
func reachOf(groups []Grant, about func(allow.Rule) bool) (reach string) {
	for _, g := range groups {
		for _, r := range g.Allow {
			if r.API == allow.MemoryRecall && about(r) && slices.Index(allow.Reaches, r.Reach) > slices.Index(allow.Reaches, reach) {
				reach = r.Reach
			}
		}
	}
	return reach
}

// reach goes by groups: a group whose people may read along counts even when
// the writer is all of it. That can cut what they are told, never add to it.
func (g *Groups) reach(theirs []Grant, admin bool, about func(allow.Rule) bool, reads func(Grant) bool) memoryReach {
	is := memoryReach{Reach: reachAll}
	if !admin {
		is.Reach = reachOf(theirs, about)
	}
	for name, gr := range g.now() {
		if one := (Grant{name, gr}); reads(one) && reachOf([]Grant{one}, about) != reachAll {
			is.Along = true
			if is.Reach == reachAll {
				is.Reach = reachOrganisation
			}
		}
	}
	return is
}

// DeskReach is the reach of somebody in these groups in a session of the desk.
func (g *Groups) DeskReach(theirs []Grant, admin bool, s fleetapi.DeskSession) memoryReach {
	of := func(r allow.Rule) bool { return r.Names(s.Name, ledProject(s)) }
	return g.reach(theirs, admin, of, func(gr Grant) bool {
		if slices.Contains(gr.Access, custom.ChatView) && slices.Contains(s.Groups, gr.Name) && gr.Sessions == "all" {
			return true
		}
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return slices.Contains([]string{allow.DeskView, allow.DeskSend, allow.DeskAnswer}, r.API) && of(r)
		})
	})
}

// ChatReach is the reach of somebody in these groups in a chat with an agent.
func (g *Groups) ChatReach(theirs []Grant, admin bool, x agentchat.Chat) memoryReach {
	of := func(r allow.Rule) bool { return r.Profiles != nil && allow.Has(r.Profiles, x.Profile) }
	return g.reach(theirs, admin, of, func(gr Grant) bool {
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return r.API == allow.AgentsChat && allow.Has(r.Profiles, x.Profile) && r.All()
		})
	})
}
