package agent

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// shellSend is what a harness's own shell sends: on the record of messages,
// and in nobody's record of sends or calls.
func (r *laneRig) shellSend(to, text string) {
	r.t.Helper()
	if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("shell-%d", sendRows.Add(1)), ChannelID: to,
		ChannelType: "whatsapp", SenderName: "me", Direction: "outbound", Content: text}); err != nil {
		r.t.Fatal(err)
	}
}

// A process that died inside a call left it open for good. From the next start
// on, what a turn's harness shell sends is still the turn's: it sent, and is not
// run again.
func TestACallOpenSinceADeadProcessHidesNoTurnsSend(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	_ = r.a.laneSet().acting(nil) // the process dies inside it
	r.reboot()
	time.Sleep(1100 * time.Millisecond)
	r.session.mu.Lock()
	r.session.during = func(string) { r.shellSend("ana", "Ana, done.") }
	r.session.mu.Unlock()
	r.failOn("") // and then the model fails
	ana := posted("ana", "alpha")
	r.send(ana)
	eventually(t, "ana's turn closed as one that sent", func() bool { return r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 })
}

// A long call of nobody (a delegation) runs while a turn's harness, which may
// have done more than it says, sends with its own shell and fails. When in
// doubt the turn sent it.
func TestALongCallOfNobodyHidesNoUnsureTurnsSend(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	end := r.a.laneSet().acting(nil) // a delegation, the whole time
	defer end()
	time.Sleep(1100 * time.Millisecond)
	r.a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		r.shellSend("ana", "Ana, done.")
		return "", nil, &unsureError{errors.New("the session ended mid-turn")}
	}})
	ana := posted("ana", "alpha")
	r.send(ana)
	eventually(t, "ana's turn closed as one that may have sent", func() bool { return r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 })
	if n := len(r.session.turns()); n != 0 {
		t.Fatalf("%d turns on the harness session", n)
	}
}
