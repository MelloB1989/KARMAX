package chatmemory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	wk "github.com/MelloB1989/karmax/internal/work"
)

// Capture keeps what the operator's own Claude Code sessions learn. Every
// tick it reads the sessions that ended or sat idle, the newest first, and
// asks the model for the facts in them that last. What was read is known by
// its content, so a copy or a fork of a session is read for what only it has.
// How often the model is asked is bounded for a pass and for a day; Lookback
// is the whole backlog, not a promise to read all of it.
// Each is kept, kept until a date (as a note), or dropped, by the shared
// decision call. Only prose is read: never tool calls, tool output or command
// output, and never a turn the secret filter would touch. A fact is a
// restatement, never a prompt copied.
//
// KARMAX_MEMORY_CAPTURE=1 turns it on; it is off by default.

// CaptureFromEnv is KARMAX_MEMORY_CAPTURE.
func CaptureFromEnv() bool { return memory.CaptureFromEnv() }

// CaptureChannel is the Source.Channel of a captured fact.
const CaptureChannel = "claude-code"

// CaptureMemory is the part of the memory manager capture writes through.
// Save runs F's reconcile seam, so a fact memory or its outbox already holds
// comes back SaveSame and is not written again.
type CaptureMemory interface {
	Save(ctx context.Context, e memory.MemoryEntry) (memory.Saved, error)
	AddNote(ctx context.Context, e memory.MemoryEntry) (wk.Note, error)
}

// HowtoMemory is the part of the memory manager that keeps procedures. A
// CaptureMemory that is one is given at most one how-to a pause.
type HowtoMemory interface {
	SaveHowto(ctx context.Context, h memory.Howto, e memory.MemoryEntry) (memory.Saved, error)
}

// CaptureConfig tunes a Capturer. Zero fields take defaults.
type CaptureConfig struct {
	// MaxFacts bounds the facts one session's pause may keep (3).
	MaxFacts int
	// MaxRead bounds the characters of a session read at once (100,000);
	// the rest waits for the next pass.
	MaxRead int
	// MaxCalls bounds how often one pass asks the model (5). A session that
	// needs more is read a part a pass.
	MaxCalls int
	// Lookback is how far back a session not read before is read (72h):
	// what an old session said long ago is history, not news.
	Lookback time.Duration
	// Boundary maps a working directory to its boundary; "" or an error is
	// unknown. Nil: every fact unknown.
	Boundary func(ctx context.Context, dir string) (string, error)
	// Limit bounds a day. State is where the day and what is still to be
	// written are kept; nil keeps them for as long as the Capturer lives.
	Limit DayLimit
	State KV
	// Alarm is told once on a day that reaches its limit. An error makes it be
	// told again.
	Alarm func(CaptureDay) error
	Now   func() time.Time
}

// ErrNoModel: without a model nothing is captured and no cursor moves.
var ErrNoModel = errors.New("chatmemory: capture has no model")

// Capturer is one capture pass's state.
type Capturer struct {
	cfg   CaptureConfig
	src   *SessionSource
	model CaptureModel
	mem   CaptureMemory
	cur   Cursors
	log   *zap.Logger
	kv    KV

	heard  map[string]bool // the turns that were read, by key
	asked  int             // times the model was asked in this pass
	failed map[string]bool // the sessions the last pass failed on
}

type candidate struct {
	p  Proposal
	st Stretch
}

// judged is what is still to be written of one reading of a session, and
// where the reading ended. It is stored before the first write, so that
// neither a failure nor a restart asks the model again or loses a fact.
type judged struct {
	Session string       `json:"session"`
	Facts   []judgedFact `json:"facts"`
	At      time.Time    `json:"at"`
	Turn    string       `json:"turn"`
	Heard   []string     `json:"heard"` // the keys of the turns
}

type judgedFact struct {
	Proposal Proposal `json:"proposal"`
	Verdict  Verdict  `json:"verdict"`
	Stretch  string   `json:"stretch"`
	Boundary string   `json:"boundary,omitempty"`
	Message  string   `json:"message"` // the last turn of its stretch
}

// NewCapturer wires a capture pass. mem may be nil for a dry run: nothing is
// written and Same is never counted.
func NewCapturer(cfg CaptureConfig, src *SessionSource, model CaptureModel, mem CaptureMemory, cur Cursors, log *zap.Logger) *Capturer {
	if cfg.MaxFacts <= 0 {
		cfg.MaxFacts = 3
	}
	if cfg.MaxRead <= 0 {
		cfg.MaxRead = 100_000
	}
	if cfg.MaxCalls <= 0 {
		cfg.MaxCalls = 5
	}
	if cfg.Lookback <= 0 {
		cfg.Lookback = captureRecent
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if log == nil {
		log = zap.NewNop()
	}
	cfg.Limit = cfg.Limit.withDefaults()
	if cfg.State == nil {
		cfg.State = &memKV{}
	}
	c := &Capturer{cfg: cfg, src: src, model: model, mem: mem, cur: cur, log: log, kv: cfg.State,
		heard: map[string]bool{}, failed: map[string]bool{}}
	if src != nil && cur != nil {
		src.passed = c.passed
		src.heard = func(t Turn) bool { return c.heard[t.key] }
	}
	if src != nil && mem != nil && cur != nil { // else a dry run, which stores nothing
		src.kept = c.placeOf
	}
	return c
}

// after is the cursor of a session, that of the oldest turn capture looks at
// when it has none. It is never ahead of now, or all until then would be lost.
func (c *Capturer) after(session string) (Cursor, error) {
	if c.cur == nil {
		return Cursor{}, nil
	}
	now := c.cfg.Now()
	got, known, err := c.cur.Get(session)
	switch {
	case err != nil:
		return got, err
	case !known:
		return Cursor{At: now.Add(-c.cfg.Lookback)}, nil
	case got.At.After(now):
		return Cursor{At: now}, nil
	}
	return got, nil
}

// passed reports a turn that was read, or that is behind the cursor and older
// than capture looks. A younger one behind the cursor was not read: it is from
// a fork that was at work when the cursor passed, or a clock was set back.
func (c *Capturer) passed(t Turn, after Cursor) bool {
	return c.heard[t.key] || after.Passed(Message{ID: t.ID, At: t.At}) && t.At.Before(c.cfg.Now().Add(-c.cfg.Lookback))
}

// recall loads which turns were read. What waits to be written was.
func (c *Capturer) recall(left []judged) error {
	if c.mem == nil {
		return nil // a dry run knows its own
	}
	rows, err := c.kv.KVList(heardGroup)
	if err != nil {
		return err
	}
	clear(c.heard)
	for _, r := range rows {
		for v := r.Value; len(v) >= keySize; v = v[keySize:] {
			c.heard[v[:keySize]] = true
		}
	}
	for _, l := range left {
		c.hears(l)
	}
	return nil
}

func (c *Capturer) hears(l judged) {
	for _, k := range l.Heard {
		c.heard[k] = true
	}
}

// read stores that the turns of a reading were.
func (c *Capturer) read(l judged) error {
	c.hears(l)
	if c.mem == nil || len(l.Heard) == 0 {
		return nil
	}
	return c.kv.KVSet(heardGroup, placeKey(l.Session+"/"+strings.Join(l.Heard, "")), strings.Join(l.Heard, ""), placeKept)
}

const (
	// heardGroup has a row for each reading of a session.
	heardGroup = "memory-capture-heard"
	placeGroup = "memory-capture-files"
	// placeKept outlasts captureRecent, after which a file is not listed.
	placeKept = 30 * 24 * time.Hour
)

func placeKey(path string) string {
	h := sha256.Sum256([]byte(path))
	return hex.EncodeToString(h[:16])
}

// placeOf is how far a transcript was done with before a restart. In any doubt
// it is read from its start: its cursor keeps what was read from being read
// to the model again.
func (c *Capturer) placeOf(path string) (p place, ok bool) {
	raw, ok, err := c.kv.KVGet(placeGroup, placeKey(path))
	if err != nil || !ok || json.Unmarshal([]byte(raw), &p) != nil || p.Path != path {
		return place{}, false
	}
	after, err := c.after(p.Chat)
	return p, err == nil && !after.before(p.After)
}

// done stores how far a session's transcripts are done with, now that all up
// to after is in memory and the cursor has passed it. Not storing it costs a
// second reading and no more.
func (c *Capturer) done(session string, after Cursor) {
	if c.src.kept == nil {
		return
	}
	for _, p := range c.src.places(session, after) {
		raw, err := json.Marshal(p)
		if err == nil {
			err = c.kv.KVSet(placeGroup, placeKey(p.Path), string(raw), placeKept)
		}
		if err != nil {
			c.log.Warn("capture: how far a transcript was read is not stored", zap.String("session", session), zap.Error(err))
			return
		}
		c.src.stored(p)
	}
}

// CaptureCounts are a pass's outcomes. Keep, Until and Drop are the door's
// verdicts; Same is a kept fact memory already held; Refused is a fact the
// code would not let through (a secret, a prompt copied).
type CaptureCounts struct {
	Keep, Until, Drop, Same, Refused int
}

// Captured is one fact and what became of it.
type Captured struct {
	Session  string  `json:"session"`
	Stretch  string  `json:"stretch"`
	Boundary string  `json:"boundary,omitempty"`
	Fact     string  `json:"fact"`
	Outcome  Outcome `json:"outcome"` // keep, until, drop, or "refused"
	Reason   string  `json:"reason,omitempty"`
	Ends     string  `json:"ends,omitempty"`
	// State is what the write did: memory.SaveState, "note", or "" (none).
	State string `json:"state,omitempty"`
	back  bool   // counted and then not written
}

// Refused is the outcome of a fact the code stopped.
const Refused Outcome = "refused"

// CaptureResult is one pass.
type CaptureResult struct {
	Sessions int
	Counts   CaptureCounts
	Facts    []Captured
}

// Run writes what an earlier pass could not, then reads every paused session
// once. A session that fails keeps its cursor and is retried next pass; the
// others go on. The error joins the failures. When the day's limit is reached
// it stops, and reads nothing more that day.
func (c *Capturer) Run(ctx context.Context) (CaptureResult, error) {
	var res CaptureResult
	if c.model == nil {
		return res, ErrNoModel
	}
	defer c.alarm()
	c.asked = 0
	if err := c.mayRead(0, 0); errors.Is(err, errDayFull) {
		return res, nil
	} else if err != nil {
		return res, err
	}
	var errs []error
	failed := func(session string, err error) (stop bool) {
		if errors.Is(err, errDayFull) {
			return true
		}
		c.log.Warn("capture: session not read; retried next pass", zap.String("session", session), zap.Error(err))
		errs = append(errs, fmt.Errorf("%s: %w", session, err))
		return ctx.Err() != nil
	}
	left, err := c.stored()
	if err != nil {
		return res, err
	}
	if err := c.recall(left); err != nil {
		return res, err
	}
	waits := map[string]bool{}
	for _, l := range left {
		if err := c.writeAll(ctx, l, &res); err != nil {
			waits[l.Session] = true
			if failed(l.Session, err) {
				return res, errors.Join(errs...)
			}
		}
	}
	chats, err := c.src.Chats(ctx)
	if err != nil {
		return res, errors.Join(append(errs, err)...)
	}
	// What failed the last time comes last, or a few that always fail would use
	// up every pass.
	slices.SortStableFunc(chats, func(a, b Chat) int { return cmp.Compare(btoi(c.failed[a.ID]), btoi(c.failed[b.ID])) })
	n := 0
	for ; len(chats) > 0; chats = chats[1:] {
		ch := chats[0]
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			return res, errors.Join(errs...)
		}
		if waits[ch.ID] {
			continue
		}
		err := c.session(ctx, ch, &res)
		if errors.Is(err, errPassFull) || errors.Is(err, errDayFull) {
			for _, ch := range chats {
				if ts, _, err := c.unread(ch); err == nil && len(ts) > 0 && !waits[ch.ID] {
					n++
				}
			}
			break
		}
		delete(c.failed, ch.ID)
		if err != nil {
			c.failed[ch.ID] = true
			if failed(ch.ID, err) {
				return res, errors.Join(errs...)
			}
		}
	}
	return res, errors.Join(append(errs, c.leaves(n))...)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// stored are the readings still to be written, oldest first.
func (c *Capturer) stored() ([]judged, error) {
	rows, err := c.kv.KVList(leftGroup)
	if err != nil {
		return nil, err
	}
	out := make([]judged, 0, len(rows))
	for _, r := range rows {
		var l judged
		if err := json.Unmarshal([]byte(r.Value), &l); err != nil {
			return nil, fmt.Errorf("capture: what is left of %s: %w", r.Key, err)
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b judged) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Session, b.Session)) })
	return out, nil
}

func (c *Capturer) keep(l judged) error {
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return c.kv.KVSet(leftGroup, l.Session, string(raw), 0)
}

// unread are the turns of a session to read now, and its cursor.
func (c *Capturer) unread(ch Chat) ([]Turn, Cursor, error) {
	after, err := c.after(ch.ID)
	if err != nil {
		return nil, after, err
	}
	all := c.src.Turns(ch, after)
	c.tellForks(ch.ID)
	// In a session still open, what the assistant reports between two messages
	// of the person is mostly overtaken by its next report: it is read with
	// the person's next message, or when the session ends.
	if c.src.live[ch.ID] && !slices.ContainsFunc(all, func(t Turn) bool { return t.Role == "user" }) {
		all = nil
	}
	return all, after, nil
}

// session reads one session's new turns, judges what they hold and writes
// it, then moves the cursor. Nothing moves until every write is done.
func (c *Capturer) session(ctx context.Context, ch Chat, res *CaptureResult) error {
	all, after, err := c.unread(ch)
	if err != nil {
		return err
	}
	if len(all) == 0 {
		c.done(ch.ID, after)
		return nil
	}
	all = firstPart(all, c.cfg.MaxRead)
	stretches := c.stretches(ctx, ch.ID, all)
	// One call for each stretch and one to judge.
	if most := max(1, min(c.cfg.MaxCalls, c.cfg.Limit.Calls)-1); c.mem != nil && len(stretches) > most {
		next := stretches[most].Turns[0].key
		all = all[:slices.IndexFunc(all, func(t Turn) bool { return t.key == next })]
		stretches = stretches[:most]
	}
	last := all[len(all)-1]
	size := 0
	for _, st := range stretches {
		for _, t := range st.Turns {
			size += min(len(t.Text), maxTurn)
		}
	}
	// Before the model is asked: one that always fails is paid for as well.
	if err := c.mayRead(size, len(stretches)); err != nil {
		return err
	}
	res.Sessions++

	var cands []candidate
	var out []Captured // what is not kept
	for _, st := range stretches {
		ps, err := c.model.Propose(ctx, st)
		if err != nil {
			return err
		}
		for _, p := range ps {
			if !memory.HowtosFromEnv() {
				p.Howto = nil // not asked for; the fact beside it counts
			}
			if p.Howto != nil {
				p.Fact = "how-to: " + strings.TrimSpace(p.Howto.Name)
			}
			p.Fact = strings.TrimSpace(p.Fact)
			if p.Fact == "" {
				continue
			}
			if why := refuse(p, st); why != "" {
				out = append(out, Captured{Session: ch.ID, Stretch: st.Key(), Boundary: st.Boundary,
					Fact: safety.Mask(p.Fact), Outcome: Refused, Reason: why})
				continue
			}
			cands = append(cands, candidate{p, st})
		}
	}
	l := judged{Session: ch.ID, At: last.At, Turn: last.ID, Heard: make([]string, len(all))}
	for i, t := range all {
		l.Heard[i] = t.key
	}
	if len(cands) == 0 {
		return c.settled(ctx, l, out, res)
	}
	ps := make([]Proposal, len(cands))
	for i, cd := range cands {
		ps[i] = cd.p
	}
	if err := c.judging(); err != nil {
		return err
	}
	vs, err := c.model.Judge(ctx, ps)
	if err != nil {
		return err
	}
	if len(vs) != len(ps) {
		return fmt.Errorf("decision: %d verdicts for %d facts", len(vs), len(ps))
	}
	facts, howtos := 0, 0
	for i, cd := range cands {
		v := vs[i]
		switch v.Outcome {
		case Keep, Until, Drop:
		default:
			return fmt.Errorf("decision: outcome %q", v.Outcome)
		}
		end := cd.p.end()
		if v.Outcome == Keep && !end.IsZero() && !end.After(c.cfg.Now()) {
			v.Outcome = Until // it says itself that it is over: see write
		}
		if v.Outcome == Until && end.IsZero() {
			v = Verdict{Outcome: Drop, Reason: "true for a while, with no day it ends"}
		}
		if n, most := &facts, c.cfg.MaxFacts; v.Outcome != Drop {
			if cd.p.Howto != nil {
				n, most = &howtos, 1
			}
			if *n == most {
				v = Verdict{Outcome: Drop, Reason: "over the limit for one pause"}
			} else {
				*n++
			}
		}
		if v.Outcome == Drop {
			out = append(out, Captured{Session: ch.ID, Stretch: cd.st.Key(), Boundary: cd.st.Boundary, Fact: cd.p.Fact, Outcome: Drop, Reason: v.Reason})
			continue
		}
		f := judgedFact{Proposal: cd.p, Verdict: v, Stretch: cd.st.Key(), Boundary: cd.st.Boundary, Message: cd.st.Turns[len(cd.st.Turns)-1].ID}
		if cd.p.Unclear {
			f.Boundary = ""
		}
		l.Facts = append(l.Facts, f)
	}
	return c.settled(ctx, l, out, res)
}

// settled is settle, after which the session is done with that far.
func (c *Capturer) settled(ctx context.Context, l judged, out []Captured, res *CaptureResult) error {
	if err := c.settle(ctx, l, out, res); err != nil {
		return err
	}
	after, err := c.after(l.Session)
	if err != nil {
		return err
	}
	c.done(l.Session, after)
	return nil
}

// settle ends one reading of a session: what is not kept is counted, and the
// rest is stored and then written.
func (c *Capturer) settle(ctx context.Context, l judged, out []Captured, res *CaptureResult) error {
	if len(l.Facts) > 0 {
		if err := c.keep(l); err != nil {
			return err
		}
		c.hears(l) // it is written however long that takes
	}
	res.add(out)
	if err := c.wrote(out...); err != nil {
		return err
	}
	return c.writeAll(ctx, l, res)
}

// writeAll writes what is left of one reading, then moves the cursor. On a
// failure the rest stays stored for the next pass.
func (c *Capturer) writeAll(ctx context.Context, l judged, res *CaptureResult) error {
	stored := len(l.Facts) > 0
	for len(l.Facts) > 0 {
		if c.mem != nil {
			if err := c.mayWrite(l.Facts[0].Proposal.Fact); err != nil {
				return err
			}
		}
		f, err := c.write(ctx, l.Session, l.Facts[0], l.At)
		if err != nil {
			return errors.Join(err, c.wrote(Captured{Fact: l.Facts[0].Proposal.Fact, back: true}))
		}
		res.add([]Captured{f})
		l.Facts = l.Facts[1:]
		if err := errors.Join(c.keep(l), c.wrote(f)); err != nil {
			return err
		}
	}
	if err := c.read(l); err != nil {
		return err
	}
	if err := c.move(l.Session, Turn{ID: l.Turn, At: l.At}); err != nil {
		return err
	}
	if stored || c.mem != nil {
		return c.kv.KVDelete(leftGroup, l.Session)
	}
	return nil
}

// move brings the cursor to the last turn read: never back, as a fork is read
// after what it was forked from, and never past now.
func (c *Capturer) move(session string, last Turn) error {
	if c.cur == nil {
		return nil
	}
	to := Cursor{At: last.At, ID: last.ID}
	if now := c.cfg.Now(); to.At.After(now) {
		to.At = now
	}
	if got, known, err := c.cur.Get(session); err != nil {
		return err
	} else if known && to.before(got) && !got.At.After(c.cfg.Now()) {
		return nil
	}
	return c.cur.Set(session, to)
}

// firstPart is the turns from the start that fit in limit characters, at
// least one.
func firstPart(ts []Turn, limit int) []Turn {
	n := 0
	for i, t := range ts {
		if n += min(len(t.Text), maxTurn); n > limit && i > 0 {
			return ts[:i]
		}
	}
	return ts
}

func (r *CaptureResult) add(fs []Captured) {
	r.Facts = append(r.Facts, fs...)
	for _, f := range fs {
		switch f.Outcome {
		case Refused:
			r.Counts.Refused++
		case Drop:
			r.Counts.Drop++
		case Until:
			r.Counts.Until++
		case Keep:
			r.Counts.Keep++
		}
		if f.State == string(memory.SaveSame) {
			r.Counts.Same++
		}
	}
}

// refuse says why the code will not keep a fact, or "".
func refuse(p Proposal, st Stretch) string {
	fact := p.Fact
	if p.Howto != nil {
		if err := p.Howto.Check(); err != nil {
			return err.Error()
		}
		fact = p.Howto.Text() + "\n" + strings.Join(p.Howto.Examples, "\n")
	}
	if safety.Mask(fact) != fact || looksSecret(fact) {
		return "holds a secret"
	}
	if len([]rune(fact)) > maxFact {
		return "too long to be one fact"
	}
	if p.Basis != BasisSaid && p.Basis != BasisChecked {
		return "neither said by the person nor checked"
	}
	if p.Basis == BasisSaid && !slices.ContainsFunc(st.Turns, func(t Turn) bool { return t.Role == "user" }) {
		return "said to be the person's word, who said nothing here"
	}
	norm := normal(fact)
	for _, t := range st.Turns {
		if t.Role == "user" && normal(t.Text) == norm {
			return "a prompt copied word for word"
		}
	}
	return ""
}

func normal(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.Trim(s, " .!?"))), " ")
}

// stretches splits turns where the boundary of their directory changes.
// Turns the secret filter would touch are left out: never shown, never kept.
func (c *Capturer) stretches(ctx context.Context, session string, turns []Turn) []Stretch {
	bounds := map[string]string{}
	boundary := func(dir string) string {
		if b, ok := bounds[dir]; ok {
			return b
		}
		var b string
		if c.cfg.Boundary != nil && dir != "" {
			if got, err := c.cfg.Boundary(ctx, dir); err == nil {
				b = got
			}
		}
		bounds[dir] = b
		return b
	}
	var out []Stretch
	for _, t := range turns {
		if safety.Mask(t.Text) != t.Text || looksSecret(t.Text) {
			continue
		}
		b := boundary(t.Cwd)
		if n := len(out); n > 0 && out[n-1].Boundary == b {
			out[n-1].Turns = append(out[n-1].Turns, t)
			continue
		}
		out = append(out, Stretch{Session: session, Boundary: b, Dir: t.Cwd, Turns: []Turn{t}})
	}
	return out
}

// write keeps one judged fact. Doing it twice, after a crash, keeps it once:
// a document does not hold the same words twice, nor the record the same note.
func (c *Capturer) write(ctx context.Context, session string, f judgedFact, at time.Time) (Captured, error) {
	p, v := f.Proposal, f.Verdict
	out := Captured{Session: session, Stretch: f.Stretch, Boundary: f.Boundary, Fact: p.Fact, Outcome: v.Outcome, Reason: v.Reason}
	if at.IsZero() {
		at = c.cfg.Now()
	}
	// Whose word the fact is: the person's, or the assistant's.
	person := "operator"
	if p.Basis != BasisSaid {
		person = "assistant"
	}
	src := memory.Source{Channel: CaptureChannel, Chat: session, Conversation: CaptureChannel + ":" + session,
		Person: person, Operator: true, Boundary: out.Boundary, MessageID: f.Message, At: at}
	subject := strings.ToLower(strings.TrimSpace(p.Subject))
	tags := []string{CaptureChannel}
	if subject != "" {
		tags = append([]string{subject}, tags...)
	}
	e := memory.MemoryEntry{Role: CaptureChannel, Content: p.Fact, Tags: tags, Category: "context", Importance: 2,
		OccurredAt: at, Source: src, Record: memory.RecordOf("", p.Kind, p.RecordHints)}
	over := false
	if v.Outcome == Until {
		end := p.end()
		e.ExpiresAt = &end
		out.Ends = end.In(memory.OperatorLocation()).Format("2006-01-02")
		if over = !end.After(c.cfg.Now()); over {
			// Memory does not keep it, but what it ends or corrects there it does.
			out.Outcome, out.Reason, out.back, e.EndsApart = Drop, "already over", true, true
		}
	}
	if c.mem == nil {
		return out, nil
	}
	if p.Howto != nil {
		mem, ok := c.mem.(HowtoMemory)
		if !ok {
			out.Outcome, out.Reason, out.back = Refused, "this memory keeps no how-tos", true
			return out, nil
		}
		saved, err := mem.SaveHowto(ctx, *p.Howto, e)
		var refused *memory.HowtoError
		if errors.As(err, &refused) {
			out.Outcome, out.Reason, out.back = Refused, refused.Error(), true
			return out, nil
		}
		out.State, out.back = string(saved.State), err == nil && saved.State == memory.SaveSame
		return out, err
	}
	if v.Outcome == Until && !over {
		_, err := c.mem.AddNote(ctx, e)
		if err == nil {
			out.State = "note"
			return out, nil
		}
		if !errors.Is(err, memory.ErrNotesOff) {
			return out, err
		}
		// Notes are off: a memory, filed where the store ends it.
		e.EndsApart = true
	}
	saved, err := c.mem.Save(ctx, e)
	if err != nil {
		return out, err
	}
	out.State = string(saved.State)
	if saved.State == memory.SaveOver { // or it ended just now
		out.Outcome, out.Reason = Drop, "already over"
	}
	out.back = out.back || saved.State == memory.SaveSame || saved.State == memory.SaveOver
	return out, nil
}
