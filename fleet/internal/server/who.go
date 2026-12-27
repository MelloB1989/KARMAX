package server

import (
	"net/http"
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
