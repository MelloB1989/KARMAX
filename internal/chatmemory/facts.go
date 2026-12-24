package chatmemory

import (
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
- fact: one sentence that stands alone in a year: full names, absolute dates (YYYY-MM-DD). Only what this line says.
- about: the subject in one fixed form: the project's, person's or company's name as written. When people speak of themselves ("my office", "I'm ill") it is the speaker as "Name <account>".
- matter: the question it answers, 1 to 4 plain words, the same words every time ("opening hours", "supplier", "shoe size", "visa").
- value: the answer, copied exactly; a date as YYYY-MM-DD.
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
- until: the date it stops being true, only when the line gives one (an absence, a closure, an appointment), else "".

"%[1]s" is the owner, and "KARMAX (on %[1]s's account)" is the assistant itself: take no fact from its lines.
Never give a password, key, code to log in, or any other secret.

Answer with ONLY this JSON:
{"facts":[{"line":<number>,"fact":"…","about":"…","matter":"…","value":"…","kind":"…","until":""}]}
`

// claim is one entry of the model's answer.
type claim struct {
	Line   int    `json:"line"`
	Fact   string `json:"fact"`
	About  string `json:"about"`
	Matter string `json:"matter"`
	Value  string `json:"value"`
	Kind   string `json:"kind"`
	Until  string `json:"until"`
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
			if c.Line < 1 || c.Line > len(ms) || by[c.Line-1].karmax || looksSecret(c.Fact+" "+c.Value) || looksSecret(c.Matter+": "+c.Value) {
				res.Refused++
				continue
			}
			found[c.Line-1] = append(found[c.Line-1], s.claim(c, account))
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

func (s *Syncer) claim(c claim, account map[string]string) memory.Claim {
	out := memory.Claim{About: strings.TrimSpace(c.About), What: c.Matter, Value: c.Value, Text: c.Fact, Kind: memory.Kind(strings.ToLower(strings.TrimSpace(c.Kind)))}
	if !slices.Contains(kinds, out.Kind) {
		out.Kind = memory.KindStated
	}
	if name, rest, ok := strings.Cut(out.About, "<"); ok {
		shown := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), ">"))
		if out.About = strings.TrimSpace(name); account[shown] != "" {
			out.Handle = account[shown]
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(c.Until), s.cfg.Location); err == nil {
		out.Until = t
	}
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
	i, j := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if i < 0 || j <= i {
		return nil, fmt.Errorf("no JSON object in %q", oneLine(reply, 120))
	}
	var out struct {
		Facts []claim `json:"facts"`
	}
	err := json.Unmarshal([]byte(reply[i:j+1]), &out)
	return out.Facts, err
}
