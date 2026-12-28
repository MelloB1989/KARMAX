package sched

import (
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

// Plan is the result of one placement round.
type Plan struct {
	Placed    []Placement
	Waiting   []Unplaced // fit somewhere, but not now
	NeverFits []Unplaced // ask exceeds every host, disabled ones included
}

type usage struct {
	cpu       float64
	mem, disk int64
}

func (u *usage) add(a Ask) {
	u.cpu += a.CPU
	u.mem += a.MemMB
	u.disk += a.DiskMB
}

// Place chooses a host for each queued job that fits now. active are the
// jobs already holding hosts (placing or running); queue is everything
// waiting. The result is deterministic for the same input.
func Place(cfg Config, hosts []Host, active, queue []Job, now time.Time) Plan {
	oc := cfg.overcommit()
	idx := make(map[string]int, len(hosts))
	for i, h := range hosts {
		idx[h.Name] = i
	}
	used := make([]usage, len(hosts))
	perTask, perAgent := map[string]int{}, map[string]int{}
	for _, j := range active {
		if i, ok := idx[j.Host]; ok {
			used[i].add(j.Ask)
		}
		perTask[j.Task]++
		perAgent[j.Agent]++
	}

	order := Order(cfg, queue, now)
	blocked := make([]bool, len(hosts))
	var plan Plan
	ever := make([]int, 0, len(hosts))
	wait := func(j Job, cause, reason string) {
		plan.Waiting = append(plan.Waiting, Unplaced{j.ID, reason, cause})
	}
	for _, j := range order {
		ever = ever[:0]
		anyEver := false
		for i, h := range hosts {
			if fitsEver(h, j.Ask, oc) && (h.Until.IsZero() || !now.Add(j.Ask.Timeout).After(h.Until)) {
				anyEver = true
				if !h.Disabled {
					ever = append(ever, i)
				}
			}
		}
		switch {
		case !anyEver:
			plan.NeverFits = append(plan.NeverFits, Unplaced{j.ID, "no host can ever fit " + describe(j.Ask), CauseTooBig})
			continue
		case cfg.MaxPerTask > 0 && perTask[j.Task] >= cfg.MaxPerTask:
			wait(j, CauseTaskCap, fmt.Sprintf("task %s is at its limit of %d jobs", j.Task, cfg.MaxPerTask))
			continue
		case cfg.MaxPerAgent > 0 && perAgent[j.Agent] >= cfg.MaxPerAgent:
			wait(j, CauseAgentCap, fmt.Sprintf("agent %s is at its limit of %d jobs", j.Agent, cfg.MaxPerAgent))
			continue
		case len(ever) == 0:
			wait(j, CauseDisabled, "only a disabled host can fit "+describe(j.Ask))
			continue
		}
		best, bestScore, held := -1, 0.0, false
		cand, candScore := -1, 0.0
		for _, i := range ever {
			s, ok := score(hosts[i], used[i], j.Ask, oc)
			if blocked[i] {
				held = held || ok
				continue
			}
			if !ok {
				if cand < 0 || s > candScore || (s == candScore && hosts[i].Name < hosts[cand].Name) {
					cand, candScore = i, s
				}
				continue
			}
			if best < 0 || s < bestScore || (s == bestScore && hosts[i].Name < hosts[best].Name) {
				best, bestScore = i, s
			}
		}
		if best < 0 {
			if held {
				wait(j, CauseHeld, "held for a job that has waited longer")
			} else {
				wait(j, CauseRoom, "no host has room for "+describe(j.Ask))
			}
			// A starving job keeps the host nearest to fitting it from smaller jobs.
			if cand >= 0 && !j.Queued.IsZero() && now.Sub(j.Queued) >= cfg.starveAfter() {
				blocked[cand] = true
			}
			continue
		}
		used[best].add(j.Ask)
		perTask[j.Task]++
		perAgent[j.Agent]++
		plan.Placed = append(plan.Placed, Placement{j.ID, hosts[best].Name})
	}
	return plan
}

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
