package chatmemory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	wk "github.com/MelloB1989/karmax/internal/work"
)

// Capture keeps what the operator's own Claude Code sessions learn. Every
// tick it reads the sessions that ended or sat idle, a cursor per session so
// nothing is read twice, and asks the model for the facts in them that last.
// Each is kept, kept until a date (as a note), or dropped, by the shared
// decision call. Only prose is read: never tool calls, tool output or command
// output, and never a turn the secret filter would touch. A fact is a
// restatement, never a prompt copied.
//
// KARMAX_MEMORY_CAPTURE=1 turns it on; it is off by default.

// CaptureFromEnv is KARMAX_MEMORY_CAPTURE.
func CaptureFromEnv() bool { return strings.TrimSpace(os.Getenv("KARMAX_MEMORY_CAPTURE")) == "1" }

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
	// Lookback is how far back a session not read before is read (72h):
	// what an old session said long ago is history, not news.
	Lookback time.Duration
	// Boundary maps a working directory to its boundary; "" or an error is
	// unknown. Nil: every fact unknown.
	Boundary func(ctx context.Context, dir string) (string, error)
	Now      func() time.Time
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
	// left are judged facts whose write failed, by session: they are written
	// first next time, without asking the model again.
	left map[string]judged
}

type candidate struct {
	p  Proposal
	st Stretch
}

// judged is what is left to write of one reading of a session.
type judged struct {
	facts []candidate
	last  Turn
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
	if cfg.Lookback <= 0 {
		cfg.Lookback = captureRecent
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if log == nil {
		log = zap.NewNop()
	}
	return &Capturer{cfg: cfg, src: src, model: model, mem: mem, cur: cur, log: log, left: map[string]judged{}}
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
}

// Refused is the outcome of a fact the code stopped.
const Refused Outcome = "refused"

// CaptureResult is one pass.
type CaptureResult struct {
	Sessions int
	Counts   CaptureCounts
	Facts    []Captured
}

// Run reads every paused session once. A session that fails keeps its
// cursor and is retried next pass; the others go on. The error joins the
// failures.
func (c *Capturer) Run(ctx context.Context) (CaptureResult, error) {
	var res CaptureResult
	if c.model == nil {
		return res, ErrNoModel
	}
	chats, err := c.src.Chats(ctx)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, ch := range chats {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		if err := c.session(ctx, ch, &res); err != nil {
			c.log.Warn("capture: session not read; retried next pass", zap.String("session", ch.ID), zap.Error(err))
			errs = append(errs, fmt.Errorf("%s: %w", ch.ID, err))
		}
	}
	return res, errors.Join(errs...)
}

// session reads one session's new turns, judges what they hold and writes
// it, then moves the cursor. Nothing moves until every write is done.
func (c *Capturer) session(ctx context.Context, ch Chat, res *CaptureResult) error {
	if l, ok := c.left[ch.ID]; ok {
		facts, err := c.writeAll(ctx, ch.ID, l)
		res.add(facts)
		if err != nil {
			return err
		}
	}
	var after Cursor
	if c.cur != nil {
		got, known, err := c.cur.Get(ch.ID)
		if err != nil {
			return err
		}
		if after = got; !known {
			after = Cursor{At: c.cfg.Now().Add(-c.cfg.Lookback)}
		}
	}
	all := c.src.Turns(ch, after)
	if len(all) == 0 {
		return nil
	}
	// In a session still open, what the assistant reports between two messages
	// of the person is mostly overtaken by its next report: it is read with
	// the person's next message, or when the session ends.
	if c.src.live[ch.ID] && !slices.ContainsFunc(all, func(t Turn) bool { return t.Role == "user" }) {
		return nil
	}
	all = firstPart(all, c.cfg.MaxRead)
	last := all[len(all)-1]
	res.Sessions++

	var cands []candidate
	for _, st := range c.stretches(ctx, ch.ID, all) {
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
			if why := refuse(p, st, c.cfg.Now()); why != "" {
				res.add([]Captured{{Session: ch.ID, Stretch: st.Key(), Boundary: st.Boundary,
					Fact: safety.Mask(p.Fact), Outcome: Refused, Reason: why}})
				continue
			}
			cands = append(cands, candidate{p, st})
		}
	}
	if len(cands) == 0 {
		return c.move(ch.ID, last)
	}
	ps := make([]Proposal, len(cands))
	for i, cd := range cands {
		ps[i] = cd.p
	}
	vs, err := c.model.Judge(ctx, ps)
	if err != nil {
		return err
	}
	if len(vs) != len(ps) {
		return fmt.Errorf("decision: %d verdicts for %d facts", len(vs), len(ps))
	}
	l := judged{last: last}
	facts, howtos := 0, 0
	for i, cd := range cands {
		v := vs[i]
		switch v.Outcome {
		case Keep, Until, Drop:
		default:
			return fmt.Errorf("decision: outcome %q", v.Outcome)
		}
		if v.Outcome == Until && cd.p.end().IsZero() {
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
			res.add([]Captured{{Session: ch.ID, Stretch: cd.st.Key(), Boundary: cd.st.Boundary, Fact: cd.p.Fact, Outcome: Drop, Reason: v.Reason}})
			continue
		}
		cd.p.verdict = v
		l.facts = append(l.facts, cd)
	}
	done, err := c.writeAll(ctx, ch.ID, l)
	res.add(done)
	return err
}

// writeAll writes what is left of one reading, then moves the cursor. On a
// failure the rest is kept for the next pass.
func (c *Capturer) writeAll(ctx context.Context, session string, l judged) ([]Captured, error) {
	var done []Captured
	for len(l.facts) > 0 {
		f, err := c.write(ctx, l.facts[0].p, l.facts[0].st, l.last)
		if err != nil {
			c.left[session] = l
			return done, err
		}
		done, l.facts = append(done, f), l.facts[1:]
	}
	c.left[session] = l
	if err := c.move(session, l.last); err != nil {
		return done, err
	}
	delete(c.left, session)
	return done, nil
}

func (c *Capturer) move(session string, last Turn) error {
	if c.cur == nil {
		return nil
	}
	return c.cur.Set(session, Cursor{At: last.At, ID: last.ID})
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
		default:
			r.Counts.Keep++
		}
		if f.State == string(memory.SaveSame) {
			r.Counts.Same++
		}
	}
}

// refuse says why the code will not keep a fact, or "".
func refuse(p Proposal, st Stretch, now time.Time) string {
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
	if p.Basis != BasisSaid && p.Basis != BasisChecked {
		return "neither said by the person nor checked"
	}
	if p.Basis == BasisSaid && !slices.ContainsFunc(st.Turns, func(t Turn) bool { return t.Role == "user" }) {
		return "said to be the person's word, who said nothing here"
	}
	if e := p.end(); !e.IsZero() && !e.After(now) {
		return "already over"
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

// write keeps one judged fact.
func (c *Capturer) write(ctx context.Context, p Proposal, st Stretch, last Turn) (Captured, error) {
	v := p.verdict
	out := Captured{Session: st.Session, Stretch: st.Key(), Boundary: st.Boundary, Fact: p.Fact, Outcome: v.Outcome, Reason: v.Reason}
	if p.Unclear {
		out.Boundary = ""
	}
	at := last.At
	if at.IsZero() {
		at = c.cfg.Now()
	}
	// Whose word the fact is: the person's, or the assistant's.
	person := "operator"
	if p.Basis != BasisSaid {
		person = "assistant"
	}
	src := memory.Source{Channel: CaptureChannel, Chat: st.Session, Conversation: CaptureChannel + ":" + st.Session,
		Person: person, Operator: true, Boundary: out.Boundary, MessageID: st.Turns[len(st.Turns)-1].ID, At: at}
	subject := strings.ToLower(strings.TrimSpace(p.Subject))
	tags := []string{CaptureChannel}
	if subject != "" {
		tags = append([]string{subject}, tags...)
	}
	e := memory.MemoryEntry{Role: CaptureChannel, Content: p.Fact, Tags: tags, Category: "context", Importance: 2,
		OccurredAt: at, Source: src}
	if v.Outcome == Until {
		end := p.end()
		if !end.After(c.cfg.Now()) {
			out.Outcome, out.Reason = Drop, "already over"
			return out, nil
		}
		e.ExpiresAt = &end
		out.Ends = end.UTC().Format("2006-01-02")
	}
	if c.mem == nil {
		return out, nil
	}
	if p.Howto != nil {
		mem, ok := c.mem.(HowtoMemory)
		if !ok {
			out.Outcome, out.Reason = Refused, "this memory keeps no how-tos"
			return out, nil
		}
		saved, err := mem.SaveHowto(ctx, *p.Howto, e)
		var refused *memory.HowtoError
		if errors.As(err, &refused) {
			out.Outcome, out.Reason = Refused, refused.Error()
			return out, nil
		}
		out.State = string(saved.State)
		return out, err
	}
	if v.Outcome == Until {
		_, err := c.mem.AddNote(ctx, e)
		if err == nil {
			out.State = "note"
			return out, nil
		}
		if !errors.Is(err, memory.ErrNotesOff) {
			return out, err
		}
		// Notes are off: memory keeps it with its expiry, as F's Save does.
	}
	saved, err := c.mem.Save(ctx, e)
	if err != nil {
		return out, err
	}
	out.State = string(saved.State)
	return out, nil
}
