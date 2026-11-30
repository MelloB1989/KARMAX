package attention

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Learning from the operator.
//
// Every page is recorded with what it was about. What the operator does in
// the window after it is its outcome: a reply that names it or quotes it
// means it was useful; a reply that pushes the paging itself away means it
// was not wanted; silence after a page a person sent means it was ignored, a
// weak no. Silence after a page that asks nothing — a reminder, an alarm — is
// no evidence at all, and neither is anything that cannot clearly be tied to
// a page. Each outcome adds evidence about each subject the page was about,
// fading with time. Decide reads it.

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

// pagingVerbs are what KARMAX does when it pages; a reply that tells it to
// stop doing one of them is about the paging, not about the world.
const pagingVerbs = `(?:ping|pinging|tell|telling|notify|notifying|alert|alerting|message|messaging|text|texting|bother|bothering|wake|waking|send|sending|page|paging|remind|reminding)`

// pushAway are the ways a reply pushes the paging itself away. Bare words
// ("spam", "not important") are not among them: "check my spam folder" and
// "it's not important which day" are about something else.
var pushAway = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:don'?t|do not|dont|stop|quit|no need to|never|no more)\s+` + pagingVerbs + `\b(?:\s+\w+){0,2}?\s+(?:me|us)\b`),
	regexp.MustCompile(`\bwhy\s+(?:did|do|are|would|were)\s+you\s+` + pagingVerbs + `\b`),
	regexp.MustCompile(`\bnot\s+worth\s+(?:a\s+)?` + pagingVerbs + `\b`),
	regexp.MustCompile(`\b(?:stop|no more)\s+(?:these|this|those)\s+(?:pings|alerts|messages|notifications|reminders|pages)\b`),
}

// AddressesPaging reports a reply that tells KARMAX not to page about
// something: "don't ping me for this", "why did you wake me for that", "stop
// these alerts". quoted marks a reply quoting a KARMAX message, for which a
// bare thumbs-down is enough.
func AddressesPaging(text string, quoted bool) bool {
	t := strings.ToLower(strings.ReplaceAll(text, "’", "'"))
	if quoted && strings.TrimSpace(t) == "👎" {
		return true
	}
	for _, re := range pushAway {
		if re.MatchString(t) {
			return true
		}
	}
	return false
}

// Observe reads a message the operator sent KARMAX for what it says about
// recent pages. quoted marks a reply quoting one of KARMAX's own messages.
//
// A message is feedback on a page only when it clearly names what the page
// was about (a sender, a repo, an alarm — the whole name), or quotes a
// KARMAX message while that page is the only one open, or tells KARMAX to
// stop paging while that page is the only one open. Anything else is no
// evidence.
func (e *Engine) Observe(text string, quoted bool, at time.Time) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if at.IsZero() {
		at = e.now()
	}
	open, err := e.store.OpenAttentionPages(at.Add(-e.policy.LearnWindow()))
	if err != nil {
		return
	}
	var before []store.AttentionPage
	for _, p := range open {
		if !p.SentAt.After(at) {
			before = append(before, p)
		}
	}
	if len(before) == 0 {
		return
	}
	pushed := AddressesPaging(text, quoted)
	var about []store.AttentionPage
	for _, p := range before {
		if namesSubject(text, p) {
			about = append(about, p)
		}
	}
	if len(about) == 0 && len(before) == 1 && (quoted || pushed) {
		about = before
	}
	outcome := OutcomeUseful
	if pushed {
		outcome = OutcomeUnwanted
	}
	for _, p := range about {
		e.setOutcome(p, outcome, at)
	}
}

// namesSubject reports whether text names, as a whole word or phrase, a
// subject a page was about. Short names and ids are too easily said by
// chance to count.
func namesSubject(text string, p store.AttentionPage) bool {
	t := " " + wordsOnly(text) + " "
	for k, v := range p.Subjects {
		if k == "account" {
			continue
		}
		v = wordsOnly(v)
		if len(v) >= 4 && strings.Contains(t, " "+v+" ") {
			return true
		}
	}
	return false
}

// wordsOnly lowercases s and turns everything but letters and digits into
// single spaces, so names compare word by word.
func wordsOnly(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127 {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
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

// startupGrace is how long after start the sweep waits before calling a page
// ignored: replies that arrived while the daemon was down are read first.
const startupGrace = 15 * time.Minute

// sweepIgnored closes the pages nobody answered within the window.
func (e *Engine) sweepIgnored(now time.Time) {
	if e.firstSweep.IsZero() {
		e.firstSweep = now
	}
	if now.Sub(e.firstSweep) < startupGrace {
		return
	}
	pages, err := e.store.UnansweredAttentionPages(now.Add(-e.policy.LearnWindow()))
	if err != nil {
		e.log.Debug("attention: could not read unanswered pages", zap.Error(err))
		return
	}
	for _, p := range pages {
		e.setOutcome(p, OutcomeIgnored, now)
	}
}

// setOutcome records a page's outcome — the first one only — and adds it to
// what is learned. Serialised: Observe runs on conversation workers and the
// sweep on its own, and the learned scores are read, changed and written.
func (e *Engine) setOutcome(p store.AttentionPage, outcome string, at time.Time) {
	e.learnMu.Lock()
	defer e.learnMu.Unlock()
	ok, err := e.store.SetAttentionPageOutcome(p.ID, outcome, at)
	if err != nil || !ok {
		return
	}
	e.log.Info("attention: a page's outcome", zap.String("page", p.ID), zap.String("outcome", outcome))
	// A critical page is never evidence against itself: what is critical
	// cannot be learned away, so its silence teaches nothing. Nor is silence
	// after a page that asked nothing of anyone.
	if lvl, _ := ParseLevel(p.Level); lvl == Critical {
		return
	}
	if outcome == OutcomeIgnored && !p.Asks {
		return
	}
	for _, pr := range learnedKeys(p) {
		e.learn(pr, outcomeWeight[outcome], at)
	}
}

// learnedKeys are the learned preferences a page is evidence for: one per
// thing it was about, within its kind. Never the kind alone and never the
// account: what one sender's pages taught is about that sender.
func learnedKeys(p store.AttentionPage) []store.AttentionPref {
	keys := make([]string, 0, len(p.Subjects))
	for k := range p.Subjects {
		if k != "account" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []store.AttentionPref
	for _, k := range keys {
		if v := strings.TrimSpace(p.Subjects[k]); v != "" {
			pr := store.AttentionPref{Source: p.Source, Type: p.Type, SubjectKey: k, SubjectValue: v}
			pr.ID = learnedID(pr)
			out = append(out, pr)
		}
	}
	return out
}

func learnedID(pr store.AttentionPref) string {
	return strings.ToLower("learned:" + pr.Source + "|" + pr.Type + "|" + pr.SubjectKey + "=" + pr.SubjectValue)
}

// learn adds one outcome's weight to a learned preference, fading what it
// already held. Its change time moves only when what it does changes, so the
// week's summary counts changes, not evidence. Callers hold learnMu.
func (e *Engine) learn(key store.AttentionPref, weight float64, at time.Time) {
	pr, ok, err := e.store.GetAttentionPref(key.ID)
	if err != nil {
		return
	}
	before := 0
	if ok && pr.RemovedAt.IsZero() {
		before = learnedEffect(pr, e.policy, at)
		pr.Score = Faded(pr, e.policy.HalfLife(), at)
	} else {
		created := at
		if ok {
			created = pr.CreatedAt
		}
		pr = key
		pr.CreatedAt, pr.ChangedAt, pr.Evidence, pr.Score = created, created, 0, 0
	}
	pr.Score += weight
	pr.Evidence++
	pr.LastSeen = at
	if pr.Note == resetNote {
		pr.Note = ""
	}
	if learnedEffect(pr, e.policy, at) != before {
		pr.ChangedAt = at
	}
	if err := e.store.PutAttentionPref(pr); err != nil {
		e.log.Debug("attention: could not record learned evidence", zap.Error(err))
	}
}

// resetNote marks learned evidence the operator undid. The row stays, at no
// evidence, so it outranks what its kind suggests: undone means undone.
const resetNote = "reset by you"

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

// Forget undoes a preference. The operator's own is removed. A learned one
// is reset to no evidence — kept, so nothing broader stands in for it — and
// a kind-wide one resets every subject it was learned from.
func (e *Engine) Forget(id string) (bool, error) {
	id = strings.ToLower(strings.TrimSpace(id))
	e.learnMu.Lock()
	defer e.learnMu.Unlock()
	now := e.now()
	prefs, err := e.store.AttentionPrefs()
	if err != nil {
		return false, err
	}
	reset := func(pr store.AttentionPref) error {
		pr.Score, pr.Evidence, pr.Note, pr.LastSeen, pr.ChangedAt = 0, 0, resetNote, now, now
		return e.store.PutAttentionPref(pr)
	}
	done := false
	for _, pr := range prefs {
		switch {
		case pr.ID == id && pr.Explicit:
			return e.store.RemoveAttentionPref(id, now)
		case pr.ID == id:
			return true, reset(pr)
		case !pr.Explicit && strings.HasPrefix(id, kindPrefPrefix) && kindPrefID(pr.Source, pr.Type) == id &&
			learnedEffect(pr, e.policy, now) != 0:
			if err := reset(pr); err != nil {
				return done, err
			}
			done = true
		}
	}
	return done, nil
}

// PrefView is a preference as the operator reads it.
type PrefView struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // "yours" or "learned"
	About    string `json:"about"`
	Effect   string `json:"effect"`
	Evidence int    `json:"evidence,omitempty"`
	LastSeen string `json:"last_seen,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Prefs lists what is in force: every preference the operator gave, every
// subject learned evidence moves, and every kind enough subjects moved.
func (e *Engine) Prefs() ([]PrefView, error) {
	prefs, err := e.store.AttentionPrefs()
	if err != nil {
		return nil, err
	}
	now := e.now()
	loc := e.policy.Location()
	var out []PrefView
	type tally struct {
		pr       store.AttentionPref
		down, up int
	}
	kinds := map[string]*tally{}
	var order []string
	for _, pr := range prefs {
		v := PrefView{ID: pr.ID, About: describePref(pr), Note: pr.Note, LastSeen: pr.LastSeen.In(loc).Format("2006-01-02 15:04")}
		if pr.Explicit {
			v.Kind, v.Effect = "yours", effectWords(pr.Level)
			out = append(out, v)
			continue
		}
		effect := learnedEffect(pr, e.policy, now)
		if effect == 0 {
			continue
		}
		id := kindPrefID(pr.Source, pr.Type)
		k := kinds[id]
		if k == nil {
			k = &tally{pr: store.AttentionPref{ID: id, Source: pr.Source, Type: pr.Type}}
			kinds[id] = k
			order = append(order, id)
		}
		if effect < 0 {
			k.down++
		} else {
			k.up++
		}
		v.Kind, v.Effect, v.Evidence = "learned", learnedWords(effect), pr.Evidence
		out = append(out, v)
	}
	for _, id := range order {
		k := kinds[id]
		effect, n := 0, 0
		switch {
		case k.down >= KindWideSubjects && k.up == 0:
			effect, n = -1, k.down
		case k.up >= KindWideSubjects && k.down == 0:
			effect, n = 1, k.up
		default:
			continue
		}
		k.pr.Note = fmt.Sprintf("learned from %d of its kind", n)
		out = append(out, PrefView{ID: id, Kind: "learned", About: describePref(k.pr), Effect: learnedWords(effect) + " for those not listed above"})
	}
	return out, nil
}

func learnedWords(effect int) string {
	if effect < 0 {
		return "one level lower (pages become digest lines)"
	}
	return "one level higher (digest lines become pages)"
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
		switch effect := learnedEffect(pr, e.policy, now); {
		case !pr.RemovedAt.IsZero() || pr.Note == resetNote:
			removed++
		case pr.Explicit:
			yours++
		case effect < 0:
			lower++
		case effect > 0:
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
