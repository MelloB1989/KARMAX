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
// With either, a memory written with an end ends then: see endsExactly.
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
)

type held struct {
	path   string
	fact   docFact
	at     time.Time
	queued bool
}

// reconciled applies the decider's answer. done is false when the fact is new
// and is still to be written, linked to what it may disagree with.
func (m *Manager) reconciled(ctx context.Context, r Reconciler, cfg ReconcileConfig, entry *MemoryEntry) (saved Saved, done bool, err error) {
	near := m.near(ctx, *entry, cfg.Candidates, func(of []Source) bool { return sameReach(of, entry.Source) })
	if len(near) == 0 {
		return Saved{}, false, nil
	}
	// What ends later than the same words held elsewhere is not a repeat.
	repeats := func(h held) bool { return entry.ExpiresAt == nil || h.path == PathFor(*entry, nil) }
	for _, h := range near {
		if factHash(h.fact.text()) == factHash(entry.Content) && repeats(h) {
			m.nowSays(h.path, h.fact.text())
			return Saved{State: SaveSame, Of: h.path, Was: h.fact.text()}, true, nil
		}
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
	switch {
	case d.Verdict == VerdictSame && d.P >= cfg.Same && repeats(of):
		m.nowSays(of.path, of.fact.text())
		return Saved{State: SaveSame, Of: of.path, Was: of.fact.text()}, true, nil
	case (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= cfg.Replace && !cfg.Merge:
		if e, err := m.load(ctx, of.path); err == nil && e != nil && len(splitFacts(e.Content)) == 1 && of.path != PathFor(*entry, nil) {
			entry.Supersedes = of.path
		} else {
			link(entry, []held{of})
		}
	case (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= cfg.Replace:
		id, err := m.replace(ctx, of, *entry, string(d.Verdict))
		return Saved{State: SaveReplaced, ID: id, Of: of.path, Was: of.fact.text()}, true, err
	case d.Verdict != VerdictNew:
		link(entry, []held{of}) // too unsure to act on
	}
	return Saved{}, false, nil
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
	if err := m.checkText(&entry); err != nil {
		return Saved{}, err
	}
	path, facts, err := m.factsFrom(ctx, handle, func(Source) bool { return true })
	if err != nil {
		return Saved{}, err
	}
	if IsHowtoPath(path) {
		return Saved{}, refusedHowto("a how-to changes only by being told again as one")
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
	ends, rules := endsAsAWhole(PathFor(entry, nil)), m.rules()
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
		if file != "" && !isNote(file) && !IsLoopLogPath(file) && !IsFactPath(file) && !IsHowtoPath(file) && (endsAsAWhole(file) == ends || rules.on()) && !slices.Contains(docs, file) {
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
		for _, f := range splitFacts(e.Content) {
			if plain.since(docKey(m.namespace, d), f.text()).IsZero() && may(known[docKey(m.namespace, d)][factHash(f.text())]) {
				out = append(out, held{path: d, fact: f, at: EventTime(*e), queued: queued[d+factHash(f.text())]})
			}
		}
	}
	score := func(h held) float64 {
		words := h.fact.header + " " + h.fact.body
		return max(matchScore(text, words), matchScore(asked, words))
	}
	slices.SortStableFunc(out, func(a, b held) int {
		return cmp.Or(cmp.Compare(score(b), score(a)), newestFirst(a.at, b.at, a.path, b.path))
	})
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
	past := m.historyRow(of.path, of.fact.text(), text, why, entry.Source)
	defer func() {
		if err == nil {
			m.nowSays(of.path, text)
		}
	}()
	if out := remote.queueing(); out != nil {
		id, err := out.queue(m, rowFact, of.path, entry, []string{of.fact.text()}, past)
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

func (m *Manager) historyRow(handle, was, now, why string, s Source) *store.MemoryHistoryRow {
	s.Audience = s.audience()
	raw, _ := json.Marshal(s)
	return &store.MemoryHistoryRow{ID: uuid.New().String(), Doc: docKey(m.namespace, handle), Old: was, New: now, Why: why,
		Source: string(raw), At: time.Now().UnixMilli()}
}

// Past is what a fact said before it was replaced.
type Past struct {
	Was, Became string
	// Why is WhyUpdated, WhyContradicted or WhyCorrected.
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
