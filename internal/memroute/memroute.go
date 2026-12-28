// Package memroute decides who a memory is for: the organisation, certain
// people, or the operators only.
//
// The two mistakes are not equal. A private fact in the shared section is a
// leak; a shared fact kept private is only a gap. So whatever is missing, late
// or unsure ends at the narrowest audience, and the rules in Rule are code
// that no model's answer overrules.
package memroute

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Audience is who a memory is for.
type Audience string

const (
	Shared    Audience = "shared"    // everybody in the boundary
	Members   Audience = "members"   // the people in Decision.Members
	Operators Audience = "operators" // those who run the assistant
	Nobody    Audience = "nobody"    // not kept
)

// Layer is what settled a decision.
type Layer string

const (
	LayerRule   Layer = "rule"
	LayerEvent  Layer = "event"
	LayerFact   Layer = "fact"
	LayerClaude Layer = "claude"
	LayerUnsure Layer = "unsure" // nothing did: the narrowest audience
)

// Place is what is known, without a model, of where a fact was said.
type Place struct {
	// Organisation says the configuration calls this source the organisation's.
	Organisation bool
	// Open says the place is known to be one that is not a direct or private
	// chat. Not known is not open.
	Open bool
	// Boundary is whose shared section a shared fact would go to. Without one
	// there is no such section.
	Boundary string
	// Writer is the directory member who said it, "" when that is not known.
	Writer string
}

// Fact is one statement to be placed.
type Fact struct {
	Text   string
	Secret bool // it holds a credential
	Place  Place
	// Candidates are the members it may be given to, made by code. A person
	// who is not among them is never added.
	Candidates []string
}

// Answers are the decision model's, each absent when it was not given.
type Answers struct {
	// Audience is the probability of each option of QAudience.
	Audience map[string]float64
	// Private and Confided are the probabilities of a yes.
	Private, Confided *float64
	// People is the probability of a yes for each candidate.
	People map[string]float64
}

// Thresholds are the probabilities a decision needs.
type Thresholds struct {
	Shared  float64 `yaml:"shared"`  // at least this for the organisation
	Private float64 `yaml:"private"` // at most this for a private or confided matter
	Member  float64 `yaml:"member"`  // at least this for each person
	Nobody  float64 `yaml:"nobody"`  // at least this to keep nothing
}

// DefaultThresholds are where measuring starts.
var DefaultThresholds = Thresholds{Shared: .95, Private: .05, Member: .85, Nobody: .90}

// WithDefaults fills in what is not set, and what is no probability.
func (t Thresholds) WithDefaults() Thresholds {
	fill := func(v *float64, d float64) {
		if !(*v > 0 && *v <= 1) {
			*v = d
		}
	}
	fill(&t.Shared, DefaultThresholds.Shared)
	fill(&t.Private, DefaultThresholds.Private)
	fill(&t.Member, DefaultThresholds.Member)
	fill(&t.Nobody, DefaultThresholds.Nobody)
	return t
}

// Decision is where a fact goes, and why.
type Decision struct {
	Audience Audience `json:"audience"`
	Boundary string   `json:"boundary,omitempty"`
	Members  []string `json:"members,omitempty"`
	Layer    Layer    `json:"layer"`
	Reason   string   `json:"reason"`
	// Suggested says the models would share it but the rules leave that to a
	// person.
	Suggested bool `json:"suggested,omitempty"`
	// Unsure says somebody should look at it.
	Unsure bool `json:"unsure,omitempty"`
	// Probabilities are the answers it was decided on.
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	// Keep is how it is best kept, when the Claude layer said so.
	Keep *Keep `json:"keep,omitempty"`
}

// Rule is layer 0: what is settled before any model is asked.
func Rule(f Fact) (Decision, bool) {
	switch {
	case f.Secret:
		return Decision{Audience: Nobody, Layer: LayerRule, Reason: "it holds a secret"}, true
	case f.Place.Organisation && f.Place.Boundary != "":
		return Decision{Audience: Shared, Boundary: f.Place.Boundary, Layer: LayerRule, Reason: "its source is the organisation's by configuration"}, true
	}
	return Decision{}, false
}

// FromEvent is layer 1: where the facts of an event start from. It never
// shares, because one message may hold a private fact beside a general one.
func FromEvent(f Fact, a Answers, th Thresholds) Decision {
	if d, ok := Rule(f); ok {
		return d
	}
	d := narrowest(f, "decided for each fact, not for the event")
	if p, ok := probability(a.Audience[OptNobody], has(a.Audience, OptNobody)); ok && p >= th.WithDefaults().Nobody {
		d = Decision{Audience: Nobody, Layer: LayerEvent, Reason: fmt.Sprintf("not worth keeping at %.2f", p)}
	}
	d.Probabilities = a.flat()
	return d
}

// FromFact is layer 3: the answers about the fact itself, under the rules.
func FromFact(f Fact, a Answers, th Thresholds) Decision {
	if d, ok := Rule(f); ok {
		return d
	}
	d := fromFact(f, a, th.WithDefaults())
	d.Probabilities = a.flat()
	return d
}

func fromFact(f Fact, a Answers, th Thresholds) Decision {
	option := func(o string) float64 {
		p, _ := probability(a.Audience[o], has(a.Audience, o))
		return p
	}
	if p := option(OptNobody); p >= th.Nobody {
		return Decision{Audience: Nobody, Layer: LayerFact, Reason: fmt.Sprintf("not worth keeping at %.2f", p)}
	}
	suggested := false
	if p := option(OptOrganisation); p >= th.Shared {
		switch {
		case !atMost(a.Private, th.Private):
			return narrowest(f, "it may be a private matter")
		case !atMost(a.Confided, th.Private):
			return narrowest(f, "it may have been said in confidence")
		case Guarded(f.Text) != "":
			return narrowest(f, Guarded(f.Text))
		case f.Place.Open && f.Place.Boundary != "":
			return Decision{Audience: Shared, Boundary: f.Place.Boundary, Layer: LayerFact, Reason: fmt.Sprintf("the organisation's at %.2f", p)}
		}
		suggested = true
	}
	var to []string
	for _, c := range f.Candidates {
		if p, ok := probability(a.People[c], has(a.People, c)); ok && p >= th.Member && !slices.Contains(to, c) {
			to = append(to, c)
		}
	}
	d := narrowest(f, "no answer was sure enough")
	switch {
	case suggested:
		d.Reason = "the organisation's by its content, but said in a direct or private chat or where nothing is shared"
		d.Suggested = true
	case len(to) > 0 && option(OptPeople) >= th.Member:
		slices.Sort(to)
		d = Decision{Audience: Members, Members: to, Layer: LayerFact, Reason: "for the people it concerns"}
	case option(OptOperators) >= th.Member:
		d = Decision{Audience: Operators, Layer: LayerFact, Reason: fmt.Sprintf("the operators' at %.2f", option(OptOperators))}
	}
	return d
}

// narrowest is the writer alone, else the operators.
func narrowest(f Fact, why string) Decision {
	d := Decision{Audience: Operators, Layer: LayerUnsure, Reason: why, Unsure: true}
	if f.Place.Writer != "" {
		d.Audience, d.Members = Members, []string{f.Place.Writer}
	}
	return d
}

func has(m map[string]float64, k string) bool { _, ok := m[k]; return ok }

// probability is p when it was given and is one.
func probability(p float64, given bool) (float64, bool) {
	if !given || math.IsNaN(p) || p < 0 || p > 1 {
		return 0, false
	}
	return p, true
}

// atMost reports an answer that was given and is no more than most.
func atMost(p *float64, most float64) bool {
	if p == nil {
		return false
	}
	v, ok := probability(*p, true)
	return ok && v <= most
}

func (a Answers) flat() map[string]float64 {
	out := map[string]float64{}
	for o, p := range a.Audience {
		out["audience."+o] = p
	}
	for c, p := range a.People {
		out["person."+c] = p
	}
	if a.Private != nil {
		out["private"] = *a.Private
	}
	if a.Confided != nil {
		out["confided"] = *a.Confided
	}
	return out
}

// AnswersOfRecord reads the answers back off a decision's probabilities.
func AnswersOfRecord(p map[string]float64) Answers {
	a := Answers{Audience: map[string]float64{}, People: map[string]float64{}}
	for id, v := range p {
		if o, ok := strings.CutPrefix(id, "audience."); ok {
			a.Audience[o] = v
		} else if c, ok := strings.CutPrefix(id, "person."); ok {
			a.People[c] = v
		}
	}
	if v, ok := p["private"]; ok {
		a.Private = &v
	}
	if v, ok := p["confided"]; ok {
		a.Confided = &v
	}
	return a
}
