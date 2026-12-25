package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// brokenHarness sends from its own shell, and fails as turn says.
type brokenHarness struct {
	r    *laneRig
	turn HarnessTurn
}

func (h brokenHarness) Send(_ context.Context, _, _, text string) (HarnessTurn, error) {
	if text != laneProbePrompt {
		h.r.shellSend("ana", "Ana, done.")
	}
	return h.turn, errors.New("the session ended mid-turn")
}

// The harness may have done more than it says, or ran out of time, and the
// model behind it is down too: the turn may have sent, whichever of the two
// failures comes back.
func TestReviewAnUnsureHarnessStaysUnsureBehindItsFallback(t *testing.T) {
	for name, turn := range map[string]HarnessTurn{
		"unsure":       {Unsure: true},
		"out of time":  {TimedOut: true},
		"both of them": {Unsure: true, TimedOut: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			defer r.besideALongCall()()
			time.Sleep(1100 * time.Millisecond)
			r.a.SetHarnessBrain(NewHarnessBrain(brokenHarness{r, turn}, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				return "", nil, errors.New("all models failed")
			}}))
			r.closesAsSent()
		})
	}
}

func (r *laneRig) closesAsSent() {
	r.t.Helper()
	ana := posted("ana", "alpha")
	r.send(ana)
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 {
			return
		}
	}
	r.t.Errorf("the turn may have sent and failed, and is %v: it waits to run again", r.statuses([]bus.Event{ana}))
}

// placeless is a store that does not take where a turn's own call runs.
type placeless struct{ laneStore }

func (p placeless) RunIn(id, agentID, owner string) error {
	return errors.New("database is locked")
}

// stillPosting has sent, seconds into a call that is not over when the turn fails.
type stillPosting struct {
	slowPost
	sent, over chan struct{}
}

func (g stillPosting) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	time.Sleep(3100 * time.Millisecond)
	res, err := g.slowPost.Execute(ctx, in)
	close(g.sent)
	<-g.over
	return res, err
}

// A call of the turn is open, and where it runs is not on record: when it ends
// is not known, so what is sent after it began may be the turn's.
func TestReviewAnOwnOpenCallOfAnUnknownPlaceIsNotOver(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	real := l.st
	defer r.besideALongCall()() // on record in full
	l.st = placeless{real}
	g := stillPosting{slowPost{r: r}, make(chan struct{}), make(chan struct{})}
	defer close(g.over)
	r.session.mu.Lock()
	r.session.during = func(string) {
		ctx := r.inTurn()
		go func() { _, _ = r.a.executeRecorded(ctx, g, nil) }()
		<-g.sent
	}
	r.session.mu.Unlock()
	r.failOn("")
	r.closesAsSent()
}

// Each thing that must keep a message from being taken for another's, asked
// directly, beside a call of nobody that runs the whole time.
func TestReviewWhatKeepsAMessageTheTurnsOwn(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	defer l.acting(nil)()
	time.Sleep(1100 * time.Millisecond)
	down := errors.New("down")
	for _, c := range []struct {
		name  string
		cause turnFailure
		have  func(b *turnBatch)
		sent  int
	}{
		{"nothing: it is another's", turnFailure{err: down}, nil, 0},
		{"it may have acted", turnFailure{err: &unsureError{down}}, nil, 1},
		{"it ran out of time", turnFailure{err: ErrRanOutOfTime}, nil, 1},
		{"it ran a tool that may act", turnFailure{err: down, calls: []karmahelper.ToolCallRecord{{Name: "Bash"}}}, nil, 1},
		{"a call was not written down", turnFailure{err: down}, func(b *turnBatch) { b.unrecorded.Store(true) }, 1},
		{"its own send, on record as failed", turnFailure{err: down}, func(b *turnBatch) {
			l.recordSend(b, "whatsapp", "ana", "", b.id, false)(false)
		}, 1},
	} {
		started := time.Now()
		b := &turnBatch{id: c.name}
		if c.have != nil {
			c.have(b)
		}
		older := map[string]bool{}
		rows, err := r.st.ListOutboundSince(started.Add(-time.Hour), 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			older[m.ID] = true
		}
		r.shellSend("ana", b.id) // a text of its own
		did, _ := l.whatItDid(b, started, older, &c.cause)
		if did == nil || did.Unread || len(did.Sent) != c.sent {
			t.Errorf("%s: %+v, want %d sent", c.name, did, c.sent)
		}
	}
}
