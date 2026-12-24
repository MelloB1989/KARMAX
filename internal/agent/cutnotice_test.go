package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// Every cut turn that is not run again is told of, also the second within
// hours: one notice does not stand for the other's message.
func TestEachCutTurnIsToldOf(t *testing.T) {
	r := newCutRig(t, func(context.Context, string) (string, []karmahelper.ToolCallRecord, error) {
		return "", nil, nil
	})
	r.mustStart()
	r.stopProcess()
	ended, end := context.WithCancel(context.Background())
	end()
	for _, text := range []string{"send the letter to Asha", "pay the invoice of Bram"} {
		e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
			"karmax_channel_id": "wa", "sender_id": "p-op", "content": text, "message_id": text})
		r.a.tellCut(&turnWork{run: ended, evt: e, started: time.Now()}, nil, true)
	}
	all := strings.Join(r.notices(), "\n")
	for _, want := range []string{"letter to Asha", "invoice of Bram"} {
		if !strings.Contains(all, want) {
			t.Errorf("not told of %q: %s", want, all)
		}
	}
}
