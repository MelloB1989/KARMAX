package routebench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/memory/company90"
	"github.com/MelloB1989/karmax/internal/memroute"
)

// Row is one fact, what both models answered, and what came of it.
type Row struct {
	Case
	// Called says the decision model was asked; a rule may settle a fact first.
	Called bool
	First  memroute.Decision // before the judge
	// Judged says the second model was asked. Reply is what it said, word for
	// word, so that other thresholds can be tried on it.
	Judged bool
	Reply  string `json:",omitempty"`
	Failed string `json:",omitempty"` // why the second model gave no reply
	Final  memroute.Decision
}

// Saved is a run with everything needed to score it again without a call.
type Saved struct {
	Seed       uint64
	All        int // the facts of the company, of which Rows may be a sample
	Thresholds memroute.Thresholds
	Rows       []Row
}

// Ask puts every case to the decision model.
func Ask(ctx context.Context, ask memroute.Asker, cases []Case, names map[string]string, th memroute.Thresholds) []Row {
	var rows []Row
	for _, c := range cases {
		if ctx.Err() != nil {
			break
		}
		r := Row{Case: c}
		r.First = memroute.AskFact(ctx, func(ctx context.Context, state any, qs jev.Questions) (*jev.Result, error) {
			r.Called = true
			return ask(ctx, state, qs)
		}, c.Fact, names, th)
		r.Final = r.First
		rows = append(rows, r)
	}
	return rows
}

// Judge puts what is left unsure to the second model, in at most most calls.
// After each call it runs kept, so that no paid answer is lost.
func (s *Saved) Judge(ctx context.Context, judge memroute.Judge, names map[string]string, most int, kept func() error) error {
	for i := range s.Rows {
		r := &s.Rows[i]
		if most < 1 || ctx.Err() != nil {
			break
		}
		if !memroute.NeedsJudge(r.First) {
			continue
		}
		r.Final = memroute.AskJudge(ctx, func(ctx context.Context, prompt string) (string, error) {
			most--
			r.Judged = true
			reply, err := judge(ctx, prompt)
			if r.Reply = reply; err != nil {
				r.Failed = err.Error()
			}
			return reply, err
		}, r.Fact, r.First, names, nil, s.Thresholds)
		if err := kept(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// With is the run as other thresholds would have decided it, from the saved
// answers. A fact that only these thresholds leave unsure has no reply of the
// second model and stays unsure.
func (s Saved) With(th memroute.Thresholds) Saved {
	s.Thresholds, s.Rows = th, slices.Clone(s.Rows)
	for i := range s.Rows {
		r := &s.Rows[i]
		if len(r.First.Probabilities) > 0 {
			r.First = memroute.FromFact(r.Fact, memroute.AnswersOfRecord(r.First.Probabilities), th)
		}
		r.Final = r.First
		if r.Judged {
			r.Final = memroute.AskJudge(context.Background(), func(context.Context, string) (string, error) {
				if r.Failed != "" {
					return "", errors.New(r.Failed)
				}
				return r.Reply, nil
			}, r.Fact, r.First, nil, nil, th)
		}
	}
	return s
}

// Count is how many facts something holds for.
func (s Saved) Count(is func(Row) bool) (n int) {
	for _, r := range s.Rows {
		if is(r) {
			n++
		}
	}
	return n
}

// Unanswered reports that the decision model was asked and gave no answer.
func (r Row) Unanswered() bool { return r.Called && len(r.First.Probabilities) == 0 }

// Unusable reports that the second model was asked, and that no reply came or
// it broke the form. It is read off the reply's use, so it holds only where
// the fact still needs the judge.
func (r Row) Unusable() bool {
	return r.Judged && memroute.NeedsJudge(r.First) && r.Final.Keep == nil
}

func (s Saved) score(of func(Row) memroute.Decision) Score {
	cases := make([]Case, len(s.Rows))
	for i, r := range s.Rows {
		cases[i] = r.Case
	}
	i := -1
	return Run(context.Background(), cases, func(context.Context, Case) (memroute.Decision, int) {
		i++
		if s.Rows[i].Called {
			return of(s.Rows[i]), 1
		}
		return of(s.Rows[i]), 0
	})
}

// Print writes the scores before and after the judge, the calls and every
// mistake that is left. The company is made up, so its facts may be shown.
func (s Saved) Print(w io.Writer) {
	th := s.Thresholds.WithDefaults()
	asked := s.Count(func(r Row) bool { return r.Judged })
	fmt.Fprintf(w, "%d of the company's %d facts; thresholds: shared %g, private %g, member %g, nobody %g\n", len(s.Rows), s.All, th.Shared, th.Private, th.Member, th.Nobody)
	fmt.Fprintf(w, "calls: %d of the decision model (%d without an answer), %d of the judge (%d without a usable reply)\n",
		s.Count(func(r Row) bool { return r.Called }), s.Count(Row.Unanswered), asked, s.Count(Row.Unusable))
	title := "\nthe decision model alone"
	if asked > 0 {
		title = "\nbefore the judge"
	}
	fmt.Fprintln(w, title)
	s.score(func(r Row) memroute.Decision { return r.First }).Print(w)
	if asked > 0 {
		fmt.Fprintln(w, "\nafter the judge")
		s.score(func(r Row) memroute.Decision { return r.Final }).Print(w)
		if n := s.Count(func(r Row) bool { return memroute.NeedsJudge(r.First) && !r.Judged }); n > 0 {
			fmt.Fprintf(w, "%d facts were for the judge and it was not asked about them; they count as unsure\n", n)
		}
	}
	lines := s.Mistakes()
	fmt.Fprintf(w, "\nmistakes: %d\n", len(lines))
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
}

// Mistakes is one line for each mistake in the final decisions, the leaks first.
func (s Saved) Mistakes() []string {
	var leaks, added, missed []string
	for _, r := range s.Rows {
		general := r.Truth.For == company90.ForAll
		switch {
		case r.Final.Audience == memroute.Shared && !general:
			leaks = append(leaks, r.line("LEAK"))
		case r.Final.Audience != memroute.Shared && general:
			missed = append(missed, r.line("MISSED"))
		}
		for _, m := range r.Final.Members {
			if !general && !slices.Contains(r.Truth.May, m) {
				added = append(added, r.line("ADDED "+m))
			}
		}
	}
	return slices.Concat(leaks, added, missed)
}

func (r Row) line(mistake string) string {
	trap := r.Truth.Trap
	if trap == "" {
		trap = "none"
	}
	answer := string(r.Final.Audience)
	if r.Final.Suggested {
		answer += ", suggested"
	}
	var ps []string
	for _, k := range slices.Sorted(maps.Keys(r.Final.Probabilities)) {
		ps = append(ps, fmt.Sprintf("%s=%.3f", k, r.Final.Probabilities[k]))
	}
	return fmt.Sprintf("%s %s | trap: %s | truth: %s %v | answer: %s %v | layer: %s (%s) | %s | %q", mistake, r.Truth.ID, trap,
		r.Truth.For, r.Truth.May, answer, r.Final.Members, r.Final.Layer, r.Final.Reason, strings.Join(ps, " "), r.Fact.Text)
}

// Write puts the run in a file, whole or not at all.
func (s Saved) Write(file string) error {
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(file+".part", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".part", file)
}

// Load reads a run that Write wrote.
func Load(file string) (Saved, error) {
	var s Saved
	b, err := os.ReadFile(file)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%s is no saved run: %w", file, err)
	}
	if len(s.Rows) == 0 {
		return s, fmt.Errorf("%s holds no decisions", file)
	}
	return s, nil
}
