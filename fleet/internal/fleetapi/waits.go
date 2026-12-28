package fleetapi

import "time"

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
}

// Bare is w for who may see that an agent waits, but not on whom or what.
func (w *Waits) Bare() *Waits {
	if w == nil {
		return nil
	}
	text := w.Text
	if w.Why == WaitAsks {
		text = "asks something"
	}
	return &Waits{Why: w.Why, Since: w.Since, Text: text}
}
