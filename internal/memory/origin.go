package memory

import "strings"

// origin is what the record of a fact says of where it is from, as far as it
// matters for who may be told: a record that says less than it seems to is
// originUnknown.
type origin int

const (
	originUnknown   origin = iota
	originDirect           // a chat that is not known to be of several people
	originScheduled        // a loop or a timer, which may write down what it read anywhere
	originKnown            // before several people, or typed by the operator as a correction
)

// CorrectionChannel is the channel of what the operator typed as the new text of
// a memory, which is no chat.
const CorrectionChannel = "correction"

// The channels that say something without a chat. Any other says too little: two
// chats that were made one kept their channel only, and what moved or was
// imported without a record has a channel too.
var (
	knownAlone  = map[string]bool{CorrectionChannel: true}
	directAlone = map[string]bool{"app": true, "voice": true} // the operator alone with KARMAX
	timed       = map[string]bool{"timer.fired": true, "scheduler.job": true}
	noOrigin    = map[string]bool{"memory-move": true, "memingest": true, "forget": true, "open": true}
)

func (s Source) origin() origin {
	switch {
	case s.apart(), directAlone[s.Channel]:
		return originDirect
	case s.Unsure:
		return originUnknown
	case s.Mixed, s.Chat != "", s.Conversation != "", knownAlone[s.Channel]:
		return originKnown
	case noOrigin[s.Channel]:
		return originUnknown
	case timed[s.Channel], strings.HasPrefix(s.Channel, "loop:"),
		s.Channel != "" && s.Operator && s.At.IsZero(): // Internal, with the name of a loop
		return originScheduled
	}
	return originUnknown
}

// AfterFact is s, the source of a new text that also says what a fact of the
// source old says: it is no better known, and no less apart, than that.
func (s Source) AfterFact(old Source) Source {
	switch old.origin() {
	case originDirect:
		s.Apart = true
	case originUnknown, originScheduled:
		s.Unsure = true
	}
	return s
}
