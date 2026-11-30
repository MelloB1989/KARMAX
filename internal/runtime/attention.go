package runtime

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/tools"
)

// brainComponent names the harness in health pages and preferences.
const brainComponent = "KARMAX brain"

// attentionSweepEvery is how often what time makes due is delivered: the end
// of quiet hours, a digest, a component down past its grace.
const attentionSweepEvery = time.Minute

// startAttentionSweep runs the attention engine's sweep now — what fell due
// while the daemon was down is delivered on the way up — and every minute.
func (rt *KarmaxRuntime) startAttentionSweep(ctx context.Context) {
	if rt.attention == nil {
		return
	}
	go func() {
		rt.attention.Sweep()
		t := time.NewTicker(attentionSweepEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				rt.attention.Sweep()
			}
		}
	}()
}

// observeOperator reads a message from the operator's own chat as a reaction
// to what KARMAX recently paged them about.
func (rt *KarmaxRuntime) observeOperator(evt bus.Event) {
	if rt.attention == nil || evt.Kind != bus.EventCommsMessage {
		return
	}
	chatID, _ := evt.Payload["channel_id"].(string)
	if !rt.isOperatorChat(evt.AgentID, chatID) {
		return
	}
	text, _ := evt.Payload["content"].(string)
	quoted, _ := evt.Payload["quoted_is_from_me"].(bool)
	at := evt.Timestamp
	if ts, ok := evt.Payload["timestamp"].(time.Time); ok && !ts.IsZero() {
		at = ts
	}
	rt.attention.Observe(text, quoted, at)
}

// attentionTools lends the operator's turn the tool that sets what pages
// them, so "don't ping me for X" takes effect from the turn it is said in.
func (rt *KarmaxRuntime) attentionTools(evt bus.Event) []tools.Tool {
	if rt.attention == nil || !isOperatorTurn(evt, rt.isOperatorChat) {
		return nil
	}
	said, _ := evt.Payload["content"].(string)
	if said == "" {
		said, _ = evt.Payload["message"].(string)
	}
	return []tools.Tool{&attention.PrefsTool{Engine: rt.attention, OperatorSaid: said}}
}
