package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// WithAccess is ops with customize.yaml's groups, for the admins' questions about them.
func WithAccess(ops Ops, g *Groups) Ops { return withAccess{Ops: ops, groups: g} }

type withAccess struct {
	Ops
	groups *Groups
}

func groupsOf(ops Ops) *Groups {
	for {
		switch w := ops.(type) {
		case withAccess:
			return w.groups
		case withDesk:
			ops = w.Ops
		case withFiles:
			ops = w.Ops
		case withSkills:
			ops = w.Ops
		case withKarmaxNotes:
			ops = w.Ops
		case withExtensions:
			ops = w.Ops
		default:
			return nil
		}
	}
}

// AccessLogOps is the log of what was done with groups' rights.
type AccessLogOps interface {
	AccessLog(login string, n int) ([]fleetapi.AccessUse, error)
}

// explainRoutes are the admins' questions about groups' rights.
func explainRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	groups := groupsOf(ops)
	off := notFound{errors.New("there are no groups: fleetd does not listen on a tailnet (fleet.yaml tailnet)")}
	route("GET "+fleetapi.PathAccessExplain, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if groups == nil {
			return nil, off
		}
		login, api := r.URL.Query().Get("login"), r.URL.Query().Get("api")
		if !strings.Contains(login, "@") {
			return nil, badRequest{errors.New("login: want a full Tailscale login")}
		}
		if _, ok := allow.Find(api); api != "" && !ok {
			return nil, badRequest{errors.New("api: want one of " + strings.Join(append(allow.Names(true), allow.Names(false)...), ", "))}
		}
		out := fleetapi.AccessExplained{Login: login, API: api, Groups: []string{}, Rights: []fleetapi.AccessRight{}, Warning: groups.Warning()}
		have := map[string]bool{}
		for _, g := range groups.Of(tailnet.Who{Login: login}) {
			out.Groups = append(out.Groups, g.Name)
			for _, x := range rightsOf(g) {
				have[x.API] = true
				if api == "" || x.API == api {
					out.Rights = append(out.Rights, x)
				}
			}
			if g.Domain != "" && !slices.ContainsFunc(g.Logins, func(l string) bool { return strings.EqualFold(l, login) }) {
				out.Notes = append(out.Notes, "group "+g.Name+" takes them by their domain: not on a device shared from another tailnet")
			}
		}
		for _, a := range allow.Table {
			if !have[a.Name] && (api == "" || a.Name == api) {
				out.Not = append(out.Not, a.Name)
			}
		}
		for name, g := range groups.Config().Groups {
			if len(g.Devices) > 0 && !slices.Contains(out.Groups, name) {
				out.Notes = append(out.Notes, "group "+name+" takes devices by their id too: one of theirs may be in it")
			}
		}
		if l, err := ops.AccessList(); err == nil {
			for _, d := range l.Devices {
				if strings.EqualFold(d.Login, login) {
					out.Notes = append(out.Notes, "their device "+d.Name+" is tagged "+string(d.Role)+" (fleetctl access), which gives rights of its own")
				}
			}
		}
		slices.Sort(out.Notes)
		return out, nil
	}, fullOnly...)
	route("GET "+fleetapi.PathAccessCheck, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if groups == nil {
			return nil, off
		}
		w := groups.Warning()
		return fleetapi.AccessChecked{OK: w == "", Warning: w}, nil
	}, fullOnly...)
	// A text that is not saved yet, checked as if it were: nothing changes.
	route("POST "+fleetapi.PathAccessCheck, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if groups == nil {
			return nil, off
		}
		var in fleetapi.AccessCheck
		if err := body(r, &in); err != nil {
			return nil, err
		}
		warn, err := groups.check(in.Text)
		if err != nil {
			return fleetapi.AccessChecked{Warning: err.Error()}, nil
		}
		return fleetapi.AccessChecked{OK: true, Warning: strings.Join(warn, "\n")}, nil
	}, fullOnly...)
	route("GET "+fleetapi.PathAccessLog, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		l, err := opsAs[AccessLogOps](ops)
		if err != nil {
			return nil, err
		}
		n, err := intParam(r, "n")
		if err != nil {
			return nil, err
		}
		return l.AccessLog(r.URL.Query().Get("login"), int(n))
	}, fullOnly...)
}
