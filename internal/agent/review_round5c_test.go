package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// silentHarness fails as turn says, having done nothing.
type silentHarness struct{ turn HarnessTurn }

func (h silentHarness) Send(context.Context, string, string, string) (HarnessTurn, error) {
	return h.turn, errors.New("harness turn timed out after 10m")
}

// The model is down: the session hangs until its time is up, and the fallback
// fails too. Nothing was sent and the session was closed, so nobody goes on
// with the message: it waits for the model, or somebody is told of it.
func TestReviewAMessageOfAnOutageThatTimesOutIsNotLost(t *testing.T) {
	for name, turn := range map[string]HarnessTurn{
		"unsure":       {Unsure: true},
		"out of time":  {TimedOut: true},
		"both of them": {TimedOut: true, Unsure: true},
	} {
		t.Run(name, func(t *testing.T) {
			var h heard
			r := laneAgent(t, "0s", h.listen)
			defer func() {
				_ = r.a.Stop()
				r.a.laneSet().wait(5 * time.Second)
			}()
			r.a.SetHarnessBrain(NewHarnessBrain(silentHarness{turn}, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				return "", nil, errors.New("all models failed")
			}}))
			ana := posted("ana", "alpha")
			r.send(ana)
			l := r.a.laneSet()
			for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				l.mu.Lock()
				down := l.out != nil
				l.mu.Unlock()
				if down {
					r.waitOut(true)
					return // it waits for the model
				}
				if r.statuses([]bus.Event{ana})[store.TurnFailed] == 1 {
					r.waitIdle()
					if said := h.all(); len(said) == 0 {
						t.Fatal("closed as failed: not told, not run again, and no session goes on with it")
					}
					return
				}
			}
			t.Fatalf("neither held nor closed: %v", r.statuses([]bus.Event{ana}))
		})
	}
}
