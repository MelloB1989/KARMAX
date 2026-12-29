package sched

import (
	"fmt"
	"slices"
	"time"
)

// Alert kinds.
const (
	AlertStuck      = "stuck"      // the oldest queued job has waited too long
	AlertOverloaded = "overloaded" // the queue asks for more than is free
	AlertNeverFits  = "never_fits" // a job is bigger than every host
)

// Alert asks the operator for capacity. Key stays the same for as long as
// the episode lasts, so the caller alerts once per Key.
type Alert struct {
	Key   string
	Kind  string
	Job   string // the job that raised it, for stuck and never_fits
	Since time.Time
	Msg   string
}

// Episodes is the start of each open alert episode by its kind or job; the
// caller keeps it between ticks (it marshals as JSON).
type Episodes map[string]time.Time

// Pressure reports capacity alerts. prev is the previous call's Episodes; the
// returned Episodes replaces it. Only jobs Place leaves waiting for room
// count: a job held by MaxPerTask or MaxPerAgent never raises an alert.
func Pressure(cfg Config, hosts []Host, active, queue []Job, past Past, now time.Time, prev Episodes) ([]Alert, Episodes) {
	next := Episodes{}
	var alerts []Alert
	open := func(id, kind, job, msg string) {
		since, ok := prev[id]
		if !ok {
			since = now
		}
		next[id] = since
		alerts = append(alerts, Alert{
			Key: fmt.Sprintf("%s@%d", id, since.UnixNano()), Kind: kind, Job: job, Since: since, Msg: msg,
		})
	}

	byID := make(map[string]Job, len(queue))
	for _, j := range queue {
		byID[j.ID] = j
	}
	plan := Place(cfg, hosts, active, queue, past, now)
	for _, u := range plan.NeverFits {
		j := byID[u.Job]
		open(AlertNeverFits+":"+j.ID, AlertNeverFits, j.ID,
			fmt.Sprintf("job %s (task %s) asks for %s, more than any build host has: add a bigger one", j.ID, j.Task, describe(j.Ask)))
	}
	var waiting []Job
	for _, u := range plan.Waiting {
		if u.Capacity() {
			waiting = append(waiting, byID[u.Job])
		}
	}

	var oldest *Job
	for i := range waiting {
		if j := &waiting[i]; !j.Queued.IsZero() && (oldest == nil || j.Queued.Before(oldest.Queued)) {
			oldest = j
		}
	}
	if oldest != nil && now.Sub(oldest.Queued) >= cfg.stuckAfter() {
		open(AlertStuck, AlertStuck, oldest.ID,
			fmt.Sprintf("job %s (task %s) has waited %s for a build host: add a VM", oldest.ID, oldest.Task, now.Sub(oldest.Queued).Round(time.Second)))
	}

	holding := slices.Clone(active)
	for _, p := range plan.Placed {
		j := byID[p.Job]
		j.Host = p.Host
		holding = append(holding, j)
	}
	free, tracked := freeCapacity(hosts, holding, cfg.overcommit())
	var want usage
	for _, j := range waiting {
		want.add(j.Ask)
	}
	over := (tracked[0] && want.cpu > free.cpu+1e-9) || (tracked[1] && want.mem > free.mem) || (tracked[2] && want.disk > free.disk)
	if len(waiting) > 0 && over {
		open(AlertOverloaded, AlertOverloaded, "",
			fmt.Sprintf("%d queued jobs ask for cpu=%g mem=%dMB disk=%dMB, only cpu=%g mem=%dMB disk=%dMB is free: add a VM",
				len(waiting), want.cpu, want.mem, want.disk, free.cpu, free.mem, free.disk))
	}
	return alerts, next
}

// freeCapacity is what the enabled hosts have left. A resource some enabled
// host leaves untracked (0) is unlimited, so tracked reports it false.
func freeCapacity(hosts []Host, active []Job, oc float64) (u usage, tracked [3]bool) {
	byName := map[string]bool{}
	tracked = [3]bool{true, true, true}
	enabled := false
	for _, h := range hosts {
		if h.Disabled {
			continue
		}
		enabled = true
		byName[h.Name] = true
		u.cpu += h.CPU * oc
		u.mem += int64(float64(h.MemMB) * oc)
		u.disk += h.DiskMB
		tracked[0] = tracked[0] && h.CPU > 0
		tracked[1] = tracked[1] && h.MemMB > 0
		tracked[2] = tracked[2] && h.DiskMB > 0
	}
	if !enabled {
		return u, [3]bool{true, true, true}
	}
	for _, j := range active {
		if byName[j.Host] {
			u.add(Ask{CPU: -j.Ask.CPU, MemMB: -j.Ask.MemMB, DiskMB: -j.Ask.DiskMB})
		}
	}
	u.cpu, u.mem, u.disk = max(u.cpu, 0), max(u.mem, 0), max(u.disk, 0)
	return u, tracked
}
