// Package work is the record of live work: items, the refs that identify
// them, notes, sessions, company boundaries and claims.
//
// KARMAX's own tables decide; a copier sends every change to GitLoom's
// /v1/state afterwards, and nothing here ever waits for GitLoom. The package
// decides facts only (the same PR, alarm, thread or task). Judgements, such
// as "is this message about that item", belong to the caller, which passes
// the answer in.
//
// Callers should depend on the smallest interface that serves them: Reader,
// Router, Owners, Notes, Folder, Boundaries or Log. Service is all of them.
package work

import (
	"context"
	"errors"
	"time"
)

// Errors a caller can test for with errors.Is. Anything else is a storage
// failure: reads still work, and the caller takes the route it took before
// work items existed.
var (
	ErrNotFound = errors.New("work: not found")
	// ErrOwned: someone else owns the item. Say why in Reason to act anyway.
	ErrOwned = errors.New("work: owned by someone else")
	// ErrStale: the caller's epoch is no longer the item's, so its result
	// belongs to an owner that has been replaced.
	ErrStale = errors.New("work: the owner has changed")
	// ErrBoundary: the two sides are not in one boundary.
	ErrBoundary = errors.New("work: different boundaries")
	// ErrNotSame: a person has said these are different work.
	ErrNotSame = errors.New("work: recorded as not the same work")
	// ErrState: the state table does not allow the move.
	ErrState = errors.New("work: not allowed in this state")
	// ErrNotGone: an alarm or fault has not passed its GoneWhen yet.
	ErrNotGone = errors.New("work: the condition has not been gone long enough")
	ErrInvalid = errors.New("work: invalid request")
	// ErrChecker: a fault's check, and nobody else, says when it is over.
	ErrChecker = errors.New("work: only the check that opened it can close it; or the operator dismisses it, in their own chat")
	// ErrOff: KARMAX_WORK is not set, so nothing is written.
	ErrOff = errors.New("work: switched off")
	// ErrInstall: another KARMAX keeps this record. Nothing is written here
	// until TakeInstall moves it.
	ErrInstall = errors.New("work: another KARMAX keeps this record")
)

// Mode is KARMAX_WORK. The zero value is off.
type Mode string

const (
	Off    Mode = "off"
	Shadow Mode = "shadow"
	On     Mode = "on"
)

// Kind is what an item is about.
type Kind string

const (
	KindWork  Kind = "work"
	KindAlarm Kind = "alarm"
	KindFault Kind = "fault"
)

// State is where an item is in its life. See Moves for the allowed changes.
type State string

const (
	Open    State = "open"
	Active  State = "active"
	Blocked State = "blocked"
	Done    State = "done"
	Folding State = "folding"
	Folded  State = "folded"
	Dropped State = "dropped"
)

// Live reports whether the work is still going on.
func (s State) Live() bool { return s == Open || s == Active || s == Blocked }

// OwnerKind is who does the work.
type OwnerKind string

const (
	Orchestrator OwnerKind = "orchestrator"
	Loop         OwnerKind = "loop"
	Task         OwnerKind = "task"
	Fleet        OwnerKind = "fleet"
	Operator     OwnerKind = "operator"
)

// How a ref came to belong to an item, and how an event was matched.
type How string

const (
	// Fact: decided by code from a system's own identifier.
	Fact How = "fact"
	// Judged: decided by a model. It joins nothing on its own until it is
	// confirmed by a person, the owner or a second independent fact.
	Judged How = "judged"
	// Confirmed: judged, then confirmed.
	Confirmed How = "confirmed"
	// Started: the event started the item.
	Started How = "new"
	// Noted: not an arrival; a line that records why a non-owner acted, or that
	// a session joined or split the item.
	Noted How = "noted"
	// Unmatched: no fact places the event. Judge, then call AttachTo or Create.
	Unmatched How = "unmatched"
	// Unsure: the model was sure the event is not new work but not which item
	// it is about. It is kept on the likeliest one and gives that item nothing:
	// no refs, no reader, no summary and no outcome, until its owner settles it.
	Unsure How = "unsure"
)

// Audience of a row nobody but the operator may be shown. A row that came
// from a chat has that chat's conversation key instead.
const AudienceOperator = "operator"

// Ref kinds.
const (
	RefPR     = "pr"
	RefAlarm  = "alarm"
	RefThread = "thread"
	RefTask   = "task"
	RefEvent  = "event"
	RefBranch = "branch"
)

// Ref is one system's own identifier for a piece of work. Build PR and branch
// refs with PRRef and BranchRef, which leave the login out.
type Ref struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	How  How    `json:"how,omitempty"`
}

// Owner is who is doing an item. An empty Kind means nobody.
type Owner struct {
	Kind     OwnerKind `json:"kind"`
	Sessions []string  `json:"sessions"`
	// Since and LeaseUntil are Unix seconds.
	Since      int64 `json:"since"`
	LeaseUntil int64 `json:"lease_until"`
	// Taken is "taken" when claimed outright, "inferred" when KARMAX worked
	// it out from what the operator did.
	Taken Taking `json:"how,omitempty"`
	// Held: the operator's lease ran out and the item is still theirs.
	Held bool `json:"held"`
}

type Taking string

const (
	Taken    Taking = "taken"
	Inferred Taking = "inferred"
)

type Helper struct {
	Session string `json:"session"`
	Role    string `json:"role"`
}

// EarlierOwners counts owners who are no longer named, and says between which
// times (Unix seconds) they lost the work.
type EarlierOwners struct {
	Count int   `json:"count"`
	From  int64 `json:"from"`
	To    int64 `json:"to"`
}

func (e *EarlierOwners) add(o EarlierOwners) {
	switch {
	case o.Count == 0:
	case e.Count == 0:
		*e = o
	default:
		*e = EarlierOwners{Count: e.Count + o.Count, From: min(e.From, o.From), To: max(e.To, o.To)}
	}
}

// OwnerMove is an owner whose item was joined into another one, by hand or by
// a change of the company map.
type OwnerMove struct {
	// Item is the item they had, and Epoch its epoch.
	Item  string `json:"item"`
	Owner Owner  `json:"owner"`
	Epoch int64  `json:"epoch"`
	// Now is the epoch of the item they own now; their old one is accepted as
	// long as that lasts. 0 means they lost the work and must be told to stop.
	Now int64 `json:"now,omitempty"`
	// Before are the epochs that led to Epoch when the work was lost: they
	// count again if the owner gets it back.
	Before []int64 `json:"before,omitempty"`
	At     int64   `json:"at"`
	// Told: MarkTold said they know.
	Told bool `json:"told,omitempty"`
}

// Lost reports an owner that was displaced rather than moved.
func (m OwnerMove) Lost() bool { return m.Now == 0 }

// Related is a visible "possibly the same" link. It never joins anything.
type Related struct {
	Item string  `json:"item"`
	P    float64 `json:"p"`
	// Event is the event the link came from, so a split can take it back.
	Event string `json:"event,omitempty"`
}

// GoneWhen is what must hold before an alarm or fault may be done. Check
// names a test the caller runs; QuietS is seconds without an event;
// Successes counts consecutive good runs.
type GoneWhen struct {
	Check     string `json:"check"`
	QuietS    int64  `json:"quiet_s"`
	Successes int    `json:"successes"`
}

type LastEvent struct {
	Ref  string `json:"ref"`
	At   int64  `json:"at"`
	What string `json:"what"`
}

// Item is one piece of work. It never carries the text of a message.
type Item struct {
	V        int      `json:"v"`
	ID       string   `json:"id"`
	Rev      int64    `json:"rev"`
	Boundary string   `json:"boundary"`
	Audience string   `json:"audience"`
	Kind     Kind     `json:"kind"`
	Title    string   `json:"title"`
	Status   State    `json:"status"`
	Severity string   `json:"severity"`
	Count    int      `json:"count"`
	Epoch    int64    `json:"epoch"`
	Owner    Owner    `json:"owner"`
	Helpers  []Helper `json:"helpers"`
	Watching []string `json:"watching"`
	Refs     []Ref    `json:"refs"`

	Related []Related `json:"related"`
	NotSame []string  `json:"not_same"`
	// JoinedInto is the item this one was joined to; calls naming this item
	// act on that one.
	JoinedInto string `json:"joined_into"`
	// Moved: the map put this work in another boundary. JoinedInto leads
	// there, and nothing of what it said is left here.
	Moved bool `json:"moved,omitempty"`
	// Arrival is where its first event came in.
	Arrival Arrival `json:"arrival,omitzero"`
	// OwnerMoves are the latest owners a join displaced or moved.
	OwnerMoves []OwnerMove `json:"owner_moves,omitempty"`
	// Lapsed is the turn or loop run a sweep last let go of the item for, as
	// long as nobody owns it and nothing that named it was told. A join that
	// gives it an owner first turns it into a lost OwnerMove.
	Lapsed *OwnerMove `json:"lapsed,omitempty"`
	// Earlier are the owners who lost the work and no longer fit there.
	Earlier EarlierOwners `json:"earlier_owners,omitzero"`

	NextStep   string    `json:"next_step"`
	WaitingFor string    `json:"waiting_for"`
	Outcome    string    `json:"outcome"`
	Summary    string    `json:"summary"`
	GoneWhen   GoneWhen  `json:"gone_when"`
	LastEvent  LastEvent `json:"last_event"`
	WriteID    string    `json:"write_id"`

	// The rest is Unix seconds. PurgeAfter is 0 while the work is live.
	CreatedAt  int64 `json:"created_at"`
	UpdatedAt  int64 `json:"updated_at"`
	ClosedAt   int64 `json:"closed_at,omitempty"`
	PurgeAfter int64 `json:"purge_after,omitempty"`
	// DeadOwners counts owners in a row that died holding the item.
	DeadOwners int `json:"dead_owners,omitempty"`
	// DeadTurns are those of them that were turns or loop runs.
	DeadTurns int `json:"dead_turns,omitempty"`
	// Told: MarkTold said somebody knows its last owner died.
	Told bool `json:"told,omitempty"`
	// ClosedBy is the event that finished the item, if one did.
	ClosedBy string `json:"closed_by,omitempty"`
	// Dismissed: the operator does not want to hear of this fault.
	Dismissed *Dismissal `json:"dismissed,omitempty"`
}

// Dismissal is the operator's word that a fault may be left. Reason is theirs.
// Until 7 days later the fault stays dropped however often it is seen, unless
// it is Worse than Severity.
type Dismissal struct {
	At       int64  `json:"at"`
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
}

// Status is what GET /api/work/status answers. It needs no database.
type Status struct {
	Mode Mode `json:"mode"`
	// Claims is KARMAX_WORK_CLAIMS: whether ownership is enforced. While it is
	// false owners are recorded, and anyone may change an item.
	Claims bool `json:"claims"`
	// Degraded: the last write failed. Reads still work.
	Degraded bool   `json:"degraded"`
	Reason   string `json:"reason,omitempty"`
	// The copy to GitLoom, as of the copier's last pass. StuckSince is when
	// the oldest failure still going on began, 0 for none; an hour is a fault.
	Pending int `json:"pending"`
	// OtherInstall is the KARMAX that keeps this record instead; while it is
	// set nothing is written here. See TakeInstall.
	OtherInstall string `json:"other_install,omitempty"`
	StuckSince   int64  `json:"stuck_since,omitempty"`
	// StuckWhy is the last error while StuckSince is set, if one is known.
	StuckWhy string `json:"stuck_why,omitempty"`
	// CopyWaits: this GitLoom has no /v1/state yet; asked again hourly.
	CopyWaits bool `json:"copy_waits,omitempty"`
	// ComparePending: the two sides have yet to be compared since the start,
	// an outage or a failed comparison. Rows are sent meanwhile.
	ComparePending bool `json:"compare_pending,omitempty"`
	// Quarantined rows were refused for good. Quarantine names the first few
	// and why; they block nothing else.
	Quarantined int      `json:"quarantined"`
	Quarantine  []string `json:"quarantine,omitempty"`
}

// Query selects items; zero fields do not filter. Newest activity first.
type Query struct {
	Boundary string
	States   []State // empty means the live ones; use AllStates for every one
	Kind     Kind
	Owner    OwnerKind
	Session  string // owned by this session
	Limit    int    // default 100
}

// EventLine is one event of an item. What is a short label, never the text.
type EventLine struct {
	EventID  string  `json:"event_id"`
	Item     string  `json:"item"`
	At       int64   `json:"at"`
	What     string  `json:"what"`
	How      How     `json:"how"`
	Via      Ref     `json:"via"` // the ref that matched it, if one did
	P        float64 `json:"p,omitempty"`
	Audience string  `json:"audience"`
	Delivery string  `json:"delivery"`
}

// Delivery states of an event.
const (
	DeliveryPending   = "pending"
	DeliveryDelivered = "delivered"
	DeliveryFailed    = "failed"
)

type Reader interface {
	Status() Status
	// Get returns the item itself, even when it was joined into another.
	Get(ctx context.Context, id string) (Item, error)
	// View is the item as one chat may see it: its own events, the status and
	// the kind of owner. ErrNotFound means the item has nothing of that chat.
	// Audience "" or AudienceOperator sees what Get answers.
	View(ctx context.Context, id, audience string) (Item, error)
	List(ctx context.Context, q Query) ([]Item, error)
	// Lookup finds the item a ref belongs to within one boundary, following
	// joins. A ref that is only judged is returned with How Judged.
	Lookup(ctx context.Context, boundary string, ref Ref) (Item, How, error)
	// Events are the item's newest events, newest first. An audience other
	// than "" or AudienceOperator sees only its own chat's events.
	Events(ctx context.Context, id, audience string, limit int) ([]EventLine, error)
}

// Arrival is where an event came in, as keys of the boundary map: build them
// with AccountKey, OwnerKey, ChatKey and DirKey. More than one key at a level
// is fine; two that map to different boundaries mean unknown.
type Arrival struct {
	Chats    []string `json:"chats,omitempty"`
	Accounts []string `json:"accounts,omitempty"`
	// Owners own the source's object: a PR's repository owner, an alarm's
	// account. They count only when ObjectIsEvent.
	Owners []string `json:"owners,omitempty"`
	// ObjectIsEvent: the object itself is the event (a GitHub notification,
	// an alarm), so its owner decides before the chat or the login.
	ObjectIsEvent bool `json:"object_is_event,omitempty"`
}

// Mention is an object the event talks about but is not about. It never sets
// a boundary, and is ignored unless Owners map to the arrival's boundary.
type Mention struct {
	Ref    Ref
	Owners []string
}

// Event is one arrival to place on an item. It carries identifiers and
// labels only; never put a message's text in Title or What.
type Event struct {
	ID      string // stable, so a redelivery resolves to the same item
	Arrival Arrival
	// Refs identify the event's own object: its PR, alarm, thread or task.
	Refs     []Ref
	Mentions []Mention
	Kind     Kind // default KindWork
	Title    string
	What     string
	Severity string
	Audience string // default AudienceOperator
	At       time.Time
	// Outcome is set when the event itself proves the work finished (the PR
	// was merged). Such an event never reopens an item.
	Outcome string
	// Quiet leaves a finished item finished: the event is only noted on it.
	Quiet    bool
	GoneWhen GoneWhen // for a new alarm or fault
	// Related become visible links on whichever item the event lands on: the
	// other items it is probably about too.
	Related []Related
	// Said is kept beside the event's own refs, for who tells the state.
	Said *Said
}

// Said is what a tracker's event says of the state of the thing it is about.
type Said struct {
	At      int64  `json:"at,omitempty"`    // by the tracker's own clock, in seconds; 0: it gave none
	State   string `json:"state,omitempty"` // where the event's What does not tell it
	Checked bool   `json:"checked"`         // it proved with a secret that the tracker sent it
}

// SaidRef is a ref as an event keeps it, with what the event said of it.
type SaidRef struct {
	Ref
	Said *Said `json:"said,omitempty"`
}

// Placed says where an event went.
type Placed struct {
	Boundary string
	// How is Unmatched when no fact decided; Item is then empty.
	How  How
	Item Item
	// Created and Reopened describe what happened to Item.
	Created  bool
	Reopened bool
	// Suggested are items a judged ref of this event points to.
	Suggested []string
	// Repeat: this event id was placed before; nothing changed.
	Repeat bool
}

type Router interface {
	// Attach places an event by fact alone. If How is Unmatched the caller
	// judges and calls AttachTo or Create; nothing was written.
	Attach(ctx context.Context, ev Event) (Placed, error)
	// AttachTo joins an event to a chosen item on a judgement with
	// probability p. It refuses across boundaries (ErrBoundary), inside an
	// island unless both came from one chat, and where a person has split
	// them or the event is about another PR or alarm than the item is
	// (ErrNotSame). Refs it brings are Judged.
	AttachTo(ctx context.Context, ev Event, item string, p float64) (Placed, error)
	// Create starts an item for an event, or joins the one that appeared by
	// fact in the meantime. related, like ev.Related, become visible links.
	Create(ctx context.Context, ev Event, related []Related) (Placed, error)
	// Confirm turns a judged ref into one that joins. by is recorded.
	Confirm(ctx context.Context, item string, ref Ref, by Actor) (Item, error)
	// Join drops item from and moves its refs, events and notes to into.
	// by.Epoch, if set, is that of from. If both were owned, into's owner keeps
	// the work unless from's is the operator, and the other is displaced; if
	// only from was, its owner moves along. OwnerMoves of the answer names
	// them, and Sweep lists the displaced until MarkTold.
	Join(ctx context.Context, from, into string, by Actor) (Item, error)
	// Split moves an event, the refs it brought and everything that came
	// through them to a new item, and records that the two are not the same.
	Split(ctx context.Context, item, eventID string, by Actor) (Item, error)
	// SetDelivery records whether an event reached the owner.
	SetDelivery(ctx context.Context, eventID, delivery string) error
	// AttachUnsure keeps an event on a live item as Unsure. It refuses where
	// AttachTo does, and on an item that is not live (ErrState).
	AttachUnsure(ctx context.Context, ev Event, item string, p float64) (Placed, error)
	// Settle decides an Unsure event of item: into item itself keeps it there
	// as judged, into another live item moves it there, and "" splits it off
	// to a new item. It answers the item the event is on afterwards.
	Settle(ctx context.Context, item, eventID, into string, by Actor) (Item, error)
}

// Actor is who is calling. Session is required except for the operator: a
// task's or fleet job's id, or the Claude session.
type Actor struct {
	Kind    OwnerKind `json:"kind"`
	Session string    `json:"session"`
	// Epoch is the item's epoch when the actor began. 0 skips the check.
	Epoch int64 `json:"epoch,omitempty"`
	// Reason lets someone who is not the owner act, and is recorded.
	Reason string `json:"reason,omitempty"`
	// Signed: the caller's token proves that this session is who calls. No
	// request can say so itself.
	Signed bool `json:"-"`
}

type Claim struct {
	Item  string
	By    Actor
	Taken Taking        // default Taken
	Lease time.Duration // default by owner kind, see Lease; at most 24 h
}

// Claimed is a claim's answer. When Won is false, Item.Owner is who has it.
type Claimed struct {
	Won bool `json:"won"`
	// Previous is the owner that lost the item to this claim, to be told.
	Previous *Owner `json:"previous,omitempty"`
	Item     Item   `json:"item"`
}

// Change edits an item; nil fields stay as they are.
type Change struct {
	Status     *State // Active or Blocked
	WaitingFor *string
	NextStep   *string
	Summary    *string
	Severity   *string
	Watch      string  // add this session to Watching
	Help       *Helper // add or change a helper
}

// Finish records an outcome. An alarm or fault also has to pass GoneWhen.
type Finish struct {
	Item    string
	By      Actor
	Outcome string
	// Fact: a system says so (the PR is merged); ownership is not checked.
	Fact bool
	// CheckPassed and Successes answer the item's GoneWhen.
	CheckPassed bool
	Successes   int
}

// Beat says a session is alive. It renews the lease of what it owns; one of
// the operator's sessions renews everything the operator owns and not held.
type Beat struct {
	Session   string    `json:"session"`
	Kind      OwnerKind `json:"kind"`
	Directory string    `json:"directory"`
	Remote    string    `json:"remote"`
	Branch    string    `json:"branch"`
	Head      string    `json:"head"`
	Boundary  string    `json:"boundary"` // default: from Directory and Remote
	Ended     bool      `json:"ended"`
}

type Session struct {
	Beat
	Items  []string `json:"items"`
	SeenAt int64    `json:"seen_at"`
}

// Liveness of an owner whose lease ran out.
type Liveness int

const (
	LifeUnknown Liveness = iota // could not ask; extended up to an hour
	Alive
	Dead
)

// Sweep is what the caller knows that this package cannot. Nil functions
// answer "unknown", which never takes work from the operator.
type Sweep struct {
	// Every is how often the caller sweeps. Three times that without a sweep
	// means the machine was asleep, and each lease that ran out meanwhile is
	// excused once. 0 stands for five minutes.
	Every time.Duration
	// Alive is asked about tasks, fleet jobs, turns and loop runs. Of a turn
	// or loop run, "unknown" means it is gone.
	Alive    func(context.Context, Item) Liveness
	Unpushed func(context.Context, Item) (unpushed, known bool)
}

// Swept lists what a sweep changed and what the caller must now do.
type Swept struct {
	// Redeliver: an orchestrator turn or loop run died; its event goes out
	// once more. A second death in a row is not redelivered.
	Redeliver []Item
	// TakenOver: a task, agent or inferred operator lease passed to the
	// orchestrator.
	TakenOver []Item
	Held      []Item
	// Stuck: three owners died in a row; blocked, tell the operator.
	Stuck []Item
	// Quiet: 14 days without an event or a change; judge finished, dropped
	// or unsure. An Update (say, a next step) keeps it off this list for
	// another 14 days.
	Quiet []Item
	// Unfolded: a crashed fold went back to Done.
	Unfolded []Item
	// Ownerless are the live items whose owner died and that nobody has taken
	// since, those just redelivered or stuck included. Every sweep lists them
	// until they are claimed or passed to MarkTold.
	Ownerless []Item
	// Displaced are the items with an owner in OwnerMoves who lost the work to
	// a join and is still to be told, on every sweep until MarkTold.
	Displaced []Item
}

type Owners interface {
	// Claim is one transaction on the item's epoch. Losing is not an error.
	// The operator beats any machine; nobody else beats an owner, whose lease
	// only Sweep ends: the machine may just have woken up.
	Claim(ctx context.Context, c Claim) (Claimed, error)
	// Release gives the item up: to the actor to, as a hand-off, or to nobody
	// when to is zero. "karmax work give" hands it to the orchestrator.
	Release(ctx context.Context, item string, by, to Actor) (Item, error)
	Update(ctx context.Context, item string, by Actor, ch Change) (Item, error)
	Finish(ctx context.Context, f Finish) (Item, error)
	// Drop closes an item nothing is owed on. reason is kept as the outcome.
	Drop(ctx context.Context, item string, by Actor, reason string) (Item, error)
	// Dismiss drops a fault though its check did not find it gone. It is the
	// operator's alone: call it only for what they approved in their own chat.
	// The fault's check cannot (ErrChecker). seen is the severity they were
	// shown: a fault that is worse by now is refused (ErrState).
	Dismiss(ctx context.Context, item, seen, reason string) (Item, error)
	Heartbeat(ctx context.Context, b Beat) (Session, error)
	Session(ctx context.Context, id string) (Session, error)
	// Sweep applies expired leases, quiet items and crashed folds.
	Sweep(ctx context.Context, s Sweep) (Swept, error)
	// MarkTold says that what a sweep listed the item for has been passed on.
	// Pass the item as it was listed: a later death or join is told again.
	MarkTold(ctx context.Context, listed Item) error
}

// Note is a fact with an expiry, purged 7 days after it.
type Note struct {
	V         int    `json:"v"`
	ID        string `json:"id"`
	Rev       int64  `json:"rev"`
	Boundary  string `json:"boundary"`
	Audience  string `json:"audience"`
	Item      string `json:"item"`
	Event     string `json:"event,omitempty"` // the event it came from
	Text      string `json:"text"`
	By        string `json:"by"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
	ExpiresAt int64  `json:"expires_at"`
	WriteID   string `json:"write_id"`
}

type NoteQuery struct {
	Boundary string // required unless Item is set
	Item     string
	// Audience "" or AudienceOperator sees all; a chat sees only its own.
	Audience string
	Limit    int // default 50
}

type Notes interface {
	// AddNote stores n; Text, ExpiresAt and one of Item or Boundary are
	// required, and at most 2,000 characters are accepted.
	AddNote(ctx context.Context, n Note) (Note, error)
	// Notes are the live ones, newest first.
	Notes(ctx context.Context, q NoteQuery) ([]Note, error)
	// ForgetNote ends a note now.
	ForgetNote(ctx context.Context, id string) error
}

type Folder interface {
	// StartFold moves Done to Folding. ErrState means someone else has it.
	StartFold(ctx context.Context, item string) (Item, error)
	// FinishFold moves Folding to Folded. Call it only after an exact read
	// shows the memory. ErrState means an event reopened the item meanwhile,
	// or the fold took over 10 minutes; the next fold updates that memory.
	FinishFold(ctx context.Context, item string) (Item, error)
}

// Mapping ties an account, repository owner, chat or directory to a boundary.
type Mapping struct {
	Ref      string `json:"ref"`
	Boundary string `json:"boundary"` // "" while unmapped
	Island   string `json:"island,omitempty"`
	SeenAt   int64  `json:"seen_at,omitempty"`
}

// Remapped is what a change of the map did to live items: old id to new. The
// old id goes on leading to the new one.
type Remapped struct {
	Mapping Mapping           `json:"mapping"`
	Items   map[string]string `json:"items"`
	// Owners were displaced or moved because their item met the same work in
	// the new boundary.
	Owners []OwnerMove `json:"owners,omitempty"`
}

type Boundaries interface {
	// Boundary is where an arrival belongs: a mapped boundary, else its
	// island. An object that is the event and has an unmapped owner gives the
	// owner's island even when the login is mapped, so that one PR never lands
	// in two boundaries. It only remembers that it was asked.
	Boundary(ctx context.Context, a Arrival) (string, error)
	// SessionBoundary is the same for a session's directory and remote.
	SessionBoundary(ctx context.Context, directory, remote string) (string, error)
	// SetMapping is for a person: a model may only propose. Everything whose
	// arrival leads elsewhere now goes there, with its owner, notes and refs,
	// and is joined to the same work if the boundary has it already.
	SetMapping(ctx context.Context, ref, boundary string) (Remapped, error)
	// PreviewMapping is what SetMapping would answer now, for asking first.
	// It changes nothing.
	PreviewMapping(ctx context.Context, ref, boundary string) (Remapped, error)
	Mappings(ctx context.Context) ([]Mapping, error)
	// Unmapped are the refs that have put events in an island.
	Unmapped(ctx context.Context) ([]Mapping, error)
}

// Receipt proves a session was given its pack.
type Receipt struct {
	Session string `json:"session"`
	Item    string `json:"item"`
	Hash    string `json:"hash"`
	State   string `json:"state"`
	At      int64  `json:"at"`
}

// Route is one shadow decision: ids and probabilities, never text.
type Route struct {
	ID       string  `json:"id"`
	EventID  string  `json:"event_id"`
	Boundary string  `json:"boundary"`
	Chosen   string  `json:"chosen"` // item id, "" for new
	P        float64 `json:"p"`
	How      How     `json:"how"`
	Model    string  `json:"model"`
	At       int64   `json:"at"`
	Verdict  string  `json:"verdict"` // a person's mark: "", "right" or "wrong"
}

type Log interface {
	AddReceipt(ctx context.Context, r Receipt) error
	// Receipts of one session, newest first.
	Receipts(ctx context.Context, session string, limit int) ([]Receipt, error)
	AddRoute(ctx context.Context, r Route) (Route, error)
	// Routes are newest first; unmarked limits them to those without a verdict.
	Routes(ctx context.Context, unmarked bool, limit int) ([]Route, error)
	MarkRoute(ctx context.Context, id, verdict string) error
}

// Service is the whole record. New returns the stored one and
// worktest.New an in-memory one.
type Service interface {
	Reader
	Router
	Owners
	Notes
	Folder
	Boundaries
	Log
	// TakeInstall makes this KARMAX the one that keeps the record; the other
	// is refused from then on. It is the operator's to ask for. It happens
	// when GitLoom is next reached.
	TakeInstall(ctx context.Context) error
	// AsChecker is the same record for the check that opens and closes
	// KARMAX's own faults: no other caller can close those items or place
	// events on SelfAccount.
	AsChecker(check string) Service
}
