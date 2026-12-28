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

// Misses counts, by job, the reconcile ticks in a row its host was reached
// and showed no live container; the caller keeps it between ticks (it
// marshals as JSON).
type Misses map[string]int

// Reconcile compares the ledger's jobs with the containers observed on each
// host. A host missing from observed was not reached this tick, and its jobs
// are left alone. Placing jobs carry the time placement began in Started. A
// job is orphaned only after Config.OrphanAfter misses in a row, so a
// container that just exited is left for its runner to collect. prev is the
// previous call's Misses; the returned Misses replaces it.
func Reconcile(cfg Config, jobs []Job, observed map[string][]Container, now time.Time, prev Misses) ([]Action, Misses) {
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
			if why != "" && c.Owner != cfg.OwnerOn(host) {
				continue // another fleetd's, or this host is another one's machine: not ours to stop
			}
			if why != "" {
				acts = append(acts, Action{Kind: ActKill, Job: c.Job, Host: host, Container: c.ID, Reason: why})
				continue
			}
			if old, dup := seen[j.ID]; !dup || (!old.Alive() && c.Alive()) {
				seen[j.ID] = c
			}
		}
	}

	active := make([]Job, 0, len(jobs))
	for _, j := range jobs {
		if j.Active() {
			active = append(active, j)
		}
	}
	sort.Slice(active, func(a, b int) bool { return active[a].ID < active[b].ID })
	next := Misses{}
	for _, j := range active {
		c, found := seen[j.ID]
		timed := j.Ask.Timeout > 0 && !j.Started.IsZero() && now.Sub(j.Started) > j.Ask.Timeout
		if timed && (j.State == Running || found) {
			acts = append(acts, Action{Kind: ActTimeout, Job: j.ID, Host: j.Host, Container: c.ID,
				Reason: fmt.Sprintf("ran past its %s timeout", j.Ask.Timeout)})
			continue
		}
		if _, reached := observed[j.Host]; !reached {
			if n, ok := prev[j.ID]; ok {
				next[j.ID] = n
			}
			continue
		}
		if found && c.Alive() {
			continue
		}
		if !found && j.State == Placing && (j.Started.IsZero() || now.Sub(j.Started) < cfg.placeGrace()) {
			continue
		}
		next[j.ID] = prev[j.ID] + 1
		if next[j.ID] < cfg.orphanAfter() {
			continue
		}
		delete(next, j.ID)
		reason := "no container on " + j.Host
		if found {
			reason = "its container " + c.State + " and no runner collected it"
		}
		acts = append(acts, Action{Kind: ActOrphaned, Job: j.ID, Host: j.Host, Container: c.ID, Reason: reason})
	}
	return acts, next
}
