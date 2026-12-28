package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// MoveStep is how far a move has gone.
type MoveStep string

const (
	// MoveQueued: every fact that moves is queued for the new place, by this
	// call or one before, and the store does not show them all yet. Move again
	// once the outbox has sent them.
	MoveQueued MoveStep = "queued"
	// MoveRemoving: the store shows the new place; the old one's removal is
	// queued.
	MoveRemoving MoveStep = "removing"
	// MoveDone: the new place holds every fact that moved, the old place
	// none, and the old path reads the new one.
	MoveDone MoveStep = "done"
)

// ErrNothingToMove: neither place holds what a move names.
var ErrNothingToMove = errors.New("memory: nothing to move there, and nothing moved")

// Moved is what a move did: how far it went, and the facts it moved.
type Moved struct {
	Step  MoveStep
	Facts []string
}

// Move takes a document, or one section of it ("file.md#section"), or only
// the facts of it named in only, to the document at to. It goes through the
// outbox, the new place first: the old facts are removed only once the store
// itself (not the outbox) shows every one at the new place, so a move that
// stops half-way loses nothing, and calling it again goes on from where it
// stopped. A fact keeps where it came from, and so who may read it, and
// GitLoom's metadata line; a move back brings both back. Once all has moved,
// the old path is a handle of the facts that moved, and of nothing else at the
// new place (see stands); new notes are never filed by it.
//
// queueOnly is a manager of a command, whose outbox queues and never sends:
// the running KARMAX sends what it queues.
func (m *Manager) Move(ctx context.Context, from, to string, only []string) (Moved, error) {
	return m.move(ctx, from, to, only, nil)
}

// MoveBack is the Move that undoes another, which found both places as was
// says: what the place it takes from had before stays there too, and each fact
// stands again where it stood, with the tags and the sources it had.
func (m *Manager) MoveBack(ctx context.Context, from, to string, only []string, was Standing) (Moved, error) {
	return m.move(ctx, from, to, only, &was)
}

func (m *Manager) move(ctx context.Context, from, to string, only []string, was *Standing) (Moved, error) {
	file, _, _ := strings.Cut(from, "#")
	if file == to || !strings.HasSuffix(to, ".md") || strings.Contains(to, "#") {
		return Moved{}, errors.New("memory: no move from " + from + " to " + to)
	}
	m.mu.Lock()
	remote := m.remote
	var out *outbox
	if remote != nil {
		out = remote.outboxed()
	}
	m.mu.Unlock()
	if remote == nil || out == nil {
		return Moved{}, errors.New("memory: a move needs GitLoom and the outbox (KARMAX_MEMORY_OUTBOX)")
	}
	// A move to a path makes it a place of its own again, whatever it was
	// moved to before: an undo writes to it, not to where it pointed.
	if err := m.db.DropMemoryPathAlias(to, factHashes(only)...); err != nil {
		return Moved{}, err
	}
	src, facts, err := moving(ctx, remote, from, only)
	if err != nil {
		return Moved{}, err
	}
	dst, err := remote.load(ctx, to)
	if err != nil {
		return Moved{}, err
	}
	held, err := remote.shows(ctx, to)
	if err != nil {
		return Moved{}, err
	}
	if dst != nil { // without what a queued removal takes out
		still := hashesOf(textsOf(dst.Content))
		maps.DeleteFunc(held, func(h, _ string) bool { return !still[h] })
	}
	texts, other := factTexts(facts), docKey(m.namespace, to)
	stray, err := m.strays(ctx, remote, file, to, dst)
	if err != nil {
		return Moved{}, err
	}
	if len(stray) > 0 {
		e := MemoryEntry{ID: to, MoveOf: &MoveOf{Other: docKey(m.namespace, file), Facts: factHashes(stray)}}
		if _, err := out.queue(m.namespace, m.agentID, rowFact, to, e, stray, nil); err != nil {
			return Moved{}, err
		}
		var gone []string
		for _, h := range factHashes(stray) {
			gone = append(gone, saidID(other, h))
			delete(held, h)
		}
		if err := m.db.DropSaid(gone); err != nil {
			return Moved{}, err
		}
	}
	if len(facts) == 0 {
		if dst == nil {
			return Moved{}, ErrNothingToMove
		}
		if err := m.moveDone(ctx, remote, file, to, was != nil); err != nil {
			return Moved{}, err
		}
		if len(only) == 0 && len(stray) < len(textsOf(dst.Content)) {
			// All moved: the old path reads the new one from now on.
			if err := m.aliasMove(from, file, to); err != nil {
				return Moved{Step: MoveDone}, err
			}
		}
		m.follow(ctx, file) // only now: the old path may read the new one
		return Moved{Step: MoveDone}, nil
	}
	known, err := m.factSources([]string{file})
	if err != nil {
		return Moved{}, err
	}
	if err := m.rulesOut(file, to, texts, known[docKey(m.namespace, file)]); err != nil {
		return Moved{}, err
	}
	if was == nil {
		if err := m.sameReaders(file, to, texts, known[docKey(m.namespace, file)]); err != nil {
			return Moved{}, err
		}
		if err := sameEnds(file, to, src, dst); err != nil {
			return Moved{}, err
		}
	}
	sources, err := m.moveSources(file, to, texts, was)
	if err != nil {
		return Moved{}, err
	}
	with, err := m.carried(file, to, texts, was)
	if err != nil {
		return Moved{}, err
	}
	// Once more at every step: a mark may have come since, and one at a place
	// whose fact has not arrived may have been taken for left over.
	if with != nil {
		if err := m.db.SaveNoteChange(*with); err != nil {
			return Moved{}, err
		}
	}
	missing := slices.DeleteFunc(slices.Clone(facts), func(f docFact) bool { _, ok := held[factHash(f.text())]; return ok })
	if len(missing) > 0 {
		rows, err := out.unsavedOf(m.namespace, to)
		if err != nil {
			return Moved{}, err
		}
		onTheWay := map[string]bool{} // queued before, not sent yet
		for _, r := range rows {
			for _, t := range r.was {
				delete(onTheWay, factHash(t))
			}
			for _, t := range r.added() {
				onTheWay[factHash(t)] = true
			}
		}
		stored, err := remote.shows(ctx, file)
		if err != nil {
			return Moved{}, err
		}
		slug, part, isFolder := PersonOfPath(to)
		for _, f := range missing {
			if onTheWay[factHash(f.text())] {
				continue
			}
			e := MemoryEntry{
				ID: to, Content: f.text(), Tags: slices.Clone(src.Tags), Category: src.Category, Importance: src.Importance,
				OccurredAt: dayOf(f.header), MoveOf: &MoveOf{Other: docKey(m.namespace, file), Facts: factHashes([]string{f.text()})},
				Source: originOf(sources[factHash(f.text())]), Moved: true, Meta: firstNonEmpty(f.meta, stored[factHash(f.text())]), Namespace: m.namespace, AgentID: m.agentID,
			}
			if end := src.ends; endsAsAWhole(file) && endsAsAWhole(to) && !staysFor(end) {
				e.ExpiresAt = &end
			}
			if was != nil {
				if e.Stood = was.of(f.text()); len(was.Order) > 0 {
					e.Tags, e.Category = slices.Clone(was.Tags), "" // it is only a tag more
				}
				// The document is of its newest fact's time, of which a header
				// has the day only.
				if s := e.Stood; s != nil && !was.OccurredAt.IsZero() && (s.Header == "" || dayOf(s.Header).Equal(noon(was.OccurredAt.UTC()))) {
					e.OccurredAt = was.OccurredAt
				}
			}
			if isFolder {
				e.Person, e.Part, e.Tags = slug, part, unionTags(e.Tags, []string{PersonTag(slug)})
			}
			if _, err := out.queueWith(m.namespace, m.agentID, rowFact, to, e, nil, nil, with); err != nil {
				return Moved{}, err
			}
		}
		return Moved{Step: MoveQueued, Facts: texts}, nil
	}
	// The store shows every fact at the new place: the old ones go, but for
	// those that are here without the move this undoes.
	removal := MemoryEntry{ID: file}
	if was != nil {
		stay, err := m.staying(file, texts, *was)
		if err != nil {
			return Moved{}, err
		}
		if err := m.unmarked(file, slices.DeleteFunc(slices.Clone(texts), func(t string) bool { return !stay[factHash(t)] }), *was); err != nil {
			return Moved{}, err
		}
		if texts = slices.DeleteFunc(texts, func(t string) bool { return stay[factHash(t)] }); len(texts) == 0 {
			return Moved{Step: MoveDone}, m.moveDone(ctx, remote, file, to, true)
		}
		if removal.Retag, err = m.retag(file, texts, *was); err != nil {
			return Moved{}, err
		}
	}
	removal.MoveOf = &MoveOf{Other: other, Facts: factHashes(texts)}
	if len(only) == 0 {
		if err := m.db.RecordMovedFacts(from, to, factHashes(texts)); err != nil {
			return Moved{}, err
		}
	}
	if _, err := out.queue(m.namespace, m.agentID, rowFact, file, removal, texts, nil); err != nil {
		return Moved{}, err
	}
	m.log.Info("memory: moved", zap.String("from", from), zap.String("to", to), zap.Int("facts", len(texts)))
	return Moved{Step: MoveRemoving, Facts: texts}, nil
}

// shows is what the store itself has at a path, by hash, with GitLoom's
// metadata line of each: a load also shows what waits in the outbox, which may
// never get there, and KARMAX's own copy of a new write, which has no such line.
func (g *gitloomBackend) shows(ctx context.Context, path string) (map[string]string, error) {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	out := map[string]string{}
	raw, err := g.client.Get(cctx, path, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
	if isAbsent(err) || err == nil && raw == nil {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	for _, f := range splitFacts(raw.Content) {
		out[factHash(f.text())] = f.meta
	}
	return out, nil
}

// Holds are the facts a Move of these would take now. It changes nothing.
func (m *Manager) Holds(ctx context.Context, from string, only []string) ([]string, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		return nil, errors.New("memory: a move needs GitLoom")
	}
	_, facts, err := moving(ctx, remote, from, only)
	return factTexts(facts), err
}

// moving is the document (or section) at from, nil for none, and which of its
// facts move: those named in only, or all.
func moving(ctx context.Context, remote *gitloomBackend, from string, only []string) (*MemoryEntry, []docFact, error) {
	src, err := remote.load(ctx, from)
	if err != nil || src == nil {
		return nil, nil, err
	}
	facts := splitFacts(src.Content)
	if len(only) > 0 {
		wanted := hashesOf(only)
		facts = slices.DeleteFunc(facts, func(f docFact) bool { return !wanted[factHash(f.text())] })
	}
	return src, facts, nil
}

// moveSources records for a new place where each fact came from as the old one
// has it, and returns that by the fact's hash. A fact that an undo takes back
// goes with the sources it came with, not with that place's own.
func (m *Manager) moveSources(file, to string, texts []string, was *Standing) (map[string][]Source, error) {
	known, err := m.factSources([]string{file})
	if err != nil {
		return nil, err
	}
	of := maps.Clone(known[docKey(m.namespace, file)])
	if of == nil {
		of = map[string][]Source{}
	}
	there, err := m.db.MemorySources([]string{docKey(m.namespace, to)})
	if err != nil {
		return nil, err
	}
	has := map[string]string{} // by id
	for _, r := range there {
		has[r.ID] = r.Source
	}
	var rows []store.MemorySourceRow
	for _, t := range texts {
		h := factHash(t)
		if was != nil {
			if own, ok := was.Sources[h]; ok {
				of[h] = own
			}
		}
		for _, s := range of[h] {
			for _, r := range sourceRows(m.namespace, to, t, s, time.Now()) {
				if is, ok := has[r.ID]; ok && is != r.Source {
					// The place has the fact for the same audience from somebody
					// else, and who said it to whom decides too who may read it.
					r.ID = shortHash(r.ID, r.Source)
				}
				rows = append(rows, r)
			}
		}
	}
	return of, m.db.AddMemorySources(rows)
}

// Standing is how a move finds its two places: what an undo needs to leave both
// as they were. Facts are named by their hash (factHash).
type Standing struct {
	// Order is every section of the document moved from, in order.
	Order []Section `json:"order,omitempty"`
	// Tags, Category and OccurredAt are that document's, and Sources where the facts that
	// move came from there.
	Tags       []string            `json:"tags,omitempty"`
	Category   string              `json:"category,omitempty"`
	OccurredAt time.Time           `json:"occurred_at,omitzero"`
	Sources    map[string][]Source `json:"sources,omitempty"`
	// Held are the facts that move which the new place has already, with where
	// it has them from.
	Held map[string][]Source `json:"held,omitempty"`
	// PageTags are the tags the new place had, at the time At.
	PageTags []string  `json:"page_tags,omitempty"`
	At       time.Time `json:"at,omitzero"`
	// Dated is when the facts were said where they come from, and HeldDated
	// where the new place has them already. Brought are the marks and the like
	// that the move adds to the new place, and Own those it has (carried).
	Dated     map[string]Dated `json:"dated,omitempty"`
	HeldDated map[string]Dated `json:"held_dated,omitempty"`
	Brought   []string         `json:"brought,omitempty"`
	Own       []string         `json:"own,omitempty"`
	// Names are the rows of the old place that the new one has too.
	Names []store.NameRow `json:"names,omitempty"`
	// Refused is why the move may not be made, if it may not (ErrReaders, ErrEnds).
	Refused error `json:"-"`
	// Exposed is why not even an undo may make it: others would read a rule.
	Exposed error `json:"-"`
}

// Section is one section of a document: its header, empty for the opening text,
// and its fact.
type Section struct {
	Header string `json:"header,omitempty"`
	Fact   string `json:"fact"`
}

// Stood is where a fact stood in its document: its header, and what came after
// it there.
type Stood struct {
	Header string   `json:"header,omitempty"`
	Before []string `json:"before,omitempty"`
}

// Finds is how a Move of these facts would find both places now. It changes
// nothing.
func (m *Manager) Finds(ctx context.Context, from, to string, facts []string) (Standing, error) {
	var out Standing
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		return out, errors.New("memory: a move needs GitLoom")
	}
	file, _, _ := strings.Cut(from, "#")
	src, err := remote.load(ctx, file)
	if err != nil {
		return out, err
	}
	dst, err := remote.load(ctx, to)
	if err != nil {
		return out, err
	}
	known, err := m.factSources([]string{file, to})
	if err != nil {
		return out, err
	}
	if src != nil {
		for _, f := range splitFacts(src.Content) {
			out.Order = append(out.Order, Section{Header: f.header, Fact: factHash(f.text())})
		}
		out.Tags, out.Category, out.OccurredAt = slices.Clone(src.Tags), src.Category, src.OccurredAt
	}
	there := map[string]bool{}
	if dst != nil {
		there, out.PageTags = hashesOf(textsOf(dst.Content)), slices.Clone(dst.Tags)
	}
	out.At = time.Now()
	out.Exposed = m.rulesOut(file, to, facts, known[docKey(m.namespace, file)])
	if out.Refused = m.sameReaders(file, to, facts, known[docKey(m.namespace, file)]); out.Refused == nil {
		out.Refused = sameEnds(file, to, src, dst)
	}
	if err := m.findsMarks(&out, file, to, facts); err != nil {
		return out, err
	}
	out.Sources, out.Held = map[string][]Source{}, map[string][]Source{}
	for h := range hashesOf(facts) {
		out.Sources[h] = known[docKey(m.namespace, file)][h]
		if there[h] {
			out.Held[h] = known[docKey(m.namespace, to)][h]
		}
	}
	return out, nil
}

func (s Standing) held(fact string) bool { _, ok := s.Held[factHash(fact)]; return ok }

// Only is s with nothing in it about facts but these.
func (s Standing) Only(facts []string) Standing {
	in := hashesOf(facts)
	not := func(h string, _ []Source) bool { return !in[h] }
	s.Sources, s.Held = maps.Clone(s.Sources), maps.Clone(s.Held)
	maps.DeleteFunc(s.Sources, not)
	maps.DeleteFunc(s.Held, not)
	s.Dated, s.HeldDated = maps.Clone(s.Dated), maps.Clone(s.HeldDated)
	maps.DeleteFunc(s.Dated, func(h string, _ Dated) bool { return !in[h] })
	maps.DeleteFunc(s.HeldDated, func(h string, _ Dated) bool { return !in[h] })
	return s
}

// of is where a fact stood, nil when that was not kept.
func (s Standing) of(fact string) *Stood {
	h := factHash(fact)
	i := slices.IndexFunc(s.Order, func(o Section) bool { return o.Fact == h })
	if i < 0 {
		return nil
	}
	out := &Stood{Header: s.Order[i].Header}
	for _, o := range s.Order[i+1:] {
		out.Before = append(out.Before, o.Fact)
	}
	return out
}

// put is doc with the fact body under the header it had, before the first of
// the facts there that came after it.
func (s *Stood) put(doc, body string) string {
	if s == nil {
		return doc
	}
	facts, h := splitFacts(doc), factHash(body)
	i := slices.IndexFunc(facts, func(f docFact) bool { return factHash(f.text()) == h })
	if i < 0 {
		return doc
	}
	f := facts[i]
	facts = slices.Delete(facts, i, i+1)
	if j := slices.IndexFunc(facts, func(f docFact) bool { return slices.Contains(s.Before, factHash(f.text())) }); j >= 0 && facts[j].header != "" {
		i = j
	}
	if s.Header != "" {
		f.header = s.Header
	} else if i == 0 && f.meta == "" && f.body != "" {
		f.header = "" // the opening text again
	}
	return joinFacts(slices.Insert(facts, i, f))
}

// SameFact reports two facts that say the same.
func SameFact(a, b string) bool { return factHash(a) == factHash(b) }

// staying are the facts, by hash, that stay at a place though the move that
// brought them is undone: those it had before, and those somebody else has told
// it since. It takes off them the sources that the move brought.
func (m *Manager) staying(file string, texts []string, was Standing) (map[string]bool, error) {
	rows, err := m.db.MemorySources([]string{docKey(m.namespace, file)})
	if err != nil {
		return nil, err
	}
	stay, gone := map[string]bool{}, []string(nil)
	for _, t := range texts {
		h := factHash(t)
		own, brought := map[string]bool{}, map[string]bool{sourceText(originOf(was.Sources[h])): true}
		for _, s := range was.Held[h] {
			own[sourceText(s)] = true
		}
		for _, s := range was.Sources[h] {
			brought[sourceText(s)] = true
		}
		stay[h] = was.held(t)
		var its []string
		for _, r := range rows {
			if r.Fact != h {
				continue
			}
			var s Source
			if json.Unmarshal([]byte(r.Source), &s) != nil {
				stay[h] = true // not the move's
				continue
			}
			switch text := sourceText(s); {
			case own[text]:
			case brought[text]:
				its = append(its, r.ID)
			default:
				stay[h] = true
			}
		}
		if stay[h] {
			gone = append(gone, its...)
		}
	}
	return stay, m.db.DropMemorySources(gone)
}

// sourceText is a source as it is kept, to be compared.
func sourceText(s Source) string {
	s.Audience = s.audience()
	raw, _ := json.Marshal(s)
	return string(raw)
}

// originOf is the one source a fact moves with, beside all it has.
func originOf(of []Source) Source {
	if len(of) == 0 {
		return Internal("memory-move")
	}
	return Narrowest(of...)
}

// ErrReaders: a move would change who may read what it moves.
var ErrReaders = errors.New("memory: the move would change who may read it")

// sameReaders is ErrReaders for a move that changes who may read. Everywhere
// but in a rules.md each fact is read by whom its own sources allow, whatever
// else its document holds, and it moves with them. A rules.md is the operator's
// alone and only written with scopes on: a fact others may read does not go in,
// and a rule comes out only as rulesOut says, never into a file of the folder.
func (m *Manager) sameReaders(from, to string, facts []string, of map[string][]Source) error {
	in, out := isRulesPath(to), isRulesPath(from)
	switch {
	case in == out:
		return nil
	case out:
		if _, _, folder := PersonOfPath(to); folder {
			return fmt.Errorf("%w: only the operator reads %s", ErrReaders, from)
		}
		return m.rulesOut(from, to, facts, of)
	case !m.scopesHold():
		return fmt.Errorf("%w: %s is only written with KARMAX_MEMORY_SCOPES=on; without it a rule belongs in facts", ErrReaders, to)
	}
	if toldToOthers(facts, of) {
		return fmt.Errorf("%w: only the operator reads %s, and others may read %s", ErrReaders, to, from)
	}
	return nil
}

// rulesOut is ErrReaders for facts that somebody but the operator could read
// once they are out of a rules.md. It holds for an undo too.
func (m *Manager) rulesOut(from, to string, facts []string, of map[string][]Source) error {
	switch {
	case !isRulesPath(from) || isRulesPath(to):
		return nil
	case !m.scopesHold():
		return fmt.Errorf("%w: only the operator reads %s, and everybody would read %s, as KARMAX_MEMORY_SCOPES is not on", ErrReaders, from, to)
	case toldToOthers(facts, of):
		return fmt.Errorf("%w: only the operator reads %s, and whoever was in the chat it was said in would read %s", ErrReaders, from, to)
	}
	return nil
}

// scopesHold reports that KARMAX_MEMORY_SCOPES keeps each fact to whom it was
// told. A command that moves notes has no other word on it.
func (m *Manager) scopesHold() bool { return allowedScopes(ScopesFromEnv(), m.log) == ScopesOn }

// toldToOthers reports a fact with a source that somebody but the operator may
// be told. One without a source is the operator's only.
func toldToOthers(facts []string, of map[string][]Source) bool {
	return slices.ContainsFunc(facts, func(t string) bool {
		return slices.ContainsFunc(of[factHash(t)], func(s Source) bool { return s.audience() != AudienceOperator })
	})
}

// Retag is what a removal does to the tags of its document: an undo's gives a
// page back those it had.
type Retag struct {
	Drop []string `json:"drop,omitempty"`
	Add  []string `json:"add,omitempty"`
}

func (t *Retag) of(tags []string) []string {
	tags = slices.DeleteFunc(slices.Clone(tags), func(x string) bool { return strings.HasPrefix(x, audiencePrefix) || hasTag(t.Drop, x) })
	return unionTags(tags, t.Add)
}

// retag is how a page gets back the tags it had before the moves that an undo
// takes back: without those that these facts brought, but for what somebody
// else has written there since. nil leaves them as they are.
func (m *Manager) retag(page string, texts []string, was Standing) (*Retag, error) {
	slug, part, ok := PersonOfPath(page)
	if !ok || was.At.IsZero() {
		return nil, nil
	}
	if time.Since(was.At) > keepDone {
		m.log.Warn("memory: a page keeps the tags a move gave it: who else wrote them is not known any more", zap.String("path", logPath(page, Source{})))
		return nil, nil
	}
	rows, err := m.db.MemoryOutboxSince(m.namespace, page, was.At.UnixMilli())
	if err != nil {
		return nil, err
	}
	theirs := map[string]bool{}
	var aud *gitloom.StoredMemory // the page's audience tag, as each write settles it
	if was.PageTags != nil {
		aud = &gitloom.StoredMemory{Tags: was.PageTags}
	}
	for _, r := range readRows(rows) {
		if len(r.entry.TagHashes) == 0 {
			continue // a move's, or it gives no tags
		}
		for _, h := range r.entry.TagHashes {
			theirs[h] = true
		}
		aud = &gitloom.StoredMemory{Tags: settleAudience([]string{"x"}, aud, r.entry.Source)}
	}
	out := &Retag{Add: slices.DeleteFunc(slices.Clone(was.PageTags), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })}
	if aud != nil {
		for _, t := range aud.Tags {
			if strings.HasPrefix(t, audiencePrefix) {
				out.Add = append(out.Add, t)
			}
		}
	}
	for _, t := range texts {
		e := MemoryEntry{Tags: append(slices.Clone(was.Tags), PersonTag(slug)), Category: was.Category, Source: originOf(was.Sources[factHash(t)]), Person: slug, Part: part}
		for _, tag := range ToGitLoom(e, page, nil).Tags {
			if !hasTag(was.PageTags, tag) && !theirs[shortHash("tag", tag)] && !hasTag(out.Drop, tag) {
				out.Drop = append(out.Drop, tag)
			}
		}
	}
	return out, nil
}

func factTexts(facts []docFact) []string {
	out := make([]string, len(facts))
	for i, f := range facts {
		out[i] = f.text()
	}
	return out
}

func factHashes(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = factHash(t)
	}
	return out
}

// stands is what a handle names after the moves of `karmax memory people
// move`: a place, and which of the facts there, by hash. only is nil when it
// names all there is at the place: a handle that was never moved, or an old
// path where notes were filed again since, which are what it names now.
func (m *Manager) stands(ctx context.Context, handle string) (at string, only map[string]bool, err error) {
	to := m.moved(handle)
	if to == handle {
		return handle, nil, nil
	}
	if e, err := m.loadAt(ctx, handle); err != nil {
		return "", nil, err
	} else if e != nil && strings.TrimSpace(e.Content) != "" {
		return handle, nil, nil
	}
	only, err = m.db.MovedFacts(handle)
	return to, only, err
}

// placeOf is the place a handle names (see stands), itself when that cannot be
// told.
func (m *Manager) placeOf(ctx context.Context, handle string) string {
	at, _, err := m.stands(ctx, handle)
	if err != nil {
		return handle
	}
	return at
}

// oldTarget is the document an old handle's facts are in now, and those facts,
// each named by its section. moved is false for a handle that is not an old one.
func (m *Manager) oldTarget(ctx context.Context, g *gitloomBackend, handle string) (path string, was []string, moved bool, err error) {
	at, only, err := m.stands(ctx, handle)
	if err != nil || only == nil {
		return "", nil, false, err
	}
	gone := fmt.Errorf("%w: %s", ErrNotStored, handle)
	path, _, section := strings.Cut(at, "#")
	if section {
		sec, err := g.load(ctx, at)
		if err != nil {
			return "", nil, true, err
		} else if sec == nil {
			return "", nil, true, gone
		}
		in := hashesOf(textsOf(sec.Content))
		maps.DeleteFunc(only, func(h string, _ bool) bool { return !in[h] })
	}
	doc, err := g.load(ctx, path)
	if err != nil {
		return "", nil, true, err
	} else if doc == nil {
		return "", nil, true, gone
	}
	for _, f := range splitFacts(doc.Content) {
		if only[factHash(f.text())] {
			was = append(was, sectionFact(f.header, f.text()))
		}
	}
	if len(was) == 0 {
		return "", nil, true, gone
	}
	return path, was, true, nil
}

// removeAt takes facts out of a document without the outbox.
func (g *gitloomBackend) removeAt(ctx context.Context, path string, was []string) error {
	doc, err := g.load(ctx, path)
	if err != nil {
		return err
	}
	if doc != nil {
		if left, _ := removeFacts(doc.Content, was); strings.TrimSpace(left) == "" {
			return g.forget(ctx, path)
		}
	}
	return g.editDoc(ctx, path, rowFact, MemoryEntry{ID: path}, was)
}

// aliasMove has the old path read the new one: the file when it was moved
// whole, or the section by itself.
func (m *Manager) aliasMove(from, file, to string) error {
	if from == file {
		return m.db.AliasMemoryPath(file, to, time.Now())
	}
	return m.db.AliasMemoryPath(from, to, time.Now())
}

// QueueOnly gives a manager an outbox that queues and never sends: a command
// beside a running KARMAX, whose sender sends what it queues.
func (m *Manager) QueueOnly() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remote == nil {
		return errors.New("memory: no GitLoom")
	}
	out, err := newOutbox(m.db, m.log, true, func(string, string) *gitloomBackend { return nil })
	if err != nil {
		return err
	}
	m.remote.out = out
	return nil
}

// dayOf is the day a section's header starts with, at noon: a day, the same
// everywhere.
func dayOf(header string) time.Time {
	if d := headerDay(header, time.UTC); !d.IsZero() {
		return noon(d)
	}
	return time.Time{}
}
