package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// A lane's turn is cut by a stop, and its session then ends with an error and
// perhaps half a sentence. That is no answer: nothing is said or written down
// as one, so the next process takes the message up again, or somebody is told.
func TestALaneTurnsErrorAfterAStopIsNoAnswer(t *testing.T) {
	for name, said := range map[string]string{"half a sentence": "Let me look at the", "nothing": ""} {
		for bundle, words := range map[string][]string{"one message": {"hello"}, "a bundle": {"hello", "and this too"}} {
			t.Run(name+", "+bundle, func(t *testing.T) {
				r := laneAgent(t, "0s", nil)
				in := make(chan struct{}, 9)
				release := r.busyWith()
				r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
					in <- struct{}{}
					<-ctx.Done()
					LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: said, Failed: true})
					return HarnessTurn{}, ctx.Err()
				}), "k", "agent", nil))
				var evs []bus.Event
				for _, w := range words {
					evs = append(evs, says(operatorChat, w))
				}
				r.send(evs...)
				r.waitScreened(len(evs))
				release()
				select {
				case <-in:
				case <-time.After(20 * time.Second):
					t.Fatal("no turn")
				}
				r.rebootStopped()
				r.waitIdle()
				for _, sent := range r.chats.all() {
					if said != "" && strings.Contains(sent, said) {
						t.Errorf("the error's half sentence was said: %q", sent)
					}
				}
				notes, err := r.st.ListNotifications(20)
				if err != nil {
					t.Fatal(err)
				}
				again := 0
				for _, p := range r.session.turns() {
					if strings.Contains(p, "hello") {
						again++
					}
				}
				if again < 1 && len(notes) == 0 { // the turn cut was this sendFunc, so one in r.session is the rerun
					t.Errorf("not run again and nobody is told (turns with it %d)", again)
				}
			})
		}
	}
}

// A lane's turn is cut by a stop, and its session runs a tool while it stops,
// which only its late error result tells of. The next process does not run
// the turn again: it tells of it.
func TestALaneTurnThatActsWhileItStopsIsNotRunAgain(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	in, heard := make(chan struct{}, 9), make(chan struct{}, 9)
	r.a.SetHarnessBrain(NewHarnessBrain(sendFunc(func(ctx context.Context) (HarnessTurn, error) {
		late := LateReplyFrom(ctx)
		in <- struct{}{}
		<-ctx.Done()
		go func() {
			time.Sleep(100 * time.Millisecond)
			late(HarnessTurn{Available: true, ToolCalls: shellCalls(1), Failed: true})
			heard <- struct{}{}
		}()
		return HarnessTurn{}, ctx.Err()
	}), "k", "agent", nil))
	e := says(operatorChat, "send the letter")
	r.send(e)
	select {
	case <-in:
	case <-time.After(20 * time.Second):
		t.Fatal("no turn")
	}
	r.stop()
	select {
	case <-heard:
	case <-time.After(20 * time.Second):
		t.Fatal("the late result was never handled")
	}
	r.reboot()
	r.waitIdle()
	for _, p := range r.session.turns() {
		if strings.Contains(p, "send the letter") {
			t.Errorf("run again, though its session ran a tool:\n%s", p)
		}
	}
	notes, err := r.st.ListNotifications(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) == 0 {
		t.Error("nobody is told of a turn that ran a tool and stopped")
	}
}

// A lane's turn given up at its time limit, whose session then ends with an
// error, has not finished: nobody is told it has, and what it left stays open.
func TestALaneTurnsErrorAfterItsTimeIsNotFinishedAfterAll(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	var late func(HarnessTurn)
	s := &cutSender{turn: func(ctx context.Context, p string) (HarnessTurn, error) {
		if late == nil {
			late = LateReplyFrom(ctx)
			return HarnessTurn{ToolCalls: shellCalls(2), TimedOut: true}, errors.New("turn timed out")
		}
		return HarnessTurn{Available: true, Text: "ok"}, nil
	}}
	release := r.busyWith()
	r.a.SetHarnessBrain(withFallback(s))
	r.send(hook("two", "second job"))
	r.waitScreened(1)
	release()
	eventually(t, "told", func() bool { return len(h.all()) == 1 })
	r.waitIdle()
	late(HarnessTurn{Available: true, Failed: true})
	for _, got := range h.all() {
		if strings.Contains(got, "has finished after all") {
			t.Errorf("it ended with an error, and the operator is told it finished: %q", got)
		}
	}
	if n := len(r.a.laneSet().open); n != 1 {
		t.Errorf("%d records open; what it left was closed, though it never finished", n)
	}
}

// News that waited too long unscreened, and was screened just before a stop
// that came before its turn, is taken up by the next process like news
// screened after it, not dropped as too old.
func TestOldNewsScreenedJustBeforeAStopIsNotDropped(t *testing.T) {
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "10m", func(a *Agent) { a.SetScreener(s.screen) })
	// Another turn goes on until the stop, which so comes before theirs.
	release := r.session.hold()
	r.send(posted("elsewhere", "occupying"))
	r.waitScreened(1)
	r.clock.advance(time.Hour)
	r.waitTurns(1)
	for i := 0; i < 3; i++ {
		r.sendQuickly(posted("ops room", "news "+string(rune('a'+i))+"."))
	}
	r.clock.advance(48 * time.Hour)
	s.release()
	eventually(t, "all screened and stored", func() bool {
		rows, _, err := r.st.OpenLanes("a")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, row := range rows {
			if row.Screened && strings.Contains(row.EventJSON, "ops room") {
				n++
			}
		}
		return n == 3
	})
	r.rebootStopped()
	release()
	r.clock.advance(time.Hour)
	r.waitIdle()
	notes, _ := r.st.ListNotifications(20)
	for _, n := range notes {
		if strings.Contains(n.Body, "too old to act on") && strings.Contains(n.Body, "ops room") {
			t.Errorf("news screened just before the stop was dropped: %s", n.Body)
		}
	}
	if all := strings.Join(r.session.turns(), "\n"); !strings.Contains(all, "message in ops room") {
		t.Errorf("the news was not read:\n%s", all)
	}
}
