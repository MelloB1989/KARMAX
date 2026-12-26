package server

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// GroupsEvery is how often customize.yaml is looked at for a change; a
// request looks too, so this bounds only how long an open one outlives it.
const GroupsEvery = time.Second

// Grant is one group a caller is in, by its name in customize.yaml.
type Grant struct {
	Name string
	custom.Group
}

// Groups are customize.yaml's groups, as the file says now. A file that is
// broken or cannot be read is no groups, until it is good again: nobody keeps
// a right on the word of a file that is no longer there.
type Groups struct {
	Path string
	Log  func(format string, args ...any)
	// Moved is called when the groups changed, once what they are now can be read.
	Moved func()
	// CheckUser, when set, is why no session may run as an OS user. A group has
	// no rights until its user passed, and none once it does not.
	CheckUser func(ctx context.Context, user string) error

	mu      sync.Mutex
	seen    bool
	last    string // the file as last read, or why it could not be
	bad     bool
	file    map[string]custom.Group // what a good file says
	groups  map[string]custom.Group // those of them that may be used
	users   map[string]error        // each user's last check
	checked int                     // counts the checks started, for the last to win
}

// usersEvery is how often the groups' users are checked again.
const usersEvery = 10 * time.Minute

// Run looks for a change every GroupsEvery, for the requests that are open.
func (g *Groups) Run(ctx context.Context) {
	t := time.NewTicker(GroupsEvery)
	defer t.Stop()
	for checked := time.Now(); ; {
		g.now()
		if time.Since(checked) > usersEvery {
			g.mu.Lock()
			g.checkUsers()
			g.mu.Unlock()
			checked = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// now is the groups the file has, read again only when its bytes changed.
func (g *Groups) now() map[string]custom.Group {
	b, err := os.ReadFile(g.Path)
	is := "file:" + string(b)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		is, b, err = "absent", nil, nil
	case err != nil:
		is = "error:" + err.Error()
	}
	g.mu.Lock()
	if g.seen && g.last == is {
		defer g.mu.Unlock()
		return g.groups
	}
	first := !g.seen
	g.seen, g.last = true, is
	var c custom.Config
	if err == nil {
		c, err = custom.Parse(g.Path, b)
	}
	was := g.bad
	g.bad, g.file = err != nil, c.Groups
	g.checkUsers()
	groups := g.usable()
	g.mu.Unlock()
	switch {
	case g.Log == nil:
	case err != nil:
		g.Log("no group has access until this is fixed (fleetd -check): %v", err)
	case was:
		g.Log("%s is good again: its groups have their access", g.Path)
	}
	if !first && g.Moved != nil {
		g.Moved()
	}
	return groups
}

// usable sets and returns the groups that may be used. g.mu is held.
func (g *Groups) usable() map[string]custom.Group {
	g.groups = nil
	for name, gr := range g.file {
		if gr.User != "" && g.CheckUser != nil {
			if err, ok := g.users[gr.User]; !ok || err != nil {
				continue
			}
		}
		if g.groups == nil {
			g.groups = map[string]custom.Group{}
		}
		g.groups[name] = gr
	}
	return g.groups
}

// checkUsers has each group's user checked in the background, which takes a
// sudo or more; one that passed before keeps that until it is known. g.mu is held.
func (g *Groups) checkUsers() {
	users := map[string]error{}
	for _, gr := range g.file {
		if gr.User != "" {
			users[gr.User] = nil
		}
	}
	g.checked++
	for u := range g.users { // a user no group has now is checked anew if one has it again
		if _, ok := users[u]; !ok {
			delete(g.users, u)
		}
	}
	if g.CheckUser == nil || len(users) == 0 {
		return
	}
	turn, had := g.checked, maps.Clone(g.users)
	go func() {
		for u := range users {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			users[u] = g.CheckUser(ctx, u)
			cancel()
			if err := users[u]; err != nil && g.Log != nil && (had[u] == nil || had[u].Error() != err.Error()) {
				g.Log("no group whose sessions run as %s has access until this is fixed: %v", u, err)
			}
		}
		g.mu.Lock()
		if turn != g.checked {
			g.mu.Unlock()
			return
		}
		was := g.groups
		g.users = users
		same := reflect.DeepEqual(was, g.usable())
		g.mu.Unlock()
		if !same && g.Moved != nil {
			g.Moved()
		}
	}()
}

// OrphanGrace is how long after its person left its groups a session is
// ended: a file that is being saved can be empty for a moment.
const OrphanGrace = time.Minute

// EndOrphans ends the chat sessions whose person is in none of the groups
// they were made by any more, until ctx ends. An admin's are never ended.
func (g *Groups) EndOrphans(ctx context.Context, d ChatDesk) {
	since := map[string]time.Time{}
	t := time.NewTicker(OrphanGrace / 4)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		g.endOrphans(ctx, d, since, time.Now())
	}
}

// endOrphans is one look; since is when each session was first seen without its person's right.
func (g *Groups) endOrphans(ctx context.Context, d ChatDesk, since map[string]time.Time, now time.Time) {
	g.now()
	g.mu.Lock()
	file, bad := g.file, g.bad
	g.mu.Unlock()
	if bad { // it says nothing about anyone
		clear(since)
		return
	}
	l, err := d.Changes(ctx, "", 0)
	if err != nil {
		return
	}
	orphans := map[string]bool{}
	for _, s := range l.Sessions {
		if s.Owner == "" || len(s.Groups) == 0 || slices.ContainsFunc(s.Groups, func(name string) bool {
			gr, ok := file[name]
			return ok && isIn(gr, s.Owner, s.OwnerDevice)
		}) {
			continue
		}
		orphans[s.Name] = true
		if since[s.Name].IsZero() {
			since[s.Name] = now
		}
		if now.Sub(since[s.Name]) < OrphanGrace {
			continue
		}
		did := "ended"
		if err := d.End(ctx, s.Name); err != nil {
			did = "not ended: " + err.Error()
		}
		if g.Log != nil {
			g.Log("chat: session %s of %q, who is in none of its groups any more (%s): %s", s.Name, s.Owner, strings.Join(s.Groups, ", "), did)
		}
	}
	for name := range since {
		if !orphans[name] {
			delete(since, name)
		}
	}
}

// isIn says a login, or the device by its StableID, is in gr.
func isIn(gr custom.Group, login, device string) bool {
	return slices.ContainsFunc(gr.Logins, func(l string) bool { return strings.EqualFold(l, login) }) ||
		device != "" && slices.Contains(gr.Devices, device)
}

// Of is the groups w is in, by name: by login, or by the device's StableID;
// never by a device's name.
func (g *Groups) Of(w tailnet.Who) []Grant {
	if g == nil || w.Login == "" {
		return nil
	}
	var out []Grant
	for name, gr := range g.now() {
		if isIn(gr, w.Login, w.StableID) {
			out = append(out, Grant{Name: name, Group: gr})
		}
	}
	slices.SortFunc(out, func(a, b Grant) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func grantsOf(groups []*Groups, w tailnet.Who) []Grant {
	var out []Grant
	for _, g := range groups {
		out = append(out, g.Of(w)...)
	}
	return out
}

// memberPath is what a group lets a device with no tag reach: whoami and the
// chat API. For all else it is a device with no tag.
func memberPath(r *http.Request) bool {
	return r.URL.Path == "/v1/whoami" && r.Method == http.MethodGet || chatPath(r)
}
