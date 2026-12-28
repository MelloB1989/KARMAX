package memsuggest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// Mode is KARMAX_MEMORY_ROUTING's level, and what its rows in memory_routes
// are kept under.
const Mode = "suggest"

// record is a decision as memory_routes has it: never the fact's words.
type record struct {
	Audience      string             `json:"audience"`
	Boundary      string             `json:"boundary,omitempty"`
	Members       []string           `json:"members,omitempty"`
	Layer         string             `json:"layer"`
	Reason        string             `json:"reason"`
	Suggested     bool               `json:"suggested,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// Row is the record of a verdict about the fact with this hash, said in a
// place of boundary.
func Row(namespace, factHash, boundary, was string, source any, v Verdict, jev map[string]float64, at time.Time) (store.MemoryRouteRow, error) {
	d := record{Audience: v.Audience, Members: v.People, Layer: v.By, Reason: v.Reason, Probabilities: jev}
	if v.Audience == ForShared {
		d.Boundary, d.Suggested = boundary, true
	}
	src, err := json.Marshal(source)
	if err != nil {
		return store.MemoryRouteRow{}, err
	}
	dec, err := json.Marshal(d)
	if err != nil {
		return store.MemoryRouteRow{}, err
	}
	return store.MemoryRouteRow{ID: uuid.NewString(), At: at.UnixMilli(), Mode: Mode, Namespace: namespace, Fact: factHash,
		Audience: v.Audience, Layer: v.By, Was: was, Source: string(src), Decision: string(dec)}, nil
}

// The groups of kv_memory that hold what was answered, by boundary and fact,
// and which note a number means, by its path and the sum of its text. Neither
// holds a memory's text.
const (
	answerGroup = "memory-suggestion-answers"
	numberGroup = "memory-suggestion-numbers"
)

// answer is one yes or no.
type answer struct {
	Yes bool      `json:"yes"`
	By  string    `json:"by"`
	At  time.Time `json:"at"`
}

// Suggestion is a note that could be told to everybody of a boundary.
type Suggestion struct {
	Number   int       `json:"number"`
	Boundary string    `json:"boundary"`
	Text     string    `json:"text"`
	From     string    `json:"from"`
	Date     time.Time `json:"date,omitzero"`
	Reason   string    `json:"reason"`

	line  memory.OpenLine
	facts []string
}

// shown is the note a number means, as it was when it was listed.
type shown struct {
	Boundary string `json:"boundary"`
	ID       string `json:"id"`
	Sum      string `json:"sum"`
}

// Book lists the suggestions and takes the answers.
type Book struct {
	Store     *store.Store
	Scopes    *memory.Scopes
	Namespace string
}

// answering keeps to one listing or answer at a time: both give out numbers.
var answering sync.Mutex

// List are the notes that are suggested and were not answered. A note is
// suggested only when all it holds is, by every decision about it: it is
// opened whole or not at all.
func (b Book) List(ctx context.Context) ([]Suggestion, error) {
	answering.Lock()
	defer answering.Unlock()
	return b.list(ctx)
}

func (b Book) list(ctx context.Context) ([]Suggestion, error) {
	rows, err := b.Store.MemoryRoutesIn(Mode, b.Namespace)
	if err != nil {
		return nil, err
	}
	ok := map[string]record{} // by fact
	never := map[string]bool{}
	for _, r := range rows {
		var d record
		if json.Unmarshal([]byte(r.Decision), &d) != nil || !d.Suggested || d.Audience != ForShared || d.Boundary == "" ||
			ok[r.Fact].Boundary != "" && ok[r.Fact].Boundary != d.Boundary {
			never[r.Fact] = true
			continue
		}
		ok[r.Fact] = d
	}
	var facts []string
	for f := range ok {
		if !never[f] {
			facts = append(facts, f)
		}
	}
	slices.Sort(facts)
	notes, err := b.Scopes.NotesOf(ctx, facts)
	if err != nil {
		return nil, err
	}
	var out []Suggestion
	for id, in := range notes {
		boundary, open := ok[in[0]].Boundary, false
		for _, f := range in {
			if never[f] || ok[f].Boundary == "" || ok[f].Boundary != boundary {
				boundary = ""
				break
			}
			a, answered, err := b.answered(boundary, f)
			if err != nil {
				return nil, err
			}
			if answered && !a.Yes {
				boundary = ""
				break
			}
			open = open || !answered
		}
		if boundary == "" || !open {
			continue
		}
		line, why, err := b.Scopes.LineOf(ctx, id)
		if err != nil {
			return nil, err
		}
		if why != "" || line.ID == "" {
			continue
		}
		out = append(out, Suggestion{Boundary: boundary, Text: line.Text, From: line.From, Date: line.Date, Reason: because(ok[in[0]]), line: line, facts: in})
	}
	slices.SortFunc(out, func(x, y Suggestion) int {
		if c := x.Date.Compare(y.Date); c != 0 {
			return c
		}
		return strings.Compare(x.line.ID, y.line.ID)
	})
	return out, b.number(out)
}

func because(d record) string {
	if p, ok := d.Probabilities[ForShared]; ok {
		return fmt.Sprintf("%s: for everybody at %.2f, private at %.2f", d.Reason, p, d.Probabilities["private"])
	}
	return d.Reason
}

func answerKey(boundary, fact string) string { return boundary + ":" + fact }

func (b Book) answered(boundary, fact string) (a answer, ok bool, err error) {
	v, ok, err := b.Store.KVGet(answerGroup, answerKey(boundary, fact))
	if err != nil || !ok {
		return a, false, err
	}
	// One that cannot be read counts as a no.
	_ = json.Unmarshal([]byte(v), &a)
	return a, true, nil
}

// number gives each suggestion a number that stays its own: a list read
// yesterday still means the same notes.
func (b Book) number(all []Suggestion) error {
	have, err := b.Store.KVList(numberGroup)
	if err != nil {
		return err
	}
	of, last := map[string]int{}, 0
	for _, e := range have {
		if n, err := strconv.Atoi(e.Key); err == nil {
			of[e.Value], last = n, max(last, n)
		}
	}
	for i := range all {
		s := &all[i]
		v, err := json.Marshal(shown{s.Boundary, s.line.ID, s.line.Sum})
		if err != nil {
			return err
		}
		n, ok := of[string(v)]
		if !ok {
			last++
			n = last
			if err := b.Store.KVSet(numberGroup, strconv.Itoa(n), string(v), 0); err != nil {
				return err
			}
		}
		s.Number = n
	}
	return nil
}

// ErrNotSuggested is a number that means nothing to answer.
var ErrNotSuggested = errors.New("is not suggested: it was answered, or the memory changed after it was listed. List again")

// Answer is what the operator says to suggestion n. A yes opens the note as
// it was listed, by the way `karmax memory open` does, and says under which
// list it can be closed again; a note that changed since is not opened.
func (b Book) Answer(ctx context.Context, n int, yes bool, by string) (list string, err error) {
	if strings.TrimSpace(by) == "" {
		return "", errors.New("who answers is not known")
	}
	answering.Lock()
	defer answering.Unlock()
	v, ok, err := b.Store.KVGet(numberGroup, strconv.Itoa(n))
	if err != nil {
		return "", err
	}
	var was shown
	if !ok || json.Unmarshal([]byte(v), &was) != nil {
		return "", fmt.Errorf("%d %w", n, ErrNotSuggested)
	}
	all, err := b.list(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(all, func(s Suggestion) bool {
		return s.Boundary == was.Boundary && s.line.ID == was.ID && s.line.Sum == was.Sum
	})
	if i < 0 {
		return "", fmt.Errorf("%d %w", n, ErrNotSuggested)
	}
	s := all[i]
	if yes {
		o, err := b.Scopes.Open(ctx, s.Boundary, "suggestion-"+strconv.Itoa(n), by, []memory.OpenLine{s.line})
		if err != nil {
			return "", err
		}
		if o.Opened != 1 {
			return "", fmt.Errorf("%d was not opened: %s", n, strings.Join(o.Not, "; "))
		}
		list = "suggestion-" + strconv.Itoa(n)
	}
	a, err := json.Marshal(answer{Yes: yes, By: by, At: time.Now().UTC()})
	if err != nil {
		return list, err
	}
	for _, f := range s.facts {
		if err := b.Store.KVSet(answerGroup, answerKey(s.Boundary, f), string(a), 0); err != nil {
			if yes {
				err = fmt.Errorf("it is shared, as list %s, but that it was answered could not be kept: %w", list, err)
			}
			return list, err
		}
	}
	return list, nil
}
