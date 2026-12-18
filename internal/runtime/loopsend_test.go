package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	wacli "github.com/MelloB1989/wacli/tools"
	"go.uber.org/zap"
)

// laneSender is the WhatsApp channel as the send tool sees it, recording what it sends.
type laneSender struct{ sent []string }

func (l *laneSender) SendReplying(_ context.Context, to, text, _ string) ([]byte, error) {
	l.sent = append(l.sent, to+"|"+text)
	return []byte(`{"ok":true,"message":{"id":"3EB0AAA"}}`), nil
}
func (l *laneSender) Exclusive(ctx context.Context, _ string, fn func(context.Context) error) error {
	return fn(ctx)
}

// Live on 19 Dec: wa-monitor's {to, message} update reached the loop as a success; nothing had been sent.
func TestALoopsSendThatSaysNothingFailsInTheLoop(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"ok":true,"message":{"id":"3EB0BBB"}}`))
	}))
	defer srv.Close()
	lane := &laneSender{}
	reg := tools.NewRegistry()
	for _, tl := range builtin.RouteWhatsAppSend(builtin.FromGoFunctionTools(wacli.All(wacli.New(srv.URL))), lane) {
		reg.Register(tl)
	}
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), tools: reg}, loop: "wa-monitor"}
	w.run.Store(&loopRunState{})
	w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"channel_id": teamChat, "content": "hi"}})
	ctx := context.Background()

	if out, err := w.Tool(ctx, "whatsapp_send_message", map[string]any{"to": opChat, "reply_to": ""}); err == nil {
		t.Errorf("a send with no text came back as a success: %s", out)
	}
	out, err := w.Tool(ctx, "whatsapp_send_message", map[string]any{"to": opChat, "message": "📣 Update"})
	if err != nil || !strings.Contains(out, "3EB0AAA") {
		t.Errorf("a send keyed message: out %s, err %v; want it sent with its id", out, err)
	}
	if len(lane.sent) != 1 || lane.sent[0] != opChat+"|📣 Update" || hits.Load() != 0 {
		t.Errorf("channel sent %q, wacli API hit %d times; want the one update through the channel", lane.sent, hits.Load())
	}
}
