package sched

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"
)

// Reconcile action kinds.
const (
	ActOrphaned = "orphaned" // mark the job orphaned: its container is gone
	ActKill     = "kill"     // remove a container the ledger has no live job for
	ActTimeout  = "timeout"  // kill the job's container and mark it timed out
)

// Action is one thing the caller does to bring a host in line with the ledger.
type Action struct {
	Kind      string
	Job       string
	Host      string
	Container string // the container ID, when one was seen
	Reason    string
}

// Reconcile compares the ledger's jobs with the containers observed on each
// host. A host missing from observed was not reached this tick, and its jobs
// are left alone. Placing jobs carry the time placement began in Started.
func Reconcile(cfg Config, jobs []Job, observed map[string][]Container, now time.Time) []Action {
	byID := make(map[string]Job, len(jobs))
	for _, j := range jobs {
		byID[j.ID] = j
	}
	var acts []Action
	seen := map[string]Container{}
	for _, host := range slices.Sorted(maps.Keys(observed)) {
		for _, c := range observed[host] {
			j, ok := byID[c.Job]
			var why string
			switch {
			case !ok:
				why = "no job in the ledger"
			case !j.Active():
				why = "job is " + j.State
			case j.Host != host:
				why = "job belongs on " + j.Host
			}
			if why != "" {
				acts = append(acts, Action{Kind: ActKill, Job: c.Job, Host: host, Container: c.ID, Reason: why})
				continue
			}
			seen[j.ID] = c
		}
	}

	active := make([]Job, 0, len(jobs))
	for _, j := range jobs {
		if j.Active() {
			active = append(active, j)
		}
	}
	sort.Slice(active, func(a, b int) bool { return active[a].ID < active[b].ID })
	for _, j := range active {
		c, found := seen[j.ID]
		if j.State == Running && j.Ask.Timeout > 0 && !j.Started.IsZero() && now.Sub(j.Started) > j.Ask.Timeout {
			acts = append(acts, Action{Kind: ActTimeout, Job: j.ID, Host: j.Host, Container: c.ID,
				Reason: fmt.Sprintf("ran past its %s timeout", j.Ask.Timeout)})
			continue
		}
		if _, reached := observed[j.Host]; !reached || found {
			continue
		}
		if j.State == Placing && (j.Started.IsZero() || now.Sub(j.Started) < cfg.placeGrace()) {
			continue
		}
		acts = append(acts, Action{Kind: ActOrphaned, Job: j.ID, Host: j.Host, Reason: "no container on " + j.Host})
	}
	return acts
}
