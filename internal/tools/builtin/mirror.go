package builtin

import "sync"

const (
	MirrorNotification = "notification"
	MirrorApproval     = "approval"
)

// MirrorEvent is an operator-facing item that already reached the phone app.
type MirrorEvent struct {
	Kind  string
	Title string
	Body  string
	// Keep is the start of Body that is always shown whole, however long the
	// rest is: how to answer, and until when.
	Keep       string
	Source     string
	ProposalID string
	// Summary and Action are an approval's own text, whole, for whoever
	// must judge it (the hard-floor classifier); Body is them joined for
	// display.
	Summary string
	Action  string
	// Floor names the hard-floor rule an approval falls under, when whoever
	// raised it said so. Empty means unknown, not "not on the floor".
	Floor string
	// Urgent marks a notification whoever raised it judged cannot wait.
	Urgent bool
	// Critical marks a notification that must reach the operator even in
	// their quiet hours: something down in production, a security matter,
	// something that will not wait for morning. It implies Urgent.
	Critical bool
	// Push tells the operator's phone an approval is waiting. The observer
	// calls it when the approval does wait for them; one the operating
	// policy clears needs no one, and is not announced.
	Push func()
}

var (
	mirrorMu   sync.RWMutex
	mirrorHook func(MirrorEvent)
)

// SetMirrorHook installs the single observer of operator notifications and approvals.
func SetMirrorHook(fn func(MirrorEvent)) {
	mirrorMu.Lock()
	mirrorHook = fn
	mirrorMu.Unlock()
}

// notifyMirror hands ev to the observer, and reports whether there was one.
func notifyMirror(ev MirrorEvent) bool {
	mirrorMu.RLock()
	fn := mirrorHook
	mirrorMu.RUnlock()
	if fn != nil {
		fn(ev)
	}
	return fn != nil
}
