package agentchat

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// NoSubject is what a chat without a subject counts as.
const NoSubject = "none"

var plainSubject = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,79}$`)

// CheckSubject says what is wrong with a subject.
func CheckSubject(s string) error {
	if !plainSubject.MatchString(s) {
		return errors.New("subject: want 1 to 80 of a-z, 0-9 and ._:/- with a letter or a digit first")
	}
	return nil
}

// About is the chat's subject, NoSubject when it has none.
func (c Chat) About() string { return cmp.Or(c.Subject, NoSubject) }

// TakenError is a start or a subject beyond the count of chats on one subject.
type TakenError struct {
	Subject string
	Chats   []Chat // those there are, the one last spoken in first
	Join    bool   // a start goes to the first of them instead
}

func (e *TakenError) Error() string {
	ids := make([]string, len(e.Chats))
	for i, c := range e.Chats {
		ids[i] = c.ID
	}
	return fmt.Sprintf("there may be no more chats on the subject %q: go on in %s, or end one", e.Subject, strings.Join(ids, ", "))
}

// ErrSubject is a second subject for a chat.
var ErrSubject = errors.New("the chat has a subject already, and keeps it")

// join answers a start with the chat that is there, and says its first text in
// it. The request is filed with it: sent again, it says nothing twice. m.mu is held.
func (m *Manager) join(id, text string, files []fleetapi.ChatFile, by Writer, filed *ledger.ChatAsk, now time.Time, mine func(Chat) error) (Chat, error) {
	c := m.chats[id]
	if c == nil || !c.Ended.IsZero() {
		return Chat{}, ledger.ErrNoChat
	}
	if err := mine(*c); err != nil {
		return Chat{}, err
	}
	if strings.TrimSpace(text) != "" || len(files) > 0 {
		if err := m.say(c, text, files, by, filed, now); err != nil {
			return Chat{}, err
		}
	} else if filed != nil {
		if err := m.file(*c, nil, filed); err != nil {
			return Chat{}, err
		}
	}
	x := *m.chats[id]
	x.Existing = true
	return x, nil
}

// say files a message of a person's in a chat that has not ended. m.mu is held.
func (m *Manager) say(c *Chat, text string, files []fleetapi.ChatFile, by Writer, filed *ledger.ChatAsk, now time.Time) error {
	return m.sayAs(c, text, files, by, filed, now, clip(text))
}

// sayAs is say; answer is what stands as the answer when a question is open.
func (m *Manager) sayAs(c *Chat, text string, files []fleetapi.ChatFile, by Writer, filed *ledger.ChatAsk, now time.Time, answer string) error {
	if err := m.spent(*c, now); err != nil {
		return err
	}
	if c.Sleeps() && m.Wake != nil {
		var open []Chat
		for _, x := range m.chats {
			if x.Ended.IsZero() && !x.Sleeps() && strings.EqualFold(x.Owner, c.Owner) {
				open = append(open, *x)
			}
		}
		if err := m.Wake(*c, open); err != nil {
			return ErrTooMany{err}
		}
	}
	ms, err := m.DB.ChatMessages(c.ID, c.Answered, 10*MaxPending)
	if err != nil {
		return err
	}
	if n := len(slices.DeleteFunc(ms, func(x ledger.ChatMessage) bool { return x.Role != fleetapi.TurnUser })); n >= MaxPending {
		return ErrTooMany{fmt.Errorf("%d messages wait for an answer in this chat already", n)}
	}
	x := *c
	if x.Said == 0 {
		x.name(text)
	}
	x.Last = now.UTC()
	if x.Said <= x.Answered {
		x.Since = now.UTC()
	}
	x.Others = slices.DeleteFunc(slices.Clone(x.Others), func(w written) bool { return w.ID <= x.Answered })
	if !strings.EqualFold(by.Login, x.Owner) {
		x.Others = append(x.Others, written{Writer: by}) // file gives it its message's id
	}
	if err := m.file(x, &ledger.ChatMessage{Role: fleetapi.TurnUser, Text: text, At: now, By: &by.Person, Files: files, More: x.answered(by.Person, answer)}, filed); err != nil {
		return err
	}
	m.wake()
	return nil
}

// titleWords is how long a title of a first message's words is, in characters.
const titleWords = 60

// name gives a chat that its owner gave no title one: the first words of text.
func (c *Chat) name(text string) {
	if c.Title != c.Profile {
		return
	}
	var out string
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		if out == "" {
			if r := []rune(w); len(r) > titleWords {
				w = string(r[:titleWords-1]) + "…"
			}
			out = w
		} else if utf8.RuneCountInString(out)+1+utf8.RuneCountInString(w) <= titleWords {
			out += " " + w
		} else {
			break
		}
	}
	if len(out) <= MaxTitle {
		c.Title = cmp.Or(out, c.Title)
	}
}

// MaxTitle bounds a title, in bytes.
const MaxTitle = 200

// CheckTitle says what is wrong with a title that a person gives.
func CheckTitle(s string) error {
	if len(s) > MaxTitle || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return fmt.Errorf("title: at most %d bytes of one line", MaxTitle)
	}
	return nil
}

// SetTitle renames a chat.
func (m *Manager) SetTitle(id, title string, still func() error) (Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return Chat{}, ledger.ErrNoChat
	}
	if err := still(); err != nil {
		return Chat{}, err
	}
	x := *c
	x.Title = title
	if err := m.save(x); err != nil {
		return Chat{}, err
	}
	return *m.chats[id], nil
}

// SetSubject gives a chat that has no subject one, once. allowed is asked with
// the owner's other chats that have not ended.
func (m *Manager) SetSubject(id, subject string, allowed func(held []Chat) error) (Chat, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return Chat{}, ledger.ErrNoChat
	}
	var held []Chat
	for _, x := range m.chats {
		if x.ID != id && x.Ended.IsZero() && strings.EqualFold(x.Owner, c.Owner) {
			held = append(held, *x)
		}
	}
	err := allowed(held)
	switch {
	case err != nil && (c.Subject == "" || !errors.As(err, new(*TakenError))):
		return Chat{}, err
	case c.Subject == subject:
		return *c, nil
	case c.Subject != "":
		return Chat{}, ErrSubject
	case !c.Ended.IsZero():
		return Chat{}, ErrEnded
	}
	x := *c
	x.Subject = subject
	if err := m.save(x); err != nil {
		return Chat{}, err
	}
	return *m.chats[id], nil
}
