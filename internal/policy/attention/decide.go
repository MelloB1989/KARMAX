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
	"regexp"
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
	// Critical marks something down in production, a security matter, or a
	// critical system alert, as its source or raiser knows it.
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
	// Condition names the standing condition the item reports, and Clears
	// marks one saying it ended (see sources.Event).
	Condition string
	Clears    bool
	// Asks marks an item a person sent the operator, which a reply would
	// answer. Silence after a page about one is evidence it was not wanted;
	// silence after a page that asks nothing (a reminder, an alarm) is not.
	Asks bool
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
	// Missed marks an item that would have paged but was over before it
	// could: it is a digest line saying so.
	Missed bool
}

// DigestUrgency is the screener's urgency at or above which an item that is
// not urgent still earns a digest line rather than only a record.
const DigestUrgency = 0.5

// Decide is the one function that sets an item's level. Its rules, in order:
//
//  1. A hard-floor approval is critical. Nothing below touches it.
//  2. Backlog is log: it happened before KARMAX was watching.
//  3. The operator's own preference (explicit: said to KARMAX, or written in
//     karmax.yaml) that lowers (routine, log) sets that level — over the
//     source's critical mark and over the expiry promotion below: the
//     operator knows which alarms are production and which meetings matter
//     at 05:45. A "log" said in conversation stops at routine for a critical
//     item unless they said it covers critical ones. One that raises
//     (urgent) only ever raises, after everything else (rule 7).
//  4. Otherwise, something its source marked critical (production down, a
//     security alert) is critical while it is news.
//  5. Otherwise the evidence sets a base level: urgent when the source
//     marked it urgent, the screener escalated it, or the screener's urgency
//     is at the policy's threshold; else routine when its caller marked it
//     notable or the screener scored it at DigestUrgency; else log.
//  6. An urgent item during quiet hours that expires before they end is
//     critical: waiting would mean never.
//  7. An explicit "urgent" raises what is below urgent to urgent. Without
//     one, learned evidence about the item's subject — or about its kind,
//     when several distinct subjects agree — moves a level that is not
//     critical by one: down for the ignored, up for the useful.
//  8. An urgent item that happened too long ago to be news is routine.
//  9. An item that would have paged but has already expired (a reminder for
//     a meeting that began while its turn ran) is a digest line, Missed.
func Decide(it Item, p policy.Policy, prefs []store.AttentionPref, now time.Time) Decision {
	switch {
	case it.Approval:
		return Decision{Level: Critical, Reason: "an approval on the hard floor waits on you"}
	case it.Backlog:
		return Decision{Level: Log, Reason: "from before KARMAX was watching"}
	}
	expired := !it.ExpiresAt.IsZero() && !it.ExpiresAt.After(now)
	missed := func(d Decision) Decision {
		if expired && d.Level >= Urgent {
			return Decision{Level: Routine, Reason: "over before it reached you: " + d.Reason, Pref: d.Pref, Missed: true}
		}
		return d
	}

	// The operator's own word. One that lowers (routine, log) is applied
	// here, over the source's critical mark and the expiry rule. One that
	// raises (urgent) only ever raises: it is applied at the end, and never
	// holds back what would have paged anyway.
	explicit, hasExplicit := explicitFor(it, prefs)
	if hasExplicit && !validPrefLevel(explicit.Level) {
		hasExplicit = false // unreadable: no preference, never a raise
	}
	raise := false
	if hasExplicit {
		if lvl, ok := ParseLevel(explicit.Level); ok && lvl < Urgent {
			// A "never tell me" said in conversation lowers a critical item
			// only as far as the digest, unless the operator said it covers
			// critical ones too: an outage is never silently lost to a
			// preference about the noise around it.
			if lvl == Log && it.Critical && !explicit.CoversCritical && !strings.HasPrefix(explicit.ID, configPrefPrefix) {
				lvl = Routine
			}
			return missed(Decision{Level: lvl, Reason: "you asked: " + describePref(explicit), Pref: explicit.ID})
		}
		raise = true
	}
	raised := func(d Decision) Decision {
		if raise && d.Level < Urgent {
			return Decision{Level: Urgent, Reason: "you asked: " + describePref(explicit), Pref: explicit.ID}
		}
		return d
	}
	if it.Critical && p.Fresh(it.At, now) {
		return missed(Decision{Level: Critical, Reason: "marked critical"})
	}

	var d Decision
	switch {
	case it.SourceUrgent || it.Critical:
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

	if d.Level == Urgent && !expired && p.Fresh(it.At, now) && p.InQuiet(now) {
		expires := it.ExpiresAt
		if expires.IsZero() && it.At.After(now) {
			expires = it.At
		}
		if !expires.IsZero() && expires.Before(p.QuietEnd(now)) {
			return Decision{Level: Critical, Reason: "over before your quiet hours end: " + d.Reason}
		}
	}

	if raise {
		d = raised(d)
	} else if pr, effect, ok := learnedFor(it, prefs, p, now); ok {
		switch {
		case effect < 0 && d.Level > Log:
			d = Decision{Level: d.Level - 1, Reason: "you have not wanted these: " + describePref(pr), Pref: pr.ID}
		case effect > 0 && d.Level == Routine:
			d = Decision{Level: Urgent, Reason: "you act on these: " + describePref(pr), Pref: pr.ID}
		}
	}

	if d.Level == Urgent && !p.Fresh(it.At, now) && !raise {
		d = Decision{Level: Routine, Reason: "too old to be news: " + d.Reason, Pref: d.Pref}
	}
	return missed(d)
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
		if v == want {
			return true
		}
		if !pr.Explicit {
			continue
		}
		// The operator's own may name a pattern ("*-staging-*") or part of
		// a name ("Alex" for "Alex Example").
		if strings.ContainsAny(want, "*?") {
			if globMatch(want, v) {
				return true
			}
			continue
		}
		if strings.Contains(v, want) {
			return true
		}
	}
	return false
}

// validPrefLevel reports a level an explicit preference may name.
func validPrefLevel(level string) bool {
	lvl, ok := ParseLevel(level)
	return ok && lvl != Critical
}

// globMatch matches a pattern whose * and ? stand for any characters, / and
// all: "*docs*" matches "acme/docs".
func globMatch(pattern, v string) bool {
	var b strings.Builder
	b.WriteString("^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(v)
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

// KindWideSubjects is how many distinct subjects of one kind (source and
// type) must each have earned the same learned effect before that effect
// applies to the whole kind — to subjects never seen. Four ignored DMs from
// one person say something about that person, not about everyone.
const KindWideSubjects = 3

// kindPrefPrefix names a kind-wide learned preference. It is derived from
// the subjects' evidence each time, never stored, so undoing it undoes them.
const kindPrefPrefix = "learned-kind:"

// learnedEffect is what a learned preference's evidence does now: -1 lowers,
// +1 raises, 0 nothing. Rounded: evidence fades a little between pages, and
// the fourth of four ignored pages an hour apart is still the fourth.
func learnedEffect(pr store.AttentionPref, p policy.Policy, now time.Time) int {
	score := math.Round(Faded(pr, p.HalfLife(), now))
	limit := float64(p.IgnoredToDemote())
	switch {
	case score <= -limit:
		return -1
	case score >= limit:
		return 1
	}
	return 0
}

// learnedFor is the learned evidence that applies to an item: about one of
// its subjects when there is any, else about its kind, when enough distinct
// subjects of that kind agree. It returns the preference to name, and its
// effect.
func learnedFor(it Item, prefs []store.AttentionPref, p policy.Policy, now time.Time) (store.AttentionPref, int, bool) {
	var (
		best       store.AttentionPref
		bestEffect int
		found      bool
		down, up   int
	)
	primary := primaryKey(it.Subjects)
	for _, pr := range prefs {
		if pr.Explicit || !pr.RemovedAt.IsZero() {
			continue
		}
		effect := learnedEffect(pr, p, now)
		if ok, _ := matches(pr, it); ok {
			// Evidence about this very subject decides, even when it says
			// "no change": it outranks what the kind suggests.
			if !found || abs(effect) > abs(bestEffect) {
				best, bestEffect, found = pr, effect, true
			}
			continue
		}
		// The kind counts distinct values of one subject key — the one that
		// says who or what asked — so one person's DMs, filed by sender and
		// by space, are one subject, not two.
		if strings.EqualFold(pr.Source, it.Source) && strings.EqualFold(pr.Type, it.Type) &&
			pr.SubjectKey != "" && strings.EqualFold(pr.SubjectKey, primary) {
			switch effect {
			case -1:
				down++
			case 1:
				up++
			}
		}
	}
	if found {
		return best, bestEffect, bestEffect != 0
	}
	kind := store.AttentionPref{ID: kindPrefID(it.Source, it.Type, primary), Source: it.Source, Type: it.Type}
	switch {
	case down >= KindWideSubjects && up == 0:
		kind.Note = fmt.Sprintf("learned from %d of its kind", down)
		return kind, -1, true
	case up >= KindWideSubjects && down == 0:
		kind.Note = fmt.Sprintf("learned from %d of its kind", up)
		return kind, 1, true
	}
	return store.AttentionPref{}, 0, false
}

func kindPrefID(source, typ, key string) string {
	return strings.ToLower(kindPrefPrefix + source + "|" + typ + "|" + key)
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Faded is a learned preference's score as of now: evidence halves every
// half-life since it was last added to.
func Faded(pr store.AttentionPref, halfLife time.Duration, now time.Time) float64 {
	if halfLife <= 0 || pr.LastSeen.IsZero() || !now.After(pr.LastSeen) {
		return pr.Score
	}
	return pr.Score * math.Pow(0.5, float64(now.Sub(pr.LastSeen))/float64(halfLife))
}

// describePref names what a preference matches, as the operator would say
// it: "gchat dm from Alex Example", "every github ci_failed".
func describePref(pr store.AttentionPref) string {
	kind := strings.TrimSpace(strings.ReplaceAll(pr.Source+" "+pr.Type, "_", " "))
	if kind == "" {
		kind = "anything"
	}
	var b strings.Builder
	b.WriteString(kind)
	if v := pr.SubjectValue; v != "" {
		switch strings.ToLower(pr.SubjectKey) {
		case "sender", "from", "author", "person":
			b.WriteString(" from " + v)
		case "repo", "space", "channel", "project", "calendar":
			b.WriteString(" in " + v)
		default:
			b.WriteString(" about " + v)
		}
	}
	if pr.Contains != "" {
		fmt.Fprintf(&b, " mentioning %q", pr.Contains)
	}
	if strings.HasPrefix(pr.ID, kindPrefPrefix) {
		return "every " + b.String() + " (" + pr.Note + ")"
	}
	return b.String()
}
