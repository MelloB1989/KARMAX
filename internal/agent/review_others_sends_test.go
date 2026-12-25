package agent

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
)

// slowPost sends by a tool with no record of its own, at a moment the store
// gives it (at), or now.
type slowPost struct {
	r  *laneRig
	at func() time.Time
}

func (g slowPost) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "own.post"} }
func (g slowPost) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	m := store.StoredChannelMessage{ID: fmt.Sprintf("own-%d", time.Now().UnixNano()), ChannelID: "ana", ChannelType: "whatsapp",
		SenderName: "me", Direction: "outbound", Content: "Ana, done."}
	if g.at != nil {
		m.CreatedAt = g.at()
	}
	return tools.SuccessResult("ok"), g.r.st.SaveChannelMessage(m)
}

// longCall is a call of another session that goes on until it is let go.
type longCall struct{ started, over chan struct{} }

func (c longCall) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "other.work"} }
func (c longCall) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	close(c.started)
	<-c.over
	return tools.SuccessResult("ok"), nil
}

func (r *laneRig) besideALongCall() (over func()) {
	c := longCall{make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.a.executeRecorded(context.Background(), c, nil)
	}()
	<-c.started
	return func() { close(c.over); <-done }
}

// forgetful is a store that does not take the record of one turn's calls.
type forgetful struct{ laneStore }

func (f forgetful) BeginTurnRun(id, batchID string) error {
	if batchID != nobodysTurn {
		return errors.New("database is locked")
	}
	return f.laneStore.BeginTurnRun(id, batchID)
}

func (r *laneRig) sendsAndFails(own tools.Tool) {
	r.t.Helper()
	defer r.besideALongCall()()
	r.session.mu.Lock()
	r.session.during = func(string) {
		if _, err := r.a.executeRecorded(r.inTurn(), own, nil); err != nil {
			r.t.Error(err)
		}
	}
	r.session.mu.Unlock()
	r.failOn("") // and then the model fails
	ana := posted("ana", "alpha")
	r.send(ana)
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 {
			break
		}
	}
	if s := r.statuses([]bus.Event{ana}); s[store.TurnFailed] != 1 {
		r.t.Errorf("the turn sent and failed, and is %v: it waits to run again", s)
	}
}

// The turn's own call could not be written down, a call of nobody's could. It
// is not known then that the message is another's.
func TestReviewAnUnrecordedCallIsNotAnothers(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) { a.laneDeps.store = forgetful{a.store} })
	r.sendsAndFails(slowPost{r: r})
}

// The service says when a message went, and its clock is a second ahead: the
// turn's own call is over by then, and a longer one of nobody's is not.
func TestReviewAMessageDatedASecondAfterItsCallIsItsOwn(t *testing.T) {
	for _, off := range []time.Duration{0, time.Second} {
		t.Run(off.String(), func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			r.sendsAndFails(slowPost{r: r, at: func() time.Time { return time.Now().Add(off) }})
		})
	}
}

// The turn's answer went, and the process died before it noted that. The
// message is on record. A call of another session does not make it another's.
func TestReviewAnAnswerThatWentIsKnownBesideAnotherCall(t *testing.T) {
	for _, beside := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside another call %v", beside), func(t *testing.T) {
			r, proc := mortalAgent(t, "1ns")
			if beside {
				r.besideALongCall()
			}
			r.session.reply = func(string) string { return "about alpha" }
			proc().arm("send-made", 0)
			r.send(says(operatorChat, "alpha"))
			eventually(t, "it died", proc().dead.Load)
			r.reboot()
			r.waitIdle()
			if got := r.chats.all(); len(got) != 1 {
				t.Errorf("the chat got %q, want the one answer and no doubt about it", got)
			}
		})
	}
}

// What two weeks of calls cost each call, each look, and the daily clearing.
func TestReviewWhatTheRecordOfCallsCosts(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	const n = 200_000
	old := time.Now().Add(-13 * 24 * time.Hour).UnixMilli()
	if _, err := r.st.DB().Exec(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < ?)
		INSERT INTO turn_runs (id, batch_id, started_at, ended_at) SELECT 'x'||i, 'b'||(i/20), ?+i*5000, ?+i*5000+900 FROM c`, n, old, old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := range 200 {
		id := fmt.Sprintf("c%d", i)
		if err := errors.Join(r.st.BeginTurnRun(id, "b"), r.st.EndTurnRun(id)); err != nil {
			t.Fatal(err)
		}
	}
	call := time.Since(start) / 200
	start = time.Now()
	if _, err := r.st.TurnRuns(time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	look := time.Since(start)
	start = time.Now()
	if _, err := r.st.PruneLanes(time.Now().Add(-laneKeep)); err != nil {
		t.Fatal(err)
	}
	prune := time.Since(start)
	t.Logf("with %d calls kept: %v for a call, %v for a look, %v to clear", n, call, look, prune)
	if call > 50*time.Millisecond || look > time.Second || prune > 5*time.Second {
		t.Error("too slow")
	}
}

// Without lanes nothing is written.
func TestReviewWithoutLanesNoCallIsRecorded(t *testing.T) {
	r := laneAgent(t, "", nil)
	if _, err := r.a.executeRecorded(context.Background(), slowPost{r: r}, nil); err != nil {
		t.Fatal(err)
	}
	if runs, err := r.st.TurnRuns(time.Time{}); err != nil || len(runs) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
}
