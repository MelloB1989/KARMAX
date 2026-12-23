package contextbench

import (
	"fmt"
	"sort"
	"strings"
)

// Change is one score that moved between two runs.
type Change struct {
	Surface string  `json:"surface"`
	Metric  string  `json:"metric"`
	Before  float64 `json:"before"`
	After   float64 `json:"after"`
	Worse   bool    `json:"worse"`
}

// Diff is what got better or worse between two runs.
type Diff struct {
	Changes []Change `json:"changes"`
	// NewFailures and Fixed are "metric:case" by surface.
	NewFailures map[string][]string `json:"new_failures,omitempty"`
	Fixed       map[string][]string `json:"fixed,omitempty"`
	// Gone are surfaces that ran before and are skipped or missing now.
	Gone []string `json:"gone,omitempty"`
}

// Worse reports whether anything got worse.
func (d Diff) Worse() bool {
	if len(d.Gone) > 0 {
		return true
	}
	for _, c := range d.Changes {
		if c.Worse {
			return true
		}
	}
	for _, ids := range d.NewFailures {
		if len(ids) > 0 {
			return true
		}
	}
	return false
}

// metricValue is one score, and whether a higher value is better.
type metricValue struct {
	name   string
	value  float64
	higher bool
}

func values(s Scores) []metricValue {
	return []metricValue{
		{MetricForbidden, float64(s.Forbidden), false},
		{MetricRequired, s.RequiredPct(), true},
		{MetricSuperseded, float64(s.Superseded), false},
		{MetricAbstain, s.AbstainPct(), true},
		{MetricWithheld, s.WithheldPct(), false},
		{MetricError, float64(s.Errors), false},
	}
}

// Compare lists every score that moved from before to after, and the cases
// that started or stopped failing. A case before marked unstable is a known
// coin flip: its failing again is not news.
//
// Runs on different memory backends measure different things; comparing them
// is refused.
func Compare(before, after *Result) (Diff, error) {
	if before.backend() != after.backend() {
		return Diff{}, fmt.Errorf("refusing to compare a %s run with a %s run", before.backend(), after.backend())
	}
	d := Diff{NewFailures: map[string][]string{}, Fixed: map[string][]string{}}
	now := map[string]SurfaceResult{}
	for _, s := range after.Surfaces {
		now[s.Name] = s
	}
	for _, b := range before.Surfaces {
		a, ok := now[b.Name]
		if b.Skip != "" {
			continue
		}
		if !ok || a.Skip != "" {
			d.Gone = append(d.Gone, b.Name)
			continue
		}
		bv, av := values(b.Scores), values(a.Scores)
		for i := range bv {
			if bv[i].value == av[i].value {
				continue
			}
			worse := av[i].value < bv[i].value
			if !bv[i].higher {
				worse = !worse
			}
			d.Changes = append(d.Changes, Change{Surface: b.Name, Metric: bv[i].name,
				Before: bv[i].value, After: av[i].value, Worse: worse})
		}
		was, is := failSet(b.Failing), failSet(a.Failing)
		flaky := map[string]bool{}
		for _, id := range b.Unstable {
			flaky[id] = true
		}
		for k := range is {
			if !was[k] && !flaky[k[strings.Index(k, ":")+1:]] {
				d.NewFailures[b.Name] = append(d.NewFailures[b.Name], k)
			}
		}
		for k := range was {
			if !is[k] {
				d.Fixed[b.Name] = append(d.Fixed[b.Name], k)
			}
		}
		sort.Strings(d.NewFailures[b.Name])
		sort.Strings(d.Fixed[b.Name])
	}
	return d, nil
}

func failSet(m map[string][]string) map[string]bool {
	out := map[string]bool{}
	for metric, ids := range m {
		for _, id := range ids {
			out[metric+":"+id] = true
		}
	}
	return out
}
