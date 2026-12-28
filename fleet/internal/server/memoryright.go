package server

import (
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// memoryReach is how far memory reaches for the person who writes a message:
// the most that their groups' memory.recall entries give for the session, and
// no more than each of the others who may read the session has there.
// It is asked for every message, never kept.
type memoryReach struct {
	Reach string // of allow.Reaches, "" for no memory
	// Along: others may read the session, so what is the writer's alone does
	// not come into it, by a search either.
	Along bool
	// None: one of them has no right to memory there, so the session gets none.
	None bool
	// Shared: somebody else can use the session's OS user too.
	Shared bool
}

// readBy cuts it to what somebody else has who may read the session.
func (is memoryReach) readBy(theirs string) memoryReach {
	is.Along = true
	if theirs == "" {
		is.None = true
	} else if is.Reach != "" {
		is.Reach = lesser(is.Reach, theirs)
	}
	return is
}

// lesser is the smaller of two reaches, "" the least.
func lesser(a, b string) string {
	if slices.Index(allow.Reaches, b) < slices.Index(allow.Reaches, a) {
		return b
	}
	return a
}

// sameLogin compares two logins by their ASCII letters alone. One with other
// characters is nobody's: strings.EqualFold takes the Kelvin sign for a k.
func sameLogin(a, b string) bool {
	return a != "" && !strings.ContainsFunc(a+b, func(r rune) bool { return r <= ' ' || r > '~' }) && strings.EqualFold(a, b)
}

const reachAll = "all"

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

// others says whether a group has somebody else than login, and the least that
// one of them has. Whom a domain or a device stands for is not known: they have
// what this group gives. admin may be nil.
func (g *Groups) others(gr Grant, login string, admin func(login string) bool, about func(allow.Rule) bool) (some bool, least string) {
	least = reachAll
	for _, l := range gr.Logins {
		if sameLogin(l, login) {
			continue
		}
		some = true
		if admin == nil || !admin(l) {
			least = lesser(least, reachOf(g.Of(tailnet.Who{Login: l, Shared: true}), about))
		}
	}
	if gr.Domain != "" || len(gr.Devices) > 0 {
		some, least = true, lesser(least, reachOf([]Grant{gr}, about))
	}
	return some, least
}

// reach goes by the groups whose people may read along.
func (g *Groups) reach(theirs []Grant, login string, isAdmin bool, admin func(string) bool, about func(allow.Rule) bool, reads func(Grant) bool) memoryReach {
	is := memoryReach{Reach: reachAll}
	if !isAdmin {
		is.Reach = reachOf(theirs, about)
	}
	for name, gr := range g.now() {
		if one := (Grant{name, gr}); reads(one) {
			if some, least := g.others(one, login, admin, about); some {
				is = is.readBy(least)
			}
		}
	}
	return is
}

func aboutSession(s fleetapi.DeskSession) func(allow.Rule) bool {
	return func(r allow.Rule) bool { return r.Names(s.Name, ledProject(s)) }
}

func aboutProfile(profile string) func(allow.Rule) bool {
	return func(r allow.Rule) bool { return r.Profiles != nil && allow.Has(r.Profiles, profile) }
}

// ownerReach is what the owner of session o has in session s. A group that
// takes them in by their domain counts when they started o by it: only then is
// it known that the device was their own.
func (g *Groups) ownerReach(o, s fleetapi.DeskSession) string {
	by := g.Of(tailnet.Who{Login: o.Owner, StableID: o.OwnerDevice, Shared: true})
	for _, gr := range g.Of(tailnet.Who{Login: o.Owner, StableID: o.OwnerDevice}) {
		if slices.Contains(o.Groups, gr.Name) {
			by = append(by, gr)
		}
	}
	return reachOf(by, aboutSession(s))
}

// actsAs cuts is by the groups whose people may start sessions as the OS user
// of s, and so read its files; shared says that there are such people.
func (g *Groups) actsAs(is memoryReach, s fleetapi.DeskSession, login string, admin func(string) bool) (_ memoryReach, shared bool) {
	for name, gr := range g.now() {
		if gr.User != s.User || s.User == "" && !gr.AsOperator {
			continue
		}
		if s.User == "" && s.Owner == "" && gr.Domain == "" && len(gr.Devices) == 0 && !slices.ContainsFunc(gr.Logins, func(l string) bool { return admin == nil || !admin(l) }) {
			continue // the operators' own
		}
		if some, least := g.others(Grant{name, gr}, login, admin, aboutSession(s)); some {
			is, shared = is.readBy(least), true
		}
	}
	return is, shared
}

// writeAs cuts is by the groups whose people may write or answer in another
// session of the OS user of s: its Claude Code runs commands for them, which
// read the files of s. some says that there are such people.
func (g *Groups) writeAs(is memoryReach, s fleetapi.DeskSession, all []fleetapi.DeskSession, login string, admin func(string) bool) (_ memoryReach, some bool) {
	for name, gr := range g.now() {
		if !slices.ContainsFunc(all, func(o fleetapi.DeskSession) bool {
			if o.User != s.User || o.Name == s.Name {
				return false
			}
			if slices.Contains(gr.Access, custom.ChatSend) && slices.Contains(o.Groups, name) && gr.Sessions == "all" && (gr.AsOperator || gr.User == o.User) {
				return true
			}
			about := aboutSession(o)
			return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
				return (r.API == allow.DeskSend || r.API == allow.DeskAnswer) && about(r)
			})
		}) {
			continue
		}
		if others, least := g.others(Grant{name, gr}, login, admin, aboutSession(s)); others {
			is, some = is.readBy(least), true
		}
	}
	return is, some
}

// DeskReach is the reach of somebody in these groups in a session of the desk,
// before its owner is counted among its readers (DeskMemory.who). admins says
// who else is an admin of the fleet.
func (g *Groups) DeskReach(theirs []Grant, login string, admin bool, admins func(string) bool, s fleetapi.DeskSession) memoryReach {
	of := aboutSession(s)
	return g.reach(theirs, login, admin, admins, of, func(gr Grant) bool {
		if slices.Contains(gr.Access, custom.ChatView) && slices.Contains(s.Groups, gr.Name) && gr.Sessions == "all" {
			return true
		}
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return slices.Contains([]string{allow.DeskView, allow.DeskSend, allow.DeskAnswer}, r.API) && of(r)
		})
	})
}

// ChatReach is the reach of somebody in these groups in a chat with an agent,
// before its owner is counted among its readers (ChatMemory.reach).
func (g *Groups) ChatReach(theirs []Grant, login string, admin bool, admins func(string) bool, x agentchat.Chat) memoryReach {
	return g.reach(theirs, login, admin, admins, aboutProfile(x.Profile), func(gr Grant) bool {
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return r.API == allow.AgentsChat && allow.Has(r.Profiles, x.Profile) && r.All()
		})
	})
}
