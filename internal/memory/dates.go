package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"

	"github.com/MelloB1989/karmax/internal/store"
)

// The date a note is about, which changing its words does not change.

// Date is what a caller says a note is about: a moment, or a calendar day,
// which is held as noon UTC on it. The zero Date says nothing.
type Date struct {
	At  time.Time
	Day bool
}

// ErrNoDates is a date given for a note that has nowhere to keep one.
var ErrNoDates = errors.New("memory: this note keeps no date of its own")

// ParseDate reads a day (YYYY-MM-DD) or a time as ParseWhen does, and refuses
// what no note is about.
func ParseDate(s string) (Date, error) {
	s = strings.TrimSpace(s)
	var d Date
	if day, err := time.Parse(time.DateOnly, s); err == nil {
		d = Date{noon(day), true}
	} else if at, ok := ParseWhen(s, OperatorLocation(), false); ok {
		d = Date{At: at}
	} else {
		return Date{}, fmt.Errorf("%q is not a date (YYYY-MM-DD) or an RFC 3339 time", s)
	}
	if d.At.Year() < 1900 || d.At.After(time.Now().AddDate(10, 0, 0)) {
		return Date{}, fmt.Errorf("%q is not a date a note can be about: it is before 1900 or more than ten years ahead", s)
	}
	return d, nil
}

// noon is noon UTC on the day t is in there.
func noon(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
}

// isDay reports a time that is sent as a calendar day.
func isDay(w gitloom.When) bool {
	b, err := json.Marshal(w)
	return err == nil && len(b) == len(`"2026-01-02"`)
}

// storesOwn is the occurred source of a copy of KARMAX's own whose date was left
// to the store, which knows where it has it from.
const storesOwn = "stored"

type ownTokenKey struct{}

// WithOwnToken marks a call made with the operator's own token and for nobody
// else. Only the API may set it, and only for the one call: a turn started
// under it must not have it.
func WithOwnToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownTokenKey{}, true)
}

// OwnToken reports a call that WithOwnToken marked.
func OwnToken(ctx context.Context) bool {
	own, _ := ctx.Value(ownTokenKey{}).(bool)
	return own
}

// onBehalf is for whom a change to memory is made: for everybody, or for a turn
// that is from own.
type onBehalf struct {
	everybody bool
	own       Source
}

type onBehalfKey struct{}

// WithEveryMemory marks what may change or remove any memory: a request with the
// operator's own token, and KARMAX's own upkeep. Whatever says neither this nor
// whose turn it is may change none (Manager.MayTakeAway). A WithSource after it
// undoes it, so a turn started from here has its own rights and not these.
func WithEveryMemory(ctx context.Context) context.Context {
	return context.WithValue(ctx, onBehalfKey{}, onBehalf{everybody: true})
}

// WithTurnOf says whose turn a request is made in, where the work's own source
// (WithSource) does not: the token of a session names it.
func WithTurnOf(ctx context.Context, own Source) context.Context {
	return context.WithValue(ctx, onBehalfKey{}, onBehalf{own: own})
}

// behalfOf is for whom ctx changes memory: what was said last.
func behalfOf(ctx context.Context) onBehalf {
	by, ok := ctx.Value(onBehalfKey{}).(onBehalf)
	if !ok {
		by.own = SourceFrom(ctx)
	}
	by.everybody = by.everybody || by.own.Operator
	return by
}

type operatorsEditKey struct{}

// WithOperatorsEdit marks a call from a turn that is the operator's: a fact it
// corrects stays with whoever could be told it. Unlike WithOwnToken it does not
// let the call say where a fact came from.
func WithOperatorsEdit(ctx context.Context) context.Context {
	return context.WithValue(ctx, operatorsEditKey{}, true)
}

func operatorsEdit(ctx context.Context) bool {
	is, _ := ctx.Value(operatorsEditKey{}).(bool)
	return is || OwnToken(ctx)
}

// hasEdit reports rows that reword or remove facts, which is no new event.
func hasEdit(rows []row) bool {
	return slices.ContainsFunc(rows, func(r row) bool { return r.entry.Role == roleEdit || !r.adds() })
}

// foldEdit is a document with a fact of it reworded, or a correction added to
// it, and the date it is about. That stays, unless the edit gives one: what is
// said differently did not happen today. m is the edit as a memory.
func foldEdit(existing *gitloom.StoredMemory, m gitloom.NewMemory, r row, loc *time.Location) (gitloom.NewMemory, time.Time) {
	at, src, body := r.entry.OccurredAt, r.entry.Source, strings.TrimSpace(m.Content)
	if hasEnded(existing.ExpiresAt) {
		m.Tags, m.TTL = settleAudience(nil, nil, src), forGood
		return m, firstTime(at, existing.OccurredAt)
	}
	doc, alone := existing.Content, false
	if r.Kind == rowWhole {
		doc, alone = m.Content, true
	} else {
		doc = reworded(doc, r, body, loc)
		if !saidWithin(doc, body, src) {
			doc = addSection(doc, gitloom.NewMemory{Content: body}, firstTime(at, r.entry.CreatedAt), loc).Content
		}
	}
	m.Content = doc
	m.Tags = settleAudience(unionTags(userTags(existing), nil), existing, src)
	m.Cues, m.Related = unionStrings(existing.Cues, nil, 5), unionStrings(existing.Related, nil, 32)
	m.Confidence = existing.Confidence
	keepExpiry(&m, existing)
	switch {
	case at.IsZero():
		return m, existing.OccurredAt
	case alone:
		return m, at
	}
	return m, redated(existing.OccurredAt, doc, body, at, loc)
}

// reworded is a document with a row's fact in the place of those it corrects.
// Its header keeps the day it had, or gets the one that is given.
func reworded(doc string, r row, body string, loc *time.Location) string {
	left, found := removeFacts(doc, r.was)
	if !found || strings.Contains(left, body) {
		return left
	}
	at := r.entry.OccurredAt
	facts := splitFacts(doc)
	i := slices.IndexFunc(facts, factsNamed(r.was))
	header, day := facts[i].header, at
	if at.IsZero() {
		day = headerDay(header, cmp.Or(loc, time.UTC))
	}
	if factHash(facts[i].text()) != factHash(body) || !at.IsZero() {
		header = sectionHeader(body, day, loc)
	}
	doc, _ = replaceFacts(doc, r.was, body, header)
	if facts[i].header == "" && !at.IsZero() && left != "" {
		// The opening fact has no header, and so no place for a date of its own.
		facts = splitFacts(doc)
		facts[i].header = header
		doc = joinFacts(facts)
	}
	return doc
}

// redated is the date of a document in which the fact body is now about at. A
// document is dated by its newest fact, so another one may still date it.
func redated(was time.Time, doc, body string, at time.Time, loc *time.Location) time.Time {
	loc = cmp.Or(loc, time.UTC)
	newest, mine := at, hashesOf(textsOf(body))
	for _, f := range splitFacts(doc) {
		if mine[factHash(f.text())] {
			continue
		}
		day := headerDay(f.header, loc)
		if day.IsZero() || day.Format(time.DateOnly) == was.In(loc).Format(time.DateOnly) {
			return laterOf(was, at) // this one may be what dates it
		}
		newest = laterOf(newest, day)
	}
	return newest
}

// editDoc rewrites one document with a row applied, directly.
func (g *gitloomBackend) editDoc(ctx context.Context, path, kind string, e MemoryEntry, was []string) error {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()

	defer g.lockPath(path)()
	existing, err := g.current(cctx, path)
	if err != nil {
		g.setHealth(false, err)
		return err
	}
	if existing != nil && strings.TrimSpace(existing.Content) == "" {
		return fmt.Errorf("gitloom: %s read back empty; refusing to overwrite what is there", path)
	}
	rows := []row{{MemoryOutboxRow: store.MemoryOutboxRow{Path: path, Kind: kind}, entry: e, was: was}}
	m, occurred := foldRows(existing, path, rows, g.loc)
	if existing != nil && sameText(m.Content, existing.Content) && occurred.Equal(existing.OccurredAt) {
		// It already says so; the metadata is carried over, so nothing changes.
		g.skipped(path)
		return nil
	}
	return g.putAll(cctx, []datedMemory{{m, occurred, true}})
}
