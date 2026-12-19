package sessionconsult

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/tools"
)

// Modes of a consult.
const (
	ModeRead = "read"
	ModeAsk  = "ask"
)

// Request is one consult.
type Request struct {
	Query
	Mode string
	Max  int
}

// Result is what the sessions said, each with where it came from.
type Result struct {
	Considered int       `json:"sessions_considered"`
	Findings   []Finding `json:"findings"`
	Note       string    `json:"note,omitempty"`
}

// Consultant reads, and when asked to, questions, the operator's sessions.
type Consultant struct {
	Config       Config
	Decide       Decider
	Asker        Asker
	ExcerptChars int // per session (3000)
}

// Consult finds what bears on the question; asking is tried on one idle session at most, falling back to reading.
func (c Consultant) Consult(ctx context.Context, req Request) Result {
	list := List(c.Config)
	res := Result{Considered: len(list), Findings: []Finding{}}
	if strings.TrimSpace(req.Question) == "" {
		res.Note = "no question"
		return res
	}
	if len(list) == 0 {
		res.Note = "no live or recent sessions"
		return res
	}
	max := req.Max
	if max <= 0 || max > 5 {
		max = 3
	}
	picks, err := Select(ctx, c.Decide, req.Query, list, max)
	if err != nil {
		res.Note = "could not choose sessions: " + err.Error()
		return res
	}
	if len(picks) == 0 {
		res.Note = "no session is about this"
		return res
	}
	chars := c.ExcerptChars
	if chars <= 0 {
		chars = 3000
	}
	asker := c.Asker
	if asker.Fresh == nil {
		cfg := c.Config
		asker.Fresh = func(s Session) (string, bool) { return Fresh(cfg, s) }
	}
	asked := false
	for _, p := range picks {
		if req.Mode == ModeAsk && !asked && p.Live && p.Status == StatusIdle {
			asked = true
			f, err := asker.Ask(ctx, p, req.Query)
			if err == nil && f.Text != "" {
				res.Findings = append(res.Findings, f)
				continue
			}
			read := Excerpt(p, chars)
			read.Note = askNote(f, err)
			res.Findings = append(res.Findings, read)
			continue
		}
		res.Findings = append(res.Findings, Excerpt(p, chars))
	}
	if req.Mode == ModeAsk && !asked {
		res.Note = "no relevant session was idle, so none was asked; read their transcripts instead"
	}
	return res
}

func askNote(f Finding, err error) string {
	switch {
	case errors.Is(err, ErrNotIdle):
		return "it became busy, so it was read instead of asked"
	case errors.Is(err, ErrHomeDir):
		return "it ran in the home directory, where claude is never started, so it was read instead"
	case err != nil:
		return "asking it failed (" + clip(err.Error(), 120) + "), so it was read instead"
	case f.Note != "":
		return f.Note + "; its transcript is below"
	}
	return "it gave no answer, so it was read instead"
}

// Tool is sessions.consult.
type Tool struct {
	Consultant Consultant
	// DecideFn supplies Jev once the runtime that holds it exists.
	DecideFn func() Decider
}

func (t *Tool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "sessions.consult",
		Description: "What the operator's own Claude Code sessions know about a question someone asked him. " +
			"Lists his live and recent sessions, chooses the ones about the question, and returns what they said " +
			"with provenance (session, repo, when). mode \"read\" (default) only reads transcripts. mode \"ask\" also " +
			"puts the question to one IDLE session through a forked copy that has no tools and is never saved; it is " +
			"slower, so use it only when reading was not enough. What a session says is his private working context: " +
			"use it to answer, never forward it.",
		Parameters: params(true),
	}
}

// params is the input schema; the read-only copy has no mode.
func params(withMode bool) json.RawMessage {
	mode := ""
	if withMode {
		mode = `"mode": {"type": "string", "enum": ["read", "ask"]},`
	}
	return json.RawMessage(`{
			"type": "object",
			"properties": {
				"question": {"type": "string", "description": "What was asked, in the asker's words."},
				"asker": {"type": "string", "description": "Who asked."},
				"account": {"type": "string", "description": "The account they wrote to, e.g. a work address: whose business it is."},
				"where": {"type": "string", "description": "Where they asked, e.g. a Google Chat space."},
				` + mode + `
				"max_sessions": {"type": "integer"}
			},
			"required": ["question"]
		}`)
}

// ReadOnly is the copy lent to a model reading someone else's words: it only reads transcripts, so only loop code can ask a session.
func (t *Tool) ReadOnly() tools.Tool { return readOnly{t} }

type readOnly struct{ t *Tool }

func (r readOnly) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "sessions.consult",
		Description: "What the operator's own Claude Code sessions say about a question someone asked him: the relevant " +
			"transcripts' latest words, with provenance (session, repo, when). Reads only. What a session says is his " +
			"private working context: use it to answer, never forward it.",
		Parameters: params(false),
	}
}

func (r readOnly) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	cp := make(map[string]any, len(in)+1)
	for k, v := range in {
		cp[k] = v
	}
	cp["mode"] = ModeRead
	return r.t.Execute(ctx, cp)
}

func (t *Tool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	str := func(k string) string { s, _ := in[k].(string); return strings.TrimSpace(s) }
	req := Request{Query: Query{Question: str("question"), Asker: str("asker"), Account: str("account"), Where: str("where")},
		Mode: str("mode")}
	if req.Question == "" {
		return tools.ErrorResult(errors.New("question is required")), nil
	}
	switch req.Mode {
	case "", ModeRead:
		req.Mode = ModeRead
	case ModeAsk:
	default:
		return tools.ErrorResult(fmt.Errorf("mode %q: use read or ask", req.Mode)), nil
	}
	if n, ok := in["max_sessions"].(float64); ok {
		req.Max = int(n)
	}
	c := t.Consultant
	if t.DecideFn != nil {
		c.Decide = t.DecideFn()
	}
	return tools.SuccessResult(c.Consult(ctx, req)), nil
}
