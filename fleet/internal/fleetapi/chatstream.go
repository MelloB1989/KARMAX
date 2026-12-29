package fleetapi

import (
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// PathChatStream: GET PathChat + "/{id}/stream?after=C" is a session as it
// goes, text/event-stream: what is after cursor C, then what comes. An event's
// id, sent back as Last-Event-ID or as after, goes on from there.
const PathChatStream = "/stream"

// The stream's events, each with its data as JSON.
const (
	EventMessage  = "message"  // ChatStreamMessage
	EventDelta    = "delta"    // ChatDelta
	EventStatus   = "status"   // ChatStatus
	EventTool     = "tool"     // ChatTool
	EventQuestion = "question" // ChatQuestion when it opens, ChatQuestionOver when it ends
	EventThinking = "thinking" // ChatThinking, when it changes
	EventAnew     = "anew"     // {}: ChatMessages.Anew, or more came since the cursor than the client asked for (last)
	EventPing     = "ping"     // {}
)

// ChatStreamMessage is a message with its cursor, as PathChatMessages takes it.
type ChatStreamMessage struct {
	ChatMessage
	Cursor string `json:"cursor"`
}

// ChatDelta is more text of an answer that is not whole yet; the message with
// its ID replaces all of it. New says the text begins here: what was sent
// under this ID before is void.
type ChatDelta struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	New  bool   `json:"new,omitempty"`
}

// ChatThinking says whether the model thinks now: after its tools, or before
// its words. What it thinks is not told.
type ChatThinking struct {
	On bool `json:"on"`
}

// ChatQuestionOver is a question's end: Answered, or Closed without an answer.
// By is who answered over this API; it may come a moment later, in a second
// event for the same ID, and not at all for an answer at the terminal. Answer,
// with By, is what they answered, in short.
type ChatQuestionOver struct {
	ID       string  `json:"id"`
	Answered bool    `json:"answered,omitempty"`
	Closed   bool    `json:"closed,omitempty"`
	By       *ChatBy `json:"by,omitempty"`
	Answer   string  `json:"answer,omitempty"`
}

// ChatStatus is a session's status when it changes. Since is left out when fleetd did not see it begin.
type ChatStatus struct {
	Status string    `json:"status"`
	Since  time.Time `json:"since,omitzero"`
	Why    string    `json:"why,omitempty"`
	Place  int       `json:"place,omitempty"`
	// Devpod is of a chat that runs in one; its change alone sends the event too.
	Devpod *devpods.State `json:"devpod,omitempty"`
}

// ChatTool is a tool's use: Text is its input, as JSON, cut when long.
type ChatTool struct {
	ID    string    `json:"id"`
	Tool  string    `json:"tool"`
	Text  string    `json:"text"`
	State string    `json:"state"` // ToolRunning or ToolDone
	Call  *ToolCall `json:"call,omitempty"`
}

// ToolCall is one call of a tool, the same in the stream and in what is read.
type ToolCall struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Title string    `json:"title"` // what it is on, in one line: a path, a command, words looked for
	State string    `json:"state"` // CallStarted, CallOK or CallFailed
	At    time.Time `json:"at,omitzero"`
	MS    int64     `json:"ms,omitempty"` // how long it took, once it is over
}

const (
	CallStarted = "started"
	CallOK      = "ok"
	CallFailed  = "failed"
)

// PathChatTools, after PathChat + "/{id}" and before "/{call}": GET is a call with its input and output (ToolCallWhole).
const PathChatTools = "/tools"

// CallMost is how much of a call's input and output there is, in bytes, and CallsMost how many of an answer's calls are kept.
const (
	CallMost  = 8 << 10
	CallsMost = 200
)

// ToolCallWhole is a call with what went in, JSON as text, and what came out.
type ToolCallWhole struct {
	ToolCall
	Input     string `json:"input"`
	Output    string `json:"output"`
	InputCut  bool   `json:"input_cut"`
	OutputCut bool   `json:"output_cut"`
}

const (
	ToolRunning = "running"
	ToolDone    = "done"
)

// ChatSession.Kind.
const (
	KindLead  = "lead"  // a project's lead
	KindDesk  = "desk"  // another of the desk's own
	KindChat  = "chat"  // started through this API, on fleetd's machine
	KindAgent = "agent" // with a fleet agent
)

// ChatSession.Can.
const (
	CanSend   = "send"
	CanAnswer = "answer"
	CanEnd    = "end"
	CanStop   = "stop"   // an answer is being written
	CanRemove = "remove" // once it has ended: DELETE with ?remove=1
)

// ChatLast is the last words of a session, cut when long.
type ChatLast struct {
	Role string    `json:"role"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
}
