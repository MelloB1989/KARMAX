package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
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
	v := strings.ToLower(strings.TrimSpace(os.Getenv("KARMAX_MEMORY_RECONCILE")))
	return v == "1" || v == "merge", v == "merge"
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

// reconciled applies the decider's answer. done is false when the fact is new
// and is still to be written, linked to what it may disagree with.
func (m *Manager) reconciled(ctx context.Context, r Reconciler, cfg ReconcileConfig, entry *MemoryEntry) (saved Saved, done bool, err error) {
	near := m.near(ctx, *entry, cfg.Candidates)
	if len(near) == 0 {
		return Saved{}, false, nil
	}
	if saved, done, err := m.again(ctx, sameWords(near, *entry), *entry); done {
		return saved, true, err
	}
	// Only the same words are looked for in documents of both kinds.
	ends := endsAsAWhole(PathFor(*entry, nil))
	near = slices.DeleteFunc(near, func(h held) bool { return endsAsAWhole(h.path) != ends })
	if len(near) == 0 {
		return Saved{}, false, nil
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
		return Saved{}, false, nil
	}
	i := slices.IndexFunc(shown, func(c Candidate) bool { return c.ID == d.Of })
	if i < 0 {
		return Saved{}, false, nil
	}
	of := near[i]
	if d.Verdict == VerdictSame && d.P >= cfg.Same {
		if saved, done, err := m.again(ctx, []held{of}, *entry); done {
			return saved, true, err
		}
	}
	replaces := (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= cfg.Replace
	switch {
	case replaces && entry.over():
		// What it corrects is wrong all the same.
		return Saved{State: SaveOver, Of: of.path, Was: of.fact.text()}, true, m.retire(ctx, of, *entry, string(d.Verdict))
	case replaces && !cfg.Merge:
		if e, err := m.load(ctx, of.path); err == nil && e != nil && len(splitFacts(e.Content)) == 1 && of.path != PathFor(*entry, nil) {
			entry.Supersedes, entry.Outdates = of.path, of.fact.text()
		} else {
			link(entry, []held{of})
		}
	case replaces:
		id, err := m.replace(ctx, of, *entry, string(d.Verdict))
		return Saved{State: SaveReplaced, ID: id, Of: of.path, Was: of.fact.text()}, true, err
	case d.Verdict != VerdictNew:
		link(entry, []held{of}) // too unsure to act on
	}
	return Saved{}, false, nil
}

func sameWords(hs []held, entry MemoryEntry) (same []held) {
	for _, h := range hs {
		if factHash(h.fact.text()) == factHash(entry.Content) {
			same = append(same, h)
		}
	}
	return same
}

// otherwise saves, without a Reconciler, a fact that is held in the same words
// for good and now has an end, or the other way round.
func (m *Manager) otherwise(ctx context.Context, entry MemoryEntry) (saved Saved, done bool, err error) {
	if entry.ExpiresAt != nil && !endsAsAWhole(PathFor(entry, nil)) {
		return Saved{}, false, nil // the store would not end it
	}
	same := sameWords(m.near(ctx, entry, ReconcileConfig{}.withDefaults().Candidates), entry)
	if !slices.ContainsFunc(same, func(h held) bool { return !hasEnded(h.ends) && h.ends.IsZero() == (entry.ExpiresAt != nil) }) {
		return Saved{}, false, nil
	}
	return m.again(ctx, same, entry)
}

// again saves a fact that memory holds already, in the documents of same. done
// is false when it is not a repeat and is still to be written.
//
// With endsExactly it is held once, with the end last told: another end is
// written first and what is left of the old one removed after, so that a crash
// between the two leaves it twice, until it is told again.
func (m *Manager) again(ctx context.Context, same []held, entry MemoryEntry) (saved Saved, done bool, err error) {
	own := PathFor(entry, nil)
	says := func(h held) (Saved, bool, error) {
		m.nowSays(h.path, h.fact.text())
		return Saved{State: SaveSame, Of: h.path, Was: h.fact.text()}, true, nil
	}
	if !endsExactly() && entry.ExpiresAt != nil {
		same = slices.DeleteFunc(slices.Clone(same), func(h held) bool { return h.path != own })
	}
	if len(same) == 0 {
		return Saved{}, false, nil
	}
	if !endsExactly() {
		return says(same[0])
	}
	var stands *held
	var old []held
	for _, h := range same {
		switch {
		case hasEnded(h.ends): // still there, and nothing to anybody
		case h.newer(EventTime(entry)):
			if entry.over() {
				return Saved{State: SaveOver}, true, nil
			}
			return says(h)
		case entry.ExpiresAt == nil && h.ends.IsZero(), entry.ExpiresAt != nil && oneEnd(h.ends, *entry.ExpiresAt):
			stands = &h
		default:
			old = append(old, h)
		}
	}
	switch {
	case entry.over():
		if len(old) == 0 {
			return Saved{}, false, nil
		}
		saved = Saved{State: SaveOver, Of: old[0].path, Was: old[0].fact.text()}
	case stands != nil:
		saved, _, _ = says(*stands)
	case len(old) == 0: // all that is held is over
		return Saved{}, false, nil
	default:
		entry.ForGood = entry.ExpiresAt == nil
		if saved, err = m.add(entry); err != nil {
			return saved, true, err
		}
		old = slices.DeleteFunc(old, func(h held) bool { return h.path == own }) // it has the new end now
	}
	for _, h := range old {
		why := WhyUpdated
		if entry.over() {
			why = WhyEnded
		}
		if err := m.retire(ctx, h, entry, why); err != nil {
			return saved, true, err
		}
	}
	return saved, true, nil
}

// lastTold is when a fact was last told, by where it came from.
func lastTold(from []Source) (at time.Time) {
	for _, s := range from {
		at = laterOf(at, s.At)
	}
	return at
}

// saveOver ends what is held in the words of a fact that is over. The fact
// itself is not stored.
func (m *Manager) saveOver(ctx context.Context, entry MemoryEntry) (Saved, error) {
	if err := m.endNotes(ctx, entry); err != nil {
		return Saved{}, err
	}
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	path := PathFor(entry, nil)
	if out := remote.queueing(); out != nil {
		// It does the same when its turn comes, and is counted (see row.takes).
		if _, err := out.queue(m.namespace, m.agentID, rowFact, path, entry, nil, nil); err == nil {
			return Saved{State: SaveOver}, nil
		}
	}
	e, err := m.load(ctx, path)
	if err != nil || e == nil || hasEnded(e.ends) {
		return Saved{State: SaveOver}, err
	}
	for _, f := range splitFacts(e.Content) {
		h := held{path: path, fact: f, at: EventTime(*e), ends: e.ends}
		if factHash(f.text()) == factHash(entry.Content) && !h.newer(EventTime(entry)) {
			return Saved{State: SaveOver, Of: path, Was: f.text()}, m.retire(ctx, h, entry, WhyEnded)
		}
	}
	return Saved{State: SaveOver}, nil
}

// retire removes a held fact for what by says of it.
func (m *Manager) retire(ctx context.Context, h held, by MemoryEntry, why string) error {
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
		_, err := out.queue(m.namespace, m.agentID, rowFact, h.path, MemoryEntry{ID: h.path, OccurredAt: by.OccurredAt}, []string{was}, past)
		if err == nil {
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
	if err := m.checkText(&entry); err != nil {
		return Saved{}, err
	}
	path, facts, err := m.factsFrom(ctx, handle, func(Source) bool { return true })
	if err != nil {
		return Saved{}, err
	}
	i := slices.IndexFunc(facts, func(f docFact) bool { return factHash(f.text()) == factHash(was) })
	if i < 0 {
		return Saved{}, fmt.Errorf("%w: %s does not say that any more", ErrNotStored, handle)
	}
	entry.Namespace, entry.AgentID = firstNonEmpty(entry.Namespace, m.namespace), firstNonEmpty(entry.AgentID, m.agentID)
	entry.CreatedAt = time.Now()
	id, err := m.replace(ctx, held{path: path, fact: facts[i]}, entry, WhyUpdated)
	return Saved{State: SaveReplaced, ID: id, Of: path, Was: was}, err
}

// near are the facts held closest to a new one that it may take the place of:
// those for the same audience in the same boundary, so that nobody can rewrite
// what was said somewhere else.
func (m *Manager) near(ctx context.Context, entry MemoryEntry, limit int) []held {
	text := strings.TrimSpace(prefixRe.ReplaceAllString(entry.Content, ""))
	found, err := m.semantic(text, limit, SearchOpts{})
	if err != nil {
		m.log.Warn("memory: could not look for what is already held", zap.Error(err))
		return nil
	}
	ends, exact := endsAsAWhole(PathFor(entry, nil)), endsExactly()
	var docs []string
	add := func(path string) {
		file, _, _ := strings.Cut(path, "#")
		if file != "" && !isNote(file) && !IsLoopLogPath(file) && (exact || endsAsAWhole(file) == ends) && !slices.Contains(docs, file) {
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
	var out []held
	for _, d := range docs {
		e, err := m.load(ctx, d)
		if err != nil || e == nil {
			continue
		}
		if staysFor(e.ends) {
			e.ends = time.Time{}
		}
		for _, f := range splitFacts(e.Content) {
			if endsAsAWhole(d) != ends && factHash(f.text()) != factHash(entry.Content) {
				continue
			}
			from := known[docKey(m.namespace, d)][factHash(f.text())]
			if sameReach(from, entry.Source) {
				at := EventTime(*e)
				if told := lastTold(from); e.ends.IsZero() && !told.IsZero() {
					at = told // the document is dated by the newest of its facts
				}
				out = append(out, held{path: d, fact: f, at: at, ends: e.ends, queued: queued[d+factHash(f.text())]})
			}
		}
	}
	score := func(h held) float64 { return matchScore(text, h.fact.header+" "+h.fact.body) }
	slices.SortStableFunc(out, func(a, b held) int {
		return cmp.Or(cmp.Compare(score(b), score(a)), newestFirst(a.at, b.at, a.path, b.path))
	})
	if len(out) <= limit {
		return out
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
	defer func() {
		if err == nil {
			m.nowSays(of.path, text)
		}
	}()
	if out := remote.queueing(); out != nil {
		id, err := out.queue(m.namespace, m.agentID, rowFact, of.path, entry, []string{of.fact.text()}, past)
		if err == nil {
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
	return g.putOrForget(cctx, m, occurred)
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
