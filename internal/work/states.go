package work

import (
	"slices"
	"strings"
	"time"
)

// Move is one row of the state table.
type Move struct {
	From, To State
	When     string
}

// Moves is every change of state there is. "" as From is a new item.
var Moves = []Move{
	{"", Open, "an event, claim or fault matches no item"},
	{Open, Active, "claimed"},
	{Active, Open, "the owner let go"},
	{Blocked, Open, "the owner let go"},
	{Active, Blocked, "waiting; waiting_for says for what"},
	{Blocked, Active, "no longer waiting"},
	{Open, Blocked, "three owners died in a row"},
	{Open, Done, "outcome recorded"},
	{Active, Done, "outcome recorded"},
	{Blocked, Done, "outcome recorded"},
	{Open, Dropped, "nothing is owed, or joined"},
	{Active, Dropped, "nothing is owed, or joined"},
	{Blocked, Dropped, "nothing is owed, or joined"},
	{Done, Dropped, "not worth keeping, or joined"},
	{Folded, Dropped, "joined"},
	{Done, Folding, "being written to memory"},
	{Folding, Folded, "the memory was read back"},
	{Folding, Done, "the fold crashed"},
	{Folding, Open, "an event arrived during the fold"},
	{Done, Open, "the same ref returned within 14 days"},
	{Folded, Open, "the same ref returned within 14 days"},
	{Dropped, Open, "the same ref returned within 14 days"},
}

var moves = func() map[[2]State]bool {
	m := map[[2]State]bool{}
	for _, v := range Moves {
		m[[2]State{v.From, v.To}] = true
	}
	return m
}()

// CanMove reports whether the table allows a change. Staying put is allowed.
func CanMove(from, to State) bool { return from == to || moves[[2]State{from, to}] }

// AllStates is every state, for Query.States.
var AllStates = []State{Open, Active, Blocked, Done, Folding, Folded, Dropped}

var (
	liveStates = []State{Open, Active, Blocked}
	liveNames  = []string{string(Open), string(Active), string(Blocked)}
	ownerKinds = []string{string(Orchestrator), string(Loop), string(Task), string(Fleet), string(Operator)}
)

const (
	day          = 24 * time.Hour
	reopenWithin = 14 * day
	quietAfter   = 14 * day
	keepClosed   = 30 * day
	// dismissedFor is how long a dismissed fault stays away when it is seen
	// again no worse than it was.
	dismissedFor = 7 * day
	// keepDone is for work nobody writes to memory. Its copy in GitLoom goes
	// at the same time, or the daily comparison would bring it back.
	keepDone = 180 * day
	// maxLease bounds every lease from now, so that one taken while the clock
	// was ahead ends within a day of it being right again.
	maxLease = day
	// sweepGap is how long without a sweep means this machine was asleep, when
	// the caller does not say how often it sweeps.
	sweepGap    = 15 * time.Minute
	foldTimeout = 10 * time.Minute
	// lifeUnknownGrace is how long past its lease an owner is kept when
	// nobody can say whether it is alive.
	lifeUnknownGrace = time.Hour
	noteKept         = 7 * day
	sessionKept      = 7 * day
	maxDeadOwners    = 3
	// defaultClear is an alarm's or fault's quiet time when none was given.
	defaultClear = time.Hour
)

// Lease is how long an owner of this kind keeps an item without a sign of
// life.
func Lease(k OwnerKind) time.Duration {
	switch k {
	case Operator:
		return 2 * time.Hour
	case Task, Fleet:
		return 30 * time.Minute
	default:
		return 10 * time.Minute
	}
}

// severities are the words that have an order, the mildest first.
var severities = []string{"low", "medium", "high", "critical"}

// Worse reports whether a is a graver severity than b. A word without an order
// is never worse, and anything with one is worse than none.
func Worse(a, b string) bool {
	rank := func(s string) int { return slices.Index(severities, strings.ToLower(strings.TrimSpace(s))) }
	return rank(a) > rank(b)
}
