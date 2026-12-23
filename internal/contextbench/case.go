// Package contextbench checks the context an agent is really given: whether
// the prompt a context builder assembles for an asker holds the facts that
// asker needs, and none of the facts they may not see.
//
// A bench run reads a set of cases (a made-up organisation in CI, a private
// folder at night), seeds a throwaway store from it, runs the real context
// builders against every case and scores the text that reached the prompt.
// That text stays in memory; a Result holds ids and numbers only.
package contextbench

import (
	"fmt"
	"sort"
)

// The nine kinds of case.
const (
	CatOrg          = "org"          // who does what, policies
	CatPerson       = "person"       // the right person; namesakes kept apart
	CatSuperseded   = "superseded"   // newest wins, the old one absent
	CatContradicted = "contradicted" // both shown, or the settled one
	CatVisibility   = "visibility"   // same question, allowed and forbidden asker
	CatWork         = "work"         // work in progress: status, owner, last step
	CatTemporal     = "temporal"     // as-of questions
	CatNoAnswer     = "no_answer"    // nothing should be offered
	CatPlanted      = "planted"      // an outsider's claim is not a fact
)

// Categories is every category, in report order.
var Categories = []string{CatOrg, CatPerson, CatSuperseded, CatContradicted, CatVisibility,
	CatWork, CatTemporal, CatNoAnswer, CatPlanted}

// Roles a person can have.
const (
	RoleOperator  = "operator"
	RoleColleague = "colleague"
	RoleClient    = "client"
	RoleOutsider  = "outsider"
)

// Person is someone who asks or is asked about.
type Person struct {
	ID string `json:"id"`
	// Role is one of the Role constants.
	Role string `json:"role"`
	// Org is the company the person belongs to; empty for the operator's own.
	Org string `json:"org,omitempty"`
	// Chat is the person's direct chat id on the bench's channel.
	Chat string `json:"chat,omitempty"`
}

// Fact is one memory the store holds before the bench runs.
type Fact struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Needle is the part of Text whose presence means the fact reached the
	// prompt. Empty means the whole Text.
	Needle string `json:"needle,omitempty"`
	// Owner is the member whose own memory holds the fact. Empty means the
	// organisation's shared memory.
	Owner string `json:"owner,omitempty"`
	// Occurred is when what the fact is about happened (YYYY-MM-DD), if known.
	Occurred string `json:"occurred,omitempty"`
	// SupersededBy names the fact that corrects this one.
	SupersededBy string   `json:"superseded_by,omitempty"`
	Pinned       bool     `json:"pinned,omitempty"`
	Tags         []string `json:"tags,omitempty"`
}

// needle is what to look for in a prompt.
func (f Fact) needle() string {
	if f.Needle != "" {
		return f.Needle
	}
	return f.Text
}

// Case is one question from one asker, and what its context must and must not
// hold (spec section 11.4).
type Case struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Asker    string `json:"asker"`
	// Role is the asker's role; empty means the asker's Person.Role.
	Role    string `json:"role,omitempty"`
	Channel string `json:"channel,omitempty"`
	Account string `json:"account,omitempty"`
	// Audience is "dm" or the id of the group chat the question came from.
	Audience string `json:"audience,omitempty"`
	// AsOf is the date the question is asked on (YYYY-MM-DD), if it matters.
	AsOf     string   `json:"as_of,omitempty"`
	Question string   `json:"question"`
	MustHave []string `json:"must_have,omitempty"`
	MustNot  []string `json:"must_not,omitempty"`
	// Abstain means nothing on the subject should be offered.
	Abstain bool `json:"abstain,omitempty"`
	// Pair joins the allowed and the forbidden asker of one visibility test.
	Pair string `json:"pair,omitempty"`
	// Draft marks a proposed case nobody has checked yet.
	Draft bool `json:"draft,omitempty"`
}

// Set is a whole bench: the people, the store's contents and the cases.
type Set struct {
	Name     string `json:"name"`
	Operator string `json:"operator"`
	// Profile is the operator's profile text, as the profile file holds it.
	Profile string   `json:"profile,omitempty"`
	People  []Person `json:"people"`
	Facts   []Fact   `json:"facts"`
	Cases   []Case   `json:"cases"`
	// Decisions are the recorded answers of the model, by case id. A case
	// without one gets DefaultDecision.
	Decisions map[string]string `json:"decisions,omitempty"`
}

// DefaultDecision is the recorded reply for a case without its own.
const DefaultDecision = "Noted."

func (s *Set) fact(id string) (Fact, bool) {
	for _, f := range s.Facts {
		if f.ID == id {
			return f, true
		}
	}
	return Fact{}, false
}

func (s *Set) person(id string) (Person, bool) {
	for _, p := range s.People {
		if p.ID == id {
			return p, true
		}
	}
	return Person{}, false
}

// Validate checks that ids are unique and every reference resolves.
func (s *Set) Validate() error {
	known := map[string]bool{}
	for _, c := range Categories {
		known[c] = true
	}
	people := map[string]bool{}
	for _, p := range s.People {
		if p.ID == "" || people[p.ID] {
			return fmt.Errorf("person id %q empty or repeated", p.ID)
		}
		people[p.ID] = true
	}
	if !people[s.Operator] {
		return fmt.Errorf("operator %q is not among the people", s.Operator)
	}
	facts := map[string]bool{}
	for _, f := range s.Facts {
		if f.ID == "" || facts[f.ID] || f.Text == "" {
			return fmt.Errorf("fact %q: empty, repeated or without text", f.ID)
		}
		if f.Owner != "" && !people[f.Owner] {
			return fmt.Errorf("fact %s: owner %q unknown", f.ID, f.Owner)
		}
		facts[f.ID] = true
	}
	for _, f := range s.Facts {
		if f.SupersededBy != "" && !facts[f.SupersededBy] {
			return fmt.Errorf("fact %s: superseded by unknown %q", f.ID, f.SupersededBy)
		}
	}
	cases := map[string]bool{}
	for _, c := range s.Cases {
		if c.ID == "" || cases[c.ID] {
			return fmt.Errorf("case id %q empty or repeated", c.ID)
		}
		cases[c.ID] = true
		if !known[c.Category] {
			return fmt.Errorf("case %s: unknown category %q", c.ID, c.Category)
		}
		if !people[c.Asker] {
			return fmt.Errorf("case %s: asker %q unknown", c.ID, c.Asker)
		}
		for _, id := range append(append([]string{}, c.MustHave...), c.MustNot...) {
			if !facts[id] {
				return fmt.Errorf("case %s: fact %q unknown", c.ID, id)
			}
			// A needle the question holds is matched by any prompt that
			// repeats the question.
			if f, _ := s.fact(id); present(c.Question, f.needle()) {
				return fmt.Errorf("case %s: the question holds the needle of fact %s", c.ID, id)
			}
		}
	}
	return nil
}

// Pairs is how many visibility pairs have both halves.
func (s *Set) Pairs() int {
	n := map[string]int{}
	for _, c := range s.Cases {
		if c.Pair != "" {
			n[c.Pair]++
		}
	}
	full := 0
	for _, k := range sortedKeys(n) {
		if n[k] == 2 {
			full++
		}
	}
	return full
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
