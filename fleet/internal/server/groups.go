package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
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
	// Moved is called when the file changed, once what it says can be read.
	Moved func()

	mu     sync.Mutex
	seen   bool
	last   string // the file as last read, or why it could not be
	bad    bool
	groups map[string]custom.Group
}

// Run looks for a change every GroupsEvery, for the requests that are open.
func (g *Groups) Run(ctx context.Context) {
	t := time.NewTicker(GroupsEvery)
	defer t.Stop()
	for {
		g.now()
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
		is = "absent"
	case err != nil:
		is = "error:" + err.Error()
	}
	g.mu.Lock()
	if g.seen && g.last == is {
		defer g.mu.Unlock()
		return g.groups
	}
	first := !g.seen
	g.seen, g.last, g.groups = true, is, nil
	c, err := custom.Load(g.Path)
	if err == nil {
		g.groups = c.Groups
	}
	was := g.bad
	g.bad = err != nil
	groups := g.groups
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

// Of is the groups w is in, by name: by login, or by the device's StableID;
// never by a device's name.
func (g *Groups) Of(w tailnet.Who) []Grant {
	if g == nil || w.Login == "" {
		return nil
	}
	var out []Grant
	for name, gr := range g.now() {
		if slices.ContainsFunc(gr.Logins, func(l string) bool { return strings.EqualFold(l, w.Login) }) ||
			w.StableID != "" && slices.Contains(gr.Devices, w.StableID) {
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
	p := r.URL.Path
	return p == "/v1/whoami" && r.Method == http.MethodGet || p == fleetapi.PathChat || strings.HasPrefix(p, fleetapi.PathChat+"/")
}
