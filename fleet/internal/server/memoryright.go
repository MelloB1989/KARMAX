package server

import (
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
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
	// Off is why nobody has memory now; turn is of the groups it was told by.
	Off  error
	turn int
	// Without are the groups of those with no right to it.
	Without []string
}

// only says that it is what a company shares, and nothing else.
func (is memoryReach) only() bool { return is.Reach == allow.ReachShared }

// none is why there is no reach at all.
func (is memoryReach) none() error {
	if is.Off != nil {
		return is.Off
	}
	return errNoReach
}

// ownerOf is who has a session or a chat, as Without names them.
const ownerOf = "its owner"

// readByOne is readBy for one person, whom Without names as as.
func (is memoryReach) readByOne(login, theirs, as string) memoryReach {
	if !plainLogin(login) {
		theirs = ""
	}
	if is.Reach != "" && lesser(is.Reach, theirs) == "" {
		is.Without = append(is.Without, as)
	}
	return is.readBy(theirs)
}

// notForAll is noneShared as an error.
type notForAll struct{ says string }

func (e notForAll) Error() string { return e.says }

// noneShared says why a session gets nothing of what is shared, by group.
func noneShared(is memoryReach) string {
	named := func(all []string) string {
		all = slices.Clone(all)
		slices.Sort(all)
		for i, n := range all {
			if n != ownerOf {
				all[i] = "the group " + n
			}
		}
		return strings.Join(slices.Compact(all), ", ")
	}
	return "There is nothing from the shared memory here, because not everybody who may read it has a right to that memory: " + named(is.Without) + "."
}

// asker is for whom KARMAX is asked. What is shared is asked for without a
// word of anything else.
// The groups must still be those that is was told by.
func (g *Groups) asker(by who.Person, is memoryReach) (outbound.MemoryAsker, error) {
	if turn, err := g.memory(); err != nil {
		return outbound.MemoryAsker{}, err
	} else if turn != is.turn {
		return outbound.MemoryAsker{}, errSettles
	}
	a := outbound.MemoryAsker{Login: by.Login, Email: by.Email, Reach: is.Reach, WithoutOwn: is.Along || is.only()}
	if is.only() {
		a.Boundary = g.Boundary
	}
	return a, nil
}

// SharedAsker is for whom KARMAX is asked for what is shared, outside of the
// desk and the chats: theirs are the asker's groups, admin says that they have
// an admin's device, admins who else is one, about which entries of
// memory.recall count, and reads (nil for nobody) whose people may read the
// answer. The error is why there is none, in words for people. Login is never
// empty: an asker that is no person gives a name of its own.
func (g *Groups) SharedAsker(by who.Person, theirs []Grant, admin bool, admins func(string) bool, about func(allow.Rule) bool, reads func(Grant) bool) (outbound.MemoryAsker, error) {
	if !plainLogin(by.Login) {
		return outbound.MemoryAsker{}, outbound.ErrNoAsker
	}
	if g.Boundary == "" {
		return outbound.MemoryAsker{}, errNoBoundary
	}
	turn, err := g.memory()
	if err != nil {
		return outbound.MemoryAsker{}, err
	}
	if !admin && lesser(allow.ReachShared, reachOf(theirs, about)) == "" {
		return outbound.MemoryAsker{}, errNoReach
	}
	if reads == nil {
		reads = func(Grant) bool { return false }
	}
	is := g.readAlong(memoryReach{Reach: allow.ReachShared, turn: turn}, by.Login, admins, about, reads)
	if is.None {
		return outbound.MemoryAsker{}, notForAll{noneShared(is)}
	}
	return g.asker(by, is)
}

// most is what an admin has: nothing in a fleet that does not say whose it is.
func (g *Groups) most() string {
	if g.Boundary == "" {
		return ""
	}
	if g.WideMemory {
		return reachAll
	}
	return allow.ReachShared
}

// readBy cuts it to what somebody else has who may read the session.
func (is memoryReach) readBy(theirs string) memoryReach {
	is.Along = true
	if is.Reach == "" {
		is.None = is.None || theirs == ""
	} else if least := lesser(is.Reach, theirs); least == "" {
		is.None = true
	} else {
		is.Reach = least
	}
	return is
}

// lesser is what two reaches both have, "" for nothing.
func lesser(a, b string) string {
	if a+b == "own"+allow.ReachShared || a+b == allow.ReachShared+"own" {
		return ""
	}
	if slices.Index(allow.Reaches, b) < slices.Index(allow.Reaches, a) {
		return b
	}
	return a
}

// sameLogin compares two logins by their ASCII letters alone. One with other
// characters is nobody's: strings.EqualFold takes the Kelvin sign for a k.
func sameLogin(a, b string) bool {
	return plainLogin(a) && plainLogin(b) && strings.EqualFold(a, b)
}

// plainLogin says whether a login is ASCII alone. Another one has no memory.
func plainLogin(l string) bool {
	return l != "" && !strings.ContainsFunc(l, func(r rune) bool { return r <= ' ' || r > '~' })
}

const reachAll = "all"

// reachOf is the most that the entries of some groups give, of those that are about it.
func reachOf(groups []Grant, about func(allow.Rule) bool) (reach string) {
	for _, g := range groups {
		for _, r := range g.Allow {
			if r.API != allow.MemoryRecall || !about(r) {
				continue
			}
			if reach != "" && lesser(reach, r.Reach) == "" {
				reach = "organisation" // own and shared
			} else if slices.Index(allow.Reaches, r.Reach) > slices.Index(allow.Reaches, reach) {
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
		if !plainLogin(l) {
			least = ""
		} else if admin == nil || !admin(l) {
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
	turn, err := g.memory()
	if err != nil {
		return memoryReach{Off: err}
	}
	is := memoryReach{Reach: g.most(), turn: turn}
	if !isAdmin {
		is.Reach = reachOf(theirs, about)
	}
	return g.readAlong(is, login, admin, about, reads)
}

// readAlong cuts is by the groups whose people may read along.
func (g *Groups) readAlong(is memoryReach, login string, admin func(string) bool, about func(allow.Rule) bool, reads func(Grant) bool) memoryReach {
	for name, gr := range g.named() {
		if one := (Grant{name, gr}); reads(one) {
			some, least := g.others(one, login, admin, about)
			if !some {
				continue
			}
			if is.Reach != "" && lesser(is.Reach, least) == "" {
				is.Without = append(is.Without, name)
			}
			is = is.readBy(least)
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

// ownerReach is what the owner of session o has in session s.
func (g *Groups) ownerReach(o, s fleetapi.DeskSession) string {
	return reachOf(g.ownerGroups(o), aboutSession(s))
}

// ownerGroups are the groups of the owner of session o as they are now. One
// that takes them in by their domain counts when they started o by it: only
// then is it known that the device was their own.
func (g *Groups) ownerGroups(o fleetapi.DeskSession) []Grant {
	by := g.Of(tailnet.Who{Login: o.Owner, StableID: o.OwnerDevice, Shared: true})
	for _, gr := range g.Of(tailnet.Who{Login: o.Owner, StableID: o.OwnerDevice}) {
		if slices.Contains(o.Groups, gr.Name) {
			by = append(by, gr)
		}
	}
	return by
}

// actsAs cuts is by the groups whose people may start sessions as the OS user
// of s, and so read its files; shared says that there are such people.
func (g *Groups) actsAs(is memoryReach, s fleetapi.DeskSession, login string, admin func(string) bool) (_ memoryReach, shared bool) {
	for name, gr := range g.named() {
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
	for name, gr := range g.named() {
		if !slices.ContainsFunc(all, func(o fleetapi.DeskSession) bool {
			return o.User == s.User && o.Name != s.Name && writesIn(Grant{name, gr}, o)
		}) {
			continue
		}
		if others, least := g.others(Grant{name, gr}, login, admin, aboutSession(s)); others {
			is, some = is.readBy(least), true
		}
	}
	return is, some
}

// writesIn says of a group whether its people may write or answer in o.
func writesIn(gr Grant, o fleetapi.DeskSession) bool {
	if slices.Contains(gr.Access, custom.ChatSend) && slices.Contains(o.Groups, gr.Name) && gr.Sessions == "all" && (gr.AsOperator || gr.User == o.User) {
		return true
	}
	about := aboutSession(o)
	return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
		return (r.API == allow.DeskSend || r.API == allow.DeskAnswer) && about(r)
	})
}

// DeskReach is the reach of somebody in these groups in a session of the desk,
// before its owner is counted among its readers (DeskMemory.who). admins says
// who else is an admin of the fleet.
func (g *Groups) DeskReach(theirs []Grant, login string, admin bool, admins func(string) bool, s fleetapi.DeskSession) memoryReach {
	return g.reach(theirs, login, admin, admins, aboutSession(s), readsSession(s))
}

// readsSession says of a group whether its people may read or write in s.
func readsSession(s fleetapi.DeskSession) func(Grant) bool {
	of := aboutSession(s)
	return func(gr Grant) bool {
		if (slices.Contains(gr.Access, custom.ChatView) || slices.Contains(gr.Access, custom.ChatSend)) && slices.Contains(s.Groups, gr.Name) && gr.Sessions == "all" {
			return true
		}
		return slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			return slices.Contains([]string{allow.DeskView, allow.DeskSend, allow.DeskAnswer}, r.API) && of(r)
		})
	}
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
