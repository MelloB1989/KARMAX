package memory

import (
	"context"
	"encoding/json"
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

// openChannel is that of a copy that a person opened for a boundary.
const openChannel = "open"

// The channels that say something without a chat. Any other says too little: two
// chats that were made one kept their channel only, and what moved or was
// imported without a record has a channel too.
var (
	directAlone = map[string]bool{"app": true, "voice": true} // the operator alone with KARMAX
	timed       = map[string]bool{"timer.fired": true, "scheduler.job": true}
	noOrigin    = map[string]bool{"memory-move": true, "memingest": true, "forget": true, openChannel: true}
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
	chats []Source // the chats it read, or documents of somebody in one, and for whom an open copy was (openTo)
	of    []*Conversation
	with  []*Turn // see JoinTurns; never changed, and none has any of its own

	// What its reads counted (rulecount.go), one for all turns it is joined with.
	count *turnCount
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
	of := []Source{SourceFrom(ctx).own(from)}
	if from.Conversation != "" && !from.Apart && !from.Unsure {
		of = nil // the chat alone says all of it
	}
	for _, t := range TurnFrom(ctx).each() {
		t.mu.Lock()
		if of == nil {
			t.chats = withChat(t.chats, from)
		}
		t.note(of)
		t.mu.Unlock()
	}
}

func withChat(all []Source, one Source) []Source {
	if slices.ContainsFunc(all, func(c Source) bool { return c.Conversation == one.Conversation }) {
		return all
	}
	return append(slices.Clip(all), one)
}

// saw notes the sources of facts that the turn was shown.
func (t *Turn) saw(from ...Source) {
	for _, one := range t.each() {
		one.mu.Lock()
		one.note(from)
		one.mu.Unlock()
	}
}

// note is saw for one turn alone. t.mu is held.
func (t *Turn) note(from []Source) {
	for _, s := range from {
		if _, open := s.openTo(); open {
			t.chats = withChat(t.chats, openCopy(s.Audience))
			continue
		}
		t.seen = t.seen.AfterFact(s)
	}
	t.tell()
}

// openCopy stands among the chats of a turn for copies that were opened to one
// boundary, by the audience that Put gave them.
func openCopy(audience string) Source {
	return Source{Channel: openChannel, Conversation: audience, Audience: audience}
}

// openTo is the boundary for all of which a person opened the copy that s is the
// source of (Scopes.Open).
func (s Source) openTo() (boundary string, open bool) {
	boundary, open = strings.CutPrefix(s.Audience, sharedAudience(""))
	return boundary, open && s.Channel == openChannel && !s.Apart && !s.Unsure
}

// tell keeps what the turn was shown for its conversations. t.mu is held.
func (t *Turn) tell() {
	for _, c := range t.of {
		c.also(t.seen, t.chats)
	}
}

type turnKey struct{}

// heard notes whose turn it is: the words it answers are before its session from
// then on, though no tool read them. What KARMAX itself starts, such as a job of
// the config or a loop, says nothing of a chat; what it reads is noted when read.
//
// Of joined turns only the first is told, the one that goes on: the others are
// told whose they are themselves.
func (t *Turn) heard(s Source) {
	if t == nil || s.silent() {
		return
	}
	t, from := t.each()[0], s.origin()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.seen.Apart, t.seen.Unsure = t.seen.Apart || s.Apart, t.seen.Unsure || s.Unsure
	switch {
	case s.Conversation != "":
		t.chats = withChat(t.chats, s)
	case from == originDirect:
		t.seen.Apart = true
	case from != originScheduled || !s.Operator: // a timer from before sources were carried may be anybody's
		t.seen.Unsure = true
	}
	t.tell()
}

// silent reports a source that says nothing at all, as of a ctx without one.
func (s Source) silent() bool {
	return s.Channel == "" && s.Chat == "" && s.Conversation == "" && !s.Operator && !s.Mixed && !s.Typed && !s.Apart && !s.Unsure
}

// InTurn is ctx for the work of one turn: whose it is (SourceFrom), and what is
// read from memory under it, is noted in t. A nil t notes nothing.
func InTurn(ctx context.Context, t *Turn) context.Context {
	if ctx == nil {
		return nil
	}
	t.heard(SourceFrom(ctx))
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

// Told is where the words of the turn of ctx are from, for a task that is made
// of them: the turn's own source, no better known than what it was shown.
func Told(ctx context.Context) string { return AddTold("[]", ctx) }

// AddTold is told, what Told wrote, for a task to which the turn of ctx adds
// words. One that is empty stays so: it is from before this was kept.
func AddTold(told string, ctx context.Context) string {
	var all []json.RawMessage
	if json.Unmarshal([]byte(told), &all) != nil {
		return ""
	}
	one, err := json.Marshal(SourceFrom(ctx).AfterTurn(ctx).Recorded())
	if err != nil {
		return ""
	}
	if !slices.ContainsFunc(all, func(r json.RawMessage) bool { return string(r) == string(one) }) {
		all = append(all, one)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		return ""
	}
	return string(raw)
}

// StartFrom notes for the turn what the words it starts from are from (Told).
// What cannot be read, or says nothing, may be from anywhere.
func (t *Turn) StartFrom(told string) {
	var all []Source
	if json.Unmarshal([]byte(told), &all) != nil || len(all) == 0 {
		all = []Source{{Unsure: true}}
	}
	for _, s := range all {
		if s.silent() {
			s.Unsure = true
		}
		t.heard(s.Resumed())
	}
}

// AfterTurn is s, the source of what the turn of ctx writes down: no better
// known, and no less apart, than what the turn was shown.
func (s Source) AfterTurn(ctx context.Context) Source {
	was := s
	for _, t := range TurnFrom(ctx).each() {
		t.mu.Lock()
		s = s.after(t.seen, t.chats)
		for _, c := range t.of {
			s = s.after(c.was())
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

// after is s once these were shown: seen, and what was said in these chats.
func (s Source) after(seen Source, chats []Source) Source {
	s.Apart, s.Unsure = s.Apart || seen.Apart, s.Unsure || seen.Unsure
	for _, c := range chats {
		if boundary, open := c.openTo(); open {
			s.Unsure = s.Unsure || s.Boundary != boundary // to its own company it was opened by a person
			continue
		}
		// What is said in its own chat, or another part of it, is its own.
		if c.Conversation != s.Conversation && !sameWhole(c, s) {
			s.Apart, s.Unsure = s.Apart || !c.several(), s.Unsure || c.several()
		}
	}
	return s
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
	seen := slices.Concat(of...)
	for i, s := range seen {
		seen[i] = SourceFrom(ctx).own(s)
	}
	t.saw(seen...)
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
