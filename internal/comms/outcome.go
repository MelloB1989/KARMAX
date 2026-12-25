package comms

import (
	"errors"
	"net"
	"net/textproto"
	"regexp"
	"strings"
)

// What a failed send came to. Only two things make it "failed", which may be
// sent again: it never reached the provider, or the provider clearly refused
// it. Everything else (a dropped connection, a timeout, a 5xx, an answer that
// cannot be read) is unknown, since the provider may have taken it.

// notSent is an error that says nothing went out, in its cause's own words.
type notSent struct{ error }

func (e notSent) Unwrap() error { return e.error }
func (notSent) NotSent() bool   { return true }

// NotSent marks err as a send that did not happen: stopped before the
// provider was called, or clearly refused by it. Its words stay the same.
func NotSent(err error) error {
	if err == nil {
		return nil
	}
	return notSent{err}
}

// partlySent is an error after part of a message went out.
type partlySent struct{ error }

func (e partlySent) Unwrap() error  { return e.error }
func (partlySent) PartlySent() bool { return true }

// PartlySent marks err as one that came after a part of the message was
// taken: sending it all again would say that part twice, so the outcome is
// unknown whatever the error. Its words stay the same.
func PartlySent(err error) error {
	if err == nil {
		return nil
	}
	return partlySent{err}
}

// RefusedStatus reports whether an HTTP status is a provider's clear refusal:
// any 4xx but 408, which says the request was not read in time, not that it
// was refused. A 5xx may come after the message was taken.
func RefusedStatus(status int) bool { return status/100 == 4 && status != 408 }

// SlackRefused reports whether a Slack error code is a clear refusal: any but
// the few by which Slack says it failed itself, perhaps after posting.
func SlackRefused(code string) bool {
	switch strings.TrimSpace(code) {
	case "", "fatal_error", "internal_error", "service_unavailable", "request_timeout":
		return false
	}
	return true
}

// refusedBefore is what a command line client says when it stopped before it
// handed the message on. wacli and its bridge: no such recipient or several,
// sending switched off or the chat locked, no text, a file it could not read
// or upload, no connection to begin with. `wacli send` puts "send: " before
// each (its die("send: %v")). All come before its call to
// WhatsApp; whatever its own store says comes after it.
var refusedBefore = regexp.MustCompile(`(?i)^(?:send: )?(?:` +
	`no matches found for |reference (?:is required|".*" is ambiguous)|` +
	`dnd mode is off|chat \S+ is locked$|text or media_path required|` +
	`read media file: |upload media: |(?:whatsapp )?client is not connected|` +
	`(?:\w+ "[^"]*": )?dial tcp .*connection refused$)`)

// LostWords reports whether a command line client's complaint leaves open
// that the message went: any but a refusal known to come before the send. No
// words at all say nothing either.
func LostWords(s string) bool { return !refusedBefore.MatchString(strings.TrimSpace(s)) }

// outcomeOf is what err, from sending a message, makes of the send: "" for
// one that did not happen and may be made again.
func outcomeOf(err error) SendState {
	if err == nil {
		return SendSent
	}
	var partly interface{ PartlySent() bool }
	if errors.As(err, &partly) && partly.PartlySent() {
		return SendUnknown
	}
	var says interface{ NotSent() bool }
	if errors.As(err, &says) && says.NotSent() {
		return ""
	}
	if errors.Is(err, ErrDuplicateSend) || errors.Is(err, errAbandoned) || errors.Is(err, ErrAnswered) || isAddressingMistake(err) {
		return "" // ErrAnswered: the door held the send back before the provider, so nothing went; isAddressingMistake: an address that names nobody, or a send stopped in its pause
	}
	var dns *net.DNSError
	var op *net.OpError
	if errors.As(err, &dns) || errors.As(err, &op) && op.Op == "dial" {
		return "" // never connected
	}
	if errors.Is(err, ErrUnknownOutcome) {
		return SendUnknown
	}
	var limited ErrRateLimited
	if errors.Is(err, ErrRejected) || errors.As(err, &limited) {
		return ""
	}
	// A mail server's reply code is its answer; 421 closes the connection at
	// any moment, so it answers nothing.
	var smtp *textproto.Error
	if errors.As(err, &smtp) && smtp.Code >= 400 && smtp.Code != 421 {
		return ""
	}
	return SendUnknown
}

// DidNotSend reports whether err, from a send, says that surely nothing went.
func DidNotSend(err error) bool { return err != nil && outcomeOf(err) == "" }

// ErrCannotTell is a lookup that found neither the message nor its absence.
var ErrCannotTell = errors.New("the provider's history does not say whether it was sent")

// SaidIn reads an account's own messages since a send as a lookup of it: the
// message is there, or nothing was said at all, or (ErrCannotTell) something
// was that does not read the same. A provider may reformat what it is given,
// so other words are never taken as proof that it did not arrive.
func SaidIn(own []string, text string) (bool, error) {
	want := strings.Join(strings.Fields(text), " ")
	for _, s := range own {
		if strings.Join(strings.Fields(s), " ") == want {
			return true, nil
		}
	}
	if len(own) > 0 {
		return false, ErrCannotTell
	}
	return false, nil
}
