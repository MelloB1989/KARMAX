package fleetapi

import "time"

// EventQueue is in a session's stream: a ChatQueue, all of it, whenever it changes.
const EventQueue = "queue"

// ChatQueue is what waits for a session, in the order in which it goes in,
// and of the caller's own what did not go in the last day.
type ChatQueue struct {
	Messages []QueuedMessage `json:"messages"`
}

// QueuedMessage is one message of the queue. Its ID stays when the transcript
// has it: a ChatMessage with the same ID is this message.
type QueuedMessage struct {
	ID      string    `json:"id"`
	Session string    `json:"session"`
	Text    string    `json:"text"`
	Files   []string  `json:"files,omitempty"` // their names
	Time    time.Time `json:"time"`
	By      *ChatBy   `json:"by,omitempty"`
	// Mine: the caller wrote it, and alone may take it back. Client is then the id they sent it with.
	Mine   bool   `json:"mine,omitempty"`
	Client string `json:"client,omitempty"`
	// State is one of the Queue... below, Why one of the Why....
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
	// Place is 1 for the next one to go in, and absent for one that waits no more.
	Place int `json:"place,omitempty"`
	// Out says that the caller may take it out of the session's input box, where it stands and was not sent:
	// POST …/messages/{id}/out. An admin sees such a message of another's too, also once it is unsure.
	Out bool `json:"out,omitempty"`
	// NoOut is why it stands there and the caller, who may take it out, cannot now: one of the NoOut constants.
	NoOut string `json:"no_out,omitempty"`
	// Holds is who wrote the message that stands in the input box and was not sent, so that this one waits.
	Holds *ChatBy `json:"holds,omitempty"`
}

// QueuedMessage.State.
const (
	QueueWaiting = "waiting" // it can be taken back
	QueueGoing   = "going"   // it is being typed in, and cannot
	QueueSent    = "sent"    // Claude Code has it, and its transcript does not yet
	QueueExpired = "expired" // it waited for as long as a message may, and did not go
	QueueRefused = "refused" // it did not go: Why
	QueueUnsure  = "unsure"  // nobody can tell whether it arrived; it is not sent again by itself
)

// QueuedMessage.Why.
const (
	WhyBehind   = "behind"   // others are before it
	WhyBox      = "box"      // words stand in the input box at the terminal: somebody's there, or the message of Holds
	WhyAsks     = "asks"     // a question or a dialog is open
	WhyStarting = "starting" // the session is still starting
	WhyScreen   = "screen"   // no input box of Claude Code's is on the screen
	WhyStands   = "stands"   // it is in the input box itself, and not sent yet
	WhyRights   = "rights"   // waiting: they cannot be read now; refused: the writer has none here any more
	WhyOver     = "over"     // refused: the session is over
	WhyDevice   = "device"   // refused: the tailnet does not know the device it was written on any more
	WhyOut      = "out"      // refused: an admin took it out of the input box
	WhyFiles    = "files"    // waits, for 10 minutes at most, then refused: a file of it cannot be had
	WhyFleet    = "fleet"    // fleetd could not do it, and tries again
)

// ChatSent answers a message to a session on fleetd's host: Queued says that
// it waits, which only a client that asked for it (ChatSend.Queue) is told.
type ChatSent struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"` // its QueuedMessage.ID
	Queued  bool   `json:"queued,omitempty"`
	Why     string `json:"why,omitempty"`
	Place   int    `json:"place,omitempty"`
}

// How many messages may wait for a session, of one person and of all.
const (
	ChatQueueMine = 5
	ChatQueueAll  = 20
)

// Why a message cannot be taken out of the input box now, but at the terminal.
const (
	NoOutTerminal = "terminal" // somebody is at the terminal who may type
	NoOutPart     = "part"     // the box does not show it whole and alone
	NoOutScreen   = "screen"   // the box cannot be seen, or does not have it any more
	NoOutWords    = "words"    // fleetd was started anew, and does not know its exact words: it has files
)

// CodeTakenBack is the code, next to error, of the 409 to a message whose id
// was taken back or put away by its writer: it does not go under that id again.
const CodeTakenBack = "taken_back"
