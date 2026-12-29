package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Facts by their handles: read, corrected and forgotten one question at a
// time, whether the handle is the question's or one of its documents'.

// Facts is which rules this memory follows.
func (m *Manager) Facts() FactsMode {
	if f := m.rules(); f.on() {
		return f.Mode
	}
	return FactsOff
}

// at is the question a handle names, nil for none.
func (sp *space) at(handle string) *question {
	path, _, _ := strings.Cut(handle, "#")
	if d, ok := sp.docs[path]; ok {
		return sp.questions[d.Question]
	}
	for id, q := range sp.questions {
		if factHandle(id) == path && len(q.said) > 0 {
			return q
		}
	}
	return nil
}

// facing are the rules, when they are on and a handle is theirs.
func (m *Manager) facing(handle string) *facts {
	if f := m.rules(); f.on() && IsFactPath(handle) {
		return f
	}
	return nil
}

// listed are entries of a list as somebody may read them: a question once, as
// Recall shows it, in place of its documents.
func (f *facts) listed(m *Manager, who Asker, all []MemoryEntry) ([]MemoryEntry, error) {
	r, err := f.readers(who, f.now())
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return nil, err
	}
	var out []MemoryEntry
	seen := map[string]bool{}
	for _, e := range all {
		if !IsFactPath(e.ID) {
			out = append(out, e)
			continue
		}
		q := sp.at(e.ID)
		if q == nil || seen[q.id] {
			continue // a document on its way out
		}
		seen[q.id] = true
		for _, l := range q.lines(r, f.loc(), 1) {
			out = append(out, l.Entry)
		}
	}
	return out, nil
}

// correctFact puts a statement in the place of what is so.
func (m *Manager) correctFact(ctx context.Context, f *facts, handle, content string) error {
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	var last telling
	if err == nil {
		if q := sp.at(handle); q != nil {
			last = q.said[len(q.said)-1]
			if v := q.newest(); v != nil {
				last = v.said[0]
			}
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if last.ID == "" {
		return fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	from := SourceFrom(ctx)
	s := from.AfterTurn(ctx)
	// It says again some of what it corrects, so it is for no more than that was,
	// unless the same chat said that.
	if old := last.Source; old.Apart || old.Unsure || old.Conversation == "" || old.Conversation != s.Conversation {
		both := Narrowest(old, s)
		s.Audience, s.Boundary = both.Audience, both.Boundary
		s = s.AfterFact(old)
	}
	s.MessageID, s.At, s.Dated = "correction:"+uuid.New().String(), f.now(), time.Time{}
	if from.unasked() { // it is the newest all the same
		s.Dated = firstTime(last.Source.toldAt(), last.At)
	}
	return m.Learn(ctx, Said{Source: s, narrowed: s.audience() != from.audience(), Claims: []Claim{{About: last.About, Handle: last.Handle, What: last.What, Value: content, Text: content, Kind: KindCorrected, of: last.Question}}})
}

// forgetFacts drops all that was said of a question.
func (m *Manager) forgetFacts(ctx context.Context, f *facts, handle string) error {
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	id := ""
	if err == nil {
		if q := sp.at(handle); q != nil {
			id = q.id
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	return m.Learn(ctx, Said{Source: Internal("forget"), forget: id})
}

// outsider reports words of somebody nobody here knows. Theirs never take the
// place of what is held.
func (f *facts) outsider(s Source) bool {
	if s.Operator || f.off&RuleOutsider != 0 {
		return false
	}
	_, known := f.who(s.Channel, s.Account, s.Person)
	return !known
}

const (
	unconfirmed = "Not confirmed, from somebody who is not known here: "
	noLonger    = "Earlier, no longer so since "
)

func isPast(f docFact) bool { return strings.HasPrefix(f.body, noLonger) }

func allPast(facts []docFact) bool {
	return len(facts) > 0 && !slices.ContainsFunc(facts, func(f docFact) bool { return !isPast(f) })
}

// endedRow marks a plain memory as no longer so. It stays as it was written,
// with its own words to be found by, and is shown as what was: what was is no
// less true of its time, and may be what is asked.
func (f *facts) endedRow(m *Manager, path, text string, at time.Time, message string) store.NameRow {
	doc := docKey(m.namespace, path)
	return store.NameRow{ID: shortHash(nameEnded, doc, factHash(text)), Namespace: m.namespace, Kind: nameEnded, Name: doc, Means: text, Boundary: message, At: at.UnixMilli()}
}

// plain is what is known of a namespace's plain memories.
type plain struct {
	f     *facts
	who   Asker
	ended map[string][]store.NameRow // by document
	open  map[string][]store.NameRow
}

func (f *facts) plain(m *Manager, who Asker) (*plain, error) {
	if !f.on() {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return nil, err
	}
	p := &plain{f: f, who: who, ended: map[string][]store.NameRow{}, open: map[string][]store.NameRow{}}
	for _, n := range sp.names {
		if n.Kind == nameEnded {
			p.ended[n.Name] = append(p.ended[n.Name], n)
		}
		if n.Kind == nameOpen {
			p.open[n.Name] = append(p.open[n.Name], n)
		}
	}
	return p, nil
}

// since is when a fact of a document ended, zero while it holds. The store may
// have cut its text short.
func (p *plain) since(doc, text string) (at time.Time) {
	if p == nil {
		return
	}
	return said(p.ended[doc], text)
}

// said is when one of these rows was made about a text.
func said(rows []store.NameRow, text string) (at time.Time) {
	start := strings.TrimRight(strings.TrimSpace(text), ".… ")
	for _, n := range rows {
		if factHash(n.Means) == factHash(text) || len(start) >= minCut && strings.HasPrefix(strings.TrimSpace(n.Means), start) {
			at = time.UnixMilli(n.At)
		}
	}
	return at
}

// shown is a plain fact as the asker may read it, marked when it is no longer
// so or when only outsiders said it. false: they are not told it.
func (p *plain) shown(doc string, x docFact, from []Source) (docFact, bool) {
	if p == nil {
		return x, true
	}
	mark := ""
	if at := p.since(doc, x.text()); !at.IsZero() {
		mark = noLonger + at.In(p.f.loc()).Format("2006-01-02") + ": "
	} else if !said(p.open[doc], x.text()).IsZero() {
		mark = unsettled
	}
	if len(from) > 0 && !slices.ContainsFunc(from, func(s Source) bool { return s.Person == "" || !p.f.outsider(s) }) {
		if !p.who.Operator {
			return x, false
		}
		mark = unconfirmed + mark
	}
	if mark != "" {
		x.body = mark + cmp.Or(x.body, x.header)
		if day, _, ok := strings.Cut(x.header, " — "); ok && p.f.off&RuleOnePlace == 0 {
			x.header = day // the heading repeats the old words, unmarked
		}
	}
	return x, true
}

// saveClaims keeps a written note as the facts it holds, and what of it they
// do not hold and may not be dropped beside them. done is false for one that
// is kept as it is.
func (m *Manager) saveClaims(ctx context.Context, f *facts, e MemoryEntry) (saved Saved, done bool, err error) {
	if !e.Source.Known() {
		return Saved{}, false, nil // nobody said it: it settles nothing
	}
	read, err := f.Read(ctx, e)
	switch {
	case err != nil:
		f.log.Warn("memory: a note could not be taken apart; it is kept as it is", zap.Error(err))
		return Saved{}, false, nil
	case e.Pinned || read.Drop == "" && len(read.Claims) == 0 && read.Note.IsZero():
		return Saved{}, false, nil
	}
	if f.off&RuleOwnWords == 0 {
		m.words(e, &read)
	}
	if read.Drop != "" {
		for i := range read.Claims {
			read.Claims[i].ifHeld = true
		}
	}
	if len(read.Claims) > 0 {
		if saved, err = m.saveFacts(ctx, f, e, read.Claims); err != nil {
			return saved, true, err
		}
	}
	var left split
	if f.off&RuleEverySentence == 0 {
		left = rest(e, read, f.off)
	}
	if !read.Note.IsZero() {
		note, err := m.saveStory(ctx, f, e, read.Note)
		if err != nil || saved.State == "" || saved.State == SaveDropped {
			return note, true, err
		}
		left = split{} // the whole note is kept
	}
	if len(left.keep)+len(left.status) > 0 {
		got, err := m.keepRest(ctx, f, e, left)
		if err != nil || saved.State == "" || saved.State == SaveDropped {
			return got, true, err
		}
		return saved, true, nil
	}
	if saved.State == "" || saved.State == SaveDropped {
		saved, err := f.logOnly(m, e) // KARMAX's own log still has it
		saved.State, saved.Why = SaveDropped, cmp.Or(read.Drop, "nothing in it is kept")
		return saved, true, err
	}
	return saved, true, nil
}

// saveStory keeps a note that tells more than its facts for a while: in a file
// that ends as a whole, so it shares one only with what ends that day.
func (m *Manager) saveStory(ctx context.Context, f *facts, e MemoryEntry, until time.Time) (Saved, error) {
	if e.ExpiresAt != nil {
		until = earliest(until, *e.ExpiresAt)
	}
	e.EndsApart, e.ExpiresAt = true, &until
	return m.saveJudged(ctx, f, e)
}

func (m *Manager) saveFacts(ctx context.Context, f *facts, e MemoryEntry, claims []Claim) (Saved, error) {
	s := e.Source
	s.MessageID += ":note:" + factHash(e.Content)
	if e.ExpiresAt != nil {
		for i := range claims {
			if claims[i].Until.IsZero() {
				claims[i].Until = *e.ExpiresAt
			}
		}
	}
	f.learning.Lock()
	defer f.learning.Unlock()
	got, err := m.learn(ctx, f, Said{Source: s, Claims: claims})
	switch {
	case err != nil:
		return Saved{}, err
	case len(got.questions) == 0 && got.held > 0:
		return Saved{State: SaveSame}, nil
	case len(got.questions) == 0:
		return Saved{State: SaveDropped}, nil
	case got.wrote == 0:
		return Saved{State: SaveSame, Of: factHandle(got.questions[0])}, nil
	}
	return Saved{State: SaveQueued, ID: factHandle(got.questions[0])}, nil
}

func (f *facts) logOnly(m *Manager, e MemoryEntry) (Saved, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.appendToMarkdown(e); err != nil {
		return Saved{}, fmt.Errorf("write a loop's log: %w", err)
	}
	f.log.Debug("memory: a loop's log line is no memory", zap.Strings("tags", e.Tags))
	return Saved{State: SaveLogged}, nil
}
