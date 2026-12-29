package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// WithSeen has f told of each request that a person was let make.
func WithSeen(f func(ledger.PersonSeen)) TailnetOption {
	return func(c *tailnetCustom) { c.seen = f }
}

// PeopleOps is the daemon's memory of who came.
type PeopleOps interface {
	PeopleSeen() ([]ledger.PersonSeen, error)
}

const (
	mostClientWord = 32 // of a client's name, and of its version
	peopleAsks     = 5 * time.Second
)

// clientOf is a client's name/version, of plain characters and short, "" when it gives no name.
func clientOf(header string) string {
	name, version, _ := strings.Cut(header, "/")
	word := func(s string) string {
		var b strings.Builder
		for i := 0; i < len(s) && b.Len() < mostClientWord; i++ {
			if c := s[i]; c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._+-", c) >= 0 {
				b.WriteByte(c)
			}
		}
		return b.String()
	}
	if name, version = word(name), word(version); name == "" || version == "" {
		return name
	}
	return name + "/" + version
}

// mayChat says a group's people can start a chat or write to one.
func mayChat(g custom.Group) bool {
	return allow.Opens("POST "+fleetapi.PathChat, func(api string) bool { return hasAPI(g, api) }) ||
		allow.Opens("POST "+fleetapi.PathChat+"/{id}/messages", func(api string) bool { return hasAPI(g, api) })
}

func hasAPI(g custom.Group, api string) bool {
	return slices.Contains(g.Access, custom.Access(api)) || slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == api })
}

func peopleRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathPeopleSetup, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return peopleSetup(r.Context(), ops, time.Now())
	}, full)
}

func (m members) peopleSetup(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
	return peopleSetup(r.Context(), m.ops, time.Now())
}

func peopleSetup(ctx context.Context, ops Ops, now time.Time) (*fleetapi.PeopleSetup, error) {
	out := &fleetapi.PeopleSetup{People: []fleetapi.PersonSetup{}}
	g := groupsOf(ops)
	if g == nil {
		return out, nil
	}
	groups := g.named()
	for name, gr := range groups {
		if !mayChat(gr) {
			delete(groups, name)
		}
	}
	if len(groups) == 0 {
		return out, nil
	}
	o, err := opsAs[PeopleOps](ops)
	if err != nil {
		return nil, err
	}
	came, err := o.PeopleSeen()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, peopleAsks)
	defer cancel()

	in := map[string][]string{} // login → its groups
	add := func(login, group string) {
		if login = strings.ToLower(login); login != "" && !slices.Contains(in[login], group) {
			in[login] = append(in[login], group)
		}
	}
	var known []tailnet.Who
	seen := map[string]ledger.PersonSeen{}
	for _, p := range came {
		seen[p.Login] = p
		known = append(known, tailnet.Who{Login: p.Login, Shared: p.Shared}) // a visit from a shared device is of no domain
	}
	if g.Tailnet != nil {
		on, err := g.Tailnet(ctx)
		if err != nil {
			chatLog("people: tailscaled does not say who is on the tailnet: %v", err)
			out.Warning = "Tailscale did not say who is on the tailnet: people whom a group has by its domain or by a device, and who never came, are not listed"
		}
		known = append(known, on...)
	}
	for name, gr := range groups {
		for _, l := range gr.Logins {
			add(l, name)
		}
		for _, w := range known {
			of := gr
			if w.Shared {
				of.Domain = ""
			}
			if isIn(of, w.Login, w.StableID) {
				add(w.Login, name)
			}
		}
	}

	open := openChats(ctx, ops)
	for login, names := range in {
		slices.Sort(names)
		s := seen[login]
		p := fleetapi.PersonSetup{Login: login, Groups: names, Client: s.Client, LastFile: s.File, LastFetch: s.Fetched,
			LastSeen: s.Seen, ChatsOpen: open[login], Missing: []string{}}
		if p.Token, err = tokenState(ops, login, now); err != nil {
			return nil, err
		}
		if p.LastSeen.IsZero() {
			p.Missing = append(p.Missing, fleetapi.MissingVisit)
			out.Totals.NoVisit++
		}
		if p.Client == "" {
			p.Missing = append(p.Missing, fleetapi.MissingClient)
			out.Totals.NoClient++
		}
		if p.Token != "" && p.Token != daemon.ClaudeTokenOK && p.Token != daemon.ClaudeTokenEndsNow {
			p.Missing = append(p.Missing, fleetapi.MissingToken)
			out.Totals.NoToken++
		}
		if len(p.Missing) == 0 {
			out.Totals.SetUp++
		}
		out.People = append(out.People, p)
	}
	out.Totals.People = len(out.People)
	slices.SortFunc(out.People, func(a, b fleetapi.PersonSetup) int {
		if n := len(b.Missing) - len(a.Missing); n != 0 {
			return n
		}
		return strings.Compare(a.Login, b.Login)
	})
	return out, nil
}

// tokenState is the state of a person's Claude token, "" when they need none and have none.
func tokenState(ops Ops, login string, now time.Time) (string, error) {
	o, err := opsAs[ClaudeTokenOps](ops)
	if err != nil {
		return "", nil
	}
	i, err := o.ClaudeTokenOf(login, now)
	var e *daemon.ClaudeTokenError
	if errors.As(err, &e) && e.Status == http.StatusNotFound { // this fleet keeps none
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if i.State == daemon.ClaudeTokenNeeded {
		if asks, _ := o.ClaudeTokenAsks(login, now); asks == "" {
			return "", nil
		}
	}
	return i.State, nil
}

// openChats counts each login's chats that are not ended, with agents and on fleetd's host.
func openChats(ctx context.Context, ops Ops) map[string]int {
	out := map[string]int{}
	if o, err := opsAs[AgentChatOps](ops); err == nil {
		if m := o.AgentChats(); m != nil {
			for _, x := range m.All() {
				if x.Ended.IsZero() {
					out[strings.ToLower(x.Owner)]++
				}
			}
		}
	}
	if d, _ := deskOf(ops).(ChatDesk); d != nil {
		l, err := d.Changes(ctx, "", 0)
		if err != nil {
			chatLog("people: the desk's sessions are not counted: %v", err)
		}
		for _, s := range l.Sessions {
			out[strings.ToLower(s.Owner)]++
		}
	}
	return out
}
