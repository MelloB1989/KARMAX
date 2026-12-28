package chatmemory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// Reading for the memory rules (Config.Facts): the model only says what each
// line claims. What that changes in memory is worked out in internal/memory,
// so the model is not shown memories, and cannot mix one chat's into another's.

// Learner is a Memory that keeps who said what. Config.Facts needs one.
type Learner interface {
	Learn(ctx context.Context, said ...memory.Said) error
	Unsay(ctx context.Context, message memory.Source) error
}

// Roster is a Source that knows who is in a chat. Without one, only a direct
// chat's two people are known, and what is said in a group stays in it.
type Roster interface {
	// Readers are the accounts in a chat now, and the company whose staff may
	// all read it, if there is one; false when it cannot be told.
	Readers(ctx context.Context, chat Chat) (memory.Room, bool)
}

const claims = `You keep the memory of %[1]s's assistant. Below are new messages from %[2]s. Each line shows who wrote it as "Name <account>".

List every statement that answers a question somebody may ask again: about a project, a person, a company or %[1]s's family. Leave out greetings, small talk, requests, progress of the day and anything true only for hours. Most lines give none.
A fact comes from one line. The same thing said twice is two entries.

For each give:
- line: its number.
` + fields + `

"%[1]s" is the owner, and "KARMAX (on %[1]s's account)" is the assistant itself: take no fact from its lines.
Never give a password, key, code to log in, or any other secret.

Answer with ONLY this JSON:
{"facts":[{"line":<number>,` + shape + `}]}
`

const noteRules = `You keep the memory of an assistant that works for a few people every day. It must stay small and right: most of what happens is not worth keeping for long. Below is one note that wants to go into it. First say what the note is:

"nothing"  not worth keeping at all: a report that all is well or that nothing happened, a step of work under way, a reminder that was sent, news of the day, a permission or approval given for one occasion, and what a calendar, a log, an alarm, a repository or a ticket records anyway: that something was opened, reviewed, approved, merged, deployed or went off. Worth keeping of those is only what they do not say themselves: why something waits, who has to act, what must happen first, what was found to be the cause, a danger that stands open and nobody has dealt with. Give the reason in why. If it tells that something now stands otherwise than before (closed, merged, cancelled, solved, moved), give that as its one fact all the same: it takes the place of what is remembered of it, if anything is.
"facts"    all of it that is worth keeping is one or two facts.
"story"    it tells more than facts can carry: how something came about, who said what and why, a long state of affairs. Give the one or two facts in it that somebody will ask for, or none; the note itself is then kept beside them for a while and forgotten. Say in keep how long: "days" or "weeks".
"howto"    a procedure or a list that will be needed again as a whole. Rare.

A note that says the operator asked to remember it is never "nothing".

Facts are for questions somebody would ask by themselves. One is the rule. Give a second only when it would be asked for alone, and put what belongs to one answer into one fact; never more than three. When a thing's state is told, the fact is its state now.

For each fact give:
` + fields + `

Never give a password, key, code to log in, or any other secret.
`

const noteClaims = noteRules + `
Answer with ONLY this JSON:
{"note":"nothing|facts|story|howto","why":"…","keep":"","facts":[{` + shape + `,"from":[1]}],"dropped":[{"n":2,"why":"…"}]}

The note's sentences are numbered. In from, give the numbers of the sentences each fact comes from. Every sentence that no fact comes from goes in dropped with its number and why it is left out, in a few words: "small talk", "a repeat", "status of work", "a request", "a secret", or another reason.

%[1]sNOTE:
%[2]s
`

const shape = `"fact":"…","about":"…","matter":"…","value":"…","asked":["…","…"],"kind":"…","until":"","keep":"…"`

const fields = `- fact: one sentence that stands alone in a year: full names, absolute dates (YYYY-MM-DD). Only what is said here.
- about: what it is about, in one fixed form: the most particular thing that has a name or number of its own (a person, a project, one ticket or change, a machine, a meeting), written the same way every time with the name of what it is numbered in. What it belongs to goes into the fact, and is the subject only when nothing more particular is. When people speak of themselves ("my office", "I'm ill") it is the speaker as "Name <account>".
- matter: the question it answers, 1 to 4 plain words, the same words every time ("opening hours", "supplier", "shoe size", "visa"). How far a thing has got, what it waits for and what is in its way are all one question, "status", and the value says all of it.
- value: the answer, copied exactly; a date as YYYY-MM-DD.
- asked: 2 or 3 short questions it answers, in different words, as somebody who does not know the answer would ask.
- kind: one of
  "stated"    said as a fact
  "changed"   says that it changed, moved, or is new from now on
  "corrected" takes back a mistake, or settles a disagreement
  "differs"   the speaker only reports what their own notes, sheet or papers say, or what they were told
  "recalled"  repeats or assumes a value in passing, or asks if it still holds
  "plan"      an idea, a maybe, a condition, not decided
  "joke"      not meant
  "ended"     says something stopped being true
  "nickname"  the value is another name people use for the subject
- until: the date it stops being true, only when one is given (an absence, a closure, an appointment), else "".
- keep: how long it is worth knowing:
  "months" an assistant would still act differently for it then: a decision, a standing rule or preference, who somebody is or what they own, how a system is set up in a way that surprises
  "weeks"  how a piece of work, a request, an incident or a promise stands
  "days"   a measurement, an alarm, a count, what happened today`

// NoteReader is memory.FactsConfig.Read over a model: it takes a note that a
// tool or a loop saves apart into claims.
func NoteReader(ask func(ctx context.Context, prompt string) (string, error), loc *time.Location) func(context.Context, memory.MemoryEntry) (memory.Reading, error) {
	if loc == nil {
		loc = time.Local
	}
	return func(ctx context.Context, e memory.MemoryEntry) (memory.Reading, error) {
		head := ""
		if len(e.Tags) > 0 {
			head = "SUBJECT: " + e.Tags[0] + "\n"
		}
		at := e.Source.At
		if at.IsZero() {
			at = time.Now()
		}
		head += "WRITTEN: " + at.In(loc).Format("2006-01-02") + "\n"
		reply, err := ask(ctx, fmt.Sprintf(noteClaims, head, memory.Numbered(e.Content)))
		if err != nil {
			return memory.Reading{}, err
		}
		return readNote(reply, e.Content, at, loc)
	}
}

// readNote is what a model's answer makes of a note written at a time.
func readNote(reply, note string, at time.Time, loc *time.Location) (out memory.Reading, err error) {
	got, err := parseReply(reply)
	if err != nil {
		return out, err
	}
	for _, c := range got.Facts {
		if secret(c) {
			return memory.Reading{}, nil // the note goes the way of any other, with its secrets masked
		}
		cl := c.claim(nil, at, loc)
		cl.From = c.From
		out.Claims = append(out.Claims, cl)
	}
	for _, d := range got.Dropped {
		out.Dropped = append(out.Dropped, memory.Dropped{N: d.N, Why: strings.TrimSpace(d.Why)})
	}
	switch got.Note {
	case "nothing":
		out.Drop = cmp.Or(strings.TrimSpace(got.Why), "not worth keeping")
	case "story":
		out.Note = fades(got.Keep, at)
		if out.Note.IsZero() {
			out.Note = fades("weeks", at)
		}
		// One memory for both, when a fact ends some day as the story does.
		for i, c := range out.Claims {
			if !c.Fades.IsZero() && !looksSecret(note) {
				if out.Note.After(c.Fades) {
					c.Fades = out.Note
				}
				c.Text += "\n" + note
				out.Claims[i], out.Note = c, time.Time{}
				break
			}
		}
	case "howto":
		out.Claims = nil // it is kept whole
	}
	return out, nil
}

// How long what fades is kept.
const (
	keptDays  = 14 * 24 * time.Hour
	keptWeeks = 45 * 24 * time.Hour
)

func fades(keep string, at time.Time) time.Time {
	switch strings.ToLower(strings.TrimSpace(keep)) {
	case "days":
		return at.Add(keptDays)
	case "weeks":
		return at.Add(keptWeeks)
	}
	return time.Time{}
}

func secret(c claim) bool {
	return looksSecret(c.Fact+" "+c.Value) || looksSecret(c.Matter+": "+c.Value)
}

// claim is one entry of the model's answer.
type claim struct {
	Line   int      `json:"line"`
	Fact   string   `json:"fact"`
	About  string   `json:"about"`
	Matter string   `json:"matter"`
	Value  string   `json:"value"`
	Asked  []string `json:"asked"`
	Kind   string   `json:"kind"`
	Until  string   `json:"until"`
	Keep   string   `json:"keep"`
	From   []int    `json:"from,omitempty"` // a note's sentences it comes from
}

var kinds = []memory.Kind{memory.KindStated, memory.KindChanged, memory.KindCorrected, memory.KindDiffers, memory.KindRecalled,
	memory.KindPlan, memory.KindJoke, memory.KindEnded, memory.KindNickname}

// Again reads messages that were edited: what they say now takes the place of
// what they said. Each carries the id of the original and when that was sent.
// It waits for a tick that is running, which may hold the old text.
func (s *Syncer) Again(ctx context.Context, chat Chat, ms ...Message) error {
	if !s.cfg.Facts || s.skip(chat) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.learn(ctx, chat, ms, map[string]string{}, &Result{}, true)
}

// Gone takes back what a deleted message claimed, whether or not it was read
// yet. id is the original's.
func (s *Syncer) Gone(ctx context.Context, chat Chat, id string) error {
	if !s.cfg.Facts {
		return nil
	}
	to, ok := s.mem.(Learner)
	if !ok {
		return errNotKept
	}
	return to.Unsay(ctx, memory.ChatSource(s.cfg.Tag, chat.Account, chat.ID, "", id, time.Time{}))
}

var errNotKept = errors.New("this memory cannot keep who said what")

// learn asks the model what messages claim and hands it to memory. all also
// tells memory of the messages that claim nothing.
func (s *Syncer) learn(ctx context.Context, chat Chat, ms []Message, names map[string]string, res *Result, all bool) error {
	to, ok := s.mem.(Learner)
	if !ok {
		return fmt.Errorf("%s: %w", s.cfg.Name, errNotKept)
	}
	type sender struct {
		name, account string
		karmax        bool
	}
	var b strings.Builder
	by := make([]sender, len(ms))
	account := map[string]string{} // as shown -> in full
	readable := 0
	for i, m := range ms {
		text := strings.Join(strings.Fields(m.Content), " ")
		name, operator := s.speaker(ctx, chat, m, names)
		by[i] = sender{name: name, account: m.Sender}
		if operator {
			by[i].account = s.operatorIn(chat, m)
			by[i].karmax = m.FromMe && s.sent(chat, m.Content, m.At)
		}
		if text == "" {
			continue
		}
		if len(text) > s.cfg.BatchChars {
			text = strings.ToValidUTF8(text[:s.cfg.BatchChars], "") + "…"
		}
		shown := bare(by[i].account)
		account[shown] = by[i].account
		readable++
		fmt.Fprintf(&b, "%d [%s] %s <%s>: %s\n", i+1, m.At.In(s.cfg.Location).Format("2006-01-02 15:04"), name, shown, text)
	}
	found := map[int][]memory.Claim{}
	if readable > 0 {
		place := s.where(chat)
		if chat.Name != "" {
			place += " called " + chat.Name
		}
		reply, err := s.ask(ctx, fmt.Sprintf(claims, s.cfg.Operator, place)+"\nMESSAGES:\n"+b.String())
		if err != nil {
			return fmt.Errorf("%s: extract %s: %w", s.cfg.Name, key(chat), err)
		}
		got, err := parseClaims(reply)
		if err != nil && all { // else it would count as saying nothing any more
			return fmt.Errorf("%s: read %s again: %w", s.cfg.Name, key(chat), err)
		}
		if err != nil {
			// Asking again would most likely get the same reply.
			s.log.Warn(s.cfg.Name+": unreadable extraction; batch skipped", zapChat(chat), zapErr(err))
			return nil
		}
		for _, c := range got {
			if c.Line < 1 || c.Line > len(ms) || by[c.Line-1].karmax || secret(c) {
				res.Refused++
				continue
			}
			found[c.Line-1] = append(found[c.Line-1], c.claim(account, ms[c.Line-1].At, s.cfg.Location))
		}
	}
	room := s.readers(ctx, chat, ms)
	place := chat.Name
	if !chat.IsGroup {
		place = "a direct chat"
	}
	for i, m := range ms {
		if len(found[i]) == 0 && !all {
			continue
		}
		src := memory.ChatSource(s.cfg.Tag, chat.Account, chat.ID, by[i].account, m.ID, m.At)
		src.Group = chat.IsGroup && !chat.MaybeDirect
		if s.cfg.Boundary != nil {
			src.Boundary = s.cfg.Boundary(chat)
		}
		// An error leaves the cursor where it is: the batch is read again, and
		// what memory already has of it changes nothing.
		if err := to.Learn(ctx, memory.Said{Source: src, Name: by[i].name, Place: place, Room: room, Claims: found[i]}); err != nil {
			return fmt.Errorf("%s: learn from %s: %w", s.cfg.Name, key(chat), err)
		}
		res.Added += len(found[i])
	}
	s.log.Debug(s.cfg.Name+": read", zapChat(chat), zap.Int("messages", len(ms)), zap.Int("claims", len(found)))
	return nil
}

// claim is it as memory takes it, said at a time. account is the accounts as
// shown, in full.
func (c claim) claim(account map[string]string, at time.Time, loc *time.Location) memory.Claim {
	out := memory.Claim{About: strings.TrimSpace(c.About), What: c.Matter, Value: c.Value, Text: c.Fact, Asked: c.Asked[:min(len(c.Asked), 3)], Kind: memory.Kind(strings.ToLower(strings.TrimSpace(c.Kind)))}
	if !slices.Contains(kinds, out.Kind) {
		out.Kind = memory.KindStated
	}
	if name, rest, ok := strings.Cut(out.About, "<"); ok {
		shown := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ">"))
		if out.About = strings.TrimSpace(name); account[shown] != "" {
			out.Handle = account[shown]
		}
	}
	out.Until = memory.LastDay(c.Until, loc)
	out.Fades = fades(c.Keep, at)
	return out
}

// operatorIn is the operator's own account in a chat.
func (s *Syncer) operatorIn(chat Chat, m Message) string {
	switch {
	case m.Sender != "":
		return m.Sender
	case chat.Account != "":
		return chat.Account
	case len(s.cfg.OperatorIDs) > 0:
		return s.cfg.OperatorIDs[0]
	}
	return s.cfg.Operator
}

// readers are who is in a chat: what the source says, or a direct chat's two.
func (s *Syncer) readers(ctx context.Context, chat Chat, ms []Message) *memory.Room {
	if r, ok := s.src.(Roster); ok {
		if room, ok := r.Readers(ctx, chat); ok {
			return &room
		}
	}
	if chat.IsGroup {
		return nil
	}
	room := memory.Room{Members: []string{s.operatorIn(chat, Message{})}}
	for _, m := range ms {
		if !m.FromMe && m.Sender != "" && !s.operators[bare(m.Sender)] && !slices.Contains(room.Members, m.Sender) {
			room.Members = append(room.Members, m.Sender)
		}
	}
	if len(room.Members) != 2 {
		return nil // nobody but the operator wrote, so who reads it is not known
	}
	return &room
}

func parseClaims(reply string) ([]claim, error) {
	got, err := parseReply(reply)
	return got.Facts, err
}

// answer is what the model says. Only a note has more than its facts.
type answer struct {
	Note  string  `json:"note"`
	Why   string  `json:"why"`
	Keep  string  `json:"keep"`
	Facts []claim `json:"facts"`
	// Dropped are a note's sentences that no fact comes from, and why.
	Dropped []memory.Dropped `json:"dropped,omitempty"`
}

func parseReply(reply string) (out answer, err error) {
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j <= i {
		return out, fmt.Errorf("no JSON object in %q", oneLine(reply, 120))
	}
	err = json.Unmarshal([]byte(reply[i:j+1]), &out)
	return out, err
}
