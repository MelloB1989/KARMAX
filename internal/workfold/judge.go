package workfold

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Decide is the shared decision call, and Ask one model turn.
type (
	Decide func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)
	Ask    func(ctx context.Context, prompt string) (string, error)
)

// NewJudge is the judge of a running KARMAX: decide says whether anything
// lasts, ask words it. Either nil gives nil, and nothing is folded.
func NewJudge(ask Ask, decide Decide) Judge {
	if ask == nil || decide == nil {
		return nil
	}
	j := liveJudge{ask: ask, decide: decide}
	if memory.HowtosFromEnv() {
		return teachingJudge{j, howto.New(howto.Decide(decide), howto.Ask(ask))}
	}
	return j
}

// teachingJudge also reads the procedure an item carried out.
type teachingJudge struct {
	Judge
	howtos howto.Model
}

func (j teachingJudge) Lasts(ctx context.Context, it work.Item, events []work.EventLine, earlier string) (Verdict, error) {
	v, err := j.Judge.Lasts(ctx, it, events, earlier)
	if err != nil {
		return v, err
	}
	// A how-to that cannot be read never holds up the fact.
	h, err := howto.From(ctx, j.howtos, safety.Mask(describe(it, events, "")))
	if err != nil {
		v.Why = strings.TrimSpace(v.Why + " (no how-to read: " + err.Error() + ")")
		return v, nil
	}
	v.Howto = h
	return v, nil
}

type liveJudge struct {
	ask    Ask
	decide Decide
}

const (
	lasts   = "lasts"
	nothing = "nothing"
	// maxFact is the longest fact kept of one item.
	maxFact = 600
)

var lastsOptions = map[string]string{
	lasts: "in three months someone would still act differently for knowing it: a decision and what it rules out, " +
		"a rule or preference, who owns or decides something, or how a system is set up now",
	nothing: "anything else, and whenever in doubt: that the work was done, progress, a fix, a build, a deploy or a review, " +
		"which the record of work, the repository or the ticket already holds",
}

const factPrompt = `A piece of work is finished. Write the one thing about it that is still worth knowing in three months, for an assistant that has not seen the work.

- One or two short sentences, at most 400 characters. Name the project, system or person it is about. Absolute dates only.
- What was decided or is now so, not that work was done.
- Only what the text below says. Never a password, key or token, a phone number or an email address.
%s- If nothing lasts, answer exactly NOTHING. Otherwise answer with the sentences alone.

`

const earlierPrompt = `- The work was finished once before and then taken up again. Memory still says what is under "earlier"; your sentences take its place, so say what holds now, and keep of it only what is still true. If it is still right as it stands, answer NOTHING.
`

func (j liveJudge) Lasts(ctx context.Context, it work.Item, events []work.EventLine, earlier string) (Verdict, error) {
	about := describe(it, events, earlier)
	why := "it was done again"
	// What an item said before is looked at again without asking whether it
	// lasts: a question about it could leave the old answer standing.
	if earlier == "" {
		d, err := j.decide(ctx, map[string]any{"finished_work": about},
			loopkit.Questions{"lasts": loopkit.Choice("Does anything about this finished work belong in long-term memory?", lastsOptions)})
		if err != nil {
			return Verdict{}, err
		}
		a, ok := d.Answers["lasts"]
		if !ok {
			return Verdict{}, errors.New("decision: no answer")
		}
		why = fmt.Sprintf("%s (p=%.2f)", a.Choice, a.Probabilities[a.Choice])
		if a.Choice != lasts {
			return Verdict{Why: why}, nil
		}
	}
	again := ""
	if earlier != "" {
		again = earlierPrompt
	}
	reply, err := j.ask(ctx, fmt.Sprintf(factPrompt, again)+safety.Fence("the record of work", about))
	if err != nil {
		return Verdict{}, err
	}
	fact := strings.Join(strings.Fields(reply), " ")
	if fact == "" {
		return Verdict{}, errors.New("the model gave no answer")
	}
	if strings.EqualFold(strings.Trim(fact, `."'*`+"`"), nothing) {
		return Verdict{Why: "nothing to say"}, nil
	}
	if n := len([]rune(fact)); n > maxFact {
		return Verdict{}, fmt.Errorf("the model gave %d characters for one fact, of at most %d", n, maxFact)
	}
	return Verdict{Lasts: true, Fact: fact, Why: why}, nil
}

func describe(it work.Item, events []work.EventLine, earlier string) string {
	var b strings.Builder
	line := func(k, v string) {
		if v = strings.Join(strings.Fields(v), " "); v != "" {
			fmt.Fprintf(&b, "%s: %.1500s\n", k, v)
		}
	}
	line("title", it.Title)
	line("summary", it.Summary)
	line("outcome", it.Outcome)
	for _, e := range events {
		line("event", e.What)
	}
	line("earlier", earlier)
	return b.String()
}
