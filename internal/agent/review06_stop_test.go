package agent

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// A session that takes longer to close than a stopping process waits: what it
// did is known only when its call returns, so its row stays open and the next
// start runs the message again.
func TestReview06ASessionSlowToCloseThatActedIsNotLeftOpen(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the journal row at the Stop is the per-message path's; with lanes: TestALaneTurnStillAtWorkAtTheEndIsNotRunAgain
	in, end := make(chan struct{}, 1), make(chan struct{})
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		<-end
		return "", []karmahelper.ToolCallRecord{{Name: "Bash"}}, ctx.Err()
	})
	defer close(end)
	r.mustStart()
	r.say("op-1", "acted", "send the letter")
	<-in
	at := time.Now()
	r.end()
	_ = r.reg.StopAll()
	if took := time.Since(at); took > 20*time.Second {
		t.Errorf("the stop took %v", took)
	}
	if st := r.row("acted"); st == store.TurnRunning {
		t.Error("left open: the next start runs a message again whose session had acted")
	}
}
