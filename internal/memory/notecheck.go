package memory

import (
	"context"
	"regexp"
	"strings"

	"github.com/MelloB1989/karmax/internal/safety"
	"go.uber.org/zap"
)

// What a reader may leave out of a note is checked here, not left to it:
// every sentence of a note is in some claim or dropped for a reason this
// code accepts. The rest is kept as a plain note, so that nothing is lost
// in the splitting.

// statusDays is how long what only tells how a piece of work stands is kept,
// when there is no work record to hand it to.
const statusDays = 14

// dropKind is what a reader's reason for leaving a sentence out comes to.
type dropKind int

const (
	dropKeep    dropKind = iota // no reason this code accepts: kept as a plain note
	dropChatter                 // greetings, thanks, small talk
	dropRepeat                  // says nothing that is not said already
	dropSecret                  // a credential; stays out only if it holds one
	dropStatus                  // how a piece of work stands, the news of a day
	dropRequest                 // a request or a question: never dropped
)

var dropWords = []struct {
	kind  dropKind
	words []string
}{
	// Asked first: a request is never dropped, whatever else it is called.
	{dropRequest, []string{"request", "asks for", "asking", "a question", "unanswered", "to do for"}},
	{dropSecret, []string{"secret", "credential", "password", "passcode", "door code", "pin code", "token", "api key", "otp"}},
	{dropChatter, []string{"small talk", "greeting", "thanks", "thank you", "pleasantr", "chatter", "joke", "banter", "filler"}},
	{dropRepeat, []string{"nothing new", "said before", "already known", "already said", "repeat", "duplicate", "same as"}},
	{dropStatus, []string{"status", "progress", "step of work", "under way", "underway", "news of the day", "today only", "for today", "of the day", "reminder", "in progress"}},
}

// dropOf is the kind of a reason a reader gave.
func dropOf(why string) dropKind {
	low := strings.ToLower(why)
	for _, d := range dropWords {
		for _, w := range d.words {
			if strings.Contains(low, w) {
				return d.kind
			}
		}
	}
	return dropKeep
}

// aValue is a run that may be a code or a key: digits, or letters and digits
// mixed, four or more long.
var aValue = regexp.MustCompile(`\b[0-9]{4,}\b|\b(?:[A-Za-z]+[0-9]+|[0-9]+[A-Za-z]+)[A-Za-z0-9]{2,}\b`)

// holdsSecret reports a sentence that gives a credential's value, not one
// that only speaks of one ("the staging password changes every second
// Monday").
func holdsSecret(s string) bool {
	return safety.Mask(s) != s || len(safety.Suspected(s)) > 0 || aValue.MatchString(s)
}

// split is a note as the reader's claims and the check leave it.
type split struct {
	keep   []string // sentences kept as a plain note
	status []string // what only tells how work stands
}

// words fills in each claim's own words, as the note has them, masked.
func (m *Manager) words(e MemoryEntry, read *Reading) {
	sents := Sentences(e.Content)
	for i := range read.Claims {
		c := &read.Claims[i]
		var w []string
		for _, k := range c.From {
			if k >= 1 && k <= len(sents) && !strings.Contains(strings.Join(w, "\n"), sents[k-1]) {
				w = append(w, sents[k-1])
			}
		}
		if c.Words == "" && len(w) > 0 {
			c.Words = m.masked(strings.Join(w, " "))
		}
	}
}

// rest is what of a note no claim holds and may not be dropped. A claim the
// rules do not keep (a joke, news of nothing held) was named and decided in
// code, and holds its sentences all the same.
func rest(e MemoryEntry, read Reading, off Rules) split {
	numbered := len(read.Dropped) > 0
	for _, c := range read.Claims {
		numbered = numbered || len(c.From) > 0
	}
	if !numbered {
		return split{} // a reader that does not number the sentences cannot be checked
	}
	sents := Sentences(e.Content)
	held := make([]bool, len(sents))
	for _, c := range read.Claims {
		for _, k := range c.From {
			if k >= 1 && k <= len(sents) {
				held[k-1] = true
			}
		}
	}
	why := make([]string, len(sents))
	for i := range why {
		why[i] = read.Drop // a note dropped as a whole drops each sentence for that
	}
	for _, d := range read.Dropped {
		if d.N >= 1 && d.N <= len(sents) {
			why[d.N-1] = d.Why
		}
	}
	var out split
	for i, s := range sents {
		if held[i] {
			continue
		}
		switch k := dropOf(why[i]); {
		case k == dropChatter, k == dropRepeat, k == dropSecret && holdsSecret(s):
		case k == dropStatus && off&RuleStatusKept != 0:
		case k == dropStatus:
			out.status = append(out.status, s)
		default:
			out.keep = append(out.keep, s)
		}
	}
	return out
}

// keepRest keeps what of a note the claims do not hold: the state of work as
// a note of the work record when that is on (KARMAX_WORK), else for 14 days;
// the rest as a plain note.
func (m *Manager) keepRest(ctx context.Context, f *facts, e MemoryEntry, rest split) (Saved, error) {
	var saved Saved
	if len(rest.status) > 0 {
		s := e
		s.Content = strings.Join(rest.status, " ")
		taken := false
		if f.off&RuleStatusKept == 0 && m.noteStore() != nil { // the record of work is on
			until := f.now().AddDate(0, 0, statusDays)
			s.ExpiresAt = &until
			if _, err := m.AddNote(ctx, s); err != nil {
				f.log.Warn("memory: the state of work could not go to the work record; it is kept for a while", zap.Error(err))
			} else {
				taken = true
			}
		}
		if !taken {
			got, err := m.saveStory(ctx, f, s, f.now().AddDate(0, 0, statusDays))
			if err != nil {
				return got, err
			}
			saved = got
		} else {
			saved = Saved{State: SaveQueued}
		}
	}
	if len(rest.keep) > 0 {
		k := e
		k.Content = strings.Join(rest.keep, " ")
		if p, ok := f.who(e.Source.Channel, e.Source.Account, e.Source.Person); ok && p.Name != "" && firstPerson(k.Content) {
			k.Content = p.Name + " wrote: " + k.Content // so that "I" is somebody
		}
		m.deciding.Lock()
		got, err := m.besides(ctx, f, k)
		m.deciding.Unlock()
		if err != nil {
			return got, err
		}
		saved = got
	}
	return saved, nil
}

// firstPerson reports words that speak of whoever wrote them.
func firstPerson(s string) bool {
	for _, w := range strings.Fields(strings.ToLower(s)) {
		switch strings.Trim(w, ".,;:!?\"'") {
		case "i", "my", "me", "mine", "i'm", "i've", "i'll":
			return true
		}
	}
	return false
}
