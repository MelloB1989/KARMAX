// Package workroute decides which piece of work an event belongs to.
//
// Facts are decided in code (facts.go), judgements by the decision model
// (ask.go), and every decision is stored with its event before it is applied
// (router.go), so a retry, a crash or a replay gives the same answer. The
// record itself is internal/work's.
//
// It logs and stores ids, labels and probabilities, never a message's text.
package workroute

import "time"

// Policy is every number routing depends on. They were tuned together, on one
// week of real messages, for one model version and one wording of the
// question; change one and the rest need measuring again.
type Policy struct {
	Shortlist          int
	Join               float64
	JoinJustBefore     float64
	JustBefore         time.Duration
	Near               float64
	LinkOthers         float64
	Link               float64
	Reopen             float64
	QuoteFact          time.Duration
	Idle               time.Duration
	CloseChats         bool
	CloseAfterMessages int
	CloseAfterQuiet    time.Duration

	// The rules below are off in Tuned; each is measured on its own first
	// (cmd/routecuts has a flag for every one).
	//
	// Context shows the model the chat's previous messages and, per item,
	// whether and how long ago it holds a message of this chat.
	Context bool
	// ChatText reads a chat event's words where the text field lacks them,
	// and says that there are none instead of showing the header.
	ChatText bool
	// QuoteIDFact: a reply that names a message already on an item joins it
	// as a fact, whatever the age of the quote, while the item is live and
	// the sender verified. Quoted words without the id stay a hint.
	QuoteIDFact bool
	// Sticky: in one chat, a message goes to the item whose last message of
	// that chat is at most this old, unless the model clearly puts another
	// item or a new one ahead. 0 is off.
	Sticky time.Duration
	// NoAskSystem: system events (CI, monitoring, webhooks without people's
	// words) are never asked about; facts join them or they stay alone.
	NoAskSystem bool
	// Unsure: "not new, not sure which". When the model puts a new item below
	// UnsureNew and no candidate reaches its cut, a message whose likeliest
	// candidate is a live item of its own chat, with a message of that chat at
	// most UnsureWithin old, is kept on that item as unsure instead of
	// starting a third one. Never for an unsigned sender or a system's object.
	// It gives the item nothing until the owner settles it (internal/work).
	Unsure       bool
	UnsureNew    float64
	UnsureWithin time.Duration
	// StickyUnsureWords: a Sticky join of a message with at least this many
	// words that shares no rare word with the item is kept as unsure: it may
	// be a new matter. 0 is off.
	StickyUnsureWords int
	// OldAfter: one place of the shortlist is kept for an item whose last
	// message is older than this, when the message names its number, a rare
	// word of its title or a person only it has. 0 is off.
	OldAfter time.Duration
}

const (
	// Shortlist: with the cuts below, 12 candidates found 75% of follow-ups in
	// a test week and 6 found 70%.
	Shortlist = 12

	// Join: at 0.86 the unseen weeks missed 41% of follow-ups. At 0.84, with
	// JoinJustBefore, they missed 26% and joins stayed 96% right.
	Join = 0.84

	// JoinJustBefore is the cut when the item holds the message just before
	// this one in the same chat, at most JustBefore earlier. Of 44 such joins
	// under 0.84, 40 were right and none was clearly another topic.
	JoinJustBefore = 0.70
	JustBefore     = 2 * time.Minute

	// Near: identical requests move by 0.02 and at most 0.13, so 5 to 6% of
	// them cross a cut within five runs. Asking twice more this close to it
	// and taking the median cut that to 3%, at 1.15 calls a decision.
	Near = 0.04

	// LinkOthers: a message about two things joined one item, and the other,
	// at 0.88 to 0.96, was left with nothing. Every such item gets a link.
	LinkOthers = 0.86

	// Link: of the follow-ups that wrongly opened a new item, 78% scored at
	// least this for some item, so the new one shows where it may belong.
	Link = 0.50

	// Reopen: a message that needs finished work taken up again, at least this
	// surely, opens it. Not measured yet; over a half, because opening erases
	// the outcome and a message left on a finished item is still seen there.
	Reopen = 0.60

	// QuoteFact: quotes up to 6 hours old joined rightly in 76 of 76 cases. A
	// day-old quote is often a way to start something else, so it is a hint.
	QuoteFact = 6 * time.Hour

	// Idle: items without an event for longer are not offered. Seven days
	// instead of three found 1 point more.
	Idle = 72 * time.Hour

	// CloseChats closes a chat item to judged joins after CloseAfterMessages
	// messages or CloseAfterQuiet without one; the next message starts an item
	// linked to it. Long chat items wander: of those with 13 or more messages,
	// 7 in 20 still were about what they began with. Off, because neither
	// number has been measured on real messages.
	CloseChats         = false
	CloseAfterMessages = 12
	CloseAfterQuiet    = 4 * time.Hour

	// ContextMessages is how many earlier messages of the chat Context shows.
	ContextMessages = 3
	// StickyClear is how low the model must put the sticky item, having chosen
	// a new one, for a message not to go to it. Not measured yet.
	StickyClear = 0.25

	// UnsureNew and UnsureWithin are guesses made on the very answers the rule
	// was found on: of 90 messages asked about that still became new items,
	// they would have put 28 more right, 5 wrong and 22 not certain.
	UnsureNew    = 0.30
	UnsureWithin = 30 * time.Minute
	// StickyUnsureWords: of 160 joins by Sticky, 119 were surely right and 24
	// maybe; the long ones that share no rare word are the doubtful ones.
	StickyUnsureWords = 8
	// OldAfter: 17 follow-ups were missed because their item, over 17 hours
	// old, was not offered or was cut off.
	OldAfter = 12 * time.Hour
)

// Tuned is the policy the constants describe.
var Tuned = Policy{Shortlist: Shortlist, Join: Join, JoinJustBefore: JoinJustBefore, JustBefore: JustBefore, Near: Near,
	LinkOthers: LinkOthers, Link: Link, Reopen: Reopen, QuoteFact: QuoteFact, Idle: Idle,
	CloseChats: CloseChats, CloseAfterMessages: CloseAfterMessages, CloseAfterQuiet: CloseAfterQuiet}

// The account is shared with screening, which matters more.
const (
	// CallsPerDay bounds the calls of one UTC day. A busy week of 2,650 events
	// needs about 450 calls a day at 1.15 a decision, so this is twice that.
	// Past it, events are placed by facts alone.
	CallsPerDay = 1000
	// reaskPercent and objectPercent are where two kinds of question stop, so
	// that messages always have calls left: events the model missed earlier,
	// and objects, which can only be linked.
	reaskPercent  = 50
	objectPercent = 30
	// ReaskEvery is the pace at which missed events are asked about again.
	ReaskEvery = 10 * time.Second
)

// What the numbers above do not cover.
const (
	askTimeout = 6 * time.Second
	extraAsks  = 2
	// poolSize is how many open items of a boundary are scored for the shortlist.
	poolSize = 200
	// wordsPerItem is how many of an item's newest events are read back, and
	// shownPerItem how many of them the model sees, besides the first one.
	wordsPerItem = 12
	shownPerItem = 4
	// quoteWindow is how many of a chat's messages a quoted text is looked for in.
	quoteWindow = 200
)
