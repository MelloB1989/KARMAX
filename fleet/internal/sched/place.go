package sched

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"
)

// Placement puts one queued job on a host.
type Placement struct {
	Job  string
	Host string
}

// Unplaced is a job left in the queue, and why.
type Unplaced struct {
	Job    string
	Reason string
	Cause  string // one of the Cause constants
}

// Why a job was left unplaced.
const (
	CauseRoom     = "room"      // no enabled host has room for it now
	CauseHeld     = "held"      // its hosts are held for a job that has waited longer
	CauseDisabled = "disabled"  // only disabled hosts could ever fit it
	CauseTaskCap  = "task_cap"  // its task is at MaxPerTask
	CauseAgentCap = "agent_cap" // its agent is at MaxPerAgent
	CauseTooBig   = "too_big"   // no host, enabled or not, could ever fit it
)

// Capacity reports whether the job waits for lack of room, as opposed to a cap.
func (u Unplaced) Capacity() bool {
	return u.Cause == CauseRoom || u.Cause == CauseHeld || u.Cause == CauseDisabled
}

// Keep is a host kept for a job that has waited too long: nothing starts there that would delay it.
type Keep struct {
	Job   string
	Host  string
	Since time.Time
}

// Past is what earlier rounds left behind for this one.
type Past struct {
	Served map[string]time.Time // when a job of each project last started
	Keeps  []Keep               // the last Plan's
}

// Plan is the result of one placement round.
type Plan struct {
	Placed    []Placement
	Waiting   []Unplaced // fit somewhere, but not now
	NeverFits []Unplaced // ask exceeds every host, disabled ones included
	Keeps     []Keep     // the hosts kept in this round, also for a job it placed
}

type usage struct {
	cpu       float64
	mem, disk int64
	jobs      int
}

func (u *usage) add(a Ask) {
	u.cpu += a.CPU
	u.mem += a.MemMB
	u.disk += a.DiskMB
	u.jobs++
}

func (u *usage) drop(a Ask) {
	u.cpu -= a.CPU
	u.mem -= a.MemMB
	u.disk -= a.DiskMB
	u.jobs--
}

// kept is a host's keep during a round.
type kept struct {
	Keep
	free time.Time // when the job is expected to fit there
	sure bool      // free rests on known usual times alone
}

// admits reports whether j may start on the kept host: it is the job the host is kept for, or it usually ends before
// that one can start.
func (k *kept) admits(j Job, now time.Time) bool {
	return k == nil || k.Job == j.ID || k.sure && j.Usual > 0 && !now.Add(j.Usual).After(k.free)
}

// Place chooses a host for each queued job that fits now. active are the
// jobs already holding hosts (placing or running); queue is everything
// waiting. The result is deterministic for the same input.
//
// A job that does not fit lets later ones pass. Once the first such job has
// waited StarveAfter, the host that is free for it first is kept for it, until
// it starts. One job at a time has a host kept, unless another can use none
// of the kept hosts: else a long queue would keep every host.
func Place(cfg Config, hosts []Host, active, queue []Job, past Past, now time.Time) Plan {
	oc := cfg.overcommit()
	idx := make(map[string]int, len(hosts))
	for i, h := range hosts {
		idx[h.Name] = i
	}
	used := make([]usage, len(hosts))
	on := make([][]Job, len(hosts))
	perTask, perAgent := map[string]int{}, map[string]int{}
	for _, j := range active {
		if i, ok := idx[j.Host]; ok {
			used[i].add(j.Ask)
			on[i] = append(on[i], j)
		}
		perTask[j.Task]++
		perAgent[j.Agent]++
	}
	capped := func(j Job) (cause, reason string) {
		switch {
		case cfg.MaxPerTask > 0 && perTask[j.Task] >= cfg.MaxPerTask:
			return CauseTaskCap, fmt.Sprintf("task %s is at its limit of %d jobs", j.Task, cfg.MaxPerTask)
		case cfg.MaxPerAgent > 0 && perAgent[j.Agent] >= cfg.MaxPerAgent:
			return CauseAgentCap, fmt.Sprintf("agent %s is at its limit of %d jobs", j.Agent, cfg.MaxPerAgent)
		}
		return "", ""
	}
	// could lists the enabled hosts that fit j when empty; ever is also true for a disabled one.
	could := func(j Job) (is []int, ever bool) {
		for i, h := range hosts {
			if fitsEver(h, j.Ask, oc) && (h.Until.IsZero() || !now.Add(j.Ask.Timeout).After(h.Until)) {
				ever = true
				if !h.Disabled {
					is = append(is, i)
				}
			}
		}
		return is, ever
	}

	order := turns(Order(cfg, queue, now), past.Served, now)
	var plan Plan
	keeps := make([]*kept, len(hosts))
	keep := func(k Keep, i int, j Job) {
		free, sure := freeAt(hosts[i], used[i], on[i], j.Ask, oc, now)
		keeps[i] = &kept{k, free, sure}
		plan.Keeps = append(plan.Keeps, k)
	}
	for _, k := range past.Keeps {
		at := slices.IndexFunc(order, func(j Job) bool { return j.ID == k.Job })
		if at < 0 {
			continue
		}
		j := order[at]
		if cause, _ := capped(j); cause != "" {
			continue
		}
		is, _ := could(j)
		if i, ok := idx[k.Host]; ok && slices.Contains(is, i) && keeps[i] == nil {
			keep(k, i, j)
			order = slices.Insert(slices.Delete(order, at, at+1), 0, j) // it goes first, or its host is kept for nothing
		}
	}
	type young struct {
		ask Ask
		is  []int
	}
	var ahead []young // jobs before this one that have no room either, and have not waited long
	for _, j := range order {
		if cause, _ := capped(j); cause != "" {
			continue
		}
		is, _ := could(j)
		if len(is) == 0 || slices.ContainsFunc(is, func(i int) bool {
			_, ok := score(hosts[i], used[i], j.Ask, oc)
			return ok || keeps[i] != nil
		}) {
			continue
		}
		if j.Queued.IsZero() || now.Sub(j.Queued) < cfg.starveAfter() {
			ahead = append(ahead, young{j.Ask, is})
			continue
		}
		// Where one before it needs as much, no smaller job passes this one: it only waits for its turn.
		if slices.ContainsFunc(ahead, func(y young) bool {
			return y.ask.CPU >= j.Ask.CPU && y.ask.MemMB >= j.Ask.MemMB && y.ask.DiskMB >= j.Ask.DiskMB &&
				!slices.ContainsFunc(is, func(i int) bool { return !slices.Contains(y.is, i) })
		}) {
			continue
		}
		first := slices.MinFunc(is, func(a, b int) int {
			x, _ := freeAt(hosts[a], used[a], on[a], j.Ask, oc, now)
			y, _ := freeAt(hosts[b], used[b], on[b], j.Ask, oc, now)
			return cmp.Or(x.Compare(y), strings.Compare(hosts[a].Name, hosts[b].Name))
		})
		keep(Keep{j.ID, hosts[first].Name, now}, first, j)
	}

	wait := func(j Job, cause, reason string) {
		plan.Waiting = append(plan.Waiting, Unplaced{j.ID, reason, cause})
	}
	for _, j := range order {
		is, ever := could(j)
		if !ever {
			plan.NeverFits = append(plan.NeverFits, Unplaced{j.ID, "no host can ever fit " + describe(j.Ask), CauseTooBig})
			continue
		}
		if cause, reason := capped(j); cause != "" {
			wait(j, cause, reason)
			continue
		}
		if len(is) == 0 {
			wait(j, CauseDisabled, "only a disabled host can fit "+describe(j.Ask))
			continue
		}
		best, bestScore := -1, 0.0
		near, nearScore := -1, 0.0
		var own, other *kept // the keep for this job, and one that keeps it from a host with room
		for _, i := range is {
			if keeps[i] != nil && keeps[i].Job == j.ID {
				own = keeps[i]
			}
			s, ok := score(hosts[i], used[i], j.Ask, oc)
			switch {
			case !ok:
				if near < 0 || s > nearScore || (s == nearScore && hosts[i].Name < hosts[near].Name) {
					near, nearScore = i, s
				}
			case !keeps[i].admits(j, now):
				other = keeps[i]
			case best < 0 || s < bestScore || (s == bestScore && hosts[i].Name < hosts[best].Name):
				best, bestScore = i, s
			}
		}
		switch {
		case best >= 0:
			used[best].add(j.Ask)
			perTask[j.Task]++
			perAgent[j.Agent]++
			plan.Placed = append(plan.Placed, Placement{j.ID, hosts[best].Name})
		case own != nil:
			i := idx[own.Host]
			wait(j, CauseRoom, fmt.Sprintf("%s, %s is kept for it from %s", needs(hosts[i], used[i], j.Ask, oc), own.Host,
				own.Since.In(now.Location()).Format("15:04")))
		case other != nil:
			wait(j, CauseHeld, fmt.Sprintf("%s is kept for job %s, which has waited longer than %s", other.Host, other.Job, minutes(cfg.starveAfter())))
		default:
			wait(j, CauseRoom, needs(hosts[near], used[near], j.Ask, oc)+", no host has that free now")
		}
	}
	return plan
}

// freeAt is when a fits host h, as the jobs on it end: now when it fits already. A job without a usual time counts until
// its timeout; one that has run past its usual time, for as long again as it is late. sure is false when either is waited
// for.
func freeAt(h Host, u usage, on []Job, a Ask, oc float64, now time.Time) (at time.Time, sure bool) {
	type end struct {
		at   time.Time
		sure bool
		ask  Ask
	}
	ends := make([]end, 0, len(on))
	for _, j := range on {
		last := j.Started.Add(j.Ask.Timeout)
		e := end{last, false, j.Ask}
		if j.Usual > 0 {
			e.at, e.sure = j.Started.Add(j.Usual), true
			if late := now.Sub(e.at); late >= 0 {
				e.at, e.sure = now.Add(late), false
				if last.Before(e.at) {
					e.at = last
				}
			}
		}
		if e.at.Before(now) {
			e.at = now
		}
		ends = append(ends, e)
	}
	slices.SortStableFunc(ends, func(x, y end) int { return x.at.Compare(y.at) })
	at, sure = now, true
	for _, e := range ends {
		if _, ok := score(h, u, a, oc); ok {
			break
		}
		u.drop(e.ask)
		at, sure = e.at, sure && e.sure
	}
	return at, sure
}

// turns lets the projects take turns, the one served longest ago first; each project's jobs keep their order. A job
// without a project goes before the projects' only when it has waited a minute longer than all that are left of them.
func turns(order []Job, served map[string]time.Time, now time.Time) []Job {
	var names []string
	var loose []Job
	of := map[string][]Job{}
	last := map[string]time.Time{}
	for _, j := range order {
		if j.Project == "" {
			loose = append(loose, j)
			continue
		}
		if of[j.Project] == nil {
			names = append(names, j.Project)
			last[j.Project] = served[j.Project]
		}
		of[j.Project] = append(of[j.Project], j)
	}
	out := make([]Job, 0, len(order))
	for len(names) > 0 {
		next, oldest := 0, of[names[0]][0].Queued
		for i, n := range names[1:] {
			if last[n].Before(last[names[next]]) { // a tie goes to the project whose first job comes first in order
				next = i + 1
			}
			if q := of[n][0].Queued; q.Before(oldest) {
				oldest = q
			}
		}
		if len(loose) > 0 && loose[0].Queued.Add(time.Minute).Before(oldest) {
			out, loose = append(out, loose[0]), loose[1:]
			continue
		}
		n := names[next]
		out = append(out, of[n][0])
		last[n] = now.Add(time.Duration(len(out))) // after every project served before it
		if of[n] = of[n][1:]; len(of[n]) == 0 {
			names = slices.Delete(names, next, next+1)
		}
	}
	return append(out, loose...)
}

// needs says what of h the ask lacks, as "needs 6 of 7 processors".
func needs(h Host, u usage, a Ask, oc float64) string {
	const eps = 1e-9
	var lacks []string
	if c := h.CPU * oc; c > 0 && u.cpu+a.CPU > c+eps {
		lacks = append(lacks, fmt.Sprintf("%g of %g processors", a.CPU, c))
	}
	if m := float64(h.MemMB) * oc; m > 0 && float64(u.mem+a.MemMB) > m+eps {
		lacks = append(lacks, fmt.Sprintf("%.4g of %.4g GB memory", float64(a.MemMB)/1024, m/1024))
	}
	if h.DiskMB > 0 && u.disk+a.DiskMB > h.DiskMB {
		lacks = append(lacks, fmt.Sprintf("%.4g of %.4g GB disk", float64(a.DiskMB)/1024, float64(h.DiskMB)/1024))
	}
	if h.MaxJobs > 0 && u.jobs >= h.MaxJobs {
		lacks = append(lacks, fmt.Sprintf("1 of %d places for jobs", h.MaxJobs))
	}
	return "needs " + strings.Join(lacks, " and ")
}

func minutes(d time.Duration) string { return fmt.Sprintf("%g minutes", d.Minutes()) }

// Order sorts the queue by aged priority, then age, then ID.
func Order(cfg Config, queue []Job, now time.Time) []Job {
	step := cfg.agingStep()
	type ranked struct {
		j    Job
		prio int64
	}
	rs := make([]ranked, len(queue))
	for i, j := range queue {
		p := int64(j.Priority)
		if !j.Queued.IsZero() && now.After(j.Queued) {
			p += int64(now.Sub(j.Queued) / step)
		}
		rs[i] = ranked{j, p}
	}
	sort.SliceStable(rs, func(a, b int) bool {
		x, y := rs[a], rs[b]
		if x.prio != y.prio {
			return x.prio > y.prio
		}
		if !x.j.Queued.Equal(y.j.Queued) {
			return x.j.Queued.Before(y.j.Queued)
		}
		return x.j.ID < y.j.ID
	})
	out := make([]Job, len(rs))
	for i, r := range rs {
		out[i] = r.j
	}
	return out
}

// fitsEver reports whether the job fits an empty h; it ignores Disabled.
func fitsEver(h Host, a Ask, oc float64) bool {
	if !labelsMatch(h.Labels, a.Labels) {
		return false
	}
	_, ok := score(h, usage{}, a, oc)
	return ok
}

// score is the share left of the host's scarcest tracked resource once the
// job is placed; the lowest score is the tightest fit. When the job does not
// fit, ok is false and the score is negative, nearest zero for the host
// closest to fitting it. A capacity of 0 is untracked.
func score(h Host, u usage, a Ask, oc float64) (s float64, ok bool) {
	const eps = 1e-9
	s, ok = 1.0, true
	for _, r := range [][3]float64{
		{h.CPU * oc, u.cpu, a.CPU},
		{float64(h.MemMB) * oc, float64(u.mem), float64(a.MemMB)},
		{float64(h.DiskMB), float64(u.disk), float64(a.DiskMB)},
	} {
		if r[0] <= 0 {
			continue
		}
		left := r[0] - r[1] - r[2]
		if left < -eps {
			ok = false
		}
		s = min(s, left/r[0])
	}
	if h.MaxJobs > 0 && u.jobs >= h.MaxJobs {
		ok = false
	}
	return s, ok
}

func labelsMatch(have, want map[string]string) bool {
	for k, v := range want {
		if hv, ok := have[k]; !ok || hv != v {
			return false
		}
	}
	return true
}

func describe(a Ask) string {
	s := fmt.Sprintf("cpu=%g mem=%dMB disk=%dMB", a.CPU, a.MemMB, a.DiskMB)
	if len(a.Labels) > 0 {
		var kv []string
		for _, k := range slices.Sorted(maps.Keys(a.Labels)) {
			kv = append(kv, k+"="+a.Labels[k])
		}
		s += " labels=" + strings.Join(kv, ",")
	}
	return s
}
