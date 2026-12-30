package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The calls of tools in a session on this host: what its transcript says of
// them. What goes in and out is read from there when somebody asks for it.

// callEnd is a call's result as a transcript has it.
type callEnd struct {
	at     time.Time
	failed bool
}

type blankKey struct{}

// blankIn takes secrets out of what a call shows: those that fleetd holds, and what looks like one.
func blankIn(ctx context.Context) func(string) string {
	if f, ok := ctx.Value(blankKey{}).(func(string) string); ok {
		return f
	}
	return agentwatch.Blank
}

// notShown stands for what a call shows while it is not known what is a secret.
const notShown = "(not shown: fleetd cannot tell now what in it is a secret)"

// blankFor is how long the secrets that fleetd holds are taken as read: a stream lasts, and a new one may come meanwhile.
const blankFor = 30 * time.Second

// withBlank has a request's calls go without the secrets that fleetd holds; they are read when the first is shown.
func withBlank(r *http.Request, ops Ops) *http.Request {
	var mu sync.Mutex
	var mask func(string) string
	var at time.Time
	return r.WithContext(context.WithValue(r.Context(), blankKey{}, func(s string) string {
		mu.Lock()
		if mask == nil || time.Since(at) > blankFor {
			mask, at = maskOf(ops), time.Now()
		}
		f := mask
		mu.Unlock()
		return f(s)
	}))
}

func maskOf(ops Ops) func(string) string {
	o, err := opsAs[agentWatchOps](ops)
	if err != nil || o.AgentWatch() == nil { // no fleet: what looks like a secret is taken out all the same
		return agentwatch.Blank
	}
	held, err := o.AgentWatch().Masker()
	if err != nil {
		chatLog("chat: what is a secret: %v", err)
		return func(string) string { return notShown }
	}
	return func(s string) string { return agentwatch.Blank(held(s)) }
}

func (s chatReader) blanks() func(string) string {
	if s.blank == nil {
		return agentwatch.Blank
	}
	return s.blank
}

func deskCall(id, name string, in json.RawMessage, at time.Time, blank func(string) string) *fleetapi.ToolCallWhole {
	if blank == nil {
		blank = agentwatch.Blank
	}
	c := agentchat.PlainCall(id, name, in, at, deskMemoryUse.Match(in), blank)
	return &c
}

// endedCalls puts how the calls of ms ended into them, and answers those that
// ended there and began before byte from.
func endedCalls(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, from int64, ms []fleetapi.ChatMessage, seen chatReader) (before []fleetapi.ToolCall) {
	for i := range ms {
		if c := ms[i].Call; c != nil {
			if e, ok := seen.ends[c.ID]; ok {
				now := agentchat.EndCall(*c, e.failed, e.at)
				ms[i].Call = &now
				delete(seen.ends, c.ID)
			}
		}
	}
	if len(seen.ends) == 0 || from <= 0 {
		return nil
	}
	back := max(0, from-streamBack)
	b, err := d.TranscriptFrom(ctx, s.User, s.Claude, back, int(from-back))
	if err != nil {
		return nil
	}
	for l := range bytes.Lines(b) {
		for _, c := range callsOf(l, seen.blank) {
			if e, ok := seen.ends[c.ID]; ok {
				before = append(before, agentchat.EndCall(c.ToolCall, e.failed, e.at))
				delete(seen.ends, c.ID)
			}
		}
	}
	return before
}

// callsOf are the calls that a line of a transcript begins.
func callsOf(line []byte, blank func(string) string) (out []*fleetapi.ToolCallWhole) {
	l, blocks := callLine(line, `"tool_use"`)
	for _, bl := range blocks {
		if bl.Type == "tool_use" && bl.ID != "" {
			out = append(out, deskCall(bl.ID, bl.Name, bl.Input, l.Timestamp, blank))
		}
	}
	return out
}

type callBlock struct {
	Type, ID, Name string
	Of             string `json:"tool_use_id"`
	Failed         bool   `json:"is_error"`
	Input, Content json.RawMessage
}

// callLine reads a line that has a block of that type, as it is written.
func callLine(line []byte, has string) (l chatLine, blocks []callBlock) {
	if !bytes.Contains(line, []byte(has)) || json.Unmarshal(line, &l) != nil || l.Message == nil || l.Side {
		return l, nil
	}
	_ = json.Unmarshal(l.Message.Content, &blocks)
	return l, blocks
}

func chatCallRoute(handle func(string, func(http.ResponseWriter, *http.Request, chatRights) (any, error)), d ChatDesk) {
	handle("GET "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatTools+"/{call}", func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatView)
		if err != nil {
			return nil, err
		}
		leave, err := callReads.enter(c.login, "reads")
		if err != nil {
			return nil, err
		}
		defer leave()
		id := r.PathValue("call")
		if s.Claude == "" || !agentchat.CallID(id) {
			return nil, notFound{ledger.ErrNoCall}
		}
		return findCall(transcriptOf(r.Context(), d, s), id, blankIn(r.Context()))
	})
}

var callReads held

// callPieces is how many pieces of a transcript one call is looked for in, from its end.
const callPieces = 32

// findCall is a call as a transcript has it.
func findCall(read transcript, id string, blank func(string) string) (any, error) {
	var end *callBlock
	var ended chatLine
	at := int64(-1)
	for range callPieces {
		b, from, err := read(at, chatPiece)
		if errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return nil, err
		}
		whole := b
		if from > 0 { // its first line may be a part of one: the next piece ends with it
			cut := bytes.IndexByte(b, '\n') + 1
			if cut == 0 || cut == len(b) {
				cut = 0 // a line longer than a piece is passed over
			}
			whole, from = b[cut:], from+int64(cut)
		}
		if bytes.Contains(whole, []byte(id)) {
			for l := range bytes.Lines(whole) {
				if !bytes.Contains(l, []byte(id)) {
					continue
				}
				if line, blocks := callLine(l, `"tool_result"`); blocks != nil {
					for _, bl := range blocks {
						if bl.Type == "tool_result" && bl.Of == id {
							end, ended = &bl, line
						}
					}
				}
			}
			for l := range bytes.Lines(whole) {
				if !bytes.Contains(l, []byte(id)) {
					continue
				}
				for _, c := range callsOf(l, blank) {
					if c.ID != id {
						continue
					}
					if end != nil {
						c.ToolCall = agentchat.EndCall(c.ToolCall, end.Failed, ended.Timestamp)
						if c.Input != agentchat.LookedInto {
							c.Output, c.OutputCut = agentchat.CallOutput(end.Content, blank)
						}
					}
					return c, nil
				}
			}
		}
		if from <= 0 {
			break
		}
		at = from
	}
	return nil, notFound{ledger.ErrNoCall}
}

// call is GET …/tools/{call} of a chat with an agent.
func (a agentChats) call(r *http.Request, m *agentchat.Manager, x agentchat.Chat) (any, error) {
	leave, err := agentReads.enter(callerOf(r).Login, "reads")
	if err != nil {
		return nil, err
	}
	defer leave()
	c, err := m.Call(r.Context(), x.ID, r.PathValue("call"))
	if errors.Is(err, ledger.ErrNoCall) {
		return nil, notFound{err}
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}
