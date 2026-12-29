package fleetapi

import (
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// The chat API: Claude Code sessions on fleetd's machine, for people on the
// tailnet. Who may do what is Tailscale's word and customize.yaml's groups;
// no token opens it. See docs/FLEET-CHAT-API.md.
const (
	// PathChat: GET lists the sessions the caller may see (ChatList), POST
	// ChatCreate starts one and answers it. GET PathChat + "/{id}" is one;
	// DELETE ends it. GET PathChat + "/{id}/messages?after=C&wait=S" is its
	// messages after cursor C (ChatMessages), held up to S seconds (at most
	// ChatMaxWait) for the first; POST ChatSend there writes to it.
	PathChat         = "/v1/chat/sessions"
	PathChatMessages = "/messages"
	// PathChatProfiles: GET is the kinds of chat with a fleet agent the caller
	// may start (ChatProfiles).
	PathChatProfiles = "/v1/chat/profiles"
)

const (
	ChatMaxWait = 50       // seconds a GET for messages is held
	ChatMaxText = 64 << 10 // bytes of one message
	ChatMaxOpen = 5        // sessions one login of a group may have
	ChatMaxHeld = 10       // reads one login may have open, and as many writes
)

// RoleGroup is a caller whose device has no tag and whom a group of
// customize.yaml lets in to the chat API alone.
const RoleGroup Role = "group"

// ChatSession.Status.
const (
	ChatStarting = "starting" // Claude Code is not taking messages yet
	ChatWorking  = "working"  // in a turn; a message waits for a pause in it
	ChatIdle     = "idle"     // its turn is over
	ChatAsking   = "asking"   // a dialog waits for a person at its terminal
	ChatAsleep   = "asleep"   // of a profile that keeps: no agent has it, and a message wakes it
	ChatEnded    = "ended"    // no Claude Code runs in it any more
	// A chat with a fleet agent also has:
	ChatQueued = "queued" // its message waits for a free slot (Place)
	ChatPaused = "paused" // its message waits for more than a slot (Why): the account's quota
)

// ChatSession is one session.
type ChatSession struct {
	ID      string    `json:"id"` // the same over a restart of fleetd
	Title   string    `json:"title"`
	Dir     string    `json:"dir,omitempty"`
	Profile string    `json:"profile,omitempty"` // of a chat with a fleet agent, which has no dir
	Subject string    `json:"subject,omitempty"` // of a chat with a fleet agent: the app's own key
	Place   int       `json:"place,omitempty"`   // queued: 1 is next
	Why     string    `json:"why,omitempty"`     // paused: for what; else, that the answer is tried again
	Status  string    `json:"status"`
	Created time.Time `json:"created"`
	Owner   string    `json:"owner"`           // the login that started it; "operator" for one of the desk's own
	Model   string    `json:"model,omitempty"` // as asked for at its start
	// Warning is why the first message of a new session was not delivered.
	Warning string `json:"warning,omitempty"`
	// Existing, of a start's answer: per_subject lets no other be, and this one was there.
	Existing bool `json:"existing,omitempty"`

	Devpod *devpods.State `json:"devpod,omitempty"` // of a chat that runs in one (docs/DEVPODS.md)

	Kind     string        `json:"kind,omitempty"`     // Kind*
	Settings *ChatSettings `json:"settings,omitempty"` // left out while they are not known
	Project  string        `json:"project,omitempty"`  // a lead's
	// Workspace is where the desk has it: of a session of kind lead or desk.
	Workspace *ChatWorkspace `json:"workspace,omitempty"`
	Last      *ChatLast      `json:"last,omitempty"`     // the last thing said, by either side
	Question  bool           `json:"question,omitempty"` // it asks something
	// Can is what the caller may do now (Can*), [] for nothing: a client reads a missing one as an older fleetd's.
	Can []string `json:"can"`
	// State is Status for a person who looks at a list: ChatWorking, ChatAsking,
	// ChatWaits (for them), ChatSleeping or ChatEnded.
	State string `json:"state,omitempty"`
	// Unread is how many answers came after what the caller has read, nil when that is not known.
	Unread *int `json:"unread,omitempty"`
	// Message, of a start, is the id of the first message.
	Message string `json:"message,omitempty"`
}

// ChatSession.State, beside ChatWorking, ChatAsking and ChatEnded.
const (
	ChatWaits    = "waiting"
	ChatSleeping = "sleeping"
)

// StateOf is the state that a status is.
func StateOf(status string) string {
	switch status {
	case ChatIdle:
		return ChatWaits
	case ChatAsleep:
		return ChatSleeping
	case ChatAsking, ChatEnded:
		return status
	}
	return ChatWorking
}

// ChatWorkspace is a workspace of the desk; Order is its place there.
type ChatWorkspace struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Order int    `json:"order"`
}

// ChatList is GET PathChat.
type ChatList struct {
	Sessions []ChatSession `json:"sessions"`
	// Undone are the caller's messages to any session that did not go, of the last day.
	Undone []QueuedMessage `json:"undone,omitempty"`
}

// ChatCreate is POST PathChat's body; Text, when set, is the first message.
type ChatCreate struct {
	Title string `json:"title,omitempty"`
	Dir   string `json:"dir,omitempty"`
	// Name starts a session of the desk by this name (desk.create), not a chat session.
	Name string `json:"name,omitempty"`
	// Folder, in place of Dir, starts one in a folder of ChatFolders; without
	// Name its name is made of what desk.create allows and Title.
	Folder string `json:"folder,omitempty"`
	// Profile starts a chat with a fleet agent, in place of Dir and Model.
	Profile string `json:"profile,omitempty"`
	Model   string `json:"model,omitempty"`
	// Effort is how hard it thinks: low, medium, high, xhigh or max. For sessions of the desk (desk.create).
	Effort string `json:"effort,omitempty"`
	Text   string `json:"text,omitempty"`
	// Files are the ids of files (PathFiles) that go with the first message.
	Files []string `json:"files,omitempty"`
	// Subject, of a chat with a fleet agent, is the app's own key for what it
	// is about ([a-z0-9._:/-], at most 80); a group's per_subject counts by it.
	Subject string `json:"subject,omitempty"`
	// ID is the client's own for this request ([a-z0-9-], 8 to 64): sent again
	// with the same text, it answers with what the first made.
	ID string `json:"id,omitempty"`
	// New, of a chat with a fleet agent without a Subject, starts one of its own beside those there are.
	New bool `json:"new,omitempty"`
}

// ChatProfiles is GET PathChatProfiles.
type ChatProfiles struct {
	Profiles []ChatProfile `json:"profiles"`
	// IDs says ChatCreate and ChatSend take a client's own ID.
	IDs bool `json:"ids"`
}

// ChatProfile is a kind of chat with a fleet agent: Open of the caller's Limit are open.
type ChatProfile struct {
	Name  string `json:"name"`
	About string `json:"about"`
	Open  int    `json:"open"`
	Limit int    `json:"limit"`
	// Devpod says that each of its chats runs in a container of its own (docs/DEVPODS.md).
	Devpod bool `json:"devpod,omitempty"`
}

// ChatPatch is PATCH PathChat + "/{id}"'s body, one of the two: a subject for a
// chat with a fleet agent that has none, or a title for one.
type ChatPatch struct {
	Subject string  `json:"subject,omitempty"`
	Title   *string `json:"title,omitempty"`
}

// PathChatRead, after PathChat + "/{id}": POST says how far the caller has read (ChatRead).
const PathChatRead = "/read"

// ChatRead is PathChatRead's body: the id of the last message that was read.
type ChatRead struct {
	Upto string `json:"upto"`
}

// ChatSend is a message to a session.
type ChatSend struct {
	Text  string   `json:"text"`
	Files []string `json:"files,omitempty"` // ids of files (PathFiles); Text may then be empty
	Fresh bool     `json:"fresh,omitempty"` // of a chat whose devpod is gone: go on from its messages alone
	ID    string   `json:"id,omitempty"`    // as ChatCreate's, for a session of any kind; one on the host has it in fleetd's memory alone, until that restarts
	// Queue says that the client knows of messages that wait (ChatSent.Queued). Without it the request
	// is held for a while, and refused when the message could not go in by then: it goes no more.
	Queue bool `json:"queue,omitempty"`
}

// ChatWaiting is the State of a message that is not with the agent yet.
const ChatWaiting = "waiting"

// ChatMessage is one message; Role is TurnUser, TurnAssistant or TurnTool. A
// tool's Text is its input, as JSON, cut when long.
type ChatMessage struct {
	ID   string    `json:"id"`
	Role string    `json:"role"`
	Text string    `json:"text"`
	Tool string    `json:"tool,omitempty"`
	Time time.Time `json:"time"`
	// Files are those that came with a message of the person's.
	Files []ChatFile `json:"files,omitempty"`
	// By is who wrote a user's message, where the session was told; Text is without that line.
	By *ChatBy `json:"by,omitempty"`
	// State is ChatWaiting, or "", in a chat with a fleet agent.
	State string `json:"state,omitempty"`
	// Stopped, of an answer that a person ended before it was whole: Text is what was said until then, or ChatStoppedText.
	Stopped *ChatStopped `json:"stopped,omitempty"`
	// Call, of a tool's use in a session, is that call as it is known here.
	Call *ToolCall `json:"call,omitempty"`
	// Question, of an agent's message, is what it asks there, and Said its words
	// without it: Text has both. Answers, of a person's, is the id of the question it answers.
	Question *ChatAsked `json:"question,omitempty"`
	Said     string     `json:"said,omitempty"`
	Answers  string     `json:"answers,omitempty"`
	// Calls are what an agent did for this answer, in order.
	Calls []ToolCall `json:"calls,omitempty"`
	// Cursor is where one goes on after it, in a page from the end (last, before).
	Cursor string `json:"cursor,omitempty"`
}

// ChatAsked is a question in a chat's history, with what became of it.
type ChatAsked struct {
	ChatQuestion
	Answered bool    `json:"answered,omitempty"`
	Closed   bool    `json:"closed,omitempty"`
	By       *ChatBy `json:"by,omitempty"`
	Answer   string  `json:"answer,omitempty"`
}

// PathChatStop, after PathChat + "/{id}": POST ends the answer that is being
// written, and nothing else (ChatStop).
const PathChatStop = "/stop"

// ChatStop answers PathChatStop: Stopped is false when no answer was being written.
type ChatStop struct {
	OK      bool `json:"ok"`
	Stopped bool `json:"stopped"`
}

// ChatStoppedText is the text of a stopped answer that has no words of its own.
const ChatStoppedText = "(Stopped.)"

// ChatStopped is who stopped an answer, and when.
type ChatStopped struct {
	By *ChatBy   `json:"by,omitempty"`
	At time.Time `json:"at"`
}

// ChatBy is a person as a chat names them; Email is absent when fleetd knows none.
type ChatBy struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

// ChatMessages is a session's messages after a cursor, oldest first. More
// says there are later ones already: ask again with Cursor.
type ChatMessages struct {
	Messages []ChatMessage `json:"messages"`
	Cursor   string        `json:"cursor"`
	Status   string        `json:"status"`
	More     bool          `json:"more,omitempty"`
	// Why, of an agent that is watched, is why there are none (AgentChat.Why).
	Why string `json:"why,omitempty"`
	// Older, of a page from the end (last, before), is the cursor to ask for
	// what is before it with (before), "" when there is nothing.
	Older *string `json:"older,omitempty"`
	// Anew says that the cursor asked with is no longer a place in this
	// session, which was cleared, or has another transcript: what one has of it
	// is to be dropped, and read again.
	Anew bool `json:"anew,omitempty"`
	// Queue is what waits for a session on fleetd's host, as it is now.
	Queue []QueuedMessage `json:"queue,omitempty"`
	// Ended are calls of messages before these that are over now.
	Ended []ToolCall `json:"ended,omitempty"`
}
