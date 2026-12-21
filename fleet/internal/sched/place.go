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
}

// Plan is the result of one placement round.
type Plan struct {
	Placed    []Placement
	Waiting   []Unplaced // fit somewhere, but not now
	NeverFits []Unplaced // ask exceeds every enabled host
}

type usage struct {
	cpu       float64
	mem, disk int64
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
			used[i].cpu += j.Ask.CPU
			used[i].mem += j.Ask.MemMB
			used[i].disk += j.Ask.DiskMB
		}
		perTask[j.Task]++
		perAgent[j.Agent]++
	}

	order := Order(cfg, queue, now)
	blocked := make([]bool, len(hosts))
	var plan Plan
	ever := make([]int, 0, len(hosts))
	for _, j := range order {
		ever = ever[:0]
		for i, h := range hosts {
			if fitsEver(h, j.Ask, oc) {
				ever = append(ever, i)
			}
		}
		if len(ever) == 0 {
			plan.NeverFits = append(plan.NeverFits, Unplaced{j.ID, "no host can ever fit " + describe(j.Ask)})
			continue
		}
		if cfg.MaxPerTask > 0 && perTask[j.Task] >= cfg.MaxPerTask {
			plan.Waiting = append(plan.Waiting, Unplaced{j.ID, fmt.Sprintf("task %s is at its limit of %d jobs", j.Task, cfg.MaxPerTask)})
			continue
		}
		if cfg.MaxPerAgent > 0 && perAgent[j.Agent] >= cfg.MaxPerAgent {
			plan.Waiting = append(plan.Waiting, Unplaced{j.ID, fmt.Sprintf("agent %s is at its limit of %d jobs", j.Agent, cfg.MaxPerAgent)})
			continue
		}
		best, bestScore, held := -1, 0.0, false
		for _, i := range ever {
			if blocked[i] {
				held = true
				continue
			}
			s, ok := score(hosts[i], used[i], j.Ask, oc)
			if !ok {
				continue
			}
			if best < 0 || s < bestScore || (s == bestScore && hosts[i].Name < hosts[best].Name) {
				best, bestScore = i, s
			}
		}
		if best < 0 {
			reason := "no host has room for " + describe(j.Ask)
			if held {
				reason = "held for a job that has waited longer"
			}
			plan.Waiting = append(plan.Waiting, Unplaced{j.ID, reason})
			// A starving job keeps its hosts from smaller jobs until it fits.
			if !j.Queued.IsZero() && now.Sub(j.Queued) >= cfg.starveAfter() {
				for _, i := range ever {
					blocked[i] = true
				}
			}
			continue
		}
		used[best].cpu += j.Ask.CPU
		used[best].mem += j.Ask.MemMB
		used[best].disk += j.Ask.DiskMB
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

func fitsEver(h Host, a Ask, oc float64) bool {
	if h.Disabled || !labelsMatch(h.Labels, a.Labels) {
		return false
	}
	return a.CPU <= h.CPU*oc && float64(a.MemMB) <= float64(h.MemMB)*oc && a.DiskMB <= h.DiskMB
}

// score is the share left of the host's scarcest resource once the job is
// placed; the lowest score is the tightest fit.
func score(h Host, u usage, a Ask, oc float64) (float64, bool) {
	cpuCap, memCap, diskCap := h.CPU*oc, float64(h.MemMB)*oc, float64(h.DiskMB)
	cpuLeft := cpuCap - u.cpu - a.CPU
	memLeft := memCap - float64(u.mem+a.MemMB)
	diskLeft := diskCap - float64(u.disk+a.DiskMB)
	const eps = 1e-9
	if cpuLeft < -eps || memLeft < -eps || diskLeft < -eps {
		return 0, false
	}
	s := 1.0
	for _, r := range [][2]float64{{cpuLeft, cpuCap}, {memLeft, memCap}, {diskLeft, diskCap}} {
		if r[1] > 0 {
			s = min(s, r[0]/r[1])
		}
	}
	return s, true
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
