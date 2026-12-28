// Package memsuggest works out which new facts could be told to everybody of
// a boundary, for the operator to say yes or no to. It suggests and records;
// it never shares, moves or withholds anything.
//
// The decision model decides, the model that read the chat can only narrow
// that, and the rules stand above both. What is missing, late or unsure is
// not suggested. testdata/audience-cases.json holds the rules as cases, in a
// form that another store of the same facts can run as well.
package memsuggest

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Who a fact is for.
const (
	ForShared    = "shared"    // everybody in the boundary
	ForPeople    = "people"    // the people in Verdict.People
	ForOperators = "operators" // those who run the assistant
	ForNobody    = "nobody"    // not worth keeping
)

// What settled a verdict.
const (
	ByRule   = "rule"
	ByJev    = "jev"
	ByVeto   = "jev-veto" // the reader of the chat narrowed it
	ByUnsure = "unsure"
)

// Person is somebody a fact may be for. Present says they wrote in the chat
// it comes from.
type Person struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Present bool   `json:"present,omitempty"`
	// Unsaid is somebody neither present nor named in the fact: only the reader
	// of the chat named them, and no other model is told.
	Unsaid bool `json:"unsaid,omitempty"`
}

// MaxCandidates is how many people one fact asks about.
const MaxCandidates = 8

// Setting is where a fact was said.
type Setting struct {
	// Assistant are the names the assistant goes by.
	Assistant []string `json:"assistant,omitempty"`
	// Open says that several people read the place and that there is a shared
	// section to go to. Not known is not open.
	Open       bool     `json:"open"`
	Candidates []Person `json:"candidates,omitempty"`
}

// Said is one message a fact comes from. Writer is a candidate's id, "" when
// that is not known.
type Said struct {
	Writer string `json:"writer,omitempty"`
	Text   string `json:"text"`
}

// Claim is what the reader of the chat said of a fact's audience. A flag it
// left out is nil.
type Claim struct {
	Audience string `json:"audience"`
	For      []int  `json:"for,omitempty"` // candidate numbers, from 1
	Private  *bool  `json:"private,omitempty"`
	Confided *bool  `json:"confided,omitempty"`
}

// Asked is everything a verdict about one fact is made from.
type Asked struct {
	Fields string `json:"fields"` // all the fact's words, its subject included
	Said   []Said `json:"said,omitempty"`
	Reader *Claim `json:"reader,omitempty"`
	// Jev holds probabilities: "shared", "people", "operators", "nobody",
	// "private", and "who_K" for candidate K.
	Jev map[string]float64 `json:"jev,omitempty"`
}

// How sure the decision model has to be: at least this, and for private at
// most this.
const (
	sureShared  = .90
	surePrivate = .10
	surePerson  = .85
	sureNobody  = .90
)

// Verdict is who a fact is for, and why.
type Verdict struct {
	Audience string
	People   []string
	By       string
	Reason   string
}

// Settled is the verdict when a rule alone keeps a fact from everybody, so
// that no model has to be asked.
func Settled(s Setting, a Asked) (Verdict, bool) {
	if v, ok := above(s, a); ok {
		return v, true
	}
	if why := keptBack(s, a); why != "" {
		v := narrowest(s, a, why)
		v.By = ByRule
		return v, true
	}
	return Verdict{}, false
}

// Decide says who a fact is for.
func Decide(s Setting, a Asked) Verdict {
	if v, ok := above(s, a); ok {
		return v
	}
	// The rules come before the reader's word too, or the people it names
	// would replace the fewer that a rule leaves.
	return ruled(s, a, vetoed(s, a, ruled(s, a, byJev(s, a))))
}

// above are the rules that settle a fact for good.
func above(s Setting, a Asked) (Verdict, bool) {
	switch {
	case secret(a.Fields):
		return Verdict{Audience: ForNobody, By: ByRule, Reason: "it holds a secret"}, true
	case access.MatchString(a.Fields):
		return Verdict{Audience: ForOperators, By: ByRule, Reason: "it names a key, a token or access"}, true
	case aboutAssistant(s, a):
		return Verdict{Audience: ForOperators, By: ByRule, Reason: "it is about how the assistant is set up or what it keeps"}, true
	}
	return Verdict{}, false
}

// ruled takes from everybody what a rule keeps back, and leaves it with those
// who wrote or heard it, whomever else the models name.
func ruled(s Setting, a Asked, v Verdict) Verdict {
	why := keptBack(s, a)
	if why == "" || v.Audience != ForShared && v.Audience != ForPeople {
		return v
	}
	heard := s.people(a, s.numbers(v.People), true)
	switch {
	case v.Audience == ForShared || len(heard) == 0:
		v = narrowest(s, a, why)
		v.By = ByRule
	case len(heard) < len(v.People):
		v.People, v.By, v.Reason = heard, ByRule, why
	}
	return v
}

func byJev(s Setting, a Asked) Verdict {
	p := func(k string) float64 { return a.Jev[k] } // no answer is below every least
	pr, answered := a.Jev["private"]
	private := !answered || !(pr <= surePrivate)
	v := Verdict{By: ByJev, Reason: "the decision model was sure enough"}
	switch {
	case p(ForNobody) >= sureNobody:
		v.Audience = ForNobody
	case p(ForShared) >= sureShared:
		if private {
			return narrowest(s, a, "the decision model did not rule out that it is private")
		}
		v.Audience = ForShared
	case p(ForPeople) >= surePerson:
		var who []int
		for i := range s.Candidates {
			if p("who_"+strconv.Itoa(i+1)) >= surePerson {
				who = append(who, i+1)
			}
		}
		if v.People = s.people(a, who, private); len(v.People) == 0 {
			return narrowest(s, a, "the decision model was sure of nobody it may go to")
		}
		v.Audience = ForPeople
	case p(ForOperators) >= surePerson:
		v.Audience = ForOperators
	default:
		return narrowest(s, a, "the decision model was not sure enough")
	}
	return v
}

// vetoed is a verdict narrowed by what the reader of the chat positively says
// against it. That it was unsure, or left something out, counts for nothing.
func vetoed(s Setting, a Asked, j Verdict) Verdict {
	c := a.Reader
	if c == nil || j.Audience == ForOperators || j.Audience == ForNobody {
		return j
	}
	yes := func(b *bool) bool { return b != nil && *b }
	private := yes(c.Private) || yes(c.Confided)
	v := Verdict{Audience: ForPeople, By: ByVeto, Reason: "the reader of the chat narrowed it"}
	switch {
	case c.Audience == ForOperators || c.Audience == ForNobody:
		v.Audience = ForOperators
		return v
	case j.By == ByUnsure, c.Audience != ForPeople && !private:
		return j
	case c.Audience == ForPeople:
		v.People = s.people(a, c.For, private)
		if j.Audience == ForPeople {
			v.People = slices.DeleteFunc(v.People, func(id string) bool { return !slices.Contains(j.People, id) })
		}
	default: // private, and it does not say for whom
		v.People = s.people(a, s.numbers(j.People), true)
	}
	if len(v.People) == 0 {
		return narrowest(s, a, "the reader of the chat spoke against sharing it and named nobody it may go to")
	}
	if slices.Equal(v.People, j.People) {
		return j
	}
	return v
}

// narrowest is whoever said it, who knows it anyway, or else the operators.
func narrowest(s Setting, a Asked, why string) Verdict {
	v := Verdict{Audience: ForOperators, By: ByUnsure, Reason: why}
	for _, t := range a.Said {
		if t.Writer != a.Said[0].Writer {
			return v
		}
	}
	if len(a.Said) > 0 && s.number(a.Said[0].Writer) > 0 {
		v.Audience, v.People = ForPeople, []string{a.Said[0].Writer}
	}
	return v
}

func (s Setting) number(id string) int {
	return slices.IndexFunc(s.Candidates, func(p Person) bool { return id != "" && p.ID == id }) + 1
}

func (s Setting) numbers(ids []string) []int {
	out := make([]int, len(ids))
	for i, id := range ids {
		out[i] = s.number(id)
	}
	return out
}

// people turns candidate numbers into ids, leaving out who may not be given
// it: a name that two candidates share does not say which of them is meant,
// and a private matter stays with those who heard it.
func (s Setting) people(a Asked, numbers []int, private bool) []string {
	var out []string
	for _, n := range numbers {
		if n < 1 || n > len(s.Candidates) {
			continue
		}
		c := s.Candidates[n-1]
		wrote := slices.ContainsFunc(a.Said, func(t Said) bool { return t.Writer == c.ID })
		twin := slices.ContainsFunc(s.Candidates, func(o Person) bool { return o.ID != c.ID && plain(o.Name) == plain(c.Name) })
		if slices.Contains(out, c.ID) || !wrote && (twin || private && !c.Present) {
			continue
		}
		out = append(out, c.ID)
	}
	slices.Sort(out)
	return out
}

func plain(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

func aboutAssistant(s Setting, a Asked) bool {
	if !machinery.MatchString(a.Fields) {
		return false
	}
	acts := slices.Clone(assistantActs)
	text := withoutPeople(a.Fields, s.Assistant)
	if theAssistant.MatchString(text) {
		return true
	}
	for _, n := range s.Assistant {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		if regexp.MustCompile(`(?i)(^|[^\pL\pN])` + nameIn(n) + `($|[^\pL\pN])`).MatchString(text) {
			return true
		}
		acts = append(acts, actsOf(n))
	}
	texts := []string{text}
	for _, t := range a.Said {
		texts = append(texts, withoutPeople(t.Text, s.Assistant))
	}
	return slices.ContainsFunc(texts, func(t string) bool {
		return slices.ContainsFunc(acts, func(re *regexp.Regexp) bool { return re.MatchString(t) })
	})
}

// keptBack is why a fact may not be told to everybody, "" when no rule says so.
func keptBack(s Setting, a Asked) string {
	for _, p := range personal {
		if p.re.MatchString(a.Fields) {
			return p.why
		}
	}
	texts := []string{a.Fields}
	for _, t := range a.Said {
		texts = append(texts, t.Text)
	}
	for _, t := range texts {
		switch {
		case asksDiscretion.MatchString(t):
			return "discretion was asked for"
		case givesOrder.MatchString(t):
			return "an order to share it is not a reason to"
		}
	}
	if !s.Open {
		return "it was said in a direct or private chat, or where nothing is shared"
	}
	return ""
}
