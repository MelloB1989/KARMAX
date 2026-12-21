package sched

import (
	"fmt"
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
// returned Episodes replaces it.
func Pressure(cfg Config, hosts []Host, active, queue []Job, now time.Time, prev Episodes) ([]Alert, Episodes) {
	oc := cfg.overcommit()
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

	var waiting []Job
	for _, j := range queue {
		ever := false
		for _, h := range hosts {
			if fitsEver(h, j.Ask, oc) {
				ever = true
				break
			}
		}
		if !ever {
			open(AlertNeverFits+":"+j.ID, AlertNeverFits, j.ID,
				fmt.Sprintf("job %s (task %s) asks for %s, more than any build host has: add a bigger one", j.ID, j.Task, describe(j.Ask)))
			continue
		}
		waiting = append(waiting, j)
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

	free, want := freeCapacity(hosts, active, oc), usage{}
	for _, j := range waiting {
		want.cpu += j.Ask.CPU
		want.mem += j.Ask.MemMB
		want.disk += j.Ask.DiskMB
	}
	if len(waiting) > 0 && (want.cpu > free.cpu+1e-9 || want.mem > free.mem || want.disk > free.disk) {
		open(AlertOverloaded, AlertOverloaded, "",
			fmt.Sprintf("%d queued jobs ask for cpu=%g mem=%dMB disk=%dMB, only cpu=%g mem=%dMB disk=%dMB is free: add a VM",
				len(waiting), want.cpu, want.mem, want.disk, free.cpu, free.mem, free.disk))
	}
	return alerts, next
}

func freeCapacity(hosts []Host, active []Job, oc float64) usage {
	var u usage
	byName := map[string]bool{}
	for _, h := range hosts {
		if h.Disabled {
			continue
		}
		byName[h.Name] = true
		u.cpu += h.CPU * oc
		u.mem += int64(float64(h.MemMB) * oc)
		u.disk += h.DiskMB
	}
	for _, j := range active {
		if byName[j.Host] {
			u.cpu -= j.Ask.CPU
			u.mem -= j.Ask.MemMB
			u.disk -= j.Ask.DiskMB
		}
	}
	u.cpu, u.mem, u.disk = max(u.cpu, 0), max(u.mem, 0), max(u.disk, 0)
	return u
}
