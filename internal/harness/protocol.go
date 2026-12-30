// Package harness runs coding harnesses as long-lived conversations.
//
// A harness call is normally one process per prompt, which costs a cold start
// every time: measured at 4.1s bare and 15.4s once a tool call is involved. Fed
// instead through --input-format stream-json, one process answers many messages
// and the second and third replies land in 1.6s and 1.8s — against the 15-18s
// the metered API path takes for the same work.
//
// That is the reason this package exists, and it also fixes the unit of work.
// Every turn carries roughly 12.7k cache-read and 6.2k cache-creation tokens of
// the CLI's own overhead. Amortised across a warm session that is cheap; paid
// per message it is ruinous. So the thing being managed here is a SESSION, and
// the supervisor's real job is deciding which ones stay warm.
package harness

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// event is one line of --output-format stream-json.
//
// Only the fields this package acts on are decoded. The CLI emits more, and
// decoding what we do not use would turn every upstream addition into a parse
// failure.
type event struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`

	SessionID string `json:"session_id"`

	// assistant / user
	Message struct {
		// Model names the brain that answered, for the transcript's footer.
		Model   string         `json:"model"`
		Content []contentBlock `json:"content"`
	} `json:"message"`

	// stream_event, only present with --include-partial-messages
	StreamEvent struct {
		Type  string `json:"type"` // content_block_delta | message_start | …
		Delta struct {
			Type string `json:"type"` // text_delta | thinking_delta
			Text string `json:"text"`
			// Reasoning arrives under its own key, not under Text. Reading
			// Text for a thinking_delta yields empty thoughts, silently.
			Thinking string `json:"thinking"`
		} `json:"delta"`
	} `json:"event"`

	// Which written lines (userEvent) this is about: the ones a turn answers, and
	// in a command_lifecycle what became of one. Absent from an older CLI.
	UserMessageUUID  string   `json:"user_message_uuid"`
	UserMessageUUIDs []string `json:"user_message_uuids"`
	CommandUUID      string   `json:"command_uuid"`
	State            string   `json:"state"`

	// rate_limit_event
	RateLimitInfo *RateLimit `json:"rate_limit_info"`

	// result
	IsError       bool    `json:"is_error"`
	APIErrorState string  `json:"api_error_status"`
	Result        string  `json:"result"`
	TotalCostUSD  float64 `json:"total_cost_usd"`
	cost          float64 // of the turn this result ends; set by dispatch for a Send
	NumTurns      int     `json:"num_turns"`
	DurationMS    int64   `json:"duration_ms"`
	Usage         Usage   `json:"usage"`
}

type contentBlock struct {
	Type string `json:"type"` // text | tool_use | tool_result
	Text string `json:"text"`

	// tool_use
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`

	// tool_result
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// Usage is what one turn consumed.
type Usage struct {
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheReadTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
}

// RateLimit is the harness's own account of how much quota is left.
//
// This is the difference between a budget that guesses and one that knows. The
// alternative — inferring a share from our own spend ledger — cannot see the
// operator's interactive sessions on the same account, which are most of the
// consumption. The harness reports both windows on every turn.
type RateLimit struct {
	Status             string            `json:"status"` // allowed | allowed_warning | …
	RateLimitType      string            `json:"rateLimitType"`
	Utilization        float64           `json:"utilization"`
	ResetsAt           int64             `json:"resetsAt"`
	IsUsingOverage     bool              `json:"isUsingOverage"`
	SurpassedThreshold float64           `json:"surpassedThreshold"`
	UnifiedWindows     map[string]Window `json:"unifiedWindows"`
}

// Window is one rate-limit window: the five-hour or the seven-day.
type Window struct {
	Utilization float64 `json:"utilization"`
	ResetsAt    int64   `json:"resetsAt"`
}

// Worst returns the most-consumed window, which is the one that will stop us.
func (r *RateLimit) Worst() (name string, w Window) {
	if r == nil {
		return "", Window{}
	}
	for n, win := range r.UnifiedWindows {
		if win.Utilization > w.Utilization {
			name, w = n, win
		}
	}
	return name, w
}

// ToolCall is one tool the harness invoked during a turn.
type ToolCall struct {
	// ID pairs the call with its tool_result.
	ID    string
	Name  string
	Input json.RawMessage
	// Failed is set when the tool_result came back flagged as an error — a
	// shell command that exited non-zero, an unknown tool. A call whose result
	// never arrived is not Failed.
	Failed bool
	// Command is the first token of a shell invocation, for the audit record.
	// Empty for anything that is not a shell tool.
	Command string
}

// ToolEvent is the streaming view of one tool call: announced, then revised.
//
// Deliberately not ToolCall, which is the settled record of a call inside a
// Turn and carries the raw Input and Command the audit records. That
// one has consumers — the audit, harnessbrain, the chat's ticket
// extraction — and keeps its name and shape.
//
// A KindToolUpdate carries only ID, Status and Output: the consumer merges it
// into the call it already has, the way ACP's tool_call_update does.
type ToolEvent struct {
	// ID is stable for the life of the call. Without it a completion can only
	// be matched by name, and a second call to the same tool resolves the
	// wrong one.
	ID        string     `json:"id"`
	Title     string     `json:"title,omitempty"`
	Kind      ToolKind   `json:"kind,omitempty"`
	Status    Status     `json:"status"`
	Locations []Location `json:"locations,omitempty"`
	Output    string     `json:"output,omitempty"`
	// Input is the tool_use call's own input, set only when this announces a
	// call (KindTool) — a KindToolUpdate carries no input, only what the call
	// resolved to, the same asymmetry Output already has. Truncated the same
	// way chatlog.ToolCall.Input is (see truncateJSONStrings), so a live call
	// and the same call read back from history describe themselves the same
	// way.
	Input json.RawMessage `json:"input,omitempty"`
}

// Turn is one complete exchange: everything between sending a user message and
// the result event that closes it.
type Turn struct {
	Text      string
	ToolCalls []ToolCall
	Usage     Usage
	CostUSD   float64
	// Model and Duration are what the transcript's footer reports. The CLI
	// names the model on every assistant message and the elapsed time on the
	// result, so neither has to be measured here.
	Model    string
	Duration time.Duration
	Limits   *RateLimit
	NumTurns int
	Err      error
	// Late marks a background turn that is the rest of a turn whose caller
	// stopped waiting for it (its time or its context ran out): it belongs to
	// that caller's conversation, not to nobody.
	Late bool
	// Unsure: the call failed, and the session may have done more than
	// ToolCalls says before it was closed.
	Unsure bool
}

// names reports whether the event says something of a written line, and whether
// that is that the process has taken it up: what follows answers it.
func (ev event) names(line string) (named, taken bool) {
	taken = ev.UserMessageUUID == line || slices.Contains(ev.UserMessageUUIDs, line) ||
		ev.CommandUUID == line && ev.State == "started"
	return taken || ev.CommandUUID == line, taken
}

// userEvent is the single line written to stdin to ask a question. The process
// says by its id when it takes the line up.
func userEvent(id, text string) ([]byte, error) {
	msg := map[string]any{
		"type": "user",
		"uuid": id,
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": text}},
		},
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// shellCommand extracts the leading command from a shell tool's input for the
// audit record. Anything unparseable returns empty.
func shellCommand(name string, input json.RawMessage) string {
	if !strings.EqualFold(name, "Bash") && !strings.EqualFold(name, "Shell") {
		return ""
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	fields := strings.Fields(in.Command)
	if len(fields) == 0 {
		return ""
	}
	// "FOO=bar cmd" and "/usr/bin/cmd" both reduce to the program being run.
	for _, f := range fields {
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") {
			continue
		}
		if i := strings.LastIndexByte(f, '/'); i >= 0 {
			f = f[i+1:]
		}
		return f
	}
	return ""
}

// PlanEntry is one line of the agent's plan.
//
// Claude Code keeps a plan in TodoWrite's input, so that is where this is read
// from; ACP delivers the same thing as a `plan` session update.
type PlanEntry struct {
	Content    string `json:"content"`
	Status     string `json:"status"` // pending | in_progress | completed
	ActiveForm string `json:"activeForm,omitempty"`
	Priority   string `json:"priority,omitempty"`
}

// planFrom reads a plan out of a TodoWrite call's input.
//
// Every field is optional on purpose: the todo shape has changed upstream
// before, and losing the whole plan over one renamed key is not a trade worth
// making.
func planFrom(input json.RawMessage) []PlanEntry {
	var in struct {
		Todos []PlanEntry `json:"todos"`
	}
	if json.Unmarshal(input, &in) != nil || len(in.Todos) == 0 {
		return nil
	}
	return in.Todos
}

// toolResultText reads a tool_result's content.
//
// The CLI writes it either as a plain string or as a list of blocks, and
// handling only one shape silently drops half the results — which is exactly
// the bug internal/chatlog had with message content.
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == "text" {
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}

// maxToolOutput is as much of a result as a transcript can use.
const maxToolOutput = 16000

// truncateOutput caps a tool result at the adapter.
//
// Capping here rather than at each consumer keeps one number in one place, and
// keeps a result that happens to be a whole file off the wire entirely.
func truncateOutput(s string) string {
	if len(s) <= maxToolOutput {
		return s
	}
	// Back up to a rune start: slicing mid-rune renders as U+FFFD.
	cut := maxToolOutput
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n…"
}

// TruncateOutput exposes truncateOutput to internal/chatlog, so a tool call's
// output is capped the same way whether it is read live off the wire or read
// back from a transcript on disk.
func TruncateOutput(s string) string { return truncateOutput(s) }

// ToolResultText exposes toolResultText to internal/chatlog, so history reads
// a tool_result's content the same way a live turn does.
func ToolResultText(raw json.RawMessage) string { return toolResultText(raw) }

// maxInputRunes is where a tool_use input's string field stops being useful
// context and starts being a payload nothing on the wire needs in full — the
// same shape of problem truncateOutput solves for a result, at the other end
// of a call.
const maxInputRunes = 4000

// truncateJSONStrings walks a JSON value depth-first and cuts every string
// leaf longer than maxInputRunes, re-marshaling the result.
//
// Decoded with UseNumber rather than into plain float64: encoding/json's
// default numeric type loses precision on a large id and can remarshal an
// ordinary integer in exponent form, and either would silently rewrite a
// tool's own input into something it never was.
func truncateJSONStrings(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		// Not JSON this can walk — malformed, or a shape the CLI has never
		// sent before. Passed through unchanged rather than dropped: a tool
		// call with input nobody could truncate is still worth showing.
		return raw
	}
	out, err := json.Marshal(truncateJSONValue(v))
	if err != nil {
		return raw
	}
	return json.RawMessage(out)
}

func truncateJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		return truncateRunes(x, maxInputRunes)
	case []any:
		for i, e := range x {
			x[i] = truncateJSONValue(e)
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = truncateJSONValue(e)
		}
		return x
	default:
		return v
	}
}

// truncateRunes cuts s to at most n runes, marking the cut with "…" — rune-safe
// the same way truncateOutput is, but counted in runes rather than bytes
// because that is the unit the input cap is specified in.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// TruncateToolInput exposes truncateJSONStrings to internal/chatlog, so a
// tool call's input is capped the same way whether it is read live off the
// wire or read back from a transcript on disk.
func TruncateToolInput(raw json.RawMessage) json.RawMessage { return truncateJSONStrings(raw) }
