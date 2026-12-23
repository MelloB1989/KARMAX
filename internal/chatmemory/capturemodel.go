package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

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
}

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

const proposeInstructions = `Below is part of a conversation between a person and a coding assistant, in the directory %s. Name the facts in it that someone would still want to know weeks from now: a decision, a preference the person stated, a fact about a person, a system or a project, a plan or deadline with a date.

Rules:
- At most 5 facts. Most conversations have none: then answer {"facts":[]}.
- Each fact stands alone: full names, absolute dates (2026-10-29, never "tomorrow"). Restate it; never copy what the person typed.
- Never a password, key, token or any other secret, nor that one was shared.
- Not progress ("tests pass", "3 of 7 done"), logs, command output, or what the code itself already shows.
- ends: the last day the fact holds, when the conversation gives one.
- unclear: true when the fact may concern a different project or company than this directory.

Answer only JSON: {"facts":[{"fact":"…","subject":"…","ends":"YYYY-MM-DD","unclear":false,"why":"…"}]}

CONVERSATION:
`

func (m liveModel) Propose(ctx context.Context, s Stretch) ([]Proposal, error) {
	var b strings.Builder
	fmt.Fprintf(&b, proposeInstructions, s.Dir)
	for _, t := range s.Turns {
		who := "person"
		if t.Role == "assistant" {
			who = "assistant"
		}
		fmt.Fprintf(&b, "%s %s: %s\n", t.At.UTC().Format("2006-01-02 15:04"), who, oneLine(t.Text, 2000))
	}
	reply, err := m.ask(ctx, b.String())
	if err != nil {
		return nil, err
	}
	return parseProposals(reply)
}

func parseProposals(reply string) ([]Proposal, error) {
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j <= i {
		return nil, fmt.Errorf("no JSON object in %q", oneLine(reply, 120))
	}
	var out struct {
		Facts []Proposal `json:"facts"`
	}
	if err := json.Unmarshal([]byte(reply[i:j+1]), &out); err != nil {
		return nil, err
	}
	return out.Facts, nil
}

// doorOptions are the door's choice, each with when it applies.
var doorOptions = map[string]string{
	string(Keep):  "a decision, a preference, or a fact about a person, a system or a project that stays true for months",
	string(Until): "true only for a while: a status, a plan, a deadline, an appointment",
	string(Drop):  "progress, a log line, an alarm, a to-do already done, or something the repository itself records",
}

func (m liveModel) Judge(ctx context.Context, ps []Proposal) ([]Verdict, error) {
	qs := loopkit.Questions{}
	for i, p := range ps {
		qs[strconv.Itoa(i)] = loopkit.Choice("Should memory keep this fact? "+p.Fact, doorOptions)
	}
	d, err := m.decide(ctx, map[string]any{"facts": ps}, qs)
	if err != nil {
		return nil, err
	}
	out := make([]Verdict, len(ps))
	for i := range ps {
		a, ok := d.Answers[strconv.Itoa(i)]
		if !ok {
			return nil, fmt.Errorf("decision: no answer for fact %d", i)
		}
		out[i] = Verdict{Outcome: Outcome(a.Choice), Reason: fmt.Sprintf("%s (p=%.2f)", doorOptions[a.Choice], a.Probabilities[a.Choice])}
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

// endOf is a proposal's last day, or a default after at.
func endOf(p Proposal, at time.Time, def time.Duration) time.Time {
	if d, err := time.Parse("2006-01-02", strings.TrimSpace(p.Ends)); err == nil {
		return d.Add(24*time.Hour - time.Second)
	}
	return at.Add(def)
}
