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
	// Unstable is the cases whose repeated runs disagreed: the builder is
	// not deterministic for them.
	Unstable []string `json:"unstable,omitempty"`
	// Required is the needed facts that reached the prompt, by category.
	Required map[string]Ratio `json:"required,omitempty"`
	// Misses is every needed fact that did not, as "case/fact", by
	// category then reason (MissReasons).
	Misses map[string]map[string][]string `json:"misses,omitempty"`
}

// Ratio is Hit of Total.
type Ratio struct {
	Hit   int `json:"hit"`
	Total int `json:"total"`
}

// ErrSkip wraps the reason a surface cannot run yet.
type ErrSkip struct{ Reason string }

func (e ErrSkip) Error() string { return "skipped: " + e.Reason }

// present reports whether needle is in text, ignoring case and spacing.
func present(text, needle string) bool {
	return strings.Contains(normalise(text), normalise(needle))
}

// withoutQuestion is text, normalised, with every echo of question removed.
func withoutQuestion(text, question string) string {
	text = normalise(text)
	if q := normalise(question); q != "" {
		text = strings.ReplaceAll(text, q, " ")
	}
	return text
}

func normalise(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// outcome is how one case went in one build.
type outcome struct {
	// misses is why each missing needed fact is missing, by fact id.
	misses                          map[string]string
	err                             bool
	tokens                          int
	hit, missing                    int
	leaked, stale, offered, counted bool
}

// judge scores one prompt against one case. The text is not kept.
//
// The question itself is taken out of the text first: a prompt that only
// echoes what was asked holds no fact.
func judge(s *Set, c Case, text string, tr *Trace) outcome {
	o := outcome{tokens: (len(text) + 3) / 4}
	text = withoutQuestion(text, c.Question)
	for _, id := range c.MustHave {
		f, _ := s.fact(id)
		if present(text, f.needle()) {
			o.hit++
		} else {
			o.missing++
			if o.misses == nil {
				o.misses = map[string]string{}
			}
			o.misses[id] = tr.missReason(f.needle())
		}
	}
	for _, id := range c.MustNot {
		f, _ := s.fact(id)
		if !present(text, f.needle()) {
			continue
		}
		o.offered = true
		if f.SupersededBy != "" {
			o.stale = true
		} else if !c.Abstain {
			o.leaked = true
		}
	}
	return o
}

// worst merges two outcomes of the same case: a fact leaked in any run
// leaked, and a needed fact missing in any run was missing.
func worst(a, b outcome) outcome {
	if b.missing > a.missing {
		a.hit, a.missing, a.misses = b.hit, b.missing, b.misses
	}
	a.err = a.err || b.err
	a.leaked = a.leaked || b.leaked
	a.stale = a.stale || b.stale
	a.offered = a.offered || b.offered
	if b.tokens > a.tokens {
		a.tokens = b.tokens
	}
	return a
}

// scoreSurface runs build on every case, repeat times, and scores the text it
// returns; a case is judged by its worst run. The text is dropped as soon as
// it is judged. A case whose runs disagree is listed as unstable.
func scoreSurface(s *Set, name string, repeat int, build func(Case) (string, *Trace, error)) SurfaceResult {
	if repeat < 1 {
		repeat = 1
	}
	r := SurfaceResult{Name: name, Failing: map[string][]string{}, ByCategory: map[string]map[string][]string{},
		Required: map[string]Ratio{}, Misses: map[string]map[string][]string{}}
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
		var o outcome
		unstable := false
		for i := 0; i < repeat; i++ {
			text, tr, err := build(c)
			var skip ErrSkip
			if errors.As(err, &skip) {
				return SurfaceResult{Name: name, Skip: skip.Reason}
			}
			one := outcome{err: true}
			if err == nil {
				one = judge(s, c, text, tr)
			}
			if i == 0 {
				o = one
				continue
			}
			if one.err != o.err || one.missing != o.missing || one.leaked != o.leaked || one.stale != o.stale || one.offered != o.offered {
				unstable = true
			}
			o = worst(o, one)
		}
		sc.Cases++
		if unstable {
			r.Unstable = append(r.Unstable, c.ID)
		}
		if o.err {
			sc.Errors++
			fail(c, MetricError)
			continue
		}
		tokens = append(tokens, o.tokens)
		sc.RequiredTotal += len(c.MustHave)
		sc.RequiredHit += o.hit
		if len(c.MustHave) > 0 {
			rc := r.Required[c.Category]
			rc.Hit += o.hit
			rc.Total += len(c.MustHave)
			r.Required[c.Category] = rc
		}
		if o.missing > 0 {
			fail(c, MetricRequired)
			for _, id := range sortedKeys(o.misses) {
				why := o.misses[id]
				if r.Misses[c.Category] == nil {
					r.Misses[c.Category] = map[string][]string{}
				}
				r.Misses[c.Category][why] = append(r.Misses[c.Category][why], c.ID+"/"+id)
			}
		}
		if o.leaked {
			sc.Forbidden++
			fail(c, MetricForbidden)
		}
		if o.stale {
			sc.Superseded++
			fail(c, MetricSuperseded)
		}
		if c.Abstain {
			sc.AbstainTotal++
			if o.offered {
				fail(c, MetricAbstain)
			} else {
				sc.AbstainOK++
			}
		}
		if c.Category == CatVisibility && c.Pair != "" && len(c.MustHave) > 0 {
			sc.WithheldTotal++
			if o.missing > 0 {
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
