package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// One fact, one memory.
//
// A fact learned twice used to be two memories, and a fact that changed was
// two that disagreed. Before a write, an optional decider is shown the facts
// already held near it and says what the new one means for them. What it says
// is applied here: a fact that takes another's place does so in one write of
// the document, so there are never two live copies, and what the old one said
// is kept in memory_history.

// Verdict is what a new fact means for the ones already held.
type Verdict string

const (
	VerdictNew         Verdict = "new"
	VerdictSame        Verdict = "same"        // Of already says it
	VerdictUpdates     Verdict = "updates"     // Of was true, and this is how it is now
	VerdictContradicts Verdict = "contradicts" // Of was wrong
)

// Candidate is a fact already held near the new one.
type Candidate struct {
	ID         string
	Text       string
	OccurredAt time.Time
	Note       string // the note it is a sentence of, when that says more
}

// Decision is the decider's answer: the verdict, the candidate it is about
// and how sure it is, 0 to 1.
type Decision struct {
	Verdict Verdict
	Of      string
	P       float64
}

// Reconciler decides what a new fact means for the ones held. It is asked
// once per write and may use a model. An error means it does not know: the
// fact is written as new, and linked to those it shares most words with.
type Reconciler interface {
	Reconcile(ctx context.Context, fact MemoryEntry, held []Candidate) (Decision, error)
}

// ReconcileFromEnv is KARMAX_MEMORY_RECONCILE. 1 compares every new fact with
// those held, skips what is held already and keeps the rest, marking what it
// makes out of date. "merge" also puts it in the old one's place: measured on
// real memory, that finds the right answer less often (62 to 71% of questions
// against 81%), so it is for measuring and not for use.
//
// With either, a memory written with an end ends then (see endsExactly), and
// one told again with another end has that one (see again).
func ReconcileFromEnv() (on, merge bool) {
	v := switches.Level("KARMAX_MEMORY_RECONCILE")
	return v != "", v == "merge"
}

// ErrNoJudgement is a Reconciler's error when it has nobody to ask.
var ErrNoJudgement = errors.New("memory: no model to compare facts with")

// ReconcileConfig says when a decision is acted on. Zero fields take the
// defaults, which are cautious guesses until they are measured.
type ReconcileConfig struct {
	// Same and Replace are the least P for dropping the new fact, and for
	// putting it in an old one's place.
	Same, Replace float64
	// Merge puts a fact in the place of the one it updates or contradicts.
	// Without it both stay, and the old one's document is superseded if it
	// holds nothing else.
	Merge bool
	// Candidates is the most facts shown to the decider.
	Candidates int
	// Timeout bounds one decision; other writes wait for it.
	Timeout time.Duration
}

func (c ReconcileConfig) withDefaults() ReconcileConfig {
	if c.Same == 0 {
		c.Same = 0.9
	}
	if c.Replace == 0 {
		c.Replace = 0.9
	}
	if c.Candidates == 0 {
		c.Candidates = 8
	}
	if c.Timeout == 0 {
		c.Timeout = 20 * time.Second
	}
	return c
}

// Why a fact was replaced.
const (
	WhyUpdated      = string(VerdictUpdates)
	WhyContradicted = string(VerdictContradicts)
	WhyCorrected    = "corrected"
	WhyEnded        = "ended"
)

type held struct {
	path   string
	fact   docFact
	at     time.Time
	ends   time.Time // its document, zero for never
	queued bool
}

// newer reports that a held fact was told after at, so that a telling from then
// says nothing about when it ends.
func (h held) newer(at time.Time) bool { return at.Before(h.at) }

// reconciled is what the decider makes of a fact: an empty verdict when it is
// new and is to be added, linked to what it may disagree with.
func (m *Manager) reconciled(ctx context.Context, r Reconciler, cfg ReconcileConfig, entry *MemoryEntry) (v verdict, err error) {
	near := m.near(ctx, *entry, cfg.Candidates, reachOf(*entry))
	// A rule of the operator's takes the place of a rule only, as anywhere else
	// others would read it; and nothing but a rule takes the place of one.
	rule := isRulesPath(PathFor(*entry, nil))
	near = slices.DeleteFunc(near, func(h held) bool { return isRulesPath(h.path) != rule })
	if v := m.again(ctx, inTheWords(near, *entry), *entry); v.do != nil {
		return v, nil
	}
	// Only the same words are looked for in documents of both kinds.
	ends := endsAsAWhole(PathFor(*entry, nil))
	near = slices.DeleteFunc(near, func(h held) bool { return endsAsAWhole(h.path) != ends })
	if len(near) == 0 {
		return v, nil
	}
	shown := make([]Candidate, len(near))
	for i, h := range near {
		shown[i] = Candidate{ID: strconv.Itoa(i + 1), Text: h.fact.text(), OccurredAt: h.at}
	}
	dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	d, err := r.Reconcile(dctx, *entry, shown)
	cancel()
	if err != nil {
		if !errors.Is(err, ErrNoJudgement) {
			m.log.Warn("memory: could not compare a fact with what is held; keeping it as new", zap.Error(err))
		}
		link(entry, slices.DeleteFunc(near, func(h held) bool { return matchScore(entry.Content, h.fact.text()) < linkFrom }))
		return v, nil
	}
	i := slices.IndexFunc(shown, func(c Candidate) bool { return c.ID == d.Of })
	if i < 0 {
		return v, nil
	}
	of, e := near[i], *entry
	if d.Verdict == VerdictSame && d.P >= cfg.Same {
		if v := m.again(ctx, []held{of}, e); v.do != nil {
			return v, nil
		}
	}
	replaces := (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= cfg.Replace
	switch {
	case replaces && e.over():
		// What it corrects is wrong all the same.
		return verdict{do: func() (Saved, error) {
			return Saved{State: SaveOver, Of: of.path, Was: of.fact.text()}, m.retire(ctx, of, e, string(d.Verdict))
		}}, nil
	case replaces && !cfg.Merge:
		if h, err := m.load(ctx, of.path); err == nil && h != nil && len(splitFacts(h.Content)) == 1 && of.path != PathFor(e, nil) {
			entry.Supersedes, entry.Outdates = of.path, of.fact.text()
		} else {
			link(entry, []held{of})
		}
	case replaces:
		return verdict{do: func() (Saved, error) {
			id, err := m.replace(ctx, of, e, string(d.Verdict))
			return Saved{State: SaveReplaced, ID: id, Of: of.path, Was: of.fact.text()}, err
		}}, nil
	case d.Verdict != VerdictNew:
		link(entry, []held{of}) // too unsure to act on
	}
	return v, nil
}

// reachOf is which held facts one may take the place of.
func reachOf(entry MemoryEntry) func(of []Source) bool {
	return func(of []Source) bool { return sameReach(of, entry.Source) }
}

func inTheWords(hs []held, entry MemoryEntry) (same []held) {
	for _, h := range hs {
		if factHash(h.fact.text()) == factHash(entry.Content) {
			same = append(same, h)
		}
	}
	return same
}

// otherwise is what becomes of a fact that nothing compares but its own words:
// it is held in them already with another end, for good, or for a while only.
func (m *Manager) otherwise(ctx context.Context, entry MemoryEntry) (v verdict, err error) {
	if entry.ExpiresAt != nil && !endsAsAWhole(PathFor(entry, nil)) {
		return v, nil // the store would not end it
	}
	same := inTheWords(m.near(ctx, entry, ReconcileConfig{}.withDefaults().Candidates, reachOf(entry)), entry)
	// With an end on both sides only those filed by when they end are one: in
	// the document of a subject the same words may be about something else.
	same = slices.DeleteFunc(same, func(h held) bool {
		return entry.ExpiresAt != nil && !h.ends.IsZero() && !(entry.EndsApart && endsByDay(h.path))
	})
	if !slices.ContainsFunc(same, func(h held) bool { return entry.ExpiresAt != nil || !h.ends.IsZero() }) {
		return v, nil
	}
	return m.again(ctx, same, entry), nil
}

// again is what becomes of a fact that memory holds already, in the documents
// of same. The verdict is empty when it is no repeat and is still to be added.
//
// With endsExactly it is held once, with the end last told: another end is
// written first and what is left of the old one removed after, so that a crash
// between the two leaves it twice, until it is told again.
func (m *Manager) again(ctx context.Context, same []held, entry MemoryEntry) verdict {
	own := PathFor(entry, nil)
	stays := func(h held) verdict {
		return verdict{do: func() (Saved, error) {
			if err := m.toldAgain(h, entry); err != nil {
				return Saved{}, err
			}
			m.nowSays(h.path, h.fact.text())
			return Saved{State: SaveSame, Of: h.path, Was: h.fact.text()}, nil
		}}
	}
	if !endsExactly() {
		if entry.ExpiresAt != nil {
			same = slices.DeleteFunc(slices.Clone(same), func(h held) bool { return h.path != own })
		}
		if len(same) == 0 {
			return verdict{}
		}
		return stays(same[0])
	}
	var stands *held
	var old []held
	for _, h := range same {
		switch {
		case h.newer(EventTime(entry)):
			if entry.over() {
				return says(h.path, h.fact.text(), entry)
			}
			return stays(h)
		case entry.ExpiresAt == nil && h.ends.IsZero(), entry.ExpiresAt != nil && oneEnd(h.ends, *entry.ExpiresAt):
			stands = &h
		default:
			old = append(old, h)
		}
	}
	if stands == nil && len(old) == 0 {
		return verdict{} // all that is held is over
	}
	rules := m.rules()
	if entry.over() && rules.on() {
		return m.ended(rules, old, entry)
	}
	return verdict{do: func() (saved Saved, err error) {
		switch {
		case entry.over():
			saved = Saved{State: SaveOver, Of: old[0].path, Was: old[0].fact.text()}
		case stands != nil:
			saved, _ = stays(*stands).do()
		default:
			entry.ForGood = entry.ExpiresAt == nil
			if saved, err = m.add(entry); err != nil {
				return saved, err
			}
			old = slices.DeleteFunc(old, func(h held) bool { return h.path == own }) // it has the new end now
		}
		after := ""
		switch {
		case saved.State == SaveQueued:
			after = saved.ID
		case stands != nil:
			after = m.queuedWith(stands.path, stands.fact.text())
		}
		for _, h := range old {
			why := WhyUpdated
			if entry.over() {
				why = WhyEnded
			}
			if err := m.retireAfter(ctx, h, entry, why, after); err != nil {
				return saved, err
			}
		}
		return saved, nil
	}}
}

// lastTold is when a fact was last told, by where it came from.
func lastTold(from []Source) (at time.Time) {
	for _, s := range from {
		at = laterOf(at, s.At)
	}
	return at
}

// retire removes a held fact for what by says of it.
func (m *Manager) retire(ctx context.Context, h held, by MemoryEntry, why string) error {
	return m.retireAfter(ctx, h, by, why, "")
}

// queuedWith is the outbox row that is still to bring a fact to a document.
func (m *Manager) queuedWith(path, text string) string {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	out := remote.outboxed()
	if out == nil {
		return ""
	}
	rows, err := out.unsavedOf(m.namespace, path)
	if err != nil {
		return ""
	}
	for _, r := range slices.Backward(rows) {
		if r.adds() && hashesOf(r.added())[factHash(text)] {
			return r.ID
		}
	}
	return ""
}

// retireAfter is retire for a fact that another takes the place of, in a
// document of its own: after is the outbox row that brings that one, and the
// old one stays until the store has it.
func (m *Manager) retireAfter(ctx context.Context, h held, by MemoryEntry, why, after string) error {
	defer m.answers.drop()
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	was, now := h.fact.text(), strings.TrimSpace(prefixRe.ReplaceAllString(by.Content, ""))
	var past *store.MemoryHistoryRow
	if factHash(was) != factHash(now) { // the same words say nothing new
		past = historyRow(m.namespace, h.path, was, now, why, by.Source)
	}
	if out := remote.queueing(); out != nil {
		// As urgent as by, which was queued first.
		_, err := out.queue(m.namespace, m.agentID, rowFact, h.path, MemoryEntry{ID: h.path, OccurredAt: by.OccurredAt, After: after, Urgency: by.Urgency}, []string{was}, past)
		if err == nil {
			m.follow(ctx, h.path)
			return nil
		}
		m.log.Warn("memory: could not queue a write; sending it now", zap.Error(err))
	}
	if past != nil {
		if err := m.db.AddMemoryHistory(*past); err != nil {
			return err
		}
	}
	var err error
	if remote != nil {
		err = remote.remove(ctx, h.path, was)
	} else {
		err = m.db.DeleteMemoryEntry(h.path)
	}
	if err != nil {
		if past != nil {
			err = errors.Join(err, m.db.DropMemoryHistory(past.ID))
		}
		return err
	}
	m.factsLeft(h.path)
	return nil
}

// inTurns is two lists of results as one, each file once.
func inTurns(a, b []SearchResult) (out []SearchResult) {
	seen := map[string]bool{}
	for i := range max(len(a), len(b)) {
		for _, l := range [][]SearchResult{a, b} {
			if i < len(l) && !seen[l[i].Entry.ID] {
				seen[l[i].Entry.ID] = true
				out = append(out, l[i])
			}
		}
	}
	return out
}

// byTurns has the held facts that share most words, and of each document as the
// store ranks them the one that shares most, take turns: a store finds by
// meaning what is said in other words.
func byTurns(byWords []held, docs []string) []held {
	first := map[string]held{}
	for _, h := range byWords {
		if _, ok := first[h.path]; !ok {
			first[h.path] = h
		}
	}
	out, i := make([]held, 0, len(byWords)), 0
	add := func(h held) {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range byWords {
		add(h)
		for ; i < len(docs); i++ {
			if h, ok := first[docs[i]]; ok && !slices.Contains(out, h) {
				add(h)
				i++
				break
			}
		}
	}
	return out
}

const (
	// linkFrom is the share of a new fact's words that a held one must have to
	// be linked to it without a judgement.
	linkFrom = 0.5
	maxLinks = 3
)

// link relates a new fact to those held in other documents. In its own they
// stand beside each other already.
func link(entry *MemoryEntry, to []held) {
	own := PathFor(*entry, nil)
	for _, h := range to {
		if len(entry.Related) < maxLinks && h.path != own && !slices.Contains(entry.Related, h.path) {
			entry.Related = append(slices.Clone(entry.Related), h.path)
		}
	}
}

// FactsFrom are the facts of the memory at a handle that came only from the
// sources from approves.
func (m *Manager) FactsFrom(ctx context.Context, handle string, from func(Source) bool) ([]string, error) {
	_, facts, err := m.factsFrom(ctx, handle, from)
	out := make([]string, len(facts))
	for i, f := range facts {
		out[i] = f.text()
	}
	return out, err
}

func (m *Manager) factsFrom(ctx context.Context, handle string, from func(Source) bool) (path string, out []docFact, err error) {
	path, _, _ = strings.Cut(handle, "#")
	if r, ok, err := m.queuedRow(handle); err != nil {
		return "", nil, err
	} else if ok {
		path = r.Path
	}
	e, err := m.load(ctx, path)
	if err != nil || e == nil {
		return path, nil, err
	}
	known, err := m.factSources([]string{path})
	if err != nil {
		return path, nil, err
	}
	for _, f := range splitFacts(e.Content) {
		of := known[docKey(m.namespace, path)][factHash(f.text())]
		if len(of) > 0 && !slices.ContainsFunc(of, func(s Source) bool { return !from(s) }) {
			out = append(out, f)
		}
	}
	return path, out, nil
}

// ReplaceFact puts entry in the place of the fact was in the memory at a
// handle, whose other facts stay. ErrNotStored when it does not say was.
func (m *Manager) ReplaceFact(ctx context.Context, handle, was string, entry MemoryEntry) (Saved, error) {
	if err := m.takesAway(ctx, handle); err != nil {
		return Saved{}, err
	}
	if err := m.checkText(&entry); err != nil {
		return Saved{}, err
	}
	entry.Namespace, entry.AgentID = firstNonEmpty(entry.Namespace, m.namespace), firstNonEmpty(entry.AgentID, m.agentID)
	entry.CreatedAt = time.Now()
	return m.judged(entry.Content, func() (v verdict, err error) {
		path, facts, err := m.factsFrom(ctx, handle, func(Source) bool { return true })
		if err != nil {
			return v, err
		}
		if IsHowtoPath(path) {
			return v, refusedHowto("a how-to changes only by being told again as one")
		}
		i := slices.IndexFunc(facts, func(f docFact) bool { return factHash(f.text()) == factHash(was) })
		if i < 0 {
			return v, fmt.Errorf("%w: %s does not say that any more", ErrNotStored, handle)
		}
		v.do = func() (Saved, error) {
			id, err := m.replace(ctx, held{path: path, fact: facts[i]}, entry, WhyUpdated)
			return Saved{State: SaveReplaced, ID: id, Of: path, Was: was}, err
		}
		return v, nil
	})
}

// near are the facts held closest to a new one that it may take the place of,
// as may says of where each came from: mostly
// those for the same audience in the same boundary, so that nobody can rewrite
// what was said somewhere else.
func (m *Manager) near(ctx context.Context, entry MemoryEntry, limit int, may func(of []Source) bool) []held {
	text := strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))
	found, err := m.semantic(text, limit, SearchOpts{})
	if err != nil {
		m.log.Warn("memory: could not look for what is already held", zap.Error(err))
		return nil
	}
	ends, exact, rules := endsAsAWhole(PathFor(entry, nil)), endsExactly(), m.rules()
	asked := ""
	if rules.on() {
		// The same thing in other words has the same subject, and answers the
		// same question.
		asked = strings.Join(slices.Concat(entry.Tags[:min(len(entry.Tags), 2)], entry.Cues[:min(len(entry.Cues), 1)]), " ")
		if more, err := m.semantic(asked, limit, SearchOpts{}); err == nil && asked != "" {
			found = inTurns(found, more)
		}
	}
	var docs []string
	add := func(path string) {
		file, _, _ := strings.Cut(path, "#")
		if file != "" && !isNote(file) && !IsLoopLogPath(file) && !IsFactPath(file) && !IsHowtoPath(file) && (exact || rules.on() || endsAsAWhole(file) == ends) && !slices.Contains(docs, file) {
			docs = append(docs, file)
		}
	}
	// What is queued first, and by hand: the store does not know it yet, and a
	// search finds it only by the words it shares. Most duplicates are written
	// close together.
	queued := map[string]bool{} // by document and fact
	for _, r := range m.queuedNear(text, limit) {
		add(r.Path)
		for h := range hashesOf(r.added()) {
			queued[r.Path+h] = true
		}
	}
	for _, r := range found {
		if r.AsOf.IsZero() && r.Entry.Role != "memory" && !strings.HasPrefix(r.Entry.ID, outboxID) {
			add(r.Entry.ID)
		}
	}
	known, err := m.factSources(docs)
	if err != nil {
		m.log.Warn("memory: could not read where facts came from", zap.Error(err))
		return nil
	}
	plain, err := rules.plain(m, TheOperator)
	if err != nil {
		m.log.Warn("memory: could not read which facts have ended", zap.Error(err))
		return nil
	}
	var out []held
	for _, d := range docs {
		e, err := m.load(ctx, d)
		if err != nil || e == nil {
			continue
		}
		if staysFor(e.ends) {
			e.ends = time.Time{}
		}
		if hasEnded(e.ends) {
			continue // still there, and nothing to anybody
		}
		for _, f := range splitFacts(e.Content) {
			if !rules.on() && endsAsAWhole(d) != ends && factHash(f.text()) != factHash(entry.Content) {
				continue // of the other kind only the same words are looked for
			}
			from := known[docKey(m.namespace, d)][factHash(f.text())]
			if plain.since(docKey(m.namespace, d), f.text()).IsZero() && may(from) {
				at := EventTime(*e)
				if told := lastTold(from); exact && e.ends.IsZero() && !told.IsZero() {
					at = told // the document is dated by the newest of its facts
				}
				out = append(out, held{path: d, fact: f, at: at, ends: e.ends, queued: queued[d+factHash(f.text())]})
			}
		}
	}
	byNearness(out, text, asked)
	if len(out) <= limit {
		return out
	}
	if rules.on() {
		out = byTurns(out, docs)
	}
	// Up to half the places are for what is queued, or a long document that
	// shares more words would crowd out a twin that shares few.
	keep, room := make([]held, 0, limit), max(1, limit/2)
	for _, h := range out {
		if h.queued && len(keep) < room {
			keep = append(keep, h)
		}
	}
	taken := len(keep)
	for _, h := range out {
		if len(keep) == limit {
			break
		}
		if !slices.Contains(keep[:taken], h) {
			keep = append(keep, h)
		}
	}
	return keep
}

// byNearness orders held facts by the words they share with text or asked,
// then newest first. Each is scored once: a score inside the comparison is
// taken again on every comparison, which on a large store costs more than the
// rest of the search.
func byNearness(out []held, text, asked string) {
	type scored struct {
		h held
		s float64
	}
	all := make([]scored, len(out))
	for i, h := range out {
		words := h.fact.header + " " + h.fact.body
		all[i] = scored{h, max(matchScore(text, words), matchScore(asked, words))}
	}
	slices.SortStableFunc(all, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.s, a.s), newestFirst(a.h.at, b.h.at, a.h.path, b.h.path))
	})
	for i := range all {
		out[i] = all[i].h
	}
}

// queuedNear are the queued facts closest to a text, nearest first, however
// little they share with it.
func (m *Manager) queuedNear(text string, limit int) []row {
	m.mu.Lock()
	out := m.remote.outboxed()
	m.mu.Unlock()
	if out == nil {
		return nil
	}
	rows, err := out.unsaved(m.namespace)
	if err != nil {
		m.log.Warn("memory: could not read what is queued", zap.Error(err))
	}
	rows = slices.DeleteFunc(rows, func(r row) bool { return !r.adds() })
	score := func(r row) float64 { return matchScore(text, r.body()) }
	slices.SortFunc(rows, func(a, b row) int { return cmp.Or(cmp.Compare(score(b), score(a)), cmp.Compare(b.Seq, a.Seq)) })
	return rows[:min(limit, len(rows))]
}

// sameReach reports that a fact from these sources and one from s are for the
// same people, and that s may speak for them. What came from nowhere known is
// kept for the operator, and is no more the operator's word than a web form
// is, so neither takes the place of the other.
func sameReach(of []Source, s Source) bool {
	return len(of) > 0 && !slices.ContainsFunc(of, func(o Source) bool {
		if o.Boundary != s.Boundary || !sameAudience(o, s) {
			return true
		}
		return s.audience() == AudienceOperator && !(o.Operator && s.Operator)
	})
}

// queuedRow is the outbox row a handle names, if it names one.
func (m *Manager) queuedRow(id string) (row, bool, error) {
	m.mu.Lock()
	out := m.remote.outboxed()
	m.mu.Unlock()
	if out == nil {
		return row{}, false, nil
	}
	return out.byID(id)
}

// replace puts entry in the place of a held fact, in one write.
func (m *Manager) replace(ctx context.Context, of held, entry MemoryEntry, why string) (id string, err error) {
	defer m.answers.drop()
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	text := strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))
	past := historyRow(m.namespace, of.path, of.fact.text(), text, why, entry.Source)
	done := m.editing(ctx, of.path, entry.Content, EventTime(entry), &of.fact, true)
	defer func() { done(err) }()
	defer func() {
		if err == nil {
			m.nowSays(of.path, text)
		}
	}()
	if out := remote.queueing(); out != nil {
		id, err := out.queue(m.namespace, m.agentID, rowFact, of.path, entry, []string{of.fact.text()}, past)
		if err == nil {
			m.saidLeft(ctx, of.path)
			return id, nil
		}
		m.log.Warn("memory: could not queue a write; sending it now", zap.Error(err))
	}
	// First, so that the old text is never lost; taken back if nothing changed.
	if err := m.db.AddMemoryHistory(*past); err != nil {
		return "", err
	}
	if remote != nil {
		err = remote.replace(ctx, entry, of.path, of.fact.text())
	} else {
		err = m.db.UpdateMemoryEntry(of.path, entry.Content)
	}
	if err != nil {
		return "", errors.Join(err, m.db.DropMemoryHistory(past.ID))
	}
	m.recordSource(of.path, entry.Content, entry.Source)
	m.factsLeft(of.path)
	return "", nil
}

// replace writes a document once with one fact in another's place.
func (g *gitloomBackend) replace(ctx context.Context, e MemoryEntry, path, was string) error {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	defer g.lockPath(path)()
	existing, err := g.current(cctx, path)
	if err != nil {
		g.setHealth(false, err)
		return err
	}
	if strings.TrimSpace(existing.Content) == "" {
		return errors.New("gitloom: " + path + " read back empty; refusing to overwrite what is there")
	}
	merged, occurred, changed := foldOnto(existing, ToGitLoom(e, path, nil), EventTime(e), g.loc, []string{was}, e.Source)
	if !changed {
		return nil
	}
	return g.put(cctx, merged, occurred)
}

// remove takes one fact out of a document.
func (g *gitloomBackend) remove(ctx context.Context, path, was string) error {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	defer g.lockPath(path)()
	existing, err := g.current(cctx, path)
	if isAbsent(err) {
		return nil
	}
	if err != nil {
		g.setHealth(false, err)
		return err
	}
	if _, found := removeFacts(existing.Content, []string{was}); !found {
		return nil
	}
	m, occurred := foldRows(existing, path, []row{{was: []string{was}}}, g.loc)
	return g.putOrForget(cctx, m, occurred, true)
}

func historyRow(namespace, handle, was, now, why string, s Source) *store.MemoryHistoryRow {
	s.Audience = s.audience()
	raw, _ := json.Marshal(s)
	return &store.MemoryHistoryRow{ID: uuid.New().String(), Doc: docKey(namespace, handle), Old: was, New: now, Why: why,
		Source: string(raw), At: time.Now().UnixMilli()}
}

// Past is what a fact said before it was replaced.
type Past struct {
	Was, Became string
	// Why is WhyUpdated, WhyContradicted, WhyCorrected or WhyEnded.
	Why    string
	Source Source
	At     time.Time
}

// history is what the facts of a memory used to say, newest first.
func (m *Manager) history(handle string) ([]Past, error) {
	if r, ok, err := m.queuedRow(handle); err != nil {
		return nil, err
	} else if ok {
		handle = r.Path
	}
	rows, err := m.db.MemoryHistory(docKey(m.namespace, handle), 100)
	out := make([]Past, 0, len(rows))
	for _, r := range rows {
		p := Past{Was: r.Old, Became: r.New, Why: r.Why, At: time.UnixMilli(r.At)}
		_ = json.Unmarshal([]byte(r.Source), &p.Source)
		out = append(out, p)
	}
	return out, err
}
