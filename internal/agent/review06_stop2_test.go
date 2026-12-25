package agent

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The second question to the session, after a reply that did nothing, is cut:
// its doubt counts like the first one's.
func TestReview06ADoubtInTheSecondQuestionIsKept(t *testing.T) {
	in, n := make(chan struct{}, 9), 0
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		if n++; n == 1 {
			return "I've sent the letter to Asha.", nil, nil
		}
		in <- struct{}{}
		<-ctx.Done()
		return "", nil, &unsureError{ctx.Err()}
	})
	r.mustStart()
	r.say("op-1", "cut", "send the letter to Asha")
	select {
	case <-in:
	case <-time.After(20 * time.Second):
		t.Fatal("no second question")
	}
	r.stopProcess()
	if st := r.row("cut"); st == store.TurnRunning {
		t.Error("the session may have acted, and the next start runs the message again")
	}
}

// Many chats at work when the process stops: still in time for systemd.
func TestReview06AStopWithManyTurnsIsInTime(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: twenty turns at once on the per-message path; with lanes the session runs one turn at a time
	in, end := make(chan struct{}, 99), make(chan struct{})
	r := newCutRig(t, func(context.Context, string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-end
		return "", nil, context.Canceled
	})
	defer close(end)
	var chats []string
	for i := range 20 {
		chats = append(chats, fmt.Sprint("chat-", i))
	}
	r.a.SetOperatorChats(chats)
	r.mustStart()
	for i := range 20 {
		r.say(fmt.Sprint("chat-", i), fmt.Sprint("m", i), "work")
	}
	began := 0
	for wait := time.After(20 * time.Second); began < 20; {
		select {
		case <-in:
			began++
			continue
		case <-wait:
		}
		break
	}
	if began < 20 {
		t.Fatalf("%d of 20 at work", began)
	}
	at := time.Now()
	r.stopProcess()
	if took := time.Since(at); took > 30*time.Second {
		t.Errorf("the stop took %v", took)
	}
	open := 0
	for i := range 20 {
		if r.row(fmt.Sprint("m", i)) == store.TurnRunning {
			open++
		}
	}
	if open > 0 || len(r.notices()) < 20 {
		t.Errorf("%d rows open, %d told of", open, len(r.notices()))
	}
}
