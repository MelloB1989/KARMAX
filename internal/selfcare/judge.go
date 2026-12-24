package selfcare

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Whose a fault is.
const (
	whoseKarmax   = "karmax"
	whoseOperator = "operator"
	whoseOutside  = "outside"
)

// verdict is what the decision model made of a fault. It changes how urgent
// the fault is and who looks at it, never whether it exists.
type verdict struct {
	Model    string  `json:"model"`
	Real     float64 `json:"real"`
	Whose    string  `json:"whose"`
	WhoseP   float64 `json:"whose_p"`
	Urgency  float64 `json:"urgency"` // 0 to 3
	JudgedAt int64   `json:"judged_at"`
}

const (
	noiseBelow     = 0.3
	operatorsAbove = 0.8
)

func (v *verdict) operators() bool {
	return v.Real >= 0.5 && v.Whose == whoseOperator && v.WhoseP >= operatorsAbove
}

func (f *fault) noise() bool {
	return f.Verdict != nil && f.Verdict.Real < noiseBelow && rank(f.rule()) < rank("high")
}

func questions() loopkit.Questions {
	return loopkit.Questions{
		"real": loopkit.Noul("Is this a fault, something that should not happen and costs something, rather than an expected condition logged as an error?").
			When("work was lost, late or wrong, or will be", "it is expected, harmless, or already handled by a retry"),
		"whose": loopkit.Choice("Who can put it right?", map[string]string{
			whoseKarmax:   "it is in this program's own code, recipes or configuration, which it can change itself",
			whoseOperator: "it needs the person who runs it: a sign-in, a payment, a permission, or something physical",
			whoseOutside:  "it is in somebody else's service, and will pass or has to be worked around",
		}),
		"urgency": loopkit.Score("How soon does it have to be fixed?",
			"never; it is noise", "when there is time", "today", "now: work or messages are being lost"),
	}
}

// judge asks about the faults not judged yet, a few at a time. The first
// failure ends it: the model is as likely to be down for the next one.
func (c *Checker) judge(ctx context.Context, open []*fault, items map[*fault]work.Item) {
	if c.o.Decide == nil {
		return
	}
	asked := 0
	for _, f := range open {
		if f.Verdict != nil || asked == judgePerCheck {
			continue
		}
		asked++
		jctx, cancel := context.WithTimeout(ctx, judgeTimeout)
		d, err := c.o.Decide(jctx, f.facts(items[f]), questions())
		cancel()
		if err != nil || d == nil {
			c.o.Log.Warn("a fault could not be judged; its item says so", zap.String("item", f.Item), zap.Error(err))
			return
		}
		a := d.Answers["whose"]
		p, ok := a.Probabilities[a.Choice]
		if !ok {
			p = a.Confidence
		}
		urgency, _ := d.Score("urgency")
		f.Verdict = &verdict{Model: d.Model, Real: d.Noul("real"), Whose: a.Choice, WhoseP: p, Urgency: urgency, JudgedAt: c.o.Now().UnixMilli()}
		if err := c.save(f); err != nil {
			c.o.Log.Warn("a verdict could not be stored", zap.Error(err))
			return
		}
	}
}

// facts is what the model is shown: counts and the template, never the values
// that were taken out of it.
func (f *fault) facts(it work.Item) map[string]any {
	return map[string]any{
		"what":                 f.title(),
		"kind":                 f.Kind,
		"times seen":           f.Count,
		"first seen":           time.UnixMilli(f.First).UTC().Format(time.RFC3339),
		"last seen":            time.UnixMilli(f.Last).UTC().Format(time.RFC3339),
		"worked since":         f.Successes,
		"failed fixes":         f.Attempts,
		"somebody works on it": it.Owner.Kind != "",
	}
}

// rule is the severity that needs no model.
func (f *fault) rule() string {
	switch {
	case f.Kind == KindCall, f.Paying:
		// Everything that uses the service goes without, every time.
		return "high"
	case f.Kind == KindDelivery:
		return "medium" // an event was lost
	}
	return "low"
}

func rank(severity string) int {
	switch severity {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

// severity is the rule's, or the model's when that is higher.
func (f *fault) severity() string {
	s := f.rule()
	if v := f.Verdict; v != nil && v.Real >= noiseBelow {
		judged := "low"
		switch {
		case v.Urgency >= 2.5:
			judged = "high"
		case v.Urgency >= 1.5:
			judged = "medium"
		}
		if rank(judged) > rank(s) {
			s = judged
		}
	}
	return s
}

func (f *fault) summary() string {
	var b strings.Builder
	if v := f.Verdict; v == nil {
		b.WriteString("This fault is not judged yet; its severity is from a rule.")
	} else {
		who := map[string]string{whoseKarmax: "KARMAX's own to fix", whoseOperator: "the operator's to fix", whoseOutside: "in somebody else's service"}[v.Whose]
		fmt.Fprintf(&b, "Judged %.0f%% likely a real fault, %s.", 100*v.Real, who)
	}
	if f.Paying {
		b.WriteString(" The service asks to be paid.")
	}
	if f.Attempts > 0 {
		fmt.Fprintf(&b, " It came back after %d attempts to fix it.", f.Attempts)
	}
	b.WriteString(" The checker closes it once it stays away and the path works; finishing it by hand opens it again.")
	return b.String()
}

// Said by services that want money before they answer again. 402 counts only
// where a status stands: after "HTTP", "status", "code" or a client's name.
var rePaying = regexp.MustCompile(`(?i)(?:^|\s)(?:https?(?:/[\d.]+)?|status(?: ?code)?|code|error|[a-z_-]+:):?\s*402\b` +
	`|\b402 payment\b|\bpayment[ _]required\b|\b(?:no|insufficient|out of|not enough)[ _](?:credits?|funds|balance)\b` +
	`|\bcredit balance is\b|\bbilling (?:hard )?limit\b`)

func needsPaying(msg string) bool {
	if len(msg) > maxMessage {
		msg = msg[:maxMessage]
	}
	return rePaying.MatchString(msg)
}
