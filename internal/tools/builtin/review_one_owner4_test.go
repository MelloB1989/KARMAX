package builtin

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Switch off, a paced message whose caller is cancelled, or whose channel is
// stopped, during the pause: comms.send does now what it did before the
// door. A stop keeps the message back; the caller's cancel never did.
func TestReview4OffAStopHoldsAPacedSendAndACancelDoesAsBefore(t *testing.T) {
	comms.SetAnswerCheck(nil)
	for _, stops := range []bool{false, true} {
		var went [2]int
		for i, now := range []bool{false, true} {
			caller, cancel := context.WithCancel(t.Context())
			channel, stop := context.WithCancel(t.Context())
			p := comms.NewPacer(comms.DefaultPacing())
			p.Sleep = func(ctx context.Context, _ time.Duration) error {
				if stops {
					stop()
				} else {
					cancel()
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(50 * time.Millisecond):
					return nil
				}
			}
			send := func(ctx context.Context, _, target, content string) error {
				return p.Deliver(ctx, comms.Delivery{Chat: target, Text: content, Paced: true, Stop: channel,
					Send: func(context.Context, string) error { went[i]++; return nil }})
			}
			tool := &CommsSendTool{SendFunc: func(c, to, text string) error { return send(context.Background(), c, to, text) }}
			if now {
				tool.SendContext = send
			}
			res, err := tool.Execute(caller, map[string]any{"channel_id": "wa", "target": "dana", "content": "hello"})
			if err != nil || res.IsError != (went[i] == 0) {
				t.Errorf("stop %v, now %v: went %d, reported %+v, %v", stops, now, went[i], res, err)
			}
			cancel()
			stop()
		}
		want := 1
		if stops {
			want = 0
		}
		if went != [2]int{want, want} {
			t.Errorf("stop %v: sent before %d, now %d, want %d", stops, went[0], went[1], want)
		}
	}
}
