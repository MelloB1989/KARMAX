package agent

import (
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	quoteSent = "the quote you asked for"
	safeAgain = "safe to send it again"
)

// asks is a message of the operator in one of their own chats.
func asks(chat, text string) bus.Event {
	e := says(chat, text)
	e.Payload["audience"] = "dm"
	return e
}

func toldOf(h *heard, part string) (out []string) {
	for _, s := range h.all() {
		if strings.Contains(s, part) {
			out = append(out, s)
		}
	}
	return out
}

func wantTheQuoteTold(t *testing.T, h *heard) {
	t.Helper()
	if got := toldOf(h, safeAgain); len(got) > 0 {
		t.Errorf("a message went out, and its turn says %q", got)
	}
	if got := toldOf(h, quoteSent); len(got) != 1 {
		t.Errorf("the quote is told of in %q, want once", got)
	}
}

// onceReleased calls f when the first turn has let the session go and has yet to report.
func onceReleased(a *Agent, f func()) {
	var once sync.Once
	a.log = zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zapcore.EncoderConfig{}), zapcore.AddSync(io.Discard), zap.DebugLevel),
		zap.Hooks(func(e zapcore.Entry) error {
			if e.Message == "LLM response received" {
				once.Do(f)
			}
			return nil
		}))
}

// The harness refuses the first turn, which leaves the session and asks the
// fallback. While the fallback works the next turn has the session, sends and
// fails. The first turn ends first.
func whileTheFallbackWorks(t *testing.T, first bus.Event, answer func() (string, error)) *heard {
	t.Helper()
	h := &heard{}
	working, sent, firstEnded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		a.SetOperatorChats([]string{operatorChat, "op2"})
	})
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		switch {
		case p == laneProbePrompt:
			return "OK", nil, nil
		case strings.Contains(own(p), "the second question"):
			_ = r.a.commsSend("wa", "a-client", quoteSent)
			close(sent)
			<-firstEnded
			return "", nil, errors.New("all models failed")
		}
		close(working)
		<-sent
		text, err := answer()
		return text, nil, err
	}}))
	r.failOn("the first question", "the second question")
	r.send(first)
	<-working
	second := asks("op2", "the second question")
	r.send(second)
	<-sent
	eventually(t, "the first turn is closed", func() bool {
		s := r.statuses([]bus.Event{first})
		return s[store.TurnFailed]+s[store.TurnOK] == 1
	})
	close(firstEnded)
	eventually(t, "the second turn failed", func() bool { return r.statuses([]bus.Event{second})[store.TurnFailed] == 1 })
	r.waitIdle()
	return h
}

func TestReviewAFailedTurnTakesTheNextOnesSend(t *testing.T) {
	h := whileTheFallbackWorks(t, asks(operatorChat, "the first question"), func() (string, error) { return "", errors.New("all models failed") })
	wantTheQuoteTold(t, h)
}

func TestReviewAFallbacksTurnTakesTheNextOnesSend(t *testing.T) {
	h := whileTheFallbackWorks(t, posted("elsewhere", "the first question"), func() (string, error) { return "It is noted.", nil })
	wantTheQuoteTold(t, h)
}

// The first turn sends to a-client and has let the session go. The next one, of
// the operator, sends there too or elsewhere, and fails once the first has reported.
func whileTheFirstHasYetToReport(t *testing.T, chat string, record func(r *laneRig, b *turnBatch)) {
	t.Helper()
	h := &heard{}
	released, quoted, firstEnded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		onceReleased(a, func() { close(released); <-quoted })
	})
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		if p == laneProbePrompt {
			return "OK", nil, nil
		}
		_ = r.a.commsSend("wa", chat, quoteSent)
		close(quoted)
		<-firstEnded
		return "", nil, errors.New("all models failed")
	}}))
	r.failOn("operator question")
	r.session.mu.Lock()
	r.session.during = func(p string) {
		if strings.Contains(p, "operator question") {
			return
		}
		l := r.a.laneSet()
		l.mu.Lock()
		var at []*turnBatch
		for b := range l.atWork {
			at = append(at, b)
		}
		l.mu.Unlock()
		if len(at) != 1 {
			t.Errorf("%d turns at work, want 1", len(at))
			return
		}
		record(r, at[0])
	}
	r.session.mu.Unlock()
	order := posted("elsewhere", "an order")
	r.send(order)
	<-released
	asked := says(operatorChat, "operator question about the roof")
	r.send(asked)
	eventually(t, "the first turn is closed", func() bool { return r.statuses([]bus.Event{order})[store.TurnOK] == 1 })
	close(firstEnded)
	eventually(t, "the second turn failed", func() bool { return r.statuses([]bus.Event{asked})[store.TurnFailed] == 1 })
	r.waitIdle()
	wantTheQuoteTold(t, h)
}

func TestReviewTwoTurnsSendToOneChat(t *testing.T) {
	whileTheFirstHasYetToReport(t, "a-client", func(r *laneRig, b *turnBatch) {
		done := r.a.laneSet().recordSend(b, "wa", "a-client", "", "the order is in", false)
		done(r.a.commsSend("wa", "a-client", "the order is in") == nil)
	})
}

// The first turn's send could not be written down, so nothing is dropped from its report.
func TestReviewASendThatCouldNotBeRecorded(t *testing.T) {
	whileTheFirstHasYetToReport(t, "a-third", func(r *laneRig, b *turnBatch) {
		if _, err := r.st.DB().Exec(`CREATE TRIGGER no_sends BEFORE INSERT ON turn_sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
			t.Error(err)
		}
		done := r.a.laneSet().recordSend(b, "wa", "a-client", "", "the order is in", false)
		if !b.unrecorded.Load() {
			t.Error("the send was recorded")
		}
		done(r.a.commsSend("wa", "a-client", "the order is in") == nil)
		if _, err := r.st.DB().Exec(`DROP TRIGGER no_sends`); err != nil {
			t.Error(err)
		}
	})
}

// A command the turn left running sends once the model is done, and no turn comes after.
func TestReviewASendAfterTheModelIsDoneIsToldOf(t *testing.T) {
	h := &heard{}
	var r *laneRig
	r = laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		onceReleased(a, func() { r.shellSend("a-third", "the late one") })
	})
	asked := posted("elsewhere", "an order")
	r.send(asked)
	eventually(t, "it is closed", func() bool { return r.statuses([]bus.Event{asked})[store.TurnOK] == 1 })
	r.waitIdle()
	if got := toldOf(h, "the late one"); len(got) != 1 {
		t.Errorf("the late send is told of in %q, want once (all: %q)", got, h.all())
	}
}
