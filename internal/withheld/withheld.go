// Package withheld keeps words that only one message may carry out of every
// other thing KARMAX writes: what it sends, stores, publishes or logs. The
// words are an approval's code, which only the message that asks for that
// approval may show, and which must be in nothing a session can read.
//
// One process has one Keeper; with none set, nothing is withheld.
package withheld

import (
	"errors"
	"sync/atomic"
)

// Keeper knows the words withheld now.
type Keeper interface {
	// Mask is text with every withheld word masked, for what is stored,
	// published or logged.
	Mask(text string) string
	// Out is text as it may be sent: unchanged when it is the one message
	// allowed to carry the words in it, else with them masked; named reports
	// that a word was masked.
	Out(text string) (out string, named bool)
}

type holder struct{ k Keeper }

var keeper atomic.Pointer[holder]

// Set makes k the process's Keeper; nil sets none.
func Set(k Keeper) {
	if k == nil {
		keeper.Store(nil)
		return
	}
	keeper.Store(&holder{k})
}

// Carrier is a Keeper that knows the messages that ask for a withheld word,
// which no session may change.
type Carrier interface {
	// Carries reports a message, by its id, that asks for a withheld word.
	Carries(id string) bool
}

// Carries is Carrier.Carries, false with no Keeper or one that keeps no
// messages.
func Carries(id string) bool {
	if h := keeper.Load(); h != nil && id != "" {
		if c, ok := h.k.(Carrier); ok {
			return c.Carries(id)
		}
	}
	return false
}

// Mask is Keeper.Mask, or text itself with no Keeper.
func Mask(text string) string {
	if h := keeper.Load(); h != nil && text != "" {
		return h.k.Mask(text)
	}
	return text
}

// Out is Keeper.Out, or text itself with no Keeper.
func Out(text string) (string, bool) {
	if h := keeper.Load(); h != nil && text != "" {
		return h.k.Out(text)
	}
	return text, false
}

// ErrNamed refuses a send that names a withheld word and cannot be rewritten.
var ErrNamed = errors.New("it names the code of an approval, which only the message that asks for it may show")

// Check is nil for text that may be sent as it is, ErrNamed for one that
// names a withheld word.
func Check(text string) error {
	if _, named := Out(text); named {
		return ErrNamed
	}
	return nil
}

// Stored is text as it may be kept. What KARMAX or anything on its behalf sent
// is also read as sent (Out), so that a code it names is void from then on.
func Stored(text string, sent bool) string {
	if sent {
		Out(text)
	}
	return Mask(text)
}
