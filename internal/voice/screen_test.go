package voice

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// screenBrain judges by keyword: "psst" is side talk, a trailing "and" is unfinished, "wait" stops it.
type screenBrain struct {
	testBrain
	mu      sync.Mutex
	judged  []Heard
	answers []Utterance
	slow    time.Duration
}

func (b *screenBrain) Screen(_ context.Context, h Heard) Verdict {
	b.mu.Lock()
	b.judged = append(b.judged, h)
	b.mu.Unlock()
	return Verdict{
		Respond: !strings.Contains(h.Text, "psst"),
		Done:    !strings.HasSuffix(h.Text, " and"),
		Stop:    strings.Contains(h.Text, "wait"),
		Amends:  h.Before != "" && strings.Contains(h.Text, "stories"),
	}
}

func (b *screenBrain) Answer(ctx context.Context, u Utterance) (Reply, error) {
	b.mu.Lock()
	b.answers = append(b.answers, u)
	b.mu.Unlock()
	if b.slow > 0 {
		select {
		case <-time.After(b.slow):
		case <-ctx.Done():
			return Reply{}, ctx.Err()
		}
	}
	return Reply{Text: "answer to " + u.Text}, nil
}

func (b *screenBrain) answered() []Utterance {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Utterance(nil), b.answers...)
}

// waitAnswered is what the brain was asked, once it was asked anything: the ack
// goes out just before the brain gets the turn, so right after an ack there may
// be nothing yet.
func (b *screenBrain) waitAnswered(t *testing.T) []Utterance {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if got := b.answered(); len(got) > 0 {
			return got
		}
	}
	return nil
}

func newScreenBrain() *screenBrain {
	return &screenBrain{testBrain: testBrain{notices: make(chan Reply, 1), ended: make(chan struct{})}}
}

func startScreened(t *testing.T, brain Brain) (func(wire), func(time.Duration) (wire, bool), func()) {
	t.Helper()
	conn, done := dial(t, brain)
	send(t, conn, wire{Type: "start", CallID: "t"})
	if h, ok := recv(t, conn, 2*time.Second); !ok || h.Type != "hello" || !h.Screens {
		t.Fatalf("a screening brain must announce itself before the greeting, got %+v", h)
	}
	if g, ok := recv(t, conn, 2*time.Second); !ok || g.Text != "hi" {
		t.Fatalf("greeting = %+v", g)
	}
	return func(m wire) { send(t, conn, m) }, func(d time.Duration) (wire, bool) { return recv(t, conn, d) }, done
}

func TestHearingOverAReplyGetsAStopVerdict(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	put(wire{Type: "hearing", Seq: 1, Text: "mm-hmm", Speaking: true})
	if v, ok := get(time.Second); !ok || v.Type != "verdict" || v.Seq != 1 || v.Stop {
		t.Fatalf("a listening noise must not stop the reply: %+v", v)
	}
	put(wire{Type: "hearing", Seq: 2, Text: "wait no", Speaking: true})
	if v, ok := get(time.Second); !ok || v.Type != "verdict" || v.Seq != 2 || !v.Stop {
		t.Fatalf("an interruption must stop the reply: %+v", v)
	}
}

func TestSideTalkIsIgnoredAndCarriedIntoTheNextTurn(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "psst did you eat"})
	if m, ok := get(time.Second); !ok || m.Type != "ignore" || m.For != 1 {
		t.Fatalf("side talk must be ignored, got %+v", m)
	}
	put(wire{Type: "utterance", ID: 2, Text: "what time is it"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" || m.For != 2 {
		t.Fatalf("want ack for 2, got %+v", m)
	}
	if m, ok := get(time.Second); !ok || m.Type != "say" || m.For != 2 {
		t.Fatalf("want the reply to 2, got %+v", m)
	}
	got := brain.waitAnswered(t)
	if len(got) != 1 || got[0].Text != "what time is it" || len(got[0].Overheard) != 1 || got[0].Overheard[0] != "psst did you eat" {
		t.Fatalf("answers = %+v", got)
	}
}

func TestAJudgementOfTheSameWordsIsReused(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "hearing", Seq: 1, Text: "what's the weather"})
	time.Sleep(screenSettle + 100*time.Millisecond)
	put(wire{Type: "utterance", ID: 1, Text: "What's the weather?"})
	for {
		m, ok := get(time.Second)
		if !ok {
			t.Fatal("no reply")
		}
		if m.Type == "say" {
			break
		}
	}
	brain.mu.Lock()
	n := len(brain.judged)
	brain.mu.Unlock()
	if n != 1 {
		t.Fatalf("judged %d times, want once", n)
	}
}

func TestAnUnfinishedTurnWaitsForTheRest(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "send the report to Bram and"})
	time.Sleep(400 * time.Millisecond)
	put(wire{Type: "utterance", ID: 2, Text: "cc me"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" || m.For != 2 {
		t.Fatalf("want ack for 2, got %+v", m)
	}
	got := brain.waitAnswered(t)
	if len(got) != 1 || got[0].Text != "send the report to Bram and cc me" {
		t.Fatalf("answers = %+v", got)
	}
}

func TestAnUnfinishedTurnIsAnsweredIfNothingFollows(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "tell me about the weather and"})
	start := time.Now()
	m, ok := get(3 * time.Second)
	if !ok || m.Type != "ack" || m.For != 1 {
		t.Fatalf("want ack for 1, got %+v", m)
	}
	if waited := time.Since(start); waited < holdUnfinished-100*time.Millisecond {
		t.Fatalf("answered after %v, before the hold", waited)
	}
}

func TestSideTalkDoesNotAbandonTheAnswerInProgress(t *testing.T) {
	brain := newScreenBrain()
	brain.slow = 500 * time.Millisecond
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "what's on today"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" {
		t.Fatalf("want ack, got %+v", m)
	}
	time.Sleep(100 * time.Millisecond)
	put(wire{Type: "utterance", ID: 2, Text: "psst pass the salt"})
	sawIgnore, sawReply := false, false
	for !(sawIgnore && sawReply) {
		m, ok := get(2 * time.Second)
		if !ok {
			t.Fatalf("ignore=%v reply=%v", sawIgnore, sawReply)
		}
		sawIgnore = sawIgnore || (m.Type == "ignore" && m.For == 2)
		sawReply = sawReply || (m.Type == "say" && m.For == 1 && m.Text == "answer to what's on today")
	}
}

func TestLateWordsThatChangeNothingDoNotRestartTheAnswer(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "how do I make filter"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" {
		t.Fatalf("want ack, got %+v", m)
	}
	put(wire{Type: "utterance", ID: 2, Text: "coffee", Tail: true})
	for {
		m, ok := get(time.Second)
		if !ok {
			t.Fatal("no ignore for the late words")
		}
		if m.Type == "ack" && m.For == 2 {
			t.Fatal("late words that change nothing restarted the answer")
		}
		if m.Type == "ignore" && m.For == 2 {
			break
		}
	}
	if got := brain.waitAnswered(t); len(got) != 1 {
		t.Fatalf("answers = %+v", got)
	}
}

func TestLateWordsThatChangeTheTurnAreAnsweredWhole(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "brief me on the ORG pipeline and the ORG"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" {
		t.Fatalf("want ack, got %+v", m)
	}
	put(wire{Type: "utterance", ID: 2, Text: "stories", Tail: true})
	for {
		m, ok := get(2 * time.Second)
		if !ok {
			t.Fatal("the amended turn was not answered")
		}
		if m.Type == "say" && m.For == 2 {
			if m.Text != "answer to brief me on the ORG pipeline and the ORG stories" {
				t.Fatalf("reply = %q", m.Text)
			}
			return
		}
	}
}

func TestLateWordsOfSideTalkAreJudgedWithIt(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "psst pass the"})
	if m, ok := get(time.Second); !ok || m.Type != "ignore" {
		t.Fatalf("want ignore, got %+v", m)
	}
	put(wire{Type: "utterance", ID: 2, Text: "salt", Tail: true})
	if m, ok := get(time.Second); !ok || m.Type != "ignore" || m.For != 2 {
		t.Fatalf("want ignore for the tail of side talk, got %+v", m)
	}
}

func TestAProvisionalReplyWaitsForItsWordsToSettle(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "what's on today", Provisional: true})
	if m, ok := get(time.Second); !ok || m.Type != "ack" {
		t.Fatalf("want ack, got %+v", m)
	}
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	put(wire{Type: "settled", For: 1})
	m, ok := get(time.Second)
	if !ok || m.Type != "say" || m.For != 1 {
		t.Fatalf("want the held reply, got %+v", m)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("the reply was not released when its words settled")
	}
}

func TestAProvisionalReplyIsReleasedWithoutASettle(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	start := time.Now()
	put(wire{Type: "utterance", ID: 1, Text: "what's on today", Provisional: true})
	get(time.Second) // ack
	m, ok := get(3 * time.Second)
	if !ok || m.Type != "say" {
		t.Fatalf("want the reply, got %+v", m)
	}
	if waited := time.Since(start); waited < settleWait-100*time.Millisecond {
		t.Fatalf("released after %v, before settleWait", waited)
	}
}

func TestLateWordsThatChangeAProvisionalTurnReplaceItsHeldReply(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "brief me on the ORG", Provisional: true})
	get(time.Second) // ack 1
	put(wire{Type: "utterance", ID: 2, Text: "stories", Tail: true})
	for {
		m, ok := get(3 * time.Second)
		if !ok {
			t.Fatal("no reply to the whole turn")
		}
		if m.Type == "say" && m.For == 1 {
			t.Fatalf("the held reply to the cut-off words was spoken: %+v", m)
		}
		if m.Type == "say" && m.For == 2 {
			return
		}
	}
}

func TestLateWordsThatChangeNothingReleaseTheHeldReply(t *testing.T) {
	put, get, done := startScreened(t, newScreenBrain())
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "how do I make filter", Provisional: true})
	get(time.Second) // ack 1
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	put(wire{Type: "utterance", ID: 2, Text: "coffee", Tail: true})
	for {
		m, ok := get(time.Second)
		if !ok {
			t.Fatal("the held reply never came")
		}
		if m.Type == "say" && m.For == 1 {
			if time.Since(start) > 500*time.Millisecond {
				t.Fatal("held until the timeout instead of released by the late words")
			}
			return
		}
	}
}

func TestTheJudgeIsToldWhichWordsAreNew(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "hearing", Seq: 1, Text: "okay okay", Speaking: true})
	if _, ok := get(time.Second); !ok {
		t.Fatal("no verdict for the first words")
	}
	put(wire{Type: "hearing", Seq: 2, Text: "okay okay wait stop", Speaking: true})
	if v, ok := get(time.Second); !ok || !v.Stop {
		t.Fatalf("the order to stop must stop the reply: %+v", v)
	}
	put(wire{Type: "hearing", Seq: 3, Text: "something else", Speaking: true})
	if _, ok := get(time.Second); !ok {
		t.Fatal("no verdict for a new stretch of talk")
	}
	brain.mu.Lock()
	defer brain.mu.Unlock()
	if len(brain.judged) != 3 {
		t.Fatalf("judged %d times, want 3", len(brain.judged))
	}
	for i, want := range []string{"", "wait stop", ""} {
		if got := brain.judged[i].Newest; got != want {
			t.Errorf("judgement %d: newest = %q, want %q", i+1, got, want)
		}
	}
}

func TestWordsSaidWhileQuietAreNotNewOverAReply(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "hearing", Seq: 1, Text: "so about", Speaking: false})
	if _, ok := get(time.Second); !ok {
		t.Fatal("no verdict")
	}
	put(wire{Type: "hearing", Seq: 2, Text: "so about tomorrow", Speaking: true})
	if _, ok := get(time.Second); !ok {
		t.Fatal("no verdict")
	}
	brain.mu.Lock()
	defer brain.mu.Unlock()
	if got := brain.judged[len(brain.judged)-1].Newest; got != "" {
		t.Errorf("newest = %q for words first judged over the reply", got)
	}
}

func TestNewWordsAreFoundThroughRevisedPunctuation(t *testing.T) {
	for _, c := range []struct{ text, before, want string }{
		{"Okay, okay, okay, sure. Hang up, hang up.", "okay okay okay.", "sure. Hang up, hang up."},
		{"That's fine, stop now", "that's fine.", "stop now"},
		{"okay okay", "okay okay", ""},
		{"okay", "okay okay", ""},
		{"no wait stop", "okay okay", ""},
		{"okay then stop", "", ""},
	} {
		if got := wordsSince(c.text, c.before); got != c.want {
			t.Errorf("wordsSince(%q, %q) = %q, want %q", c.text, c.before, got, c.want)
		}
	}
}

// steadyBrain is a screening brain whose reply only its stop verdict cuts.
type steadyBrain struct{ *screenBrain }

func (steadyBrain) Steady() bool { return true }

func startSteady(t *testing.T, brain Brain) (func(wire), func(time.Duration) (wire, bool), func()) {
	t.Helper()
	conn, done := dial(t, brain)
	send(t, conn, wire{Type: "start", CallID: "t"})
	if h, ok := recv(t, conn, 2*time.Second); !ok || h.Type != "hello" || !h.Screens || !h.Steady {
		t.Fatalf("a steady brain must say so before the greeting, got %+v", h)
	}
	if g, ok := recv(t, conn, 2*time.Second); !ok || g.Text != "hi" {
		t.Fatalf("greeting = %+v", g)
	}
	return func(m wire) { send(t, conn, m) }, func(d time.Duration) (wire, bool) { return recv(t, conn, d) }, done
}

func TestTalkOverASteadyReplyIsNotATurn(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startSteady(t, steadyBrain{brain})
	defer done()
	// Finished while the reply was still playing, and nothing in it stops the reply.
	put(wire{Type: "utterance", ID: 1, Text: "skip the mail part", Speaking: true})
	if m, ok := get(time.Second); !ok || m.Type != "ignore" || m.For != 1 {
		t.Fatalf("talk over a steady reply must be let go, got %+v", m)
	}
	// The same over a reply, with the word that stops it, is a turn.
	put(wire{Type: "utterance", ID: 2, Text: "wait skip the mail part", Speaking: true})
	if m, ok := get(time.Second); !ok || m.Type != "ack" || m.For != 2 {
		t.Fatalf("want ack for 2, got %+v", m)
	}
	if m, ok := get(time.Second); !ok || m.Type != "say" || m.For != 2 {
		t.Fatalf("want the reply to 2, got %+v", m)
	}
	// Said once the reply was over, it is a turn like any other.
	put(wire{Type: "utterance", ID: 3, Text: "and the calendar"})
	if m, ok := get(time.Second); !ok || m.Type != "ack" || m.For != 3 {
		t.Fatalf("want ack for 3, got %+v", m)
	}
	got := brain.waitAnswered(t)
	if len(got) < 1 || len(got[0].Overheard) != 1 || got[0].Overheard[0] != "skip the mail part" {
		t.Fatalf("what was said over the reply must reach the next turn as overheard: %+v", got)
	}
}

func TestTalkOverAReplyIsStillATurnWithoutSteady(t *testing.T) {
	brain := newScreenBrain()
	put, get, done := startScreened(t, brain)
	defer done()
	put(wire{Type: "utterance", ID: 1, Text: "skip the mail part", Speaking: true})
	if m, ok := get(time.Second); !ok || m.Type != "ack" || m.For != 1 {
		t.Fatalf("want ack for 1, got %+v", m)
	}
}
