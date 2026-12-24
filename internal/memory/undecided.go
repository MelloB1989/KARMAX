package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Facts learned while the decision model is away.
//
// What a name decides is decided without it. For the rest a fact is kept as it
// was told, beside what it may repeat or replace, and says that it is not
// settled yet. The queue of open decisions is a mark on the facts themselves,
// so it is never longer than memory and survives a restart. One question asked
// now and then finds out that the model is back; until then nobody else asks.

// What is open about a telling.
const (
	openQuestion = 1 << iota // which question it answers
	openPlain                // what it makes of the plain memories
)

const (
	unsettled = "Not settled yet, it may repeat or replace something known: "

	settleEach = time.Minute // between two passes
	settleMost = 100         // decisions of one pass
	settleWait = 30 * time.Minute
	tellAfter  = 4 // failed questions in a row: about ten minutes
	openPlains = 2000
	aheadOf    = 3 // memories that an open fact is shown before
	aheadMost  = 2 // open facts shown before one memory

	// endsPlain is how sure the model must be that a plain memory is no longer
	// so. It says more than one thing often, so more than sameQuestion; and it is
	// only marked, so less than what replaces it (ReconcileConfig.Replace).
	endsPlain = 0.7

	nameOpen = "open" // a plain memory still to be compared: its document, its text and its path
	nameAway = "away" // the operator was told that the model is away
	awayRow  = "facts:away"
)

var (
	errNoDecider = errors.New("no decision model is set")
)

// away is what is known of a decision model that does not answer.
type away struct {
	fails int
	since time.Time
	next  time.Time // when it is asked again
	told  bool
	clear bool // no notice of an earlier absence is left in the store
}

// ask puts one decision to the model. ok is false when it is away. Only a
// probe asks a model that did not answer last time.
func (m *Manager) ask(ctx context.Context, f *facts, fact MemoryEntry, held []Candidate, probe bool) (d Decision, ok bool, err error) {
	m.mu.Lock()
	decide := m.reconcile
	m.mu.Unlock()
	ok, err = m.consult(ctx, f, probe, func(ctx context.Context) (err error) { d, err = decide.Reconcile(ctx, fact, held); return err })
	return d, ok, err
}

// consult is one call of the model, whatever is asked.
func (m *Manager) consult(ctx context.Context, f *facts, probe bool, call func(context.Context) error) (ok bool, err error) {
	f.mu.Lock()
	gone := f.away.fails > 0 && !probe
	f.mu.Unlock()
	if gone {
		return false, nil
	}
	m.mu.Lock()
	decide, cfg := m.reconcile, m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	if err = errNoDecider; decide != nil {
		dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		err = call(dctx)
		cancel()
	}
	if err != nil && ctx.Err() != nil {
		return false, ctx.Err() // stopped, which says nothing of the model
	}
	f.answered(ctx, err)
	return err == nil, nil
}

// answered notes that the model did or did not, and tells the operator once.
func (f *facts) answered(ctx context.Context, err error) {
	now := f.now()
	f.mu.Lock()
	a := &f.away
	if err == nil {
		was := *a
		*a = away{clear: true}
		f.mu.Unlock()
		if was.fails > 0 {
			f.log.Info("memory: the decision model is back; open facts are being settled", zap.Duration("away", now.Sub(was.since)))
		}
		if !was.clear { // a restart forgets that it was away, the store does not
			if err := f.db.SaveFacts(store.FactsChange{Version: uuid.New().String(), At: now.UnixMilli(), DropNames: []string{awayRow}}); err != nil {
				f.log.Warn("memory: could not note that the decision model is back", zap.Error(err))
				f.mu.Lock()
				f.away.clear = false
				f.mu.Unlock()
			}
		}
		return
	}
	if a.fails++; a.fails == 1 {
		a.since = now
	}
	a.clear = false
	a.next = now.Add(min(settleEach<<min(a.fails-1, 10), settleWait))
	fails, since, told := a.fails, a.since, a.told
	f.mu.Unlock()
	if fails == 1 {
		f.log.Warn("memory: the decision model does not answer; new facts are kept unsettled until it does", zap.Error(err))
	}
	if fails < tellAfter || told {
		return
	}
	rows, rerr := f.db.FactNames("")
	if rerr == nil && !slices.ContainsFunc(rows, func(n store.NameRow) bool { return n.Kind == nameAway }) {
		rerr = f.db.SaveFacts(store.FactsChange{Version: uuid.New().String(), At: now.UnixMilli(), Names: []store.NameRow{{ID: awayRow, Kind: nameAway, At: since.UnixMilli()}}})
		if rerr == nil {
			text := "The model that compares new facts with what memory holds has not answered since " + since.In(f.loc()).Format("2006-01-02 15:04") +
				". New facts are kept and shown as not settled, and are settled when it is back. Nothing needs saying again."
			f.log.Error("memory: "+text, zap.Error(err))
			if f.Tell != nil {
				f.Tell(ctx, text)
			}
		}
	}
	if rerr != nil {
		f.log.Warn("memory: could not note that the decision model is away", zap.Error(rerr))
		return // told at the next try
	}
	f.mu.Lock()
	f.away.told = true
	f.mu.Unlock()
}

// Unsettled is how many facts wait for a decision, and since when the model
// has not answered: zero while it does.
func (m *Manager) Unsettled() (n int, since time.Time, err error) {
	f := m.rules()
	if !f.on() {
		return 0, since, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return 0, since, err
	}
	for _, q := range sp.questions {
		for _, t := range q.said {
			n += b2i(t.Open != 0)
		}
	}
	for _, r := range sp.names {
		n += b2i(r.Kind == nameOpen)
	}
	return n, f.away.since, nil
}

// SettleFacts asks for the decisions that are open, the oldest first and a
// bounded number at a time. The factory does so every minute.
func (m *Manager) SettleFacts(ctx context.Context) error {
	f := m.rules()
	if !f.on() {
		return nil
	}
	for range settleMost {
		f.mu.Lock()
		wait := f.away.fails > 0 && f.now().Before(f.away.next)
		f.mu.Unlock()
		if wait {
			return nil
		}
		settle := m.settleOne
		if f.Mode == FactsMark {
			settle = m.settleMarked
		}
		if more, err := settle(ctx, f); err != nil || !more {
			return err
		}
	}
	return nil
}

// settleOne settles the fact that waits longest. more is false when none does
// or the model is away.
func (m *Manager) settleOne(ctx context.Context, f *facts) (more bool, err error) {
	f.learning.Lock()
	defer f.learning.Unlock()
	defer func() {
		if err != nil {
			f.forgetSpace(m.namespace)
		}
	}()
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	f.mu.Unlock()
	if err != nil {
		return false, err
	}
	var next *telling
	for _, id := range sp.ids() {
		for i := range sp.questions[id].said {
			if t := &sp.questions[id].said[i]; t.Open != 0 && (next == nil || t.Heard.Before(next.Heard)) {
				next = t
			}
		}
	}
	if next == nil {
		return m.settlePlain(ctx, f, sp)
	}
	t, now, since := *next, f.now(), m.writes()
	c := store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: now.UnixMilli()}
	touched := map[string]bool{t.Question: true}
	if t.Open&openQuestion != 0 {
		of, _, near, err := m.compare(ctx, f, sp, t, true)
		if err != nil || len(near) > 0 {
			return false, err
		}
		own := t.Question
		f.mu.Lock()
		if of != "" && of != own {
			rows := []store.NameRow{f.questionName(m, own, of)}
			for _, n := range sp.names { // what led to it leads on
				if n.Kind == nameQuestion && n.Means == own {
					n.Means = of
					rows = append(rows, n)
				}
			}
			for _, r := range rows {
				sp.names = append(slices.DeleteFunc(slices.Clone(sp.names), func(n store.NameRow) bool { return n.ID == r.ID }), r)
			}
			c.Names = append(c.Names, rows...)
			t.Question, touched[of] = of, true
		}
		from, to := sp.question(own), sp.question(t.Question)
		moving := from.said
		from.said = nil
		for _, x := range moving {
			x.Question = t.Question
			x.Open &^= openQuestion
			if x.Open == 0 {
				x.Against = nil
			}
			if x.ID == t.ID {
				t = x
			}
			to.said = append(slices.Clone(to.said), x)
			c.Tellings = append(c.Tellings, x.row(m.namespace))
		}
		f.fill(sp, from)
		f.fill(sp, to)
		f.mu.Unlock()
		_, _, err = m.commit(f, sp, now, &c, touched, since, false)
		return true, err
	}
	held, ended, near, err := m.againstPlain(ctx, f, t, true)
	if err != nil || len(near) > 0 {
		return false, err
	}
	f.mu.Lock()
	q := sp.question(t.Question)
	if held && len(q.said) == 1 {
		c.DropTellings = append(c.DropTellings, t.ID)
	} else {
		t.Open, t.Against = 0, nil
		q.said = append(slices.DeleteFunc(slices.Clone(q.said), func(x telling) bool { return x.ID == t.ID }), t)
		c.Tellings = append(c.Tellings, t.row(m.namespace))
		c.Names, sp.names = append(c.Names, ended...), append(sp.names, ended...)
	}
	f.mu.Unlock()
	_, stale, err := m.commit(f, sp, now, &c, touched, since, true, t.Text)
	if stale { // asked again in its turn
		f.forgetSpace(m.namespace)
	}
	return true, err
}

// opened marks a plain memory, just added, as still to be compared.
func (f *facts) opened(m *Manager, e MemoryEntry) error {
	path := PathFor(e, nil)
	n := f.endedRow(m, path, e.Content, f.now(), path)
	n.ID, n.Kind = shortHash(nameOpen, n.ID), nameOpen
	f.learning.Lock()
	defer f.learning.Unlock()
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	waiting := 0
	if err == nil {
		for _, x := range sp.names {
			waiting += b2i(x.Kind == nameOpen)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if waiting >= openPlains {
		f.log.Warn("memory: too many memories wait to be compared; this one stays as it is", zap.Int("waiting", waiting))
		return nil
	}
	return f.db.SaveFacts(store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: n.At, Names: []store.NameRow{n}})
}

// settlePlain compares the plain memory that waits longest.
func (m *Manager) settlePlain(ctx context.Context, f *facts, sp *space) (more bool, err error) {
	i := slices.IndexFunc(sp.names, func(n store.NameRow) bool { return n.Kind == nameOpen })
	if i < 0 {
		return false, nil
	}
	n, from := sp.names[i], m.writes()
	c := store.FactsChange{Namespace: m.namespace, Version: uuid.New().String(), At: f.now().UnixMilli(), DropNames: []string{n.ID}}
	path := n.Boundary
	doc, err := m.load(ctx, path)
	if err != nil {
		return false, err
	}
	if doc != nil && slices.ContainsFunc(splitFacts(doc.Content), func(x docFact) bool { return factHash(x.text()) == factHash(n.Means) }) {
		known, err := m.factSources([]string{path})
		if err != nil {
			return false, err
		}
		src := Source{}
		if of := known[n.Name][factHash(n.Means)]; len(of) > 0 {
			src = of[0]
		}
		e := MemoryEntry{Content: n.Means, Source: src, OccurredAt: time.UnixMilli(n.At)}
		got, err := m.old(ctx, f, e, comparing{probe: true, ends: endsAsAWhole(n.Boundary), settles: !f.outsider(src), but: n, may: f.replaces(src)})
		if err != nil || len(got.near) > 0 {
			return false, err
		}
		c.Names = got.rows
	}
	// When something like it was written meanwhile, it is asked again in its turn.
	_, _, err = m.write(n.Means, from, true, func() (Saved, error) { return Saved{}, f.db.SaveFacts(c) })
	return true, err
}

// comparing says how a statement is set against the plain memories.
type comparing struct {
	probe   bool
	ends    bool                     // it is itself kept for a while only
	settles bool                     // it may end what they say
	message string                   // that it came in
	but     store.NameRow            // itself, when it is one of them
	may     func(from []Source) bool // which of them it may be compared with
	near    []held                   // the closest, when they were looked for already
	marks   []string                 // that say it ended, and go when it is held again
}

// compared is what a statement makes of the plain memories: same already says
// it, was are no longer so. While the model is away there is only near, the
// closest ones, which it is then open against.
type compared struct {
	same *held
	was  []held
	rows []store.NameRow // of was
	near []held
}

// nearby adds to the plain memories near a statement those that name what it
// names.
func (m *Manager) nearby(ctx context.Context, f *facts, e MemoryEntry, near []held, may func(of []Source) bool) []held {
	near = slices.Clone(near)
	if names := namedIn("", e.Content); f.off&RuleLinkBySubject == 0 && len(names) > 0 {
		by := e
		by.Content = strings.Join(names, " ")
		for _, h := range m.near(ctx, by, askedLinked, may) {
			if !slices.ContainsFunc(near, func(x held) bool { return x.path == h.path && factHash(x.fact.text()) == factHash(h.fact.text()) }) {
				near = append(near, h)
			}
		}
	}
	return near
}

// old sets a statement against the plain memories.
func (m *Manager) old(ctx context.Context, f *facts, e MemoryEntry, how comparing) (c compared, err error) {
	m.mu.Lock()
	cfg := m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	near := how.near
	if near == nil {
		near = m.near(ctx, e, cfg.Candidates, how.may)
	}
	near = m.nearby(ctx, f, e, near, how.may)
	near = slices.DeleteFunc(near, func(h held) bool {
		return docKey(m.namespace, h.path) == how.but.Name && factHash(h.fact.text()) == factHash(how.but.Means)
	})
	at := EventTime(e)
	if at.IsZero() || at.After(f.now()) {
		at = f.now()
	}
	if f.off&RuleNearRepeat == 0 { // a repeat word for word is known without a model
		for i := range near {
			if nearSame(e.Content, near[i].fact.text()) && (!endsAsAWhole(near[i].path) || how.ends) {
				c.same = &near[i]
				return c, nil
			}
		}
	}
	for len(near) > 0 && len(c.was) < 3 {
		shown := make([]Candidate, len(near))
		for i, h := range near {
			shown[i] = Candidate{ID: strconv.Itoa(i + 1), Text: h.fact.text(), OccurredAt: h.at}
		}
		d, ok, err := m.ask(ctx, f, e, shown, how.probe)
		if err != nil || !ok {
			return compared{near: near}, err
		}
		i := slices.IndexFunc(shown, func(c Candidate) bool { return c.ID == d.Of })
		switch {
		case i < 0:
			return c, nil
		case d.Verdict == VerdictSame && f.off&RuleDistinctValues == 0 && addsNumber(e.Content, near[i].fact.text()):
			return c, nil // another number, date or amount is never the same
		case d.Verdict == VerdictSame && d.P >= cfg.Same && endsAsAWhole(near[i].path) && !how.ends:
			return c, nil // that one is forgotten some day, this is to stay
		case d.Verdict == VerdictSame && d.P >= cfg.Same:
			c.same = &near[i]
			return c, nil
		case (d.Verdict == VerdictUpdates || d.Verdict == VerdictContradicts) && d.P >= endsPlain && how.settles && f.off&RuleEnd == 0:
			c.was = append(c.was, near[i])
			c.rows = append(c.rows, f.endedRow(m, near[i].path, near[i].fact.text(), at, how.message))
			near = slices.Delete(near, i, i+1)
		default:
			return c, nil
		}
	}
	return c, nil
}

// besides is what a plain memory makes of those it is set against: one that
// says it already is enough, and those that are no longer so are marked, never
// changed. It is then added beside them, unless it is over itself.
func (m *Manager) besides(ctx context.Context, f *facts, e MemoryEntry) (v verdict, err error) {
	how := comparing{ends: e.ExpiresAt != nil, settles: !f.outsider(e.Source), may: f.replaces(e.Source)}
	m.mu.Lock()
	cfg := m.reconcileCfg.withDefaults()
	m.mu.Unlock()
	if f.Mode == FactsMark { // a note is a few sentences, and each is compared
		cfg.Candidates *= 2
	}
	how.near = append([]held{}, m.near(ctx, e, cfg.Candidates, how.may)...)
	if endsExactly() {
		marks, newer, err := f.endedAs(m, e, how.may)
		if err != nil {
			return v, err
		}
		if newer {
			return says("", "", e), nil // it was so then, and is known to be over
		}
		how.marks = marks
		if f.Mode == FactsMark {
			e.frees = marks
		}
		same := inTheWords(how.near, e)
		if len(same) == 0 && f.off&RuleNearRepeat == 0 {
			for _, h := range how.near {
				alike := nearSame
				if f.Mode == FactsMark { // which loses no word without a mark
					alike = wordForWord
				}
				if alike(e.Content, h.fact.text()) {
					same = append(same, h)
				}
			}
		}
		if v := m.again(ctx, same, e); v.do != nil {
			return f.holding(m, v, marks), nil
		}
	}
	if f.Mode == FactsMark {
		if e.over() { // what is over ends its own words only
			return says("", "", e), nil
		}
		return m.marked(ctx, f, e, how.near)
	}
	c, err := m.old(ctx, f, e, how)
	if err != nil {
		return v, err
	}
	if e.over() {
		if c.same != nil {
			c.was = append(c.was, *c.same)
		}
		if !how.settles {
			c.was = nil
		}
		return m.ended(f, c.was, e), nil
	}
	if c.same != nil && len(c.was) == 0 && endsExactly() {
		if v := m.again(ctx, []held{*c.same}, e); v.do != nil { // it may end otherwise now
			return f.holding(m, v, how.marks), nil
		}
	}
	if c.same != nil && len(c.was) == 0 {
		return verdict{do: func() (Saved, error) {
			m.nowSays(c.same.path, c.same.fact.text())
			return Saved{State: SaveSame, Of: c.same.path, Was: c.same.fact.text()}, nil
		}}, nil
	}
	v.do = func() (Saved, error) {
		saved, err := m.add(e)
		if err == nil && len(c.near) == 0 && len(c.was) > 0 {
			saved.State, saved.Of, saved.Was = SaveReplaced, c.was[0].path, c.was[0].fact.text()
		}
		return saved, err
	}
	v.after = func() (err error) {
		if len(c.near) > 0 {
			err = f.opened(m, e)
		} else if len(c.was) > 0 {
			err = f.note(m, c.rows)
		}
		if err != nil { // it is kept: only what it does to others is lost
			m.log.Warn("memory: could not note what a fact makes of those held", zap.Error(err))
		}
		return nil
	}
	return f.holding(m, v, how.marks), nil
}

// ended is the verdict that ends what is held, by a fact that is over: it is
// marked, and shown as what was.
func (m *Manager) ended(f *facts, was []held, e MemoryEntry) verdict {
	saved := Saved{State: SaveOver}
	var rows []store.NameRow
	for _, h := range was {
		rows = append(rows, f.endedRow(m, h.path, h.fact.text(), *e.ExpiresAt, toldAt+strconv.FormatInt(EventTime(e).UnixMilli(), 10)))
	}
	if len(was) > 0 {
		saved.Of, saved.Was = was[0].path, was[0].fact.text()
	}
	v := verdict{do: func() (Saved, error) { return saved, nil }}
	if len(rows) > 0 {
		v.after = func() error { return f.note(m, rows) } // nothing else says it, so a failure is told
	}
	return v
}

// endedAs are the marks that a fact in the words of e is no longer so, on the
// memories it may take the place of. newer says that one was made of news later
// than e.
func (f *facts) endedAs(m *Manager, e MemoryEntry, may func(of []Source) bool) (marks []string, newer bool, err error) {
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	var names []store.NameRow
	if err == nil {
		names = slices.Clone(sp.names)
	}
	f.mu.Unlock()
	if err != nil {
		return nil, false, err
	}
	at, hash := EventTime(e), factHash(strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, "")))
	for _, n := range names {
		if n.Kind != nameEnded || factHash(n.Means) != hash {
			continue
		}
		known, err := m.sourcesOf([]string{n.Name})
		if err != nil {
			return nil, false, err
		}
		if !may(known[n.Name][hash]) {
			continue
		}
		told := n.At
		if s, ok := strings.CutPrefix(n.Boundary, toldAt); ok { // At is the end it was given
			told, _ = strconv.ParseInt(s, 10, 64)
		}
		newer = newer || at.Before(time.UnixMilli(told))
		marks = append(marks, n.ID)
	}
	return marks, newer, nil
}

// toldAt goes before the time that a mark's news was told, where a mark has the
// message it came in.
const toldAt = "told:"

// holding has a verdict also take off the marks that say the fact ended.
func (f *facts) holding(m *Manager, v verdict, marks []string) verdict {
	if len(marks) == 0 || f.Mode == FactsMark { // there it is part of what is written: see frees
		return v
	}
	after := v.after
	v.after = func() error {
		if err := f.unmark(m, marks); err != nil {
			return err
		}
		if after != nil {
			return after()
		}
		return nil
	}
	return v
}

func (f *facts) unmark(m *Manager, marks []string) error {
	return f.noted(m, store.FactsChange{DropNames: marks})
}

// note stores what was found out about plain memories.
func (f *facts) note(m *Manager, rows []store.NameRow) error {
	return f.noted(m, store.FactsChange{Names: rows})
}

func (f *facts) noted(m *Manager, c store.FactsChange) error {
	f.learning.Lock()
	defer f.learning.Unlock()
	f.mu.Lock()
	_, err := f.space(m.namespace) // up to date, so that the next look sees them
	f.mu.Unlock()
	if err != nil {
		return err
	}
	c.Namespace, c.Version, c.At = m.namespace, uuid.New().String(), f.now().UnixMilli()
	return f.db.SaveFacts(c)
}

// againstPlain sets a new statement against the plain memories, which know no
// questions: held says that one of them already says it to the same people, and
// ended are those that are no longer so. near is as of old.
func (m *Manager) againstPlain(ctx context.Context, f *facts, t telling, probe bool) (isHeld bool, ended []store.NameRow, near []held, err error) {
	if t.Outsider || t.Kind == KindPlan {
		return false, nil, nil, nil
	}
	how := comparing{probe: probe, ends: !t.Until.IsZero() || !t.Fades.IsZero(), message: t.Message, may: func(of []Source) bool { return len(of) == 0 || f.replaces(t.Source)(of) }}
	how.settles = t.states() && t.Heard.Sub(t.At) < 7*24*time.Hour
	c, err := m.old(ctx, f, MemoryEntry{Content: t.whole(), Tags: []string{t.About, t.What}, Cues: t.Asked, Source: t.Source, OccurredAt: t.At}, how)
	if err != nil {
		return false, nil, nil, fmt.Errorf("memory: is it held already: %w", err)
	}
	if c.same == nil || len(c.was) > 0 {
		return false, c.rows, c.near, nil
	}
	known, err := m.factSources([]string{c.same.path})
	of := known[docKey(m.namespace, c.same.path)][factHash(c.same.fact.text())]
	return len(of) > 0 || t.Source.audience() == AudienceOperator, nil, nil, err
}

// replaces says which plain memories a statement may take the place of, by
// where they came from. With the rules on that is also, for the operator's own
// word, one that says nothing of it: only they read those.
func (f *facts) replaces(by Source) func(of []Source) bool {
	return func(of []Source) bool {
		return sameReach(of, by) || f.on() && by.Operator && !slices.ContainsFunc(of, func(s Source) bool { return s.audience() != AudienceOperator })
	}
}

// closest are the few of what a fact was not compared with that it most likely
// is about.
func closest(text string, held []Candidate) []string {
	held = slices.Clone(held)
	slices.SortStableFunc(held, func(a, b Candidate) int { return cmp.Compare(matchScore(text, b.Text), matchScore(text, a.Text)) })
	var out []string
	for _, h := range held[:min(len(held), aheadOf)] {
		out = append(out, h.ID)
	}
	return out
}

// enders are, by plain document, the questions whose news ended it. f.mu is
// held.
func (sp *space) enders() map[string][]*question {
	by := map[string]*question{}
	for _, id := range sp.ids() {
		for _, t := range sp.questions[id].said {
			by[t.Message] = sp.questions[id]
		}
	}
	out := map[string][]*question{}
	for _, n := range sp.names {
		if q := by[n.Boundary]; n.Kind == nameEnded && q != nil && !slices.Contains(out[n.Name], q) {
			out[n.Name] = append(out[n.Name], q)
		}
	}
	return out
}

// ahead are the open facts that go before each memory they may replace, the
// newest first. f.mu is held.
func (sp *space) ahead(r readers) map[string][]*question {
	var open []*question
	for _, id := range sp.ids() {
		if q := sp.questions[id]; q.open(r) {
			open = append(open, q)
		}
	}
	last := func(q *question) (at time.Time) {
		for _, t := range q.said {
			at = laterOf(at, t.At)
		}
		return at
	}
	slices.SortStableFunc(open, func(a, b *question) int { return last(b).Compare(last(a)) })
	out := map[string][]*question{}
	for _, q := range open {
		for _, t := range q.said {
			for _, id := range t.Against {
				if o := sp.questions[id]; o != nil && last(o).After(last(q)) || len(out[id]) == aheadMost || slices.Contains(out[id], q) {
					continue
				}
				out[id] = append(out[id], q)
			}
		}
	}
	return out
}

// open reports that something these readers were told waits for a decision.
func (q *question) open(r readers) bool {
	return slices.ContainsFunc(q.said, func(t telling) bool { return t.Open != 0 && r.may(t) })
}

// settling runs SettleFacts for every namespace until ctx ends.
func (f *ManagerFactory) settling(ctx context.Context) {
	tick := time.NewTicker(settleEach)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		for _, m := range f.Managers() {
			if err := m.SettleFacts(ctx); err != nil && ctx.Err() == nil {
				f.log.Warn("memory: could not settle open facts", zap.String("namespace", m.namespace), zap.Error(err))
			}
		}
	}
}

func (f *facts) forgetSpace(ns string) {
	f.mu.Lock()
	delete(f.spaces, ns)
	f.mu.Unlock()
}
