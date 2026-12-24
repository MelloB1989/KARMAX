package runtime

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// The decision on a message that may answer an approval, in one table.
//
// Who wrote it is known by how it reached the chat, never by its words: the
// operator's own messages came in to KARMAX from them (stored inbound in
// their chat, or the message this turn answers); KARMAX's are the ones it
// sent (stored outbound); anything else in the account's history (a session's
// shell, another device, another member of a group) is somebody else's, and
// so is a message that cannot be matched to one stored (writerOf).
//
//	who        what        code named   open      outcome
//	operator   clear yes   yes          any       approve (the code picks it)
//	operator   clear yes   no           one       approve, where a plain yes will do
//	operator   clear yes   no           several   leave open: ask which
//	operator   clear no    yes          any       reject
//	operator   clear no    no           one       reject
//	operator   clear no    no           several   leave open: ask which
//	operator   question    any          any       leave open, to the session
//	operator   other       any          any       leave open, to the session
//	KARMAX     any         the request  any       nothing
//	KARMAX     any         elsewhere    any       void
//	anyone     any         yes          any       void
//	anyone     any         no           any       nothing (but a plain yes after it is not plain)
//
// "approve" and "reject" are what the message says; the checks after it
// (the hard floor, what was shown, a code that is stale or void) can still
// leave the request open. Only a message not by the operator that holds a
// code, and is not the request itself, voids it.

// writer is who wrote a message.
type writer int

const (
	byOperator writer = iota
	byKarmax
	byOther
)

// saying is what a message says to an approval.
type saying int

const (
	clearYes saying = iota
	clearNo
	asking
	otherWords
)

// outcome is what a message does to an approval.
type outcome int

const (
	nothing outcome = iota
	approve
	reject
	leaveOpen
	voidCode
)

// decision is the table above.
func decision(w writer, s saying, codeNamed, theRequest bool, open int) outcome {
	switch w {
	case byKarmax:
		if codeNamed && !theRequest {
			return voidCode
		}
		return nothing
	case byOther:
		if codeNamed {
			return voidCode
		}
		return nothing
	}
	switch {
	case s == clearYes && (codeNamed || open == 1):
		return approve
	case s == clearNo && (codeNamed || open == 1):
		return reject
	}
	return leaveOpen
}

// sayingOf reads own (a message's own words) as an answer to the approval
// whose code is code ("" for none).
func sayingOf(own, code string) saying {
	if code != "" {
		switch {
		case names("yes", code, own):
			return clearYes
		case names("no", code, own):
			return clearNo
		}
		if _, _, named := codeSpan(own, map[string]bool{strings.ToLower(code): true}); named {
			if strings.ContainsAny(own, "?¿؟") {
				return asking
			}
			return otherWords
		}
	}
	switch answerOf(comms.Plain(own)) {
	case saysYes:
		return clearYes
	case saysNo:
		return clearNo
	}
	if strings.ContainsAny(own, "?¿؟") {
		return asking
	}
	return otherWords
}

// writerOf is who wrote m, a message of the account's history in the
// operator's chat, by how it reached the chat: in to KARMAX from the operator,
// out from KARMAX, or neither. A stored message is the same as m by the
// provider's id where both have one; else by channel, chat, direction, sender
// and time: stored after the request was first shown (shown), and within
// writerClock of m. Equal words are never enough. What matches nothing is
// unknown, which counts as somebody else's (byOther).
func (t *proposalDecideTool) writerOf(m comms.SentText, shown time.Time) writer {
	text := strings.TrimSpace(m.Text)
	if text == strings.TrimSpace(t.msg.text) && near(m.At, cmp.Or(t.msg.written, time.Now())) {
		return byOperator // the message this turn answers
	}
	// The chat as the event names it, and as a store of another channel may
	// (without the platform's domain).
	var stored []store.StoredChannelMessage
	for _, chat := range slices.Compact([]string{t.msg.chat, strings.SplitN(t.msg.chat, "@", 2)[0]}) {
		got, err := t.store.ListChannelMessages(chat, writerLook)
		if err != nil {
			return byOther
		}
		stored = append(stored, got...)
	}
	stored = slices.DeleteFunc(stored, func(s store.StoredChannelMessage) bool {
		return t.msg.kind != "" && s.ChannelType != t.msg.kind
	})
	if m.ID != "" {
		for _, s := range stored {
			if s.ID == m.ID || strings.HasSuffix(s.ID, "/"+m.ID) || echoOf(s) == m.ID {
				return t.writerOfStored(s)
			}
		}
	}
	key, masked := textKey(text), textKey(approvalCodes.Mask(text))
	for _, s := range stored {
		k := textKey(s.Content)
		if (k == key || k == masked) && near(s.CreatedAt, m.At) && !s.CreatedAt.Before(shown.Add(-writerClock)) {
			if w := t.writerOfStored(s); w != byOther {
				return w
			}
		}
	}
	return byOther
}

// writerOfStored is who wrote a stored message of the operator's chat: the
// operator, when it came in from them (in a group, from them alone); KARMAX,
// when KARMAX sent it. A send seen only by its echo is somebody else's.
func (t *proposalDecideTool) writerOfStored(s store.StoredChannelMessage) writer {
	switch {
	case s.Direction == "inbound" && (t.msg.sender == "" || s.SenderID == t.msg.sender):
		return byOperator
	case s.Direction == "outbound" && echoOf(s) == "" && s.SenderID != comms.ProducerWacli:
		return byKarmax
	}
	return byOther
}

// echoOf is the provider's id of a send recorded only by its echo, or "".
func echoOf(s store.StoredChannelMessage) string {
	var meta struct {
		Source    string `json:"source"`
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal([]byte(s.Metadata), &meta) != nil || meta.Source != "echo" {
		return ""
	}
	return cmp.Or(meta.MessageID, "echo")
}

// writerClock is how far apart the provider's clock and the time a message was
// stored may be for the two to be one message.
const writerClock = 30 * time.Second

// near reports two times within writerClock of each other.
func near(a, b time.Time) bool {
	d := a.Sub(b)
	return d <= writerClock && d >= -writerClock
}

// writerLook is how many of the chat's last messages say who wrote one.
const writerLook = 200
