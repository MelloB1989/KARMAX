package runtime

import (
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// The decision on a message that may answer an approval, in one table.
//
// Who wrote it is known by how it reached the chat, never by its words: the
// operator's own messages came in to KARMAX from them (stored inbound in
// their chat, or the message this turn answers); KARMAX's are the ones it
// sent (stored outbound); anything else in the account's history (a session's
// shell, another device) is somebody else's.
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

// writerOf is who wrote a message of the account's history in the operator's
// chat, by how it reached the chat: in to KARMAX from the operator, out from
// KARMAX, or neither.
func (t *proposalDecideTool) writerOf(text string) writer {
	text = strings.TrimSpace(text)
	if text == strings.TrimSpace(t.msg.text) {
		return byOperator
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
	key, masked := textKey(text), textKey(approvalCodes.Mask(text))
	for _, m := range stored {
		if k := textKey(m.Content); k == key || k == masked {
			if m.Direction == "inbound" {
				return byOperator
			}
			return byKarmax
		}
	}
	return byOther
}

// writerLook is how many of the chat's last messages say who wrote one.
const writerLook = 200
