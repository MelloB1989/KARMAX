package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Outcome is what the door makes of one proposed fact.
type Outcome string

const (
	// Keep: a decision, preference, or fact about a person, system or project.
	Keep Outcome = "keep"
	// Until: true for a while — a status, plan or deadline. Kept as a note
	// that ends on a date.
	Until Outcome = "until"
	// Drop: progress, logs, what the repository already records.
	Drop Outcome = "drop"
)

// Stretch is a run of one session's turns in one boundary.
type Stretch struct {
	Session  string
	Boundary string // "" when the directory maps to none
	Dir      string
	Turns    []Turn
}

// Key names the stretch for a recording: its session and its first turn.
func (s Stretch) Key() string {
	if len(s.Turns) == 0 {
		return s.Session
	}
	return s.Session + "/" + s.Turns[0].ID
}

// Proposal is a fact the model read in a stretch.
type Proposal struct {
	Fact    string `json:"fact"`
	Subject string `json:"subject,omitempty"`
	// Ends is the last day the fact holds, when it says one (YYYY-MM-DD).
	Ends string `json:"ends,omitempty"`
	// Unclear: the fact may belong to another boundary than its stretch.
	Unclear bool   `json:"unclear,omitempty"`
	Why     string `json:"why,omitempty"`
	// Basis is what the fact rests on: BasisSaid, BasisChecked, or anything
	// else for a guess, a plan or a proposal, which is never kept.
	Basis string `json:"basis,omitempty"`
	// Kind and the rest of what a record says, when they were asked for
	// (KARMAX_MEMORY_FACTCHECK).
	Kind string `json:"kind,omitempty"`
	memory.RecordHints

	// Howto, when set, is a procedure instead of a fact, and Fact its name.
	Howto *memory.Howto `json:"howto,omitempty"`
}

const (
	// BasisSaid: the person said it, decided it or agreed to it.
	BasisSaid = "said"
	// BasisChecked: the assistant reports that it saw or tested it.
	BasisChecked = "checked"
)

// end is the end of the last day the fact holds, zero when it gives none.
func (p Proposal) end() time.Time { return memory.LastDay(p.Ends, memory.OperatorLocation()) }

// Verdict is the door's answer for one proposal.
type Verdict struct {
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason,omitempty"`
}

// CaptureModel is what capture asks. Propose reads; Judge decides, for all
// of one pause's proposals in one decision call.
type CaptureModel interface {
	Propose(ctx context.Context, s Stretch) ([]Proposal, error)
	Judge(ctx context.Context, ps []Proposal) ([]Verdict, error)
}

// Decide is the shared decision call (the runtime's rt.decide).
type Decide func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)

// Ask is one model turn through karmahelper.
type Ask func(ctx context.Context, prompt string) (string, error)

// NewCaptureModel is the model of a running KARMAX: ask proposes, decide
// judges. Either nil gives nil: no model, nothing captured.
func NewCaptureModel(ask Ask, decide Decide) CaptureModel {
	if ask == nil || decide == nil {
		return nil
	}
	return liveModel{ask: ask, decide: decide}
}

type liveModel struct {
	ask    Ask
	decide Decide
}

// maxTurn is how much of one turn is shown.
const maxTurn = 3000

const proposeInstructions = `Below is part of a conversation between a person and a coding assistant, in the directory %s. An assistant that helps this person every day keeps a small memory. Name what it should still know in three months because it would then act differently, and any day still ahead that it must not miss.

Worth keeping:
- a decision the person made and what it rules out, a rule or preference they stated for more than this one task;
- who someone is, what they own or decide, what access an account has;
- how a system is set up or behaves in a way that surprises, and that nobody could read in its code or documents;
- a deadline, expiry, exam, meeting or other event still ahead, with its day in ends. It is worth keeping although it passes.

Rules:
- Usually the answer is {"facts":[]}. A second fact needs a good reason; never more than 3. When in doubt, leave it out.
- Never the state of work (a day still ahead is not that): what is open, merged, deployed, reviewed, blocked, waiting, tested, sent or still to decide, nor a bug, incident, measurement or cost found on the way. Pull requests, tickets, commits and documents hold those.
- Never what the assistant suggested, planned, promised or guessed, unless the person agreed to it.
- A request for this one task ("use X for this") is not a preference.
- Each fact makes sense to someone who has not read this: say which project, repository, system and person. Absolute dates (2026-10-29, never "tomorrow"). One or two short sentences, at most 250 characters. Restate it; never copy what the person typed.
- Never a permission, approval or go-ahead the assistant was given: it was for that moment, and a memory must not pass for one.
- Never a password, key, token or any other secret, nor that one was shared, nor anyone's phone number or email address.
- basis: "said" only when a line of the person here says it or agrees to it; "checked" when the assistant reports having seen or tested it; "guess" for anything else, also when the assistant only tells what the person once said.
- ends: the last day the fact holds, only when the conversation gives that day.
- unclear: true when the fact may concern a different project or company than this directory.

Answer only JSON: {"facts":[{"fact":"…","subject":"…","basis":"said","ends":"YYYY-MM-DD","unclear":false,"why":"…"}]}

CONVERSATION:
`

func (m liveModel) Propose(ctx context.Context, s Stretch) ([]Proposal, error) {
	var b strings.Builder
	fmt.Fprintf(&b, proposeInstructions, s.Dir)
	loc := memory.OperatorLocation() // "tomorrow" is by the person's clock
	for _, t := range s.Turns {
		who := "person"
		if t.Role == "assistant" {
			who = "assistant"
		}
		fmt.Fprintf(&b, "%s %s: %s\n", t.At.In(loc).Format("2006-01-02 15:04"), who, oneLine(t.Text, maxTurn))
	}
	prompt := b.String()
	if memory.HowtosFromEnv() {
		prompt = strings.Replace(prompt, "\nCONVERSATION:\n", howtoInstructions+"\nCONVERSATION:\n", 1)
	}
	if memory.FactCheckFromEnv() != memory.FactCheckOff {
		prompt = strings.Replace(prompt, "\n\nAnswer only JSON: ", "\n"+captureRecord+strings.TrimSuffix(memory.RecordInstructions(), "\n")+"\n\nAnswer only JSON: ", 1)
		prompt = strings.Replace(prompt, `"subject":"…",`, `"subject":"…","subject_type":"…","kind":"…","field":"…",`, 1)
	}
	reply, err := m.ask(ctx, prompt)
	if err != nil {
		return nil, err
	}
	return parseProposals(reply)
}

// captureRecord asks for a record's kind beside each fact.
const captureRecord = `kind: profile (who somebody is) | trait (how they are) | preference | rule (a standing rule) | decision | event (a dated thing) | state (how a thing is now) | fact (anything else)
`

// howtoInstructions ask for a procedure beside the facts.
const howtoInstructions = `
Besides the facts, at most one how-to: a procedure the conversation carried out or explained from start to end, that will be done again (how to deploy X, how to renew Y). Usually there is none. Add it to "facts" as
{"basis":"said|checked","howto":{"name":"what it is called, telling it from similar ones","when":"one sentence, when to use it","steps":["each step, with its exact commands, none that was not there"],"examples":["three requests it answers","each in","different words"]}}
Only steps that worked, never a guess, and never a password, key, token or any other secret in it.
`

func parseProposals(reply string) ([]Proposal, error) {
	i := strings.Index(reply, "{")
	if i < 0 {
		return nil, fmt.Errorf("no JSON object in %q", oneLine(reply, 120))
	}
	var out struct {
		Facts []Proposal `json:"facts"`
	}
	// The first object only: models add a brace or a word after it.
	if err := json.NewDecoder(strings.NewReader(reply[i:])).Decode(&out); err != nil {
		return nil, err
	}
	return out.Facts, nil
}

// doorOptions are the door's choice, each with when it applies.
var doorOptions = map[string]string{
	string(Keep): "in three months an assistant would still act differently for knowing it: a decision and what it rules out, a standing rule or preference, " +
		"who someone is or what they own, or how a system is set up in a way its code and documents do not show",
	string(Until): "a deadline, an appointment, an event or a rule that ends on a day it names",
	string(Drop): "anything else, and whenever in doubt: the state of a pull request, ticket, deploy, incident or task, a measurement or cost, a bug, " +
		"a suggestion nobody agreed to, a permission or approval given to the assistant, a question still open, what a repository, ticket or document records, " +
		"a fact that does not say which project, system or person it is about, or one that another fact here already says",
}

// howtoOptions are the door's choice for a procedure.
var howtoOptions = map[string]string{
	string(Keep): "a procedure that will be done again, with steps somebody could follow without having read the conversation",
	string(Drop): "anything else, and whenever in doubt: something done once, steps that are missing or were not seen to work, " +
		"or what any manual of the tool already says",
}

func (m liveModel) Judge(ctx context.Context, ps []Proposal) ([]Verdict, error) {
	qs := loopkit.Questions{}
	for i, p := range ps {
		if p.Howto != nil {
			qs[strconv.Itoa(i)] = loopkit.Choice("Should memory keep this procedure? "+p.Howto.Text(), howtoOptions)
			continue
		}
		qs[strconv.Itoa(i)] = loopkit.Choice("Should memory keep this fact? "+p.Fact, doorOptions)
	}
	shown := slices.Clone(ps)
	for i := range shown { // the door decides by what it always saw
		shown[i].Kind, shown[i].RecordHints = "", memory.RecordHints{}
	}
	d, err := m.decide(ctx, map[string]any{"facts": shown}, qs)
	if err != nil {
		return nil, err
	}
	out := make([]Verdict, len(ps))
	for i := range ps {
		a, ok := d.Answers[strconv.Itoa(i)]
		if !ok {
			return nil, fmt.Errorf("decision: no answer for fact %d", i)
		}
		why := doorOptions
		if ps[i].Howto != nil {
			why = howtoOptions
		}
		out[i] = Verdict{Outcome: Outcome(a.Choice), Reason: fmt.Sprintf("%s (p=%.2f)", why[a.Choice], a.Probabilities[a.Choice])}
	}
	return out, nil
}

// Recorded is a model that replays recorded answers: the facts proposed per
// stretch key, and the verdict per fact. A stretch it has no answer for
// proposes nothing; a fact it has no verdict for fails the judgement, so
// nothing moves.
type Recorded struct {
	Proposals map[string][]Proposal `json:"proposals"`
	Verdicts  map[string]Verdict    `json:"verdicts"`
	// Asked counts calls, for tests.
	Asked, Judged int `json:"-"`
}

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

// ErrNotRecorded is a judgement the recording does not hold.
var ErrNotRecorded = errors.New("chatmemory: no recorded verdict")

func (r *Recorded) Propose(_ context.Context, s Stretch) ([]Proposal, error) {
	r.Asked++
	return r.Proposals[s.Key()], nil
}

func (r *Recorded) Judge(_ context.Context, ps []Proposal) ([]Verdict, error) {
	r.Judged++
	out := make([]Verdict, len(ps))
	for i, p := range ps {
		v, ok := r.Verdicts[p.Fact]
		if !ok {
			return nil, fmt.Errorf("%w for %q", ErrNotRecorded, p.Fact)
		}
		out[i] = v
	}
	return out, nil
}
