package builtin

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

// innerSend stands in for wacli's whatsapp_send_message: it records that it was
// called and never touches anything.
type innerSend struct {
	mu    sync.Mutex
	calls []map[string]any
}

func (i *innerSend) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "whatsapp_send_message"}
}
func (i *innerSend) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	i.mu.Lock()
	i.calls = append(i.calls, in)
	i.mu.Unlock()
	return tools.SuccessResult(map[string]any{"raw": `{"inner":true}`}), nil
}

type fakeSender struct {
	sent      []string
	exclusive int
	sendErr   error
}

func (f *fakeSender) Send(_ context.Context, to, text string) error {
	f.sent = append(f.sent, to+"|"+text)
	return f.sendErr
}
func (f *fakeSender) Exclusive(ctx context.Context, _ string, fn func(context.Context) error) error {
	f.exclusive++
	return fn(ctx)
}

func TestPlainTextToAnotherPersonGoesThroughTheChannelNotWacliDirectly(t *testing.T) {
	inner, ch := &innerSend{}, &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	res, err := tool.Execute(context.Background(), map[string]any{"to": "15550100002", "text": "hello"})
	if err != nil || res.IsError {
		t.Fatalf("%v %v", err, res)
	}
	if len(ch.sent) != 1 || ch.sent[0] != "15550100002|hello" || len(inner.calls) != 0 {
		t.Errorf("channel sends %q, wacli tool calls %d; want the channel only", ch.sent, len(inner.calls))
	}
}

func TestAMediaOrQuotedSendHoldsTheChatsTurnAndLeavesTheSendToWacli(t *testing.T) {
	for _, in := range []map[string]any{
		{"to": "15550100002", "media": "/tmp/x.png"},
		{"to": "15550100002", "text": "ok", "reply_to": "m1"},
	} {
		inner, ch := &innerSend{}, &fakeSender{}
		tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
		if _, err := tool.Execute(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		if ch.exclusive != 1 || len(inner.calls) != 1 || len(ch.sent) != 0 {
			t.Errorf("%v: exclusive=%d wacli calls=%d channel sends=%d", in, ch.exclusive, len(inner.calls), len(ch.sent))
		}
	}
}

func TestARecipientThatDoesNotResolveIsLeftToWaclisOwnExplanation(t *testing.T) {
	inner := &innerSend{}
	ch := &fakeSender{sendErr: &comms.UnresolvedTargetError{Target: "Sam"}}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	if _, err := tool.Execute(context.Background(), map[string]any{"to": "Sam", "text": "hi"}); err != nil {
		t.Fatal(err)
	}
	if len(inner.calls) != 1 {
		t.Errorf("wacli tool calls = %d, want it to answer for an unresolved name", len(inner.calls))
	}
}

func TestOtherToolsAreUntouched(t *testing.T) {
	other := &namedTool{name: "whatsapp_list_chats"}
	out := RouteWhatsAppSend([]tools.Tool{other}, &fakeSender{})
	if out[0] != tools.Tool(other) {
		t.Error("a tool that is not whatsapp_send_message was wrapped")
	}
}

type namedTool struct{ name string }

func (n *namedTool) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: n.name} }
func (n *namedTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.ToolResult{}, nil
}

// The agent's whatsapp_send_message to another person takes the same lane as
// the channel's own sends: it waits for a send in progress instead of landing in
// the middle of it.
func TestAWhatsappSendMessageCallWaitsForTheChatsLane(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "wacli")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\nprintf '%s' \"${@: -1}\" | base64 -w0 >> "+calls+"\necho >> "+calls+"\necho sent\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ch := whatsapp.New("wa", bin, "", "", zap.NewNop())
	inner := &innerSend{}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	const person = "15550100002@s.whatsapp.net"

	hold, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // a send in progress holds the chat's turn
		defer wg.Done()
		_ = ch.Exclusive(context.Background(), person, func(context.Context) error { close(hold); <-release; return nil })
	}()
	<-hold
	go func() {
		defer wg.Done()
		if _, err := tool.Execute(context.Background(), map[string]any{"to": person, "text": "from the tool"}); err != nil {
			t.Error(err)
		}
	}()
	for i := 0; ch.Queued(person) != 2; i++ {
		if i > 1e6 {
			t.Fatal("the tool call never queued on the chat's lane")
		}
		runtime.Gosched()
	}
	if b, _ := os.ReadFile(calls); len(b) != 0 {
		t.Fatal("the tool's message was sent while the chat's turn was held")
	}
	close(release)
	wg.Wait()
	b, _ := os.ReadFile(calls)
	got, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if string(got) != "from the tool" || len(inner.calls) != 0 {
		t.Errorf("sent %q, wacli tool calls %d", got, len(inner.calls))
	}
}
