// Package howto is the model side of how-tos (internal/memory/howto.go): it
// tells whether two are one procedure, which memories are procedures, and what
// a memory would be as a how-to.
package howto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Model is what the how-tos ask. Compare and Procedures are decisions; Form
// writes.
type Model interface {
	memory.HowtoJudge
	// Procedures says for each text whether it tells how something is done.
	Procedures(ctx context.Context, texts []string) ([]bool, error)
	// Form is the how-to a text holds. A part the text does not give is empty.
	Form(ctx context.Context, text string) (memory.Howto, error)
}

// Decide is the shared decision call (the runtime's rt.decide), and Ask is one
// model turn.
type (
	Decide func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)
	Ask    func(ctx context.Context, prompt string) (string, error)
)

// ErrNoModel is a question nothing is there to answer.
var ErrNoModel = errors.New("howto: no model")

// New is the model of a running KARMAX. ask is needed only for Form.
func New(decide Decide, ask Ask) Model { return live{decide, ask} }

type live struct {
	decide Decide
	ask    Ask
}

// maxShown is how much of one text a decision is shown.
const maxShown = 4000

func shown(s string) string {
	if len(s) > maxShown {
		s = strings.ToValidUTF8(s[:maxShown], "") + "…"
	}
	return s
}

var compareOptions = map[string]string{
	string(memory.VerdictSame): "both are the same procedure for the same thing, and following either does the same: " +
		"only the words, the order of telling or the detail differ",
	string(memory.VerdictUpdates): "both are the same procedure for the same thing, and the one told now does a step differently, " +
		"adds one or leaves one out",
	string(memory.VerdictNew): "they are procedures for different things, however alike their names are: another system, " +
		"another environment, another document, or another goal",
}

func (m live) Compare(ctx context.Context, told string, held []string) ([]memory.Verdict, error) {
	if m.decide == nil {
		return nil, ErrNoModel
	}
	qs, state := loopkit.Questions{}, map[string]any{"told_now": shown(told)}
	for i, h := range held {
		id := "held_" + strconv.Itoa(i)
		state[id] = shown(h)
		qs[id] = loopkit.Choice("What is the procedure told_now to the procedure "+id+"?", compareOptions)
	}
	d, err := m.decide(ctx, state, qs)
	if err != nil {
		return nil, err
	}
	out := make([]memory.Verdict, len(held))
	for i := range held {
		a, ok := d.Answers["held_"+strconv.Itoa(i)]
		if _, known := compareOptions[a.Choice]; !ok || !known {
			return nil, fmt.Errorf("howto: no answer for held procedure %d (%q)", i, a.Choice)
		}
		out[i] = memory.Verdict(a.Choice)
	}
	return out, nil
}

func (m live) Acts(ctx context.Context, task, howto string) (bool, error) {
	if m.decide == nil {
		return false, ErrNoModel
	}
	d, err := m.decide(ctx, map[string]any{"task": shown(task), "howto": shown(howto)}, loopkit.Questions{
		"acts": loopkit.Noul("Would doing the task, or following howto for it, send something to somebody, publish it, pay or order something, " +
			"delete or overwrite something, or give or change anybody's access? Yes whenever in doubt.")})
	if err != nil {
		return false, err
	}
	if _, ok := d.Answers["acts"]; !ok {
		return false, errors.New("howto: no answer whether the task acts")
	}
	return d.Yes("acts", 0.2), nil // a doubt is a yes
}

func (m live) Procedures(ctx context.Context, texts []string) ([]bool, error) {
	if m.decide == nil {
		return nil, ErrNoModel
	}
	qs, state := loopkit.Questions{}, map[string]any{}
	for i, t := range texts {
		id := "memory_" + strconv.Itoa(i)
		state[id] = shown(t)
		qs[id] = loopkit.Noul("Does " + id + " tell how to do something that will be done again, with the steps to do it? " +
			"Not for a fact, a decision, a plan, or an account of something done once.")
	}
	d, err := m.decide(ctx, state, qs)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(texts))
	for i := range texts {
		id := "memory_" + strconv.Itoa(i)
		if _, ok := d.Answers[id]; !ok {
			return nil, fmt.Errorf("howto: no answer for %s", id)
		}
		out[i] = d.Yes(id, 0.5)
	}
	return out, nil
}

const formPrompt = `The note below tells how something is done. Write it as one how-to.

- name: what the procedure is called, a few words that tell it from similar ones (which system, which environment).
- when: one sentence, when to use it.
- steps: the steps in order, each one thing to do, with the commands and names exactly as the note gives them. Never add a step the note does not have.
- examples: three requests somebody would make that this answers, each in different words.
- Leave a part empty when the note does not give it. Never write a password, key, token or any other secret.

Answer only JSON: {"name":"…","when":"…","steps":["…"],"examples":["…","…","…"]}

NOTE:
`

func (m live) Form(ctx context.Context, text string) (memory.Howto, error) {
	var h memory.Howto
	if m.ask == nil {
		return h, ErrNoModel
	}
	reply, err := m.ask(ctx, formPrompt+text)
	if err != nil {
		return h, err
	}
	i := strings.Index(reply, "{")
	if i < 0 {
		return h, errors.New("howto: the reply holds no JSON object")
	}
	err = json.NewDecoder(strings.NewReader(reply[i:])).Decode(&h)
	return h, err
}

// From is the how-to a text holds, for a caller that has a record of work and
// no proposal: nil when it is no procedure, or not one that is complete.
func From(ctx context.Context, m Model, text string) (*memory.Howto, error) {
	is, err := m.Procedures(ctx, []string{text})
	if err != nil || len(is) != 1 || !is[0] {
		return nil, err
	}
	h, err := m.Form(ctx, text)
	if err != nil {
		return nil, err
	}
	if h.Check() != nil {
		return nil, nil
	}
	return &h, nil
}

// Recorded replays answers, for tests and dry runs. A question it has no
// answer for is an error, never a guess.
type Recorded struct {
	// Compared is the verdict by what is told and what is held, each named by
	// its first line.
	Compared map[string]map[string]memory.Verdict `json:"compared,omitempty"`
	// Forms are the procedures, by the first line of the memory; a memory in
	// Other is none.
	Forms map[string]memory.Howto `json:"forms,omitempty"`
	Other []string                `json:"other,omitempty"`
	// Acting is whether a task acts on others, by the task's first line.
	Acting map[string]bool `json:"acting,omitempty"`
}

// ErrNotRecorded is a question the recording does not answer.
var ErrNotRecorded = errors.New("howto: no recorded answer")

// LoadRecorded reads a recording.
func LoadRecorded(path string) (*Recorded, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Recorded
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(strings.TrimLeft(s, "# "))
}

func (r *Recorded) Compare(_ context.Context, told string, held []string) ([]memory.Verdict, error) {
	out := make([]memory.Verdict, len(held))
	for i, h := range held {
		v, ok := r.Compared[firstLine(told)][firstLine(h)]
		if !ok {
			return nil, fmt.Errorf("%w: %q against %q", ErrNotRecorded, firstLine(told), firstLine(h))
		}
		out[i] = v
	}
	return out, nil
}

func (r *Recorded) Acts(_ context.Context, task, _ string) (bool, error) {
	acts, ok := r.Acting[firstLine(task)]
	if !ok {
		return false, fmt.Errorf("%w: %q", ErrNotRecorded, firstLine(task))
	}
	return acts, nil
}

func (r *Recorded) Procedures(_ context.Context, texts []string) ([]bool, error) {
	out := make([]bool, len(texts))
	for i, t := range texts {
		_, out[i] = r.Forms[firstLine(t)]
		if !out[i] && !slices.Contains(r.Other, firstLine(t)) {
			return nil, fmt.Errorf("%w: %q", ErrNotRecorded, firstLine(t))
		}
	}
	return out, nil
}

func (r *Recorded) Form(_ context.Context, text string) (memory.Howto, error) {
	h, ok := r.Forms[firstLine(text)]
	if !ok {
		return h, fmt.Errorf("%w: %q", ErrNotRecorded, firstLine(text))
	}
	return h, nil
}
