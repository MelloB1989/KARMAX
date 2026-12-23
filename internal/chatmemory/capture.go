package chatmemory

import (
	"context"
	"errors"
	"fmt"
	"os"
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

// CaptureConfig tunes a Capturer. Zero fields take defaults.
type CaptureConfig struct {
	// MaxFacts bounds the facts one session's pause may give (5).
	MaxFacts int
	// Boundary maps a working directory to its boundary; "" or an error is
	// unknown. Nil: every fact unknown.
	Boundary func(ctx context.Context, dir string) (string, error)
	// UntilDefault ends a dated fact that gives no date (7 days).
	UntilDefault time.Duration
	Now          func() time.Time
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
}

// NewCapturer wires a capture pass. mem may be nil for a dry run: nothing is
// written and Same is never counted.
func NewCapturer(cfg CaptureConfig, src *SessionSource, model CaptureModel, mem CaptureMemory, cur Cursors, log *zap.Logger) *Capturer {
	if cfg.MaxFacts <= 0 {
		cfg.MaxFacts = 5
	}
	if cfg.UntilDefault <= 0 {
		cfg.UntilDefault = 7 * 24 * time.Hour
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if log == nil {
		log = zap.NewNop()
	}
	return &Capturer{cfg: cfg, src: src, model: model, mem: mem, cur: cur, log: log}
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
	var after Cursor
	if c.cur != nil {
		got, _, err := c.cur.Get(ch.ID)
		if err != nil {
			return err
		}
		after = got
	}
	all := c.src.Turns(ch, after)
	if len(all) == 0 {
		return nil
	}
	last := all[len(all)-1]
	res.Sessions++

	stretches := c.stretches(ctx, ch.ID, all)
	type candidate struct {
		p  Proposal
		st Stretch
	}
	var cands []candidate
	var refused []Captured
	for _, st := range stretches {
		ps, err := c.model.Propose(ctx, st)
		if err != nil {
			return err
		}
		for _, p := range ps {
			p.Fact = strings.TrimSpace(p.Fact)
			if p.Fact == "" {
				continue
			}
			if why := refuse(p.Fact, st); why != "" {
				refused = append(refused, Captured{Session: ch.ID, Stretch: st.Key(), Boundary: st.Boundary,
					Fact: safety.Mask(p.Fact), Outcome: Refused, Reason: why})
				continue
			}
			if len(cands) < c.cfg.MaxFacts {
				cands = append(cands, candidate{p, st})
			}
		}
	}
	var facts []Captured
	if len(cands) > 0 {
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
		for i, cd := range cands {
			f, err := c.write(ctx, cd.p, vs[i], cd.st, last)
			if err != nil {
				return err
			}
			facts = append(facts, f)
		}
	}
	if c.cur != nil {
		if err := c.cur.Set(ch.ID, Cursor{At: last.At, ID: last.ID}); err != nil {
			return err
		}
	}
	for _, f := range append(refused, facts...) {
		res.Facts = append(res.Facts, f)
		switch {
		case f.Outcome == Refused:
			res.Counts.Refused++
		case f.Outcome == Drop:
			res.Counts.Drop++
		case f.Outcome == Until:
			res.Counts.Until++
		default:
			res.Counts.Keep++
		}
		if f.State == string(memory.SaveSame) {
			res.Counts.Same++
		}
	}
	return nil
}

// refuse says why the code will not keep a fact, or "".
func refuse(fact string, st Stretch) string {
	if safety.Mask(fact) != fact || looksSecret(fact) {
		return "holds a secret"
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
func (c *Capturer) write(ctx context.Context, p Proposal, v Verdict, st Stretch, last Turn) (Captured, error) {
	out := Captured{Session: st.Session, Stretch: st.Key(), Boundary: st.Boundary, Fact: p.Fact, Outcome: v.Outcome, Reason: v.Reason}
	if p.Unclear {
		out.Boundary = ""
	}
	switch v.Outcome {
	case Keep, Until:
	case Drop:
		return out, nil
	default:
		return out, fmt.Errorf("decision: outcome %q", v.Outcome)
	}
	at := last.At
	if at.IsZero() {
		at = c.cfg.Now()
	}
	src := memory.Source{Channel: CaptureChannel, Chat: st.Session, Conversation: CaptureChannel + ":" + st.Session,
		Person: "operator", Operator: true, Boundary: out.Boundary, MessageID: st.Turns[len(st.Turns)-1].ID, At: at}
	subject := strings.ToLower(strings.TrimSpace(p.Subject))
	tags := []string{CaptureChannel}
	if subject != "" {
		tags = append([]string{subject}, tags...)
	}
	e := memory.MemoryEntry{Role: CaptureChannel, Content: p.Fact, Tags: tags, Category: "context", Importance: 2,
		OccurredAt: at, Source: src}
	if v.Outcome == Until {
		end := endOf(p, at, c.cfg.UntilDefault)
		e.ExpiresAt = &end
		out.Ends = end.UTC().Format("2006-01-02")
	}
	if c.mem == nil {
		return out, nil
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
