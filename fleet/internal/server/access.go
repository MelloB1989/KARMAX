package server

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/access"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// AccessOps is device access as the API drives it; *daemon.Fleet is the
// real one.
type AccessOps interface {
	AccessList() (fleetapi.AccessList, error)
	ChangeAccess(c fleetapi.AccessChange, by string, now time.Time) (fleetapi.AccessList, error)
	// KnockCount is how many untagged devices asked: an admin's badge.
	KnockCount() int
	// Sandbox reports whether a worker's agent is a sandbox agent.
	Sandbox(worker string) bool
	// PickAmong is Pick among some agents only: a guest's lent ones.
	PickAmong(repo string, among []string, now time.Time) daemon.PickReply
}

// Devices is who a tailnet caller's device is, for Tailnet; *daemon.Fleet
// is the real one.
type Devices interface {
	// ResolveDevice is the device's tag: role "" when it has none.
	ResolveDevice(w tailnet.Who, now time.Time) (fleetapi.Device, error)
	// Knocked records an untagged device's request.
	Knocked(w tailnet.Who, now time.Time) error
	// RightsChanged is closed at the next change of anyone's tag.
	RightsChanged() <-chan struct{}
}

// accessRoutes are fleetctl access: the tagged devices and knocks, and a
// change to them. Admins only.
func accessRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathAccess, func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.AccessList()
	}, fullOnly...)
	route("POST "+fleetapi.PathAccess, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.AccessChange
		if err := body(r, &in); err != nil {
			return nil, err
		}
		by := ledger.Operator
		if c := callerOf(r); c != nil {
			by = c.Login + " (" + c.Device + ")"
		}
		l, err := ops.ChangeAccess(in, by, time.Now())
		switch {
		case errors.Is(err, access.ErrNoDevice):
			return nil, notFound{err}
		case errors.Is(err, access.ErrBadChange):
			return nil, badRequest{err}
		}
		return l, err
	}, fullOnly...)
}

// lentRows is the status rows of the lent agents' workers.
func lentRows(rows []daemon.Row, lent []string) []daemon.Row {
	out := []daemon.Row{}
	for _, row := range rows {
		if slices.Contains(lent, identity.Base(row.Agent)) {
			out = append(out, row)
		}
	}
	return out
}

// refuseMember is the answer to somebody who is in a group, without the right
// to what is asked: the device is not what they lack. The knock is recorded.
func refuseMember(w http.ResponseWriter, devices Devices, wh tailnet.Who, api string) {
	if err := devices.Knocked(wh, time.Now()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("fleetd cannot read its access list: %v", err))
		return
	}
	if api == "" {
		api = "what this asks for"
	}
	writeErr(w, http.StatusForbidden, fmt.Errorf("%s is in a group of this fleet, but no group of theirs gives %s. GET /v1/whoami?detail=1 says what they may do; the fleet's operator can give more", wh.Login, api))
}

// refuseDevice is the answer to a device with no tag: who fleetd sees, and
// what the operator runs to let it in. The knock is recorded.
func refuseDevice(w http.ResponseWriter, devices Devices, wh tailnet.Who) {
	if err := devices.Knocked(wh, time.Now()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("fleetd cannot read its access list: %v", err))
		return
	}
	says := access.Refusal
	if d, ok := devices.(interface{ Refusal(tailnet.Who) string }); ok { // a desk host's own words
		says = d.Refusal
	}
	writeErr(w, http.StatusForbidden, errors.New(says(wh)))
}
