package opsask

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
	// From are chat or sender ids whose messages count as the operator's.
	From []string `json:"from,omitempty"`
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
//	        operator_from: spaces/AAAA     # chats/senders whose replies decide
func TargetsFromChannels(chs []config.ChannelConfig) []Target {
	var out []Target
	for _, ch := range chs {
		if !truthy(ch.Settings["operator"]) {
			continue
		}
		t := Target{Channel: ch.ID, To: strings.TrimSpace(ch.Settings["operator_target"])}
		for _, f := range strings.Split(ch.Settings["operator_from"], ",") {
			if f = strings.TrimSpace(f); f != "" {
				t.From = append(t.From, f)
			}
		}
		if t.To != "" {
			t.From = append(t.From, t.To)
		}
		if ch.Type == "whatsapp" && ch.Settings["target_chat"] != "" {
			t.From = append(t.From, ch.Settings["target_chat"])
		}
		out = append(out, t)
	}
	return out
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

// fromOperator reports whether msg is the operator writing in their own chat:
// never a group, and either the channel vouches for the sender or the chat is
// one configured as theirs.
func fromOperator(t Target, msg comms.Message) bool {
	if g, _ := msg.Metadata["is_group"].(bool); g {
		return false
	}
	if op, _ := msg.Metadata["sender_is_operator"].(bool); op {
		return true
	}
	chat, sender := normalize(msg.ChannelID), normalize(msg.SenderID)
	for _, f := range t.From {
		if n := normalize(f); n != "" && (n == chat || n == sender) {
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

// HandleInbound is the comms interceptor: it consumes a message that answers
// an ask, and lets every other message through untouched.
func (s *Service) HandleInbound(channelID string, msg comms.Message) bool {
	t, ok := s.target(channelID)
	if !ok || msg.Direction == comms.Outbound {
		return false
	}
	r, ok := parseReply(msg.Content)
	if !ok || !fromOperator(t, msg) {
		return false
	}
	var a Ask
	var err error
	if r.code != "" {
		if a, err = s.Get(r.code); errors.Is(err, ErrNotFound) {
			s.answer(channelID, msg, fmt.Sprintf("There is no ask %s.", r.code))
			return true
		}
	} else {
		var found bool
		a, found, err = s.repliedTo(channelID, msg, r.verb)
		if errors.Is(err, errAmbiguous) {
			return true
		}
		if !found {
			return false
		}
	}
	if err != nil {
		s.log.Warn("ask reply not handled", zap.Error(err))
		return false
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

var errAmbiguous = errors.New("several asks open")

// repliedTo finds the ask a code-less answer is replying to: the thread it
// was posted in, or, for a quoted reply where only one ask is open on this
// channel, that one.
func (s *Service) repliedTo(channelID string, msg comms.Message, verb string) (Ask, bool, error) {
	threadKey, _ := msg.Metadata["thread_key"].(string)
	quoted, _ := msg.Metadata["quoted_is_from_me"].(bool)
	if msg.ReplyToID == "" && threadKey == "" && !quoted {
		return Ask{}, false, nil
	}
	// Every recent ask, not only pending ones: an answer in the thread of one
	// already decided is told so rather than passed on as chat.
	recent, err := s.List("")
	if err != nil {
		return Ask{}, false, err
	}
	var here []Ask
	for _, a := range recent {
		if _, ok := matchOption(a.Options, verb); !ok {
			continue
		}
		for _, d := range a.Deliveries {
			if d.Channel != channelID || d.Error != "" {
				continue
			}
			if d.Thread != "" && (d.Thread == msg.ReplyToID || d.Thread == threadKey) {
				return a, true, nil
			}
			if a.State == StatePending {
				here = append(here, a)
			}
			break
		}
	}
	if !quoted || len(here) == 0 {
		return Ask{}, false, nil
	}
	if len(here) > 1 {
		codes := make([]string, len(here))
		for i, a := range here {
			codes[i] = a.Code
		}
		s.answer(channelID, msg, fmt.Sprintf("Several asks are open (%s): reply with the code, e.g. \"approve %s\".",
			strings.Join(codes, ", "), codes[0]))
		return Ask{}, false, errAmbiguous
	}
	return here[0], true, nil
}

func (s *Service) answer(channelID string, msg comms.Message, text string) {
	thread := msg.ReplyToID
	if k, _ := msg.Metadata["thread_key"].(string); k != "" {
		thread = k
	}
	if _, err := s.send.PostThread(context.Background(), channelID, msg.ChannelID, thread, text); err != nil {
		s.log.Warn("ask answer not delivered", zap.String("channel", channelID), zap.Error(err))
	}
}
