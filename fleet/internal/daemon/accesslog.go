package daemon

import (
	"encoding/json"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// kindAccess is the ledger's event for a request made with a group's rights.
const kindAccess = "access.used"

// AccessUsed records who asked what with a group's rights, and whether they
// got it: never what was said in it.
func (f *Fleet) AccessUsed(u fleetapi.AccessUse) {
	d, err := json.Marshal(u)
	if err == nil {
		err = f.db.AddEvent(ledger.Event{At: u.At, Kind: kindAccess, Detail: string(d)})
	}
	if err != nil {
		f.Log("access log: %s %s by %s was not recorded: %v", u.Route, u.Path, u.Login, err)
	}
}

// maxAccessLog is how far back AccessLog looks for one login's.
const maxAccessLog = 5000

// AccessLog is the last n such requests, oldest first, of one login or all.
func (f *Fleet) AccessLog(login string, n int) ([]fleetapi.AccessUse, error) {
	if n <= 0 {
		n = 100
	}
	n = min(n, maxAccessLog)
	limit := n
	if login != "" {
		limit = maxAccessLog
	}
	evs, err := f.db.EventsWhere(ledger.EventQuery{Kinds: []string{kindAccess}, Limit: limit, Newest: true})
	out := []fleetapi.AccessUse{}
	for _, e := range evs {
		var u fleetapi.AccessUse
		if json.Unmarshal([]byte(e.Detail), &u) == nil && (login == "" || strings.EqualFold(u.Login, login)) {
			out = append(out, u)
		}
	}
	return out[max(0, len(out)-n):], err
}

// AgentsOf is fleet.yaml's agents, for customize.yaml's check.
func AgentsOf(c *config.Config) interface {
	SandboxAgent(name string) (known, sandbox bool)
} {
	return agentsOf{c}
}

type agentsOf struct{ c *config.Config }

func (a agentsOf) SandboxAgent(name string) (known, sandbox bool) {
	x, ok := a.c.Agents[name]
	return ok, x.Sandbox
}
