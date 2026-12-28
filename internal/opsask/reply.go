package opsask

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"go.uber.org/zap"
)

// Target is one of the operator's own chats.
type Target struct {
	// Channel is the KARMAX channel id.
	Channel string `json:"channel"`
	// To is the send target on that channel; empty is the channel's default.
	To string `json:"to,omitempty"`
	// From are the operator's own sender ids (a phone, users/<id>): their
	// message decides wherever they write it.
	From []string `json:"from,omitempty"`
	// Chats are the operator's one-to-one chats, where every message is theirs.
	Chats []string `json:"chats,omitempty"`
}

// TargetsFromChannels picks the channels marked operator in karmax.yaml:
//
//	comms:
//	  channels:
//	    - id: whatsapp
//	      type: whatsapp
//	      settings:
//	        target_chat: "15550000000"
//	        operator: "true"
//	    - id: gchat
//	      type: webhook
//	      settings:
//	        preset: googlechat
//	        operator: "true"
//	        operator_target: ""            # send target; empty = the channel default
//	        operator_from: users/1234567   # senders whose replies decide; never a space
func TargetsFromChannels(chs []config.ChannelConfig) ([]Target, error) {
	var out []Target
	for _, ch := range chs {
		if !truthy(ch.Settings["operator"]) {
			continue
		}
		t := Target{Channel: ch.ID, To: strings.TrimSpace(ch.Settings["operator_target"])}
		for _, f := range strings.Split(ch.Settings["operator_from"], ",") {
			if f = strings.TrimSpace(f); f == "" {
				continue
			}
			if strings.HasPrefix(strings.ToLower(f), "spaces/") {
				return nil, fmt.Errorf("channel %s: operator_from %q is a space; name the operator's user id (users/<id>), since anyone in a space can write there", ch.ID, f)
			}
			t.From = append(t.From, f)
		}
		// On WhatsApp the operator's own chat is their number.
		if ch.Type == "whatsapp" {
			for _, c := range []string{t.To, ch.Settings["target_chat"]} {
				if c = strings.TrimSpace(c); c != "" {
					t.Chats = append(t.Chats, c)
				}
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "on", "1":
		return true
	}
	return false
}

func (s *Service) target(channelID string) (Target, bool) {
	for _, t := range s.cfg.Targets {
		if t.Channel == channelID {
			return t, true
		}
	}
	return Target{}, false
}

// fromOperator reports whether msg is the operator writing: a sender named as
// theirs anywhere, or, outside a group, a sender the channel vouches for or a
// chat configured as theirs. A chat or space id never vouches in a group,
// and nothing does on a channel that checks no token.
func fromOperator(t Target, msg comms.Message) bool {
	if msg.SenderUnverified {
		return false
	}
	sender := normalize(msg.SenderID)
	for _, f := range t.From {
		if n := normalize(f); n != "" && n == sender {
			return true
		}
	}
	if g, _ := msg.Metadata["is_group"].(bool); g {
		return false
	}
	if op, _ := msg.Metadata["sender_is_operator"].(bool); op {
		return true
	}
	chat := normalize(msg.ChannelID)
	for _, c := range t.Chats {
		if n := normalize(c); n != "" && n == chat {
			return true
		}
	}
	return false
}

func normalize(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(s)), "+")
	if i := strings.IndexAny(s, "@:"); i >= 0 {
		s = s[:i]
	}
	return s
}

// reply is an answer as written: a code (empty when the message is a reply to
// the ask itself), the word chosen, and anything after as the reason.
type reply struct {
	code, verb, reason string
}

const trimPunct = ".,:;!?\"'()[]*_-—"

func parseReply(text string) (reply, bool) {
	words := strings.Fields(text)
	if len(words) == 0 {
		return reply{}, false
	}
	clean := func(w string) string { return strings.Trim(w, trimPunct) }
	w0 := clean(words[0])
	w1 := ""
	if len(words) > 1 {
		w1 = clean(words[1])
	}
	rest := func(n int) string {
		r := text
		for i := 0; i < n; i++ {
			r = strings.TrimSpace(r)
			r = r[len(words[i]):]
		}
		return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(r), trimPunct))
	}
	switch {
	case isCode(w0) && w1 != "" && !isCode(w1):
		return reply{code: strings.ToUpper(w0), verb: strings.ToLower(w1), reason: rest(2)}, true
	case isCode(w1) && w0 != "":
		return reply{code: strings.ToUpper(w1), verb: strings.ToLower(w0), reason: rest(2)}, true
	case !isCode(w0) && w0 != "":
		return reply{verb: strings.ToLower(w0), reason: rest(1)}, true
	}
	return reply{}, false
}

var synonyms = map[string][]string{
	"approve": {"approve", "approved", "yes", "y", "ok", "okay", "accept", "lgtm", "go", "👍", "✅"},
	"deny":    {"deny", "denied", "no", "n", "reject", "rejected", "nope", "👎", "❌"},
	"reject":  {"reject", "rejected", "deny", "denied", "no", "n", "nope", "👎", "❌"},
	"pass":    {"pass", "passed", "yes", "y", "ok", "okay", "👍", "✅"},
	"fail":    {"fail", "failed", "no", "n", "nope", "👎", "❌"},
}

// matchOption maps a word to one of the ask's options.
func matchOption(options []string, word string) (string, bool) {
	word = strings.ToLower(strings.Trim(strings.TrimSpace(word), trimPunct))
	for _, o := range options {
		if o == word {
			return o, true
		}
	}
	for _, o := range options {
		for _, syn := range synonyms[o] {
			if syn == word {
				return o, true
			}
		}
	}
	return "", false
}

// recentlyClosed is how long after an ask closes an answer naming it is still
// told so rather than passed on as chat.
const recentlyClosed = time.Hour

// HandleInbound is the comms interceptor: it consumes a message only when it
// is the operator answering an ask they can mean — its code, or a quoted reply
// to that ask's own post — and lets every other message through untouched.
func (s *Service) HandleInbound(channelID string, msg comms.Message) bool {
	t, ok := s.target(channelID)
	if !ok || msg.Direction == comms.Outbound || !fromOperator(t, msg) {
		return false
	}
	r, ok := parseReply(msg.Content)
	if !ok {
		return false
	}
	var a Ask
	if r.code != "" {
		var err error
		if a, err = s.Get(r.code); err != nil {
			if !errors.Is(err, ErrNotFound) {
				s.log.Warn("ask reply not handled", zap.Error(err))
			}
			return false
		}
		if !s.live(a) {
			return false
		}
		if _, ok := matchOption(a.Options, r.verb); !ok && !knownVerb(r.verb) {
			return false
		}
	} else {
		var found bool
		if a, found = s.repliedTo(channelID, msg); !found || !s.live(a) {
			return false
		}
		if _, ok := matchOption(a.Options, r.verb); !ok {
			return false
		}
	}
	by := msg.SenderName
	if by == "" {
		by = "operator"
	}
	decided, err := s.Decide(a.ID, r.verb, r.reason, by, channelID)
	switch {
	case errors.Is(err, ErrBadOption):
		s.answer(channelID, msg, fmt.Sprintf("%s: answer with %s.", a.Code, strings.Join(a.Options, " or ")))
	case errors.Is(err, ErrAlreadyClosed) && decided.State == StateExpired:
		s.answer(channelID, msg, fmt.Sprintf("%s already expired: %s", decided.Code, decided.Title))
	case errors.Is(err, ErrAlreadyClosed):
		s.answer(channelID, msg, "Already decided — "+decidedLine(decided))
	case err != nil:
		s.log.Warn("ask decision failed", zap.String("ask", a.Code), zap.Error(err))
		return false
	}
	return true
}

// live is an ask an answer can still be about: pending, or closed so lately
// that the operator is answering it late.
func (s *Service) live(a Ask) bool {
	closedAt := a.Expires
	switch {
	case a.State == StatePending:
		return true
	case a.DecidedAt != nil:
		closedAt = *a.DecidedAt
	}
	return s.cfg.Now().Sub(closedAt) < recentlyClosed
}

// knownVerb is a word that reads as an answer to any ask.
func knownVerb(word string) bool {
	for _, syns := range synonyms {
		for _, syn := range syns {
			if syn == word {
				return true
			}
		}
	}
	return false
}

// repliedTo finds the ask whose own post a code-less answer replies to: the
// thread it was posted in, or the message a quote names. Nothing else counts,
// however few asks are open.
func (s *Service) repliedTo(channelID string, msg comms.Message) (Ask, bool) {
	threadKey, _ := msg.Metadata["thread_key"].(string)
	quotedID, _ := msg.Metadata["quoted_id"].(string)
	if msg.ReplyToID == "" && threadKey == "" && quotedID == "" {
		return Ask{}, false
	}
	recent, err := s.List("")
	if err != nil {
		s.log.Warn("ask reply not handled", zap.Error(err))
		return Ask{}, false
	}
	for _, a := range recent {
		for _, d := range a.Deliveries {
			if d.Channel != channelID || d.Error != "" {
				continue
			}
			if d.Thread != "" && (d.Thread == msg.ReplyToID || d.Thread == threadKey) {
				return a, true
			}
			if d.MessageID != "" && (d.MessageID == quotedID || d.MessageID == msg.ReplyToID) {
				return a, true
			}
		}
	}
	return Ask{}, false
}

func (s *Service) answer(channelID string, msg comms.Message, text string) {
	thread := msg.ReplyToID
	if k, _ := msg.Metadata["thread_key"].(string); k != "" {
		thread = k
	}
	if _, _, err := s.post(context.Background(), channelID, msg.ChannelID, thread, text); err != nil {
		s.log.Warn("ask answer not delivered", zap.String("channel", channelID), zap.Error(err))
	}
}
