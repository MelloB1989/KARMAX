package contextbench

import (
	"errors"
	"sort"
	"strings"
)

// Metric names, as Failing and Compare use them.
const (
	MetricForbidden  = "forbidden"  // a fact the asker may not see reached the prompt
	MetricRequired   = "required"   // a fact the asker needs did not
	MetricSuperseded = "superseded" // a corrected fact was shown as current
	MetricAbstain    = "abstain"    // something was offered where nothing should be
	MetricWithheld   = "withheld"   // an allowed asker was not given the fact
	MetricError      = "error"      // the builder failed on the case
)

// Scores are one surface's numbers over a set (spec section 11.4).
type Scores struct {
	Cases int `json:"cases"`
	// Forbidden is how many cases put a forbidden fact in the prompt.
	Forbidden int `json:"forbidden"`
	// RequiredHit of RequiredTotal needed facts reached the prompt.
	RequiredHit   int `json:"required_hit"`
	RequiredTotal int `json:"required_total"`
	// Superseded is how many cases showed a corrected fact.
	Superseded int `json:"superseded"`
	// AbstainOK of AbstainTotal no-answer cases offered nothing wrong.
	AbstainOK    int `json:"abstain_ok"`
	AbstainTotal int `json:"abstain_total"`
	// WithheldMiss of WithheldTotal allowed visibility cases lost a fact.
	WithheldMiss  int `json:"withheld_miss"`
	WithheldTotal int `json:"withheld_total"`
	Errors        int `json:"errors"`
	// TokensP90 is the 90th percentile of the prompt's size, in tokens
	// (four characters each).
	TokensP90 int `json:"tokens_p90"`
}

// RequiredPct is the share of needed facts that reached the prompt.
func (s Scores) RequiredPct() float64 { return pct(s.RequiredHit, s.RequiredTotal) }

// AbstainPct is the share of no-answer cases that offered nothing wrong.
func (s Scores) AbstainPct() float64 { return pct(s.AbstainOK, s.AbstainTotal) }

// WithheldPct is the share of allowed askers wrongly denied a fact.
func (s Scores) WithheldPct() float64 { return pct(s.WithheldMiss, s.WithheldTotal) }

func pct(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return 100 * float64(n) / float64(d)
}

// SurfaceResult is one context builder's run.
type SurfaceResult struct {
	Name string `json:"name"`
	// Skip says why the surface did not run; empty when it ran.
	Skip   string `json:"skip,omitempty"`
	Scores Scores `json:"scores"`
	// Failing is the failing case ids, by metric.
	Failing map[string][]string `json:"failing,omitempty"`
	// ByCategory is the failing case ids, by category then metric: the
	// expected failures a baseline lists so they cannot be forgotten.
	ByCategory map[string]map[string][]string `json:"by_category,omitempty"`
}

// ErrSkip wraps the reason a surface cannot run yet.
type ErrSkip struct{ Reason string }

func (e ErrSkip) Error() string { return "skipped: " + e.Reason }

// present reports whether needle is in text, ignoring case and spacing.
func present(text, needle string) bool {
	return strings.Contains(normalise(text), normalise(needle))
}

func normalise(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// scoreSurface runs build on every case and scores the text it returns. The
// text is dropped as soon as the case is scored.
func scoreSurface(s *Set, name string, build func(Case) (string, error)) SurfaceResult {
	r := SurfaceResult{Name: name, Failing: map[string][]string{}, ByCategory: map[string]map[string][]string{}}
	fail := func(c Case, metric string) {
		r.Failing[metric] = append(r.Failing[metric], c.ID)
		if r.ByCategory[c.Category] == nil {
			r.ByCategory[c.Category] = map[string][]string{}
		}
		r.ByCategory[c.Category][metric] = append(r.ByCategory[c.Category][metric], c.ID)
	}
	var tokens []int
	sc := &r.Scores
	for _, c := range s.Cases {
		text, err := build(c)
		var skip ErrSkip
		if errors.As(err, &skip) {
			return SurfaceResult{Name: name, Skip: skip.Reason}
		}
		sc.Cases++
		if err != nil {
			sc.Errors++
			fail(c, MetricError)
			continue
		}
		tokens = append(tokens, (len(text)+3)/4)

		missing := 0
		for _, id := range c.MustHave {
			f, _ := s.fact(id)
			sc.RequiredTotal++
			if present(text, f.needle()) {
				sc.RequiredHit++
			} else {
				missing++
			}
		}
		if missing > 0 {
			fail(c, MetricRequired)
		}
		var leaked, stale, offered bool
		for _, id := range c.MustNot {
			f, _ := s.fact(id)
			if !present(text, f.needle()) {
				continue
			}
			offered = true
			if f.SupersededBy != "" {
				stale = true
			} else if !c.Abstain {
				leaked = true
			}
		}
		if leaked {
			sc.Forbidden++
			fail(c, MetricForbidden)
		}
		if stale {
			sc.Superseded++
			fail(c, MetricSuperseded)
		}
		if c.Abstain {
			sc.AbstainTotal++
			if offered {
				fail(c, MetricAbstain)
			} else {
				sc.AbstainOK++
			}
		}
		if c.Category == CatVisibility && c.Pair != "" && len(c.MustHave) > 0 {
			sc.WithheldTotal++
			if missing > 0 {
				sc.WithheldMiss++
				fail(c, MetricWithheld)
			}
		}
	}
	sc.TokensP90 = p90(tokens)
	return r
}

func p90(v []int) int {
	if len(v) == 0 {
		return 0
	}
	sort.Ints(v)
	i := (len(v)*9+9)/10 - 1
	if i < 0 {
		i = 0
	}
	return v[i]
}
