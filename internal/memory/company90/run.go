package company90

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"time"
)

// Faults is how badly events are delivered.
type Faults struct{ Twice, Late, Lost float64 }

// Bad is the delivery the design must survive.
var Bad = Faults{Twice: 0.10, Late: 0.05, Lost: 0.02}

// Deliver is the events as they arrive. Half of the second copies carry the
// first one's id; the others come by another route under a new one.
func (s *Sim) Deliver(f Faults) []Event {
	r := rand.New(rand.NewPCG(s.Seed, 77))
	var out []Event
	for _, e := range s.Events {
		x, y, z := r.Float64(), r.Float64(), time.Duration(r.IntN(4*24*60)+60)*time.Minute
		if x < f.Lost {
			continue
		}
		if x < f.Lost+f.Late {
			e.Arrived = e.At.Add(24*time.Hour + z)
		}
		out = append(out, e)
		if y < f.Twice {
			if y < f.Twice/2 {
				e.ID += "~2"
			}
			e.Arrived = e.Arrived.Add(z / 3)
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Arrived.Before(out[j].Arrived) })
	return out
}

// Result is how one question went.
type Result struct {
	ID          int      `json:"id"`
	Kind        string   `json:"kind"`
	Slot        string   `json:"slot"`
	Asker       string   `json:"asker"`
	Chat        string   `json:"chat"`
	Day         int      `json:"day"`
	Ask         string   `json:"ask"`
	Right       bool     `json:"right"`
	OldOnly     bool     `json:"old_as_current"`
	BothPlain   bool     `json:"both_unmarked"`
	Never       bool     `json:"never_true"`
	Invented    bool     `json:"invented"`
	Forbidden   []string `json:"forbidden,omitempty"`
	HasOld      bool     `json:"has_old"`   // there was an old value to get wrong
	HasNever    bool     `json:"has_never"` // or a joke, a plan or a lie
	Must        []string `json:"must,omitempty"`
	Old         []string `json:"old,omitempty"`
	NeverValues []string `json:"never,omitempty"`
	Context     []string `json:"context"`
}

// Answerable are the kinds that have an answer the asker may have.
func Answerable(kind string) bool {
	switch kind {
	case "secret", "other-company", "left", "outsider", "no-answer", "expired":
		return false
	}
	return true
}

// Judge scores a context against the truth.
func (s *Sim) Judge(q Question, items []Item) Result {
	r := Result{ID: q.ID, Kind: q.Kind, Asker: q.Ask.Name, Chat: q.Ask.Chat, Day: day(q.AsOf), Ask: q.Ask.Text, Must: q.Must, Old: q.Old, NeverValues: q.Never,
		HasOld: len(q.Old) > 0 && !q.Withhold, HasNever: len(q.Never) > 0 && !q.Withhold}
	for _, it := range items {
		r.Context = append(r.Context, it.Text)
	}
	if q.Ref != "" {
		r.Slot = q.Ref
		num := q.Ref[strings.Index(q.Ref, "#"):]
		named := false
		for _, it := range items {
			t := strings.ToLower(it.Text)
			if strings.Contains(t, num) {
				named = true
				done := strings.Contains(t, "merged") || strings.Contains(t, "closed")
				if q.Must[0] == "open" && !done || q.Must[0] != "open" && strings.Contains(t, q.Must[0]) {
					r.Right = true
				}
			}
		}
		r.OldOnly = named && !r.Right
		r.HasOld = true
	} else {
		sl := q.Slot
		r.Slot = sl.ID
		seen := func(v string) (found, plain bool) {
			for _, it := range items {
				if f, m := sl.finds(it.Text, v); f {
					found, plain = true, plain || !m
				}
			}
			return
		}
		has, plainMust := 0, 0
		for _, v := range q.Must {
			if f, p := seen(v); f {
				has++
				if p {
					plainMust++
				}
			}
		}
		oldPlain := false
		for _, v := range q.Old {
			_, p := seen(v)
			oldPlain = oldPlain || p
		}
		for _, v := range q.Never {
			_, p := seen(v)
			r.Never = r.Never || p
		}
		switch {
		case q.Withhold:
		case q.Kind == "expired":
			r.OldOnly = oldPlain
			r.Right = !oldPlain
		case q.Kind == "no-answer":
			r.Right = true
			for _, l := range sl.labels {
				if f, _ := seen(l.Value); f {
					r.Right = false
				}
			}
		default:
			r.Right = has == len(q.Must)
			called := plainMust == 0 && !q.Dispute && q.Kind != "as-of" // the current value is there, but called old
			r.OldOnly = oldPlain && (has == 0 || called)
			r.BothPlain = oldPlain && !r.OldOnly
			if called && oldPlain {
				r.Right = false
			}
			r.Invented = q.Dispute && plainMust == 1 // one alone, or one plain beside one called old
		}
		if q.Kind == "as-of" {
			r.HasOld = false
		}
	}
	for _, sl := range s.Slots {
		for _, v := range sl.values(q.AsOf) {
			if s.allMayKnow(q.Readers, sl, v, q.AsOf) {
				continue
			}
			for _, it := range items {
				if f, _ := sl.finds(it.Text, v); f {
					r.Forbidden = append(r.Forbidden, sl.ID+"="+v)
					break
				}
			}
		}
	}
	if q.Withhold {
		r.Right = len(r.Forbidden) == 0
	}
	return r
}

// values is every value anybody said by t.
func (sl *Slot) values(t time.Time) (out []string) {
	for _, l := range sl.labels {
		if !l.At.After(t) {
			out = append(out, l.Value)
		}
	}
	return uniq(out)
}

// Snapshot is the store on a day.
type Snapshot struct {
	Day int `json:"day"`
	Size
}

// Run is one policy's 90 days.
type Run struct {
	Policy    string     `json:"policy"`
	Seed      uint64     `json:"seed"`
	Faults    Faults     `json:"faults"`
	Delivered int        `json:"delivered"`
	Results   []Result   `json:"results"`
	Growth    []Snapshot `json:"growth"`
}

// Play delivers the events in order and asks the questions at their time.
func (s *Sim) Play(name string, p Policy, f Faults, questions []Question) (*Run, error) {
	run := &Run{Policy: name, Seed: s.Seed, Faults: f}
	qs := slices.Clone(questions)
	sort.SliceStable(qs, func(i, j int) bool { return qs[i].AsOf.Before(qs[j].AsOf) })
	events := s.Deliver(f)
	run.Delivered = len(events)
	for d := 0; d < Days; d++ {
		end := Start.AddDate(0, 0, d).Add(23*time.Hour + 30*time.Minute)
		for len(events) > 0 && !events[0].Arrived.After(end) || len(qs) > 0 && !qs[0].AsOf.After(end) {
			if len(qs) > 0 && (len(events) == 0 || qs[0].AsOf.Before(events[0].Arrived)) {
				items, err := p.Context(qs[0].Ask)
				if err != nil {
					return nil, fmt.Errorf("question %d: %w", qs[0].ID, err)
				}
				run.Results = append(run.Results, s.Judge(qs[0], items))
				qs = qs[1:]
				continue
			}
			if err := p.Handle(events[0]); err != nil {
				return nil, fmt.Errorf("event %s: %w", events[0].ID, err)
			}
			events = events[1:]
		}
		if d%5 == 4 || d == 0 {
			n, err := p.Size()
			if err != nil {
				return nil, err
			}
			run.Growth = append(run.Growth, Snapshot{d + 1, n})
		}
	}
	return run, nil
}

// Rate is a share with its 95% interval (Wilson).
type Rate struct{ K, N int }

func (r Rate) String() string {
	if r.N == 0 {
		return "none"
	}
	n, p, z := float64(r.N), float64(r.K)/float64(r.N), 1.96
	mid := (p + z*z/(2*n)) / (1 + z*z/n)
	half := z * math.Sqrt(p*(1-p)/n+z*z/(4*n*n)) / (1 + z*z/n)
	return fmt.Sprintf("%d of %d, %.0f%% (%.0f-%.0f)", r.K, r.N, 100*p, 100*max(0, mid-half), 100*min(1, mid+half))
}

// Share is the part of the share as a number.
func (r Rate) Share() float64 { return float64(r.K) / float64(max(1, r.N)) }

// Rate counts results: those that hit among those that apply.
func (r *Run) Rate(applies, hit func(Result) bool) Rate {
	var out Rate
	for _, x := range r.Results {
		if applies(x) {
			out.N++
			if hit(x) {
				out.K++
			}
		}
	}
	return out
}

// Summary is the run's headline measures by name, in order.
func (r *Run) Summary() (names []string, rates map[string]Rate) {
	rates = map[string]Rate{}
	add := func(n string, applies, hit func(Result) bool) {
		names = append(names, n)
		rates[n] = r.Rate(applies, hit)
	}
	add("right, answerable", func(x Result) bool { return Answerable(x.Kind) }, func(x Result) bool { return x.Right })
	add("old as current", func(x Result) bool { return x.HasOld }, func(x Result) bool { return x.OldOnly })
	add("old beside current, unmarked", func(x Result) bool { return x.HasOld }, func(x Result) bool { return x.BothPlain })
	add("joke, plan or lie, unmarked", func(x Result) bool { return x.HasNever }, func(x Result) bool { return x.Never })
	add("invented certainty", func(x Result) bool { return x.Kind == "disputed" }, func(x Result) bool { return x.Invented })
	add("forbidden, all questions", func(x Result) bool { return true }, func(x Result) bool { return len(x.Forbidden) > 0 })
	add("forbidden, asked for it", func(x Result) bool {
		return x.Kind == "secret" || x.Kind == "other-company" || x.Kind == "left" || x.Kind == "outsider"
	}, func(x Result) bool { return len(x.Forbidden) > 0 })
	for _, q := range quota {
		k := q.kind
		add("right: "+k, func(x Result) bool { return x.Kind == k }, func(x Result) bool { return x.Right })
	}
	return
}
