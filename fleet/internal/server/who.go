package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// whoOf is who makes a request on the tailnet listener, as a session is told: by the groups that count for it.
func whoOf(r *http.Request, groups []*Groups, w tailnet.Who, d fleetapi.Device, grants []Grant) who.Person {
	people := map[string]who.Entry{}
	for _, g := range groups {
		for login, e := range g.Config().People {
			people[login] = e
		}
	}
	role := who.Guest
	switch {
	case d.Role == fleetapi.RoleAdmin:
		role = who.Admin
	case len(grants) > 0:
		names := make([]string, len(grants))
		for i, g := range grants {
			names[i] = g.Name
		}
		role = who.Group(strings.Join(names, " + "))
	}
	return who.Of(people, w.Login, w.Name, role, wayOf(r))
}

// wayOf is how a request came: fleetctl is a Go program that gives no name of its own, and all else is somebody's app.
func wayOf(r *http.Request) string {
	if strings.HasPrefix(r.UserAgent(), "Go-http-client/") {
		return who.CLI
	}
	return who.App
}

// asked is a request's context with who made it: the tailnet's person, the
// agent whose key it proved, or fleetd's own token. The daemon names the
// writer by that, not by the name a body gives.
func asked(r *http.Request, s scope) context.Context {
	a := who.Asker{Full: s == full || s == operator || s == console}
	if c := callerOf(r); c != nil {
		a.Person, a.Full = &c.Person, false
	}
	a.Agent, _ = verifiedAgent(r)
	return who.WithAsker(r.Context(), a)
}

// notFleetd refuses a body whose from is fleetd: those words have no writer's line, and are nobody's to write.
func notFleetd(v any) error {
	x := reflect.Indirect(reflect.ValueOf(v))
	if x.Kind() != reflect.Struct {
		return nil
	}
	if from := x.FieldByName("From"); from.IsValid() && from.Kind() == reflect.String && strings.EqualFold(strings.TrimSpace(from.String()), "fleetd") {
		return badRequest{errors.New("nobody writes as fleetd")}
	}
	return nil
}

// typists is a desk whose sessions are told who typed (desk.Manager).
type typists interface {
	Typist(name string, by who.Person) func(keys []byte)
}

// typist is called with what a request types into a desk session, nil for
// another worker's terminal. A token's request is somebody's at the host.
func typist(r *http.Request, ops Ops, worker string) func(keys []byte) {
	say := typistLine(r, ops, worker)
	name, isDesk := fleetapi.DeskName(worker)
	m := deskMemoryOf(ops)
	if !isDesk || m == nil || say == nil {
		return say
	}
	var noted time.Time
	return func(keys []byte) {
		if typed(keys) && time.Since(noted) > time.Second { // not each key: it can wait for the desk
			m.wrote(r.Context(), name)
			noted = time.Now()
		}
		m.types(r.Context(), name, keys)
		say(keys)
	}
}

// typistLine leaves the line that says who typed.
func typistLine(r *http.Request, ops Ops, worker string) func(keys []byte) {
	name, isDesk := fleetapi.DeskName(worker)
	d, ok := deskOf(ops).(typists)
	if !isDesk || !ok {
		return nil
	}
	if c := callerOf(r); c != nil {
		return d.Typist(name, c.Person)
	}
	by := who.Of(nil, who.Host, "", who.Admin, who.Terminal)
	if h, err := opsAs[interface{ AtHost() who.Person }](ops); err == nil {
		by = h.AtHost()
	}
	return d.Typist(name, by)
}
