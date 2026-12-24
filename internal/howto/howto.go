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
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Model is what the how-tos ask. All but Form are decisions; Form
// writes.
type Model interface {
	memory.HowtoJudge
	// Kinds says of each passage what it is.
	Kinds(ctx context.Context, passages []string) ([]Kind, error)
	// Form is the how-to a passage holds. A part it does not give is empty.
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

// sure is how likely each part of "this is the same procedure" must be. Taken
// for the same wrongly, a how-to is lost; for another, there is one too many.
const sure = 0.8

var differs = map[string]string{
	"same": "following either does the same: only the words, the order of telling or the detail differ",
	"changed": "told_now does a step differently, adds one or leaves one out: somebody who followed held would not do " +
		"all that told_now says, or would do something it does not",
}

// Compare asks of each how-to alone, with both texts in view: whether the goal
// is the same, whether the system is, and only then what differs.
func (m live) Compare(ctx context.Context, told string, held []string) ([]memory.Verdict, error) {
	if m.decide == nil {
		return nil, ErrNoModel
	}
	out := make([]memory.Verdict, len(held))
	for i, h := range held {
		d, err := m.decide(ctx, map[string]any{"told_now": shown(told), "held": shown(h)}, loopkit.Questions{
			"goal": loopkit.Noul("Do told_now and held reach the same goal: is the result the same when either has been followed to the end? " +
				"No when they only share a tool, a place or some steps. No whenever in doubt."),
			"system": loopkit.Noul("Do told_now and held name the same system, service or thing, and the same environment, account and document of it? " +
				"No when either names one the other does not, or does not say which it means. No whenever in doubt."),
			"differs": loopkit.Choice("If told_now and held are the same procedure, how do they differ?", differs),
		})
		if err != nil {
			return nil, err
		}
		for _, q := range []string{"goal", "system", "differs"} {
			if _, ok := d.Answers[q]; !ok {
				return nil, fmt.Errorf("howto: no answer on %s for held procedure %d", q, i)
			}
		}
		switch c := d.Answers["differs"].Choice; {
		case !d.Yes("goal", sure) || !d.Yes("system", sure):
			out[i] = memory.VerdictNew
		case c == "same":
			out[i] = memory.VerdictSame
		case c == "changed":
			out[i] = memory.VerdictUpdates
		default:
			return nil, fmt.Errorf("howto: answer %q for held procedure %d", c, i)
		}
	}
	return out, nil
}

// fitting is how likely it must be that a how-to is for a task.
const fitting = 0.7

func (m live) Fits(ctx context.Context, task, howto string) (fits, acts bool, err error) {
	if m.decide == nil {
		return false, false, ErrNoModel
	}
	d, err := m.decide(ctx, map[string]any{"task": shown(task), "howto": shown(howto)}, loopkit.Questions{
		"fits": loopkit.Noul("Does howto tell how to do what task asks for, on the same system, environment and thing? " +
			"No when it is only about something near it: another goal on the same system, or the same goal on another. " +
			"Most tasks have no how-to, so no whenever in doubt."),
		"acts": loopkit.Noul("Would doing the task, or following howto for it, send something to somebody, publish it, pay or order something, " +
			"delete or overwrite something, or give or change anybody's access? Yes whenever in doubt."),
	})
	if err != nil {
		return false, false, err
	}
	for _, q := range []string{"fits", "acts"} {
		if _, ok := d.Answers[q]; !ok {
			return false, false, fmt.Errorf("howto: no answer whether the how-to %s", q)
		}
	}
	return d.Yes("fits", fitting), d.Yes("acts", 0.2), nil // a doubt that it acts is a yes
}

// Kind is what a passage of a memory is.
type Kind string

const (
	Procedure  Kind = "procedure"
	Unfinished Kind = "unfinished"
	Story      Kind = "story"
	Other      Kind = "other"
)

var kinds = map[string]string{
	string(Procedure): "tells how to do something that will be done again, and somebody could follow it from this text alone: " +
		"what to do is there, in one clear step or several, even inside a sentence or among other remarks",
	string(Unfinished): "is about how to do something that will be done again, but what to do is missing in part: " +
		"a step is open, a question, still to be found out, or said to be somewhere else",
	string(Story): "tells what somebody did, once: what happened, what was fixed, who went where. Also when it goes in steps, " +
		"unless it says that this is how it is to be done",
	string(Other): "none of these: a fact, a decision, a plan, a preference, a list, a status",
}

func (m live) Kinds(ctx context.Context, passages []string) ([]Kind, error) {
	if m.decide == nil {
		return nil, ErrNoModel
	}
	qs, state := loopkit.Questions{}, map[string]any{}
	for i, t := range passages {
		id := "note_" + strconv.Itoa(i)
		state[id] = shown(t)
		qs[id] = loopkit.Choice("What is "+id+"?", kinds)
	}
	d, err := m.decide(ctx, state, qs)
	if err != nil {
		return nil, err
	}
	out := make([]Kind, len(passages))
	for i := range passages {
		a := d.Answers["note_"+strconv.Itoa(i)]
		if _, known := kinds[a.Choice]; !known {
			return nil, fmt.Errorf("howto: no answer for passage %d (%q)", i, a.Choice)
		}
		out[i] = Kind(a.Choice)
	}
	return out, nil
}

const formPrompt = `The note below tells how something is done. Write it as one how-to.

- name: what the procedure is called, a few words that tell it from similar ones (which system, which environment).
- when: one sentence, when to use it.
- steps: the steps in order, each one thing to do, with the commands and names exactly as the note gives them. Never add a step the note does not have. One clear step is enough; steps told in one sentence are split.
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
	is, err := m.Kinds(ctx, []string{text})
	if err != nil || len(is) != 1 || is[0] != Procedure {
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
	// Forms are the procedures, by the first line of the passage. Kinds are the
	// passages that are something else.
	Forms map[string]memory.Howto `json:"forms,omitempty"`
	Kind  map[string]Kind         `json:"kinds,omitempty"`
	// Tasks are the tasks a how-to fits, by the task's first line, and whether
	// doing one acts on others.
	Tasks map[string]RecordedTask `json:"tasks,omitempty"`
}

// RecordedTask is an answer of Fits.
type RecordedTask struct {
	Fits bool `json:"fits"`
	Acts bool `json:"acts"`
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

func (r *Recorded) Fits(_ context.Context, task, _ string) (fits, acts bool, err error) {
	t, ok := r.Tasks[firstLine(task)]
	if !ok {
		return false, false, fmt.Errorf("%w: %q", ErrNotRecorded, firstLine(task))
	}
	return t.Fits, t.Acts, nil
}

func (r *Recorded) Kinds(_ context.Context, passages []string) ([]Kind, error) {
	out := make([]Kind, len(passages))
	for i, p := range passages {
		out[i] = r.Kind[firstLine(p)]
		if _, ok := r.Forms[firstLine(p)]; ok {
			out[i] = Procedure
		}
		if out[i] == "" {
			return nil, fmt.Errorf("%w: %q", ErrNotRecorded, firstLine(p))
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
