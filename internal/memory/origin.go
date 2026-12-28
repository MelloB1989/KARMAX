package memory

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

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
// a memory, which is no chat. The name proves nothing, for others can give it:
// see Correction.
const CorrectionChannel = "correction"

// Correction is the source of what the operator typed on the review page. Only
// the handler of that page may use it.
func Correction() Source {
	s := Internal(CorrectionChannel)
	s.Typed = true
	return s
}

// ReservedChannel reports a name that no loop and no caller may give as where
// something is from.
func ReservedChannel(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), CorrectionChannel)
}

// The channels that say something without a chat. Any other says too little: two
// chats that were made one kept their channel only, and what moved or was
// imported without a record has a channel too.
var (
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
	case s.Mixed, s.Chat != "", s.Conversation != "", s.Typed:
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
	if s.SaysNoMore(old) {
		return s
	}
	switch s.own(old).origin() {
	case originDirect:
		s.Apart = true
	case originUnknown, originScheduled:
		s.Unsure = true
	}
	return s
}

// Turn is what one turn was shown of memory, as far as it matters for what the
// turn writes down: a fact it saves may repeat any of it.
type Turn struct {
	mu    sync.Mutex
	seen  Source   // Apart and Unsure alone
	chats []Source // the chats it read, or documents of somebody in one
	with  []*Turn  // see JoinTurns; never changed, and none has any of its own
}

// JoinTurns is one turn that is all of these: what it is shown each of them was
// shown, and what any of them is shown, before or after, it was shown. Nil ones
// are left out, and nil is what is left of none.
func JoinTurns(turns ...*Turn) *Turn {
	var all []*Turn
	for _, t := range turns {
		for _, one := range t.each() {
			if !slices.Contains(all, one) {
				all = append(all, one)
			}
		}
	}
	for _, t := range turns {
		if t != nil && len(t.each()) == len(all) {
			return t // it is all of them already
		}
	}
	if len(all) == 0 {
		return nil
	}
	return &Turn{with: all}
}

// each is the turns that t is.
func (t *Turn) each() []*Turn {
	switch {
	case t == nil:
		return nil
	case t.with != nil:
		return t.with
	}
	return []*Turn{t}
}

// Saw notes for the turn of ctx what it was shown that no Reader gave it, and
// from where: a chat (ChatSource), or the zero Source when that is not known.
func Saw(ctx context.Context, from Source) {
	for _, t := range TurnFrom(ctx).each() {
		t.saw(from)
	}
}

func (t *Turn) saw(from Source) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if from.Conversation == "" {
		t.seen = t.seen.AfterFact(from)
	} else if !slices.ContainsFunc(t.chats, func(c Source) bool { return c.Conversation == from.Conversation }) {
		t.chats = append(t.chats, from)
	}
}

type turnKey struct{}

// InTurn is ctx for the work of one turn: what is read from memory under it is
// noted in t. A nil t notes nothing.
func InTurn(ctx context.Context, t *Turn) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, turnKey{}, t)
}

// TurnFrom is the turn of ctx, nil when there is none.
func TurnFrom(ctx context.Context) *Turn {
	t, _ := ctx.Value(turnKey{}).(*Turn)
	return t
}

// SawChat is Saw for a chat that a tool read. The turn's own is told by its id
// alone: a tool may name the account another way than the event did.
func SawChat(ctx context.Context, channel, account, chat string) {
	from := ChatSource(channel, account, chat, "", "", time.Now())
	if own := SourceFrom(ctx); own.Channel == channel && own.Chat == chat && chat != "" {
		from = own
	}
	Saw(ctx, from)
}

// AfterTurn is s, the source of what the turn of ctx writes down: no better
// known, and no less apart, than what the turn was shown.
func (s Source) AfterTurn(ctx context.Context) Source {
	was := s
	for _, t := range TurnFrom(ctx).each() {
		t.mu.Lock()
		s.Apart, s.Unsure = s.Apart || t.seen.Apart, s.Unsure || t.seen.Unsure
		for _, c := range t.chats {
			if c.Conversation != s.Conversation { // what is said in its own chat is its own
				s.Apart, s.Unsure = s.Apart || !c.several(), s.Unsure || c.several()
			}
		}
		t.mu.Unlock()
	}
	if s.Apart != was.Apart || s.Unsure != was.Unsure {
		s.Audience, s.Told, s.OpenTo = AudienceOperator, nil, "" // nor is its chat told it
	}
	return s
}

// WithTheOperator reports a source that is the operator's own: a chat of theirs,
// or the operator alone with KARMAX. What KARMAX does by itself is the
// operator's too, but nobody asked for it there.
func (s Source) WithTheOperator() bool {
	return s.Operator && (s.Chat != "" || s.Conversation != "" || directAlone[s.Channel])
}

// ReadNobodys reports that the turn of ctx is known to have read nothing of
// anybody's, nor of a place that is not known. Without a turn that is not known.
func ReadNobodys(ctx context.Context) bool {
	if TurnFrom(ctx) == nil {
		return false
	}
	s := Source{}.AfterTurn(ctx)
	return !s.Apart && !s.Unsure
}

// shown notes what the turn of ctx was shown.
func (m *Manager) shown(ctx context.Context, all []MemoryEntry) {
	t := TurnFrom(ctx)
	if t == nil {
		return
	}
	of := make([][]Source, 0, len(all))
	var ids []string
	var texts []string
	for _, e := range all {
		switch {
		case e.ID == "": // KARMAX's own line, no memory
		case isNote(e.ID):
			of = append(of, []Source{e.Source})
		default:
			ids, texts = append(ids, e.ID), append(texts, m.asWritten(e.Content))
		}
	}
	of = append(of, m.sourcesOfTexts(ctx, ids, texts)...)
	for _, t := range t.each() {
		t.mu.Lock()
		for _, s := range slices.Concat(of...) {
			t.seen = t.seen.AfterFact(SourceFrom(ctx).own(s))
		}
		t.mu.Unlock()
	}
}

// sourcesOfTexts are where these texts are from, each found at its handle. What
// is not recorded is a source that says nothing. A text of which a part is not
// recorded, or that the store cut, is also from wherever a direct chat is
// recorded in its document.
func (m *Manager) sourcesOfTexts(ctx context.Context, ids, texts []string) [][]Source {
	out, places := make([][]Source, len(ids)), make([]string, len(ids))
	for i, id := range ids {
		if r, queued, err := m.queuedRow(id); err == nil && queued {
			out[i] = []Source{r.entry.Source} // it says so itself
			continue
		}
		places[i], _, _ = strings.Cut(m.placeOf(ctx, id), "#")
	}
	known, err := m.factSources(places)
	for i, at := range places {
		if out[i] != nil {
			continue
		}
		of := known[docKey(m.namespace, at)]
		for _, f := range factsIn(texts[i]) {
			out[i] = append(out[i], of[f]...)
			if len(of[f]) > 0 {
				continue
			}
			out[i] = append(out[i], Source{})
			for _, all := range of {
				out[i] = append(out[i], slices.DeleteFunc(slices.Clone(all), func(s Source) bool { return s.origin() != originDirect })...)
			}
		}
		if err != nil || len(out[i]) == 0 {
			out[i] = append(out[i], Source{})
		}
	}
	return out
}
