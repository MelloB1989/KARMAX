package attention

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Learning from the operator.
//
// Every page is recorded with what it was about. What the operator does in
// the window after it is its outcome: a reply about it means it was useful, a
// reply that pushes it away means it was not wanted, and silence means it was
// ignored — a weak no. Each outcome adds evidence to a learned preference per
// thing the page was about (its kind, and each subject), and that evidence
// fades with time. Decide reads the most specific one.

// Outcomes of a page.
const (
	OutcomeUseful   = "useful"
	OutcomeUnwanted = "unwanted"
	OutcomeIgnored  = "ignored"
)

// outcomeWeight is how much one outcome moves a learned preference. Being
// told off counts for more than one silence, and more than one thank-you.
var outcomeWeight = map[string]float64{
	OutcomeUseful:   1,
	OutcomeUnwanted: -2,
	OutcomeIgnored:  -1,
}

// negativeCues are how a reply says "don't tell me this". Plain phrases a
// person writes, not anything about who or what was paged.
var negativeCues = []string{
	"don't ping", "dont ping", "do not ping", "stop pinging",
	"don't tell me", "dont tell me", "do not tell me", "stop telling",
	"don't notify", "dont notify", "stop notifying", "stop sending",
	"don't need to know", "dont need to know", "not needed", "no need to tell",
	"not important", "don't care", "dont care", "who cares", "irrelevant",
	"spam", "useless", "why are you telling", "why did you ping", "not useful", "👎",
}

// IsNegative reports a reply that pushes a page away.
func IsNegative(text string) bool {
	t := strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	for _, c := range negativeCues {
		if strings.Contains(t, c) {
			return true
		}
	}
	return false
}

// Observe reads a message the operator sent KARMAX for what it says about
// recent pages. quoted marks a reply to one of KARMAX's own messages.
//
// A reply naming something a page was about (its sender, repo, title) is
// about that page; otherwise a quoted reply, or a reply while only one page
// is open, is about the latest one. Anything else is not read as a reaction.
func (e *Engine) Observe(text string, quoted bool, at time.Time) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if at.IsZero() {
		at = e.now()
	}
	open, err := e.store.OpenAttentionPages(at.Add(-e.policy.LearnWindow()))
	if err != nil || len(open) == 0 {
		return
	}
	var about []store.AttentionPage
	for _, p := range open {
		if !p.SentAt.After(at) && mentions(text, p) {
			about = append(about, p)
		}
	}
	if len(about) == 0 && (quoted || len(open) == 1) && !open[0].SentAt.After(at) {
		about = open[:1]
	}
	outcome := OutcomeUseful
	if IsNegative(text) {
		outcome = OutcomeUnwanted
	}
	for _, p := range about {
		e.setOutcome(p, outcome, at)
	}
}

// mentions reports whether text names something a page was about.
func mentions(text string, p store.AttentionPage) bool {
	t := strings.ToLower(text)
	for _, v := range p.Subjects {
		if v = strings.ToLower(strings.TrimSpace(v)); len(v) >= 3 && strings.Contains(t, v) {
			return true
		}
	}
	// Two of the title's longer words are a reference to it; one is chance.
	hits := 0
	for _, w := range strings.Fields(strings.ToLower(p.Title)) {
		w = strings.Trim(w, ".,:;!?()[]\"'“”·—-#")
		if len(w) >= 5 && strings.Contains(t, w) {
			hits++
		}
	}
	return hits >= 2
}

// Feedback records an outcome for the page about an item, as the operator
// reported it through a tool or a button.
func (e *Engine) Feedback(itemID, outcome string) error {
	if _, ok := outcomeWeight[outcome]; !ok {
		return fmt.Errorf("unknown outcome %q", outcome)
	}
	pages, err := e.store.OpenAttentionPages(time.Time{})
	if err != nil {
		return err
	}
	for _, p := range pages {
		if p.ItemID == itemID {
			e.setOutcome(p, outcome, e.now())
			return nil
		}
	}
	return fmt.Errorf("no open page for %q", itemID)
}

// sweepIgnored closes the pages nobody answered within the window.
func (e *Engine) sweepIgnored(now time.Time) {
	pages, err := e.store.UnansweredAttentionPages(now.Add(-e.policy.LearnWindow()))
	if err != nil {
		e.log.Debug("attention: could not read unanswered pages", zap.Error(err))
		return
	}
	for _, p := range pages {
		e.setOutcome(p, OutcomeIgnored, now)
	}
}

func (e *Engine) setOutcome(p store.AttentionPage, outcome string, at time.Time) {
	ok, err := e.store.SetAttentionPageOutcome(p.ID, outcome, at)
	if err != nil || !ok {
		return
	}
	e.log.Info("attention: a page's outcome", zap.String("page", p.ID), zap.String("outcome", outcome))
	// A critical page is never evidence against itself: what is critical
	// cannot be learned away, so its silence teaches nothing.
	if lvl, _ := ParseLevel(p.Level); lvl == Critical {
		return
	}
	for _, pr := range learnedKeys(p) {
		e.learn(pr, outcomeWeight[outcome], at)
	}
}

// learnedKeys are the learned preferences a page is evidence for: its kind,
// and its kind with each thing it was about.
func learnedKeys(p store.AttentionPage) []store.AttentionPref {
	if p.Source == "" && p.Type == "" && len(p.Subjects) == 0 {
		return nil
	}
	out := []store.AttentionPref{{Source: p.Source, Type: p.Type}}
	keys := make([]string, 0, len(p.Subjects))
	for k := range p.Subjects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := strings.TrimSpace(p.Subjects[k]); v != "" {
			out = append(out, store.AttentionPref{Source: p.Source, Type: p.Type, SubjectKey: k, SubjectValue: v})
		}
	}
	for i := range out {
		out[i].ID = learnedID(out[i])
	}
	return out
}

func learnedID(pr store.AttentionPref) string {
	return strings.ToLower("learned:" + pr.Source + "|" + pr.Type + "|" + pr.SubjectKey + "=" + pr.SubjectValue)
}

// learn adds one outcome's weight to a learned preference, fading what it
// already held. Its change time moves only when what it does changes, so the
// week's summary counts changes, not evidence.
func (e *Engine) learn(key store.AttentionPref, weight float64, at time.Time) {
	pr, ok, err := e.store.GetAttentionPref(key.ID)
	if err != nil {
		return
	}
	before := 0.0
	if ok && pr.RemovedAt.IsZero() {
		before = Faded(pr, e.policy.HalfLife(), at)
	} else {
		created := at
		if ok {
			created = pr.CreatedAt
		}
		pr = key
		pr.CreatedAt, pr.ChangedAt, pr.Evidence = created, created, 0
	}
	pr.Score = before + weight
	pr.Evidence++
	pr.LastSeen = at
	if e.effect(before) != e.effect(pr.Score) {
		pr.ChangedAt = at
	}
	if err := e.store.PutAttentionPref(pr); err != nil {
		e.log.Debug("attention: could not record learned evidence", zap.Error(err))
	}
}

// effect is what a learned score does: -1 lowers, +1 raises, 0 nothing.
func (e *Engine) effect(score float64) int {
	limit := float64(e.policy.IgnoredToDemote())
	score = math.Round(score)
	switch {
	case score <= -limit:
		return -1
	case score >= limit:
		return 1
	}
	return 0
}

// PrefSpec is a preference as the operator states it.
type PrefSpec struct {
	Source       string
	Type         string
	SubjectKey   string
	SubjectValue string
	Contains     string
	// Level is what matching items get: "urgent" (always tell me), "routine"
	// (only in the digest), "log" (never tell me).
	Level string
	Note  string
}

// Prefer records the operator's own preference. It applies to the next
// matching item, and outranks anything learned. A matching critical item is
// never lowered by it.
func (e *Engine) Prefer(s PrefSpec) (store.AttentionPref, error) {
	lvl, ok := ParseLevel(s.Level)
	if !ok || lvl == Critical {
		return store.AttentionPref{}, fmt.Errorf("level must be urgent, routine or log, not %q", s.Level)
	}
	pr := store.AttentionPref{
		Explicit: true, Source: strings.TrimSpace(s.Source), Type: strings.TrimSpace(s.Type),
		SubjectKey: strings.TrimSpace(s.SubjectKey), SubjectValue: strings.TrimSpace(s.SubjectValue),
		Contains: strings.TrimSpace(s.Contains), Level: lvl.String(), Note: strings.TrimSpace(s.Note),
	}
	if pr.Source == "" && pr.Type == "" && pr.SubjectValue == "" && pr.Contains == "" {
		return store.AttentionPref{}, fmt.Errorf("say what it is about: a source, a type, a subject or words it contains")
	}
	pr.ID = strings.ToLower("you:" + pr.Source + "|" + pr.Type + "|" + pr.SubjectKey + "=" + pr.SubjectValue + "|" + pr.Contains)
	now := e.now()
	pr.CreatedAt, pr.LastSeen, pr.ChangedAt = now, now, now
	return pr, e.store.PutAttentionPref(pr)
}

// Forget removes a preference, the operator's or a learned one. A learned
// one starts again from no evidence.
func (e *Engine) Forget(id string) (bool, error) {
	return e.store.RemoveAttentionPref(strings.TrimSpace(id), e.now())
}

// PrefView is a preference as the operator reads it.
type PrefView struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"` // "yours" or "learned"
	About    string  `json:"about"`
	Effect   string  `json:"effect"`
	Evidence int     `json:"evidence,omitempty"`
	Score    float64 `json:"score,omitempty"`
	LastSeen string  `json:"last_seen"`
	Note     string  `json:"note,omitempty"`
}

// Prefs lists the preferences that change anything now: every one the
// operator gave, and the learned ones whose evidence is strong enough to move
// a level.
func (e *Engine) Prefs() ([]PrefView, error) {
	prefs, err := e.store.AttentionPrefs()
	if err != nil {
		return nil, err
	}
	now := e.now()
	var out []PrefView
	for _, pr := range prefs {
		v := PrefView{ID: pr.ID, About: describePref(pr), Note: pr.Note,
			LastSeen: pr.LastSeen.In(e.policy.Location()).Format("2006-01-02 15:04")}
		if pr.Explicit {
			v.Kind = "yours"
			v.Effect = effectWords(pr.Level)
		} else {
			score := Faded(pr, e.policy.HalfLife(), now)
			switch e.effect(score) {
			case -1:
				v.Effect = "one level lower (pages become digest lines)"
			case 1:
				v.Effect = "one level higher (digest lines become pages)"
			default:
				continue
			}
			v.Kind, v.Evidence, v.Score = "learned", pr.Evidence, math.Round(score*10)/10
		}
		out = append(out, v)
	}
	return out, nil
}

func effectWords(level string) string {
	switch level {
	case "urgent":
		return "always page you (outside quiet hours)"
	case "routine":
		return "never page you; in the digest only"
	case "log":
		return "never tell you; recorded only"
	}
	return level
}

// isoWeek names now's week, as "2026-W48".
func isoWeek(t time.Time) string {
	y, w := t.ISOWeek()
	return fmt.Sprintf("%d-W%02d", y, w)
}

// Weekly is the summary of the week before now: pages sent, how many the
// operator acted on, and preferences changed. Empty when nothing happened.
func (e *Engine) Weekly(now time.Time) string {
	since := now.AddDate(0, 0, -7)
	counts, err := e.store.AttentionPageCounts(since)
	if err != nil {
		return ""
	}
	sent := 0
	for _, n := range counts {
		sent += n
	}
	changed, _ := e.store.AttentionPrefsChangedSince(since)
	var lower, higher, yours, removed int
	for _, pr := range changed {
		switch {
		case !pr.RemovedAt.IsZero():
			removed++
		case pr.Explicit:
			yours++
		case pr.ChangedAt.Equal(pr.CreatedAt) && e.effect(pr.Score) == 0:
		case e.effect(Faded(pr, e.policy.HalfLife(), now)) < 0:
			lower++
		case e.effect(Faded(pr, e.policy.HalfLife(), now)) > 0:
			higher++
		}
	}
	if sent == 0 && lower+higher+yours+removed == 0 {
		return ""
	}
	acted := counts[OutcomeUseful]
	line := fmt.Sprintf("Last 7 days: %d page%s sent", sent, plural(sent))
	if answered := sent - counts[""]; answered > 0 {
		line += fmt.Sprintf(", %d%% acted on", acted*100/answered)
	}
	var prefs []string
	if yours > 0 {
		prefs = append(prefs, fmt.Sprintf("%d you set", yours))
	}
	if lower > 0 {
		prefs = append(prefs, fmt.Sprintf("%d learned quieter", lower))
	}
	if higher > 0 {
		prefs = append(prefs, fmt.Sprintf("%d learned louder", higher))
	}
	if removed > 0 {
		prefs = append(prefs, fmt.Sprintf("%d removed", removed))
	}
	if len(prefs) > 0 {
		line += "; preferences: " + strings.Join(prefs, ", ")
	}
	return line + ". Ask \"what do you no longer ping me about?\" to see them."
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// queueWeekly holds the week's summary for the next digest, once a week.
func (e *Engine) queueWeekly(now time.Time) {
	id := "weekly:" + isoWeek(now.In(e.policy.Location()))
	if _, ok, err := e.store.GetAttentionItem(id); err != nil || ok {
		return
	}
	text := e.Weekly(now)
	if text == "" {
		return
	}
	due := e.policy.NextDigest(now)
	if due.IsZero() {
		return
	}
	if _, err := e.store.AddAttentionItem(store.AttentionItem{
		ID: id, Level: Routine.String(), Source: "karmax", Type: "weekly", Title: text,
		Reason: "the weekly summary", Status: store.AttentionHeld, CreatedAt: now, DueAt: due,
	}); err != nil {
		e.log.Debug("attention: could not queue the weekly summary", zap.Error(err))
	}
}
