package fleetapi

import (
	"cmp"
	"time"
)

// Why an idle agent still has a task open (Waits.Why). A client that does not
// know a word shows the agent as waiting, as before there were any.
const (
	WaitAsks     = "asks"     // it asked something, or its last report says it needs something
	WaitReported = "reported" // its last word is a report, and nothing was sent after it
	WaitSilent   = "silent"   // it stopped without a report since the last message to it
)

// Waits says what stands between an idle agent and the end of its task. Its
// state is "waiting" whichever it is, which older clients know.
type Waits struct {
	Why   string    `json:"why"`
	Since time.Time `json:"since,omitzero"`
	// Text is Why in plain words, for people.
	Text string `json:"text"`
	// Of is who it asks.
	Of string `json:"of,omitempty"`
	// Closes is when fleetd closes the task by itself; zero when it will not,
	// and then Open may say why.
	Closes time.Time `json:"closes,omitzero"`
	Open   string    `json:"open,omitempty"`
	// OpenBare is Open without the names of others.
	OpenBare string `json:"-"`
}

// WaitsReader is who reads a Waits. The zero one sees the agent alone.
type WaitsReader struct {
	All  bool              // the operator's side: everything
	Task bool              // may see the task it is about
	Own  func(string) bool // says a name is the reader's own
}

// For is what a reader may know of w. It alone decides that, for the roster,
// the board, the snapshot and the reminders: who sees only the agent sees that
// it waits; who sees its task also why it stays open; and whom the agent asks
// or talks with only the operator's side, and the one it asks.
func (w *Waits) For(r WaitsReader) *Waits {
	if w == nil || r.All {
		return w
	}
	out := *w
	if w.Why == WaitAsks && !(r.Task && r.Own != nil && w.Of != "" && r.Own(w.Of)) {
		out.Of, out.Text = "", "asks something"
	}
	if !r.Task {
		return &Waits{Why: w.Why, Since: w.Since, Text: out.Text}
	}
	if w.Open != "" {
		out.Open = cmp.Or(w.OpenBare, "something of it is not finished")
		out.OpenBare = out.Open
	}
	return &out
}

// Bare is w for who may see that an agent waits, but not on whom or what.
func (w *Waits) Bare() *Waits { return w.For(WaitsReader{}) }
