package agentchat

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// What an assistant does, as people see it: each call of a tool with a title,
// how it ended and how long it took; and what went in and out, by itself.

const titleRunes = 200

// titleOf are the fields of a tool's input that say what it is on, the first one there is.
var titleOf = []string{"command", "file_path", "notebook_path", "pattern", "query", "url", "path", "skill", "description", "prompt"}

// PlainCall is a call as it begins, with its input as it may be seen. secret: neither is shown.
func PlainCall(id, name string, in json.RawMessage, at time.Time, secret bool, mask func(string) string) fleetapi.ToolCallWhole {
	c := fleetapi.ToolCallWhole{ToolCall: fleetapi.ToolCall{ID: id, Name: name, State: fleetapi.CallStarted, At: at}}
	if secret {
		c.Title, c.Input = LookedInto, LookedInto
		return c
	}
	seen := agentwatch.Input(name, string(in), mask) // the title too is of this: what is hidden here is hidden there
	var f map[string]any
	_ = json.Unmarshal([]byte(seen), &f)
	for _, k := range titleOf {
		if s, _ := f[k].(string); strings.TrimSpace(s) != "" {
			c.Title = title(s)
			break
		}
	}
	if args, _ := f["args"].([]any); c.Title == "" && len(args) > 0 { // a command of the profile's
		var words []string
		for _, a := range args {
			if s, ok := a.(string); ok {
				words = append(words, s)
			}
		}
		c.Title = title(strings.Join(words, " "))
	}
	c.Input, c.InputCut = cutCall(seen)
	return c
}

// title is the first line of s that says something.
func title(s string) string {
	for l := range strings.Lines(s) {
		if l = strings.Join(strings.Fields(l), " "); l == "" {
			continue
		}
		if r := []rune(l); len(r) > titleRunes {
			return string(r[:titleRunes-1]) + "…"
		}
		return l
	}
	return ""
}

func cutCall(s string) (string, bool) {
	if len(s) <= fleetapi.CallMost {
		return s, false
	}
	end := fleetapi.CallMost
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}

// EndCall is c as it ended.
func EndCall(c fleetapi.ToolCall, failed bool, at time.Time) fleetapi.ToolCall {
	c.State = fleetapi.CallOK
	if failed {
		c.State = fleetapi.CallFailed
	}
	if !at.IsZero() && at.After(c.At) && !c.At.IsZero() {
		c.MS = max(1, at.Sub(c.At).Milliseconds())
	}
	return c
}

// callLooks is how much of an output is looked at for what must not be shown,
// and callEnds how much of its end is left out then: more than a secret has.
const (
	callLooks = 128 << 10
	callEnds  = 16 << 10
)

// CallOutput is a tool's result as it may be seen: its text, and a word for what is none.
func CallOutput(content json.RawMessage, mask func(string) string) (string, bool) {
	var s string
	if json.Unmarshal(content, &s) != nil {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(content, &blocks) != nil {
			return "", false
		}
		var out []string
		for _, b := range blocks {
			if b.Type == "text" {
				out = append(out, b.Text)
			} else {
				out = append(out, "("+cmp.Or(b.Type, "something else")+")")
			}
		}
		s = strings.Join(out, "\n")
	}
	long := len(s) > callLooks
	if long {
		s = strings.ToValidUTF8(s[:callLooks], "")
	}
	if s = mask(s); long { // a secret that lay across the cut is not known by its beginning
		s = strings.ToValidUTF8(s[:max(0, len(s)-callEnds)], "")
	}
	s, cut := cutCall(s)
	return s, cut || long
}

func ownTool(name string) bool {
	return name == "mcp__fleet__"+RecallTool || name == "mcp__fleet__"+RememberTool
}

func (r *reader) blank(s string) string {
	if r.mask == nil {
		return agentwatch.Blank(s)
	}
	return r.mask(s)
}

// notShown stands for what a call shows while it is not known what is a secret.
const notShown = "(not shown: fleetd cannot tell now what in it is a secret)"

// masker takes the secrets that fleetd holds, and what looks like one, out of what calls show.
func (m *Manager) masker() func(string) string {
	if m.Mask == nil {
		return agentwatch.Blank
	}
	held, err := m.Mask()
	if err != nil {
		m.Log("chats: what is a secret: %v", err)
		return func(string) string { return notShown }
	}
	return func(s string) string { return agentwatch.Blank(held(s)) }
}

// begins notes a call of the turn's; ends, how it ended. what is kept only by a reader that is asked for it.
func (r *reader) begins(id, name string, in json.RawMessage, at time.Time) *fleetapi.ToolCall {
	if r.keep && name == "mcp__fleet__"+AskTool && len(r.asks) < 8 {
		r.asks = append(r.asks, askCall{id, in})
	}
	c := PlainCall(id, name, in, at, ownTool(name), r.blank)
	if r.keep && len(r.calls) < fleetapi.CallsMost {
		r.calls = append(r.calls, c)
	}
	return &c.ToolCall
}

func (r *reader) ends(c *fleetapi.ToolCall, failed bool, content json.RawMessage, at time.Time) *fleetapi.ToolCall {
	if c == nil {
		return nil
	}
	now := EndCall(*c, failed, at)
	if i := slices.IndexFunc(r.calls, func(x fleetapi.ToolCallWhole) bool { return x.ID == c.ID }); i >= 0 {
		r.calls[i].ToolCall = now
		if !ownTool(c.Name) {
			r.calls[i].Output, r.calls[i].OutputCut = CallOutput(content, r.blank)
		}
	}
	return &now
}

// did are the calls of a turn that is over, stopped or not: none still runs.
// One whose end was not read had more to say than a line may have.
func (r *reader) did(stopped bool) []fleetapi.ToolCallWhole {
	for i := range r.calls {
		if r.calls[i].State == fleetapi.CallStarted {
			r.calls[i].ToolCall = EndCall(r.calls[i].ToolCall, stopped, time.Time{})
		}
	}
	return r.calls
}

// turnRead reads all that a turn has written, from its start; nil when that is not known, or had a key in it.
func (m *Manager) turnRead(ctx context.Context, c Chat, atMost time.Duration) *reader {
	ctx, cancel := context.WithTimeout(ctx, atMost)
	defer cancel()
	t, ok := m.Host(c.Turn.Agent).(Wroter)
	if !ok {
		return nil
	}
	r := &reader{turn: c.Turn.ID, tell: func(Live) {}, end: cancel, lent: func() keys { return m.keysOf(c.ID) }, keep: true, mask: m.masker()}
	err := t.Wrote(ctx, c.ID, c.Turn.ID, r)
	if r.leak {
		return nil
	}
	if err != nil {
		m.Log("chat %s: what its turn on %s did is not known: %v", c.ID, c.Turn.Agent, err)
		return nil
	}
	return r
}

// Wroter is a Host that has all that a turn wrote until now, as Tailer gives it, without waiting for more.
type Wroter interface {
	Wrote(ctx context.Context, chat, turn string, w io.Writer) error
}

const wroteScript = `d="$1/$2/turns"; t="$3"
[ -e "$d/$t.started" ] || exit 1
for k in "${CLAUDE_CODE_OAUTH_TOKEN:-}" "${FLEET_TOKEN:-}" "${FLEET_AGENT_KEY:-}" "${FLEET_SANDBOX_KEY:-}" "${GH_TOKEN:-}" "${GITHUB_TOKEN:-}" "${ANTHROPIC_API_KEY:-}"; do
  [ "${#k}" -lt 8 ] || printf '%s\n' "$k"
done
echo
cat "$d/$t.out"
`

// Wrote is Wroter's.
func (h Container) Wrote(ctx context.Context, chat, turn string, w io.Writer) error {
	_, err := h.C.RootStream(ctx, nil, w, h.argv(wroteScript, chat, turn)...)
	return err
}

// callID is a call's id as Claude Code gives them.
var callID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// CallID says that s may be a call's id.
func CallID(s string) bool { return callID.MatchString(s) }

// Call is one call with what went in and out, ledger.ErrNoCall when there is none, or it is not kept.
func (m *Manager) Call(ctx context.Context, chat, id string) (fleetapi.ToolCallWhole, error) {
	if !CallID(id) {
		return fleetapi.ToolCallWhole{}, ledger.ErrNoCall
	}
	if c, _ := m.Get(chat); c.Turn != nil && c.Turn.Live { // the answer that is being written: what there is of it now
		if r := m.turnRead(ctx, c, 10*time.Second); r != nil {
			if i := slices.IndexFunc(r.calls, func(x fleetapi.ToolCallWhole) bool { return x.ID == id }); i >= 0 {
				return r.calls[i], nil
			}
		}
	}
	x, err := m.DB.ChatCall(chat, id)
	if err == nil && x == nil {
		err = ledger.ErrNoCall
	}
	if err != nil {
		return fleetapi.ToolCallWhole{}, err
	}
	return *x, nil
}
