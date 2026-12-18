// Package voice is the standard a voice integration plugs into.
//
// The audio never comes here. An integration — wacli's WhatsApp calling today,
// anything with a microphone tomorrow — owns transport, media, transcription,
// synthesis, turn-taking and barge-in, and crosses this boundary with TEXT: it
// reports what the caller said and is told what to say back. That is the whole
// contract, and it is what lets one Brain serve every integration while
// integrations vary freely underneath.
//
// The first cut streamed raw audio into KARMAX and ran the speech pipeline
// here. It worked, and every part of it was in the wrong place: speech belongs
// with the thing holding the call, and the daemon's job is deciding what to
// say. What remains here is exactly that decision, plus the registry that lets
// several integrations offer calls at once.
package voice

import "context"

// Utterance is one settled thing the caller said.
type Utterance struct {
	CallID   string
	Peer     string
	PeerName string
	Language string
	Text     string
	// Interrupted means the caller said this before the previous reply was
	// heard in full — they cut it off, or spoke again before it played. A
	// brain that knows this can pick up rather than assume it landed.
	Interrupted bool
	// Overheard is what was said on the line since the last answered turn and judged not meant for
	// the assistant, so a later "what do you think?" has something to refer to.
	Overheard []string
	// Speaker is who said it, on a line several people share; empty on a call with one caller.
	Speaker string
}

// Heard is what the caller has said so far in a turn that has not ended.
type Heard struct {
	Text string
	// Speaking means the assistant is mid-reply while this is said.
	Speaking bool
	// Newest is the part of Text said since it was last judged over the same reply; empty when
	// Text is all new. An order to stop that follows a run of listening noises is in here.
	Newest    string
	Overheard []string
	// Before is the turn the assistant already took up when Text is that turn with late-transcribed
	// words added; the verdict then says whether they change it.
	Before string
}

// Verdict is a Screener's judgement of what it heard.
type Verdict struct {
	// Respond: the words call for an answer from the assistant.
	Respond bool
	// Done: the speaker finished the thought rather than pausing mid-sentence.
	Done bool
	// Stop: the assistant should stop talking and let them speak; judged only while it speaks.
	Stop bool
	// Amends: the late words change what the assistant should say; judged only with Before.
	Amends bool
}

// Screener is a Brain that judges what it hears before answering: whether it was meant for the
// assistant, whether the speaker has finished, and whether to stop talking over them. Screen never
// fails; when it cannot judge it returns the verdict to answer and to stop.
type Screener interface {
	Screen(ctx context.Context, h Heard) Verdict
}

// Steady is a Screener whose reply nothing cuts but its own stop verdict: on a call where Steady
// reports true, words said over the reply are not taken up as a turn, and the integration is asked
// not to lower the reply while a sound is judged.
type Steady interface {
	Steady() bool
}

type sayKey struct{}

// WithSay carries the function a brain streams speech through while it is still
// composing: it speaks text now, as part of the reply being built, and reports
// false once that reply is no longer wanted (the caller moved on, or the call ended).
func WithSay(ctx context.Context, say func(text string) bool) context.Context {
	return context.WithValue(ctx, sayKey{}, say)
}

// SayFrom is the streaming function for this turn, or nil when the integration cannot stream.
func SayFrom(ctx context.Context) func(text string) bool {
	say, _ := ctx.Value(sayKey{}).(func(string) bool)
	return say
}

// Reply is what to do about it.
type Reply struct {
	// Text is spoken to the caller. Empty says nothing, which is the right
	// response to a cough. A brain that streamed its reply through SayFrom
	// leaves out what it already said.
	Text string
	// Hangup ends the call after Text (if any) is spoken.
	Hangup bool
}

// Brain decides what a call says. One conversation, one Brain: implementations
// carry per-call history and are built fresh by a Factory.
type Brain interface {
	// Greeting opens the call before the caller has said anything.
	Greeting(ctx context.Context, peer string) string
	// Answer is called once per settled utterance.
	Answer(ctx context.Context, u Utterance) (Reply, error)
}

// Notifier is a Brain with something to say when nobody asked — a task it
// handed off finishing mid-call. The server speaks whatever arrives on the
// channel; the brain closes it, or simply stops sending, when the call ends.
type Notifier interface {
	Notices() <-chan Reply
}

// Listener is a Brain that wants to know when a reply did not reach the
// caller (it was cut off, or dropped before it played), so that what it
// believes was said matches what was heard.
type Listener interface {
	ReplyUnheard()
}

// Ender is a Brain that wants to know the call is over — to stop waiting on
// work, or to route a late result somewhere the caller will still see it.
type Ender interface {
	End()
}

// RoomSizer is a Brain that wants to know how many are on a shared line (a meeting), the
// assistant included, as the integration counts them: a meeting of the assistant and one person
// is a conversation with that person, not a room to stay quiet in.
type RoomSizer interface {
	SetParticipants(n int)
}

// Factory builds the brain for one call. A conversation has its own history,
// and one shared across calls would let yesterday's call answer today's.
type Factory func(Call) Brain

// Call is what the integration said about a call when it connected.
type Call struct {
	CallID, Peer, PeerName, Direction, Language string
	// Brief is why an outbound call was placed; empty on ordinary calls.
	Brief string
	// Tags says the voice performs inline audio tags like [laughs].
	Tags bool
	// VoiceName is what the voice is called, which callers may address the assistant by.
	VoiceName string
	// Provider is the integration the call came through; "" is one that does
	// not say (wacli's WhatsApp calling).
	Provider string
	// Unverified: the integration cannot vouch for Peer. A WhatsApp caller is
	// who WhatsApp says they are; a telephone caller ID is whatever the caller
	// set. An unverified caller is never the operator.
	Unverified bool
}

// CallOptions shape an outgoing call.
type CallOptions struct {
	Language string
	Voice    string
	RingFor  int // seconds; zero means the integration's default
	// Brief is why the call is placed: what the brain opens with and what it
	// is there to get done. A call without one has nothing to say when the
	// person answers.
	Brief string
}

// Provider is a voice integration that can place calls. Answering is the
// integration's own affair — it hears the ring, it holds the media — so the
// interface carries only what KARMAX initiates.
type Provider interface {
	Name() string
	Place(ctx context.Context, to string, opts CallOptions) error
}
