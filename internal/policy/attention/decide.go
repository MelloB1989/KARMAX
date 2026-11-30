// Package attention decides what reaches the operator, and when.
//
// Paging used to be decided by each source's fixed rules: a source marked an
// event urgent, reflex floored it to escalate, and the turn's report went to
// the operator's WhatsApp whatever the hour, however often the same kind of
// thing had been ignored. Anything not paged went to an in-app inbox nobody
// opens, so it was lost.
//
// Now every message bound for the operator carries an attention level,
// decided in one place (Decide) from what is known about it: its source's
// mark and the screener's verdict as evidence, the operating policy, and what
// the operator's reactions to earlier pages have taught (preferences). The
// level decides delivery: critical pages now, urgent pages now outside quiet
// hours, routine waits for the next digest, log is recorded only. Every page
// is recorded with what the operator then did about it, and that feeds the
// preferences back.
package attention

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
)

// Level is how much of the operator's attention something deserves.
type Level int

const (
	// Log is recorded only.
	Log Level = iota
	// Routine never pages: it goes to the next digest.
	Routine
	// Urgent pages now, outside quiet hours; in them it waits for their end.
	Urgent
	// Critical pages now, even in quiet hours: a hard-floor approval,
	// something down or a security matter, something that expires before
	// quiet hours end.
	Critical
)

var levelNames = [...]string{"log", "routine", "urgent", "critical"}

func (l Level) String() string {
	if l < Log || l > Critical {
		return "log"
	}
	return levelNames[l]
}

// ParseLevel reads a level's name.
func ParseLevel(s string) (Level, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for i, n := range levelNames {
		if n == s {
			return Level(i), true
		}
	}
	return Log, false
}

// Item is one thing bound for the operator, with the evidence its level is
// decided from.
type Item struct {
	// ID is stable for the thing: the same ID is never delivered twice.
	ID     string
	Source string
	Type   string
	// Subjects name what the item is about — sender, repo, space, alarm,
	// component — by the key the source used. Preferences match on them.
	Subjects map[string]string
	// Title is one line, for a digest. Body is the page itself.
	Title string
	Body  string
	// Thread names what the item is about, so a newer item about the same
	// thing supersedes or resolves a held older one.
	Thread string
	// At is when it happened, or for something scheduled, when it happens.
	At time.Time
	// ExpiresAt is when it stops mattering, if known. A scheduled item
	// expires at At.
	ExpiresAt time.Time

	// Approval marks a decision on the hard floor that waits on the operator.
	Approval bool
	// Critical marks something down, a security matter, or a critical system
	// alert.
	Critical bool
	// SourceUrgent is the source's own mark that the operator should hear
	// about this now. Evidence, not a verdict.
	SourceUrgent bool
	// Backlog marks an item from before KARMAX was watching: context.
	Backlog bool
	// Screened, Urgency and Escalate are the screener's verdict.
	Screened bool
	Urgency  float64
	Escalate bool
	// NeedsYou marks an item that waits on the operator, as against one
	// KARMAX handled for them. It places the item in a digest; it does not
	// change its level.
	NeedsYou bool
	// Notable marks an item worth a digest line when nothing else says so.
	Notable bool
}

// Decision is an item's level and why.
type Decision struct {
	Level  Level
	Reason string
	// Pref names the preference that changed the level, if one did.
	Pref string
}

// DigestUrgency is the screener's urgency at or above which an item that is
// not urgent still earns a digest line rather than only a record.
const DigestUrgency = 0.5

// Decide is the one function that sets an item's level. Its rules, in order:
//
//  1. A hard-floor approval, or an item marked critical, is critical. Nothing
//     below can lower it.
//  2. Backlog is log: it happened before KARMAX was watching.
//  3. The evidence sets a base level: urgent when the source marked it, the
//     screener escalated it, or the screener's urgency is at the policy's
//     threshold; else routine when its caller marked it notable or the
//     screener scored it at DigestUrgency; else log.
//  4. The operator's own instruction (an explicit preference) that matches
//     sets the level it names. Without one, a learned preference with enough
//     net evidence moves it one level: down for the ignored and the unwanted,
//     up for the useful.
//  5. An urgent item that happened too long ago to be news is routine.
//  6. An urgent item during quiet hours that expires before they end is
//     critical: waiting would mean never.
func Decide(it Item, p policy.Policy, prefs []store.AttentionPref, now time.Time) Decision {
	switch {
	case it.Approval:
		return Decision{Level: Critical, Reason: "an approval on the hard floor waits on you"}
	case it.Critical:
		return Decision{Level: Critical, Reason: "marked critical"}
	case it.Backlog:
		return Decision{Level: Log, Reason: "from before KARMAX was watching"}
	}

	var d Decision
	switch {
	case it.SourceUrgent:
		d = Decision{Level: Urgent, Reason: "its source marked it urgent"}
	case it.Escalate:
		d = Decision{Level: Urgent, Reason: "screening escalated it"}
	case it.Screened && it.Urgency >= p.Threshold():
		d = Decision{Level: Urgent, Reason: fmt.Sprintf("screened urgency %.2f", it.Urgency)}
	case it.Notable:
		d = Decision{Level: Routine, Reason: "worth a line in the digest"}
	case it.Screened && it.Urgency >= DigestUrgency:
		d = Decision{Level: Routine, Reason: fmt.Sprintf("screened urgency %.2f", it.Urgency)}
	default:
		d = Decision{Level: Log, Reason: "nothing says you need it"}
	}

	if pr, ok := explicitFor(it, prefs); ok {
		if lvl, ok := ParseLevel(pr.Level); ok && lvl != Critical && lvl != d.Level {
			d = Decision{Level: lvl, Reason: "you asked: " + describePref(pr), Pref: pr.ID}
		}
	} else if pr, score, ok := learnedFor(it, prefs, p, now); ok {
		// Rounded: evidence fades a little between pages, and the fourth of
		// four ignored pages an hour apart is still the fourth.
		limit, score := float64(p.IgnoredToDemote()), math.Round(score)
		switch {
		case score <= -limit && d.Level > Log:
			d = Decision{Level: d.Level - 1, Reason: fmt.Sprintf("you have not wanted these (%s, %.1f)", describePref(pr), score), Pref: pr.ID}
		case score >= limit && d.Level == Routine:
			d = Decision{Level: Urgent, Reason: fmt.Sprintf("you act on these (%s, %.1f)", describePref(pr), score), Pref: pr.ID}
		}
	}

	if d.Level == Urgent && !p.Fresh(it.At, now) {
		d = Decision{Level: Routine, Reason: "too old to be news: " + d.Reason, Pref: d.Pref}
	}

	if d.Level == Urgent && p.InQuiet(now) {
		expires := it.ExpiresAt
		if expires.IsZero() && it.At.After(now) {
			expires = it.At
		}
		if !expires.IsZero() && expires.Before(p.QuietEnd(now)) {
			d = Decision{Level: Critical, Reason: "expires before quiet hours end: " + d.Reason, Pref: d.Pref}
		}
	}
	return d
}

// matches reports whether a preference applies to an item, and how specific
// it is (the number of things it names).
func matches(pr store.AttentionPref, it Item) (bool, int) {
	n := 0
	if pr.Source != "" {
		if !strings.EqualFold(pr.Source, it.Source) {
			return false, 0
		}
		n++
	}
	if pr.Type != "" {
		if !strings.EqualFold(pr.Type, it.Type) {
			return false, 0
		}
		n++
	}
	if pr.SubjectValue != "" {
		if !subjectMatches(pr, it) {
			return false, 0
		}
		n += 2
	}
	if pr.Contains != "" {
		hay := strings.ToLower(it.Title + "\n" + it.Body)
		if !strings.Contains(hay, strings.ToLower(pr.Contains)) {
			return false, 0
		}
		n++
	}
	return n > 0, n
}

// subjectMatches: a learned preference names its subject exactly, as it was
// seen; the operator's own may name part of it ("Alex" for "Alex Example").
func subjectMatches(pr store.AttentionPref, it Item) bool {
	want := strings.ToLower(strings.TrimSpace(pr.SubjectValue))
	for k, v := range it.Subjects {
		if pr.SubjectKey != "" && !strings.EqualFold(pr.SubjectKey, k) {
			continue
		}
		v = strings.ToLower(strings.TrimSpace(v))
		if v == want || (pr.Explicit && strings.Contains(v, want)) {
			return true
		}
	}
	return false
}

// explicitFor is the most specific of the operator's own preferences that
// match; the newest wins a tie.
func explicitFor(it Item, prefs []store.AttentionPref) (store.AttentionPref, bool) {
	var best store.AttentionPref
	bestN := 0
	for _, pr := range prefs {
		if !pr.Explicit || !pr.RemovedAt.IsZero() {
			continue
		}
		ok, n := matches(pr, it)
		if !ok {
			continue
		}
		if n > bestN || (n == bestN && pr.ChangedAt.After(best.ChangedAt)) {
			best, bestN = pr, n
		}
	}
	return best, bestN > 0
}

// minLearnedScore is the faded score below which a learned preference is no
// longer evidence of anything.
const minLearnedScore = 0.5

// learnedFor is the most specific learned preference that matches and still
// carries evidence, with its score faded to now.
func learnedFor(it Item, prefs []store.AttentionPref, p policy.Policy, now time.Time) (store.AttentionPref, float64, bool) {
	var (
		best      store.AttentionPref
		bestScore float64
		bestN     int
	)
	for _, pr := range prefs {
		if pr.Explicit || !pr.RemovedAt.IsZero() {
			continue
		}
		ok, n := matches(pr, it)
		if !ok {
			continue
		}
		score := Faded(pr, p.HalfLife(), now)
		if math.Abs(score) < minLearnedScore {
			continue
		}
		// The more specific wins; between equals, the stronger evidence.
		if n > bestN || (n == bestN && math.Abs(score) > math.Abs(bestScore)) {
			best, bestScore, bestN = pr, score, n
		}
	}
	return best, bestScore, bestN > 0
}

// Faded is a learned preference's score as of now: evidence halves every
// half-life since it was last added to.
func Faded(pr store.AttentionPref, halfLife time.Duration, now time.Time) float64 {
	if halfLife <= 0 || pr.LastSeen.IsZero() || !now.After(pr.LastSeen) {
		return pr.Score
	}
	return pr.Score * math.Pow(0.5, float64(now.Sub(pr.LastSeen))/float64(halfLife))
}

// describePref names what a preference matches, in words.
func describePref(pr store.AttentionPref) string {
	var parts []string
	if pr.Source != "" {
		parts = append(parts, pr.Source)
	}
	if pr.Type != "" {
		parts = append(parts, pr.Type)
	}
	if pr.SubjectValue != "" {
		if pr.SubjectKey != "" {
			parts = append(parts, pr.SubjectKey+" "+pr.SubjectValue)
		} else {
			parts = append(parts, pr.SubjectValue)
		}
	}
	if pr.Contains != "" {
		parts = append(parts, fmt.Sprintf("mentioning %q", pr.Contains))
	}
	if len(parts) == 0 {
		return "everything"
	}
	return strings.Join(parts, " · ")
}
