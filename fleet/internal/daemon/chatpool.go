package daemon

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// chatPool are the agents a profile's chats run on, by its names and
// patterns: those whose models: list allows its model. Ranked, they come as a
// pick would have them (pickWith): one with no busy slot first, then the most
// weekly room, the lowest 5 h quota use, the lowest 7 d. Whether one is held
// back or down is chatFree's to say.
func (f *Fleet) chatPool(p custom.Profile, ranked bool) []string {
	names := p.AgentsIn(agentsOf{f.cfg}, slices.Sorted(maps.Keys(f.cfg.Agents)))
	if p.Model != "" {
		names = slices.DeleteFunc(names, func(n string) bool {
			return !f.chatAllows(n, p.Model)
		})
	}
	if !ranked || len(names) < 2 {
		return names
	}
	busy, row := map[string]bool{}, map[string]Row{}
	for _, r := range f.Status(time.Now()) {
		if _, ok := row[r.SlotOf]; !ok { // its slots share the account
			row[r.SlotOf] = r
		}
		busy[r.SlotOf] = busy[r.SlotOf] || r.Task != "" || r.State == string(reconcile.Working)
	}
	slices.SortStableFunc(names, func(a, b string) int {
		x, y := row[a], row[b]
		if busy[a] != busy[b] {
			if busy[b] {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(weekTier(y.WeekRoom), weekTier(x.WeekRoom)), cmp.Compare(x.FiveHour, y.FiveHour), cmp.Compare(x.SevenDay, y.SevenDay))
	})
	return names
}

// chatAllows says that an agent's models: list has a model, or that it has no such list.
func (f *Fleet) chatAllows(agent, model string) bool {
	a := f.cfg.Agents[agent]
	return len(a.Models) == 0 || ModelAllowed(a.Models, strings.ToLower(model))
}

// chatLend opens a secret for one turn of a chat, whose profile names it in
// lend. It is a release like any other, by the profile: written down before
// the value is opened, and alerted.
func (f *Fleet) chatLend(c agentchat.Chat, secret string) ([]byte, error) {
	now, reader := time.Now(), "chat:"+c.Profile
	err := f.release([]ledger.Release{{At: now, Secret: secret, Agent: reader, Task: c.ID, Via: "chat"}})
	var b []byte
	if err == nil {
		b, err = f.openSecret(secret)
	}
	if err != nil {
		f.event(reader, "fleet.secret.denied", "", map[string]any{"secret": secret, "chat": c.ID, "error": err.Error()})
		return nil, err
	}
	f.event(reader, "fleet.secret.read", "", map[string]any{"secret": secret, "chat": c.ID})
	return b, nil
}

// OpenToChats warns of the profiles' agents that have a folder of the host's
// in their container which a chat's user may be able to open: whether it can is
// looked at there, before each turn (agentchat's closedTo).
func OpenToChats(c *config.Config, conf custom.Config) (out []string) {
	for _, name := range slices.Sorted(maps.Keys(conf.Profiles)) {
		for _, n := range conf.Profiles[name].AgentsIn(agentsOf{c}, slices.Sorted(maps.Keys(c.Agents))) {
			a, ok := c.Agents[n]
			if !ok || a.Sandbox {
				continue
			}
			var dirs []string
			if h := c.Hosts[a.Host]; h.Mirror() && h.SSH != nil {
				dirs = append(dirs, h.SSH.MirrorDir)
			}
			if rel, err := filepath.Rel(c.Home, c.Code); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
				dirs = append(dirs, c.Code)
			}
			if len(dirs) > 0 {
				out = append(out, fmt.Sprintf("profiles.%s: %s has %s of host %s in its container: no chat runs there if others can open it (mode o-rwx closes it)", name, n, strings.Join(dirs, " and "), a.Host))
			}
		}
	}
	return out
}
