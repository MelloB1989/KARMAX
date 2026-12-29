package agentchat

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A question with choices. The model asks it with a tool and ends its turn: a
// person may take a day to answer, and a turn may not. It is filed with that
// turn's answer, and what the person answers is their next message.

// AskTool is the model's way to ask with choices. A profile's own command of that name goes before it.
const AskTool = "ask"

// asking is a question that waits for a person.
type asking struct {
	fleetapi.ChatQuestion
	Message int64 `json:"message"` // that asks it
}

const (
	askMost   = 1000 // characters of a question
	askHeader = 30
	askLabel  = 80
	askAbout  = 200
	askWhy    = 160
	askFewest = 2
	askChoice = 6
	askWords  = 64 << 10 // bytes of what the model writes beside a question
)

const askTells = "Asks the person one question with choices, shown to them as buttons. It does not wait: it answers at once, and then you end your turn. What they choose, or write in their own words, is their next message. One question in a turn."

const askBrief = "\n\nWhen you need the person to decide something between a few ways, ask with the tool mcp__fleet__ask, and then end your turn: their answer is their next message. " +
	"Say with suggested and why which one you would take, if you would. Own words are always possible for them: give no choice such as \"Other\".\n"

var askInput = map[string]any{
	"type": "object", "additionalProperties": false, "required": []string{"question", "choices"},
	"properties": map[string]any{
		"question": text("the question", askMost),
		"header":   text("what it is about, in a word or two", askHeader),
		"multi":    map[string]any{"type": "boolean", "description": "whether several may be chosen"},
		"choices": map[string]any{"type": "array", "minItems": askFewest, "maxItems": askChoice, "items": map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"label"},
			"properties": map[string]any{
				"label":     text("the choice, in a few words", askLabel),
				"about":     text("what it means", askAbout),
				"suggested": map[string]any{"type": "boolean", "description": "you would take this one; at most one has it"},
				"why":       text("why you would, in one line", askWhy),
			}}},
	},
}

func text(about string, most int) map[string]any {
	return map[string]any{"type": "string", "description": about, "maxLength": most}
}

// withOwn is a profile with the tools that every chat's model has.
func (m *Manager) withOwn(p custom.Profile) custom.Profile {
	if p.Devpod { // it has devpod-link mcp: podAsk
		return p
	}
	p = m.withRecall(p)
	was := p.Commands
	p.Commands = map[string]custom.Command{AskTool: {About: askTells}}
	maps.Copy(p.Commands, was)
	return p
}

// ask notes what the turn asks. It answers with what the model is told.
func (m *Manager) ask(c Chat, args []string) string {
	if len(args) != 1 {
		return "Refused: want a question and its choices."
	}
	q, err := readAsk(args[0])
	if err != nil {
		return "Not asked: " + err.Error() + "."
	}
	if m.hasSecret(c.ID, q) { // it goes by the tool, and not by the look at the turn's answer
		return "Not asked: it has a secret in it, or what looks like one. Ask without it."
	}
	told := "Not asked: this turn is over."
	m.turnNow(c, func(x *Chat) []ledger.ChatMessage {
		if x.Turn.Ask != nil {
			told = "Not asked: you asked a question in this turn already. End your turn now."
			return nil
		}
		q.ID = "q-" + x.Turn.ID
		x.Turn.Ask, told = q, "Asked. End your turn now: their answer is their next message."
		return nil
	})
	return told
}

// hasSecret says that a question shows a secret that the chat was lent, one
// that fleetd holds, or what looks like one; also when that cannot be told now.
func (m *Manager) hasSecret(chat string, q *fleetapi.ChatQuestion) bool {
	lent, mask := m.keysOf(chat), m.masker()
	for _, p := range q.Questions {
		all := []string{p.Header, p.Text}
		for _, o := range p.Options {
			all = append(all, o.Label, o.About, o.Why)
		}
		for _, s := range all {
			if s != "" && (lent.in(s) || mask(s) != s) {
				return true
			}
		}
	}
	return false
}

func readAsk(s string) (*fleetapi.ChatQuestion, error) {
	var in struct {
		Question, Header string
		Multi            bool
		Choices          []fleetapi.ChatOption
	}
	if err := json.Unmarshal([]byte(s), &in); err != nil {
		return nil, errors.New("the question was not understood")
	}
	if n := len(in.Choices); n < askFewest || n > askChoice {
		return nil, fmt.Errorf("there are %d choices, want %d to %d", n, askFewest, askChoice)
	}
	in.Question, in.Header = strings.TrimSpace(in.Question), oneLine(in.Header)
	if in.Question == "" {
		return nil, errors.New("the question is empty")
	}
	if utf8.RuneCountInString(in.Question) > askMost {
		return nil, fmt.Errorf("the question is longer than %d characters", askMost)
	}
	if utf8.RuneCountInString(in.Header) > askHeader {
		return nil, fmt.Errorf("the header is longer than %d characters", askHeader)
	}
	suggested := 0
	for i := range in.Choices {
		o := &in.Choices[i]
		o.Label, o.About, o.Why = oneLine(o.Label), oneLine(o.About), oneLine(o.Why)
		for _, x := range []struct {
			what, s string
			most    int
		}{{"label", o.Label, askLabel}, {"about", o.About, askAbout}, {"why", o.Why, askWhy}} {
			if utf8.RuneCountInString(x.s) > x.most {
				return nil, fmt.Errorf("the %s of choice %d is longer than %d characters", x.what, i+1, x.most)
			}
		}
		if o.Label == "" {
			return nil, fmt.Errorf("choice %d has no label", i+1)
		}
		if slices.ContainsFunc(in.Choices[:i], func(p fleetapi.ChatOption) bool { return strings.EqualFold(p.Label, o.Label) }) {
			return nil, fmt.Errorf("choice %d has the label of another one", i+1)
		}
		if o.Suggested {
			suggested++
		} else if o.Why != "" {
			return nil, errors.New("why is for the choice that is suggested")
		}
	}
	if suggested > 1 {
		return nil, errors.New("more than one choice is suggested")
	}
	return &fleetapi.ChatQuestion{Questions: []fleetapi.ChatQuestionPart{{Header: in.Header, Text: in.Question, Multi: in.Multi, Options: in.Choices}}}, nil
}

// clipTo is s, or its first bytes, whole characters.
func clipTo(s string, most int) string {
	if len(s) <= most {
		return s
	}
	for most > 0 && !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most]
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// asks puts what the turn asks into its answer. m.mu is held.
func (c *Chat) asks(said *ledger.ChatMessage) {
	q := c.Turn.Ask
	if q == nil {
		return
	}
	said.More.Asks, said.More.Said = q, said.Text
	said.Text = strings.TrimSpace(said.Text + "\n\n" + inWordsOf(q))
	if c.Said > c.Turn.Upto { // the person wrote on before they saw it: that is no answer to it, and is answered next
		said.More.Over = &ledger.ChatOver{ID: q.ID}
		return
	}
	c.Asking = &asking{ChatQuestion: *q}
}

// inWordsOf is a question as a client reads it that knows no questions.
func inWordsOf(q *fleetapi.ChatQuestion) string {
	var b strings.Builder
	for _, p := range q.Questions {
		b.WriteString(p.Text)
		for i, o := range p.Options {
			fmt.Fprintf(&b, "\n%d. %s", i+1, o.Label)
			if o.About != "" {
				b.WriteString(": " + o.About)
			}
			if o.Suggested {
				b.WriteString(" (suggested" + strings.TrimSuffix(": "+o.Why, ": ") + ")")
			}
		}
	}
	return b.String()
}

// answered closes the question that is open, if one is, with a message of by's.
func (c *Chat) answered(by who.Person, answer string) (more ledger.ChatMore) {
	if c.Asking == nil {
		return more
	}
	c.Asked = &ledger.ChatOver{ID: c.Asking.ID, Message: c.Asking.Message, Answered: true, By: &by, Answer: answer}
	more.Answers, more.Ends, c.Asking = c.Asking.ID, c.Asked, nil
	return more
}

// clip is an answer in short, for who only sees that it was given.
func clip(s string) string {
	if s = oneLine(s); s == "" {
		return "(files)"
	}
	return title(s)
}

// ErrAnswered is an answer to a question that is not open.
type ErrAnswered struct{ error }

// Answer answers the question that a chat asks. The first answer counts.
func (m *Manager) Answer(id, question string, parts []fleetapi.ChatAnswerPart, by Writer, now time.Time, still func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	if c == nil {
		return ledger.ErrNoChat
	}
	if err := still(); err != nil {
		return err
	}
	switch o := c.Asked; {
	case !c.Ended.IsZero():
		return ErrEnded
	case c.Asking != nil && c.Asking.ID == question:
	case o != nil && o.ID == question && o.By != nil:
		return ErrAnswered{fmt.Errorf("%s answered this already: %s", cmp.Or(o.By.Name, o.By.Login), o.Answer)}
	default:
		return ErrAnswered{errors.New("this question is not open")}
	}
	text, err := answerText(c.Asking.Questions[0], parts)
	if err != nil {
		return err
	}
	return m.sayAs(c, text, nil, by, nil, now, clip(text))
}

// ErrAnswer is an answer that does not fit its question.
type ErrAnswer struct{ error }

func answerText(q fleetapi.ChatQuestionPart, parts []fleetapi.ChatAnswerPart) (string, error) {
	if len(parts) != 1 {
		return "", ErrAnswer{errors.New("want one answer: this is one question")}
	}
	p := parts[0]
	own := strings.TrimSpace(p.Text)
	switch {
	case len(p.Choices) == 0 && own == "":
		return "", ErrAnswer{errors.New("a choice or a text is required")}
	case !q.Multi && (len(p.Choices) > 1 || len(p.Choices) == 1 && own != ""):
		return "", ErrAnswer{errors.New("this question takes one choice, or a text")}
	}
	var out []string
	for _, l := range p.Choices {
		if !slices.ContainsFunc(q.Options, func(o fleetapi.ChatOption) bool { return o.Label == l }) {
			return "", ErrAnswer{fmt.Errorf("%q is not one of the choices", l)}
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	if own != "" {
		out = append(out, own)
	}
	return strings.Join(out, ", "), nil
}
