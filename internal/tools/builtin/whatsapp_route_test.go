package builtin

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/tools"
	wacli "github.com/MelloB1989/wacli/tools"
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

func (f *fakeSender) SendReplying(_ context.Context, to, text, replyTo string) ([]byte, error) {
	f.sent = append(f.sent, to+"|"+text+"|"+replyTo)
	return []byte(`{"ok":true,"resolved_to":{"jid":"` + to + `"},"message":{"id":"3EB0AAA"}}`), f.sendErr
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
	if len(ch.sent) != 1 || ch.sent[0] != "15550100002|hello|" || len(inner.calls) != 0 {
		t.Errorf("channel sends %q, wacli tool calls %d; want the channel only", ch.sent, len(inner.calls))
	}
}

func TestAMediaSendHoldsTheChatsTurnAndLeavesTheSendToWacli(t *testing.T) {
	inner, ch := &innerSend{}, &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	if _, err := tool.Execute(context.Background(), map[string]any{"to": "15550100002", "media": "/tmp/x.png"}); err != nil {
		t.Fatal(err)
	}
	if ch.exclusive != 1 || len(inner.calls) != 1 || len(ch.sent) != 0 {
		t.Errorf("exclusive=%d wacli calls=%d channel sends=%d", ch.exclusive, len(inner.calls), len(ch.sent))
	}
}

// A quoted reply is a conversation: it goes through the channel (paced), with
// its quote, not around it.
func TestAQuotedReplyGoesThroughTheChannelWithItsQuote(t *testing.T) {
	inner, ch := &innerSend{}, &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	if _, err := tool.Execute(context.Background(), map[string]any{"to": "15550100002", "text": "ok ", "reply_to": "m1"}); err != nil {
		t.Fatal(err)
	}
	if len(ch.sent) != 1 || ch.sent[0] != "15550100002|ok |m1" || len(inner.calls) != 0 || ch.exclusive != 0 {
		t.Errorf("channel sends %q, wacli calls %d, exclusive %d", ch.sent, len(inner.calls), ch.exclusive)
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

// What the routed tool returns is what wacli's own tool returns for the same
// send — ok, resolved_to and the message record with its id — so edit, delete
// and reply_to have what they need.
func TestTheRoutedToolReturnsWhatWaclisToolReturns(t *testing.T) {
	const answer = `{"ok": true, "resolved_to": {"jid": "15550100002@s.whatsapp.net", "name": "Sam"},
	  "message": {"id": "3EB0C0FFEE", "chat_jid": "15550100002@s.whatsapp.net", "content": "hello", "is_from_me": true}}`

	// wacli's real tool against a fake wacli API.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(answer))
	}))
	defer srv.Close()
	var real tools.Tool
	for _, tl := range FromGoFunctionTools(wacli.All(wacli.New(srv.URL))) {
		if tl.Manifest().Name == "whatsapp_send_message" {
			real = tl
		}
	}
	in := map[string]any{"to": "15550100002@s.whatsapp.net", "text": "hello"}
	want, err := real.Execute(context.Background(), in)
	if err != nil || want.IsError {
		t.Fatalf("wacli tool: %v %v", err, want)
	}

	// The channel against a fake wacli binary that prints the same answer.
	dir := t.TempDir()
	bin := filepath.Join(dir, "wacli")
	script := "#!/bin/bash\ncat <<'EOF'\n" + answer + "\nEOF\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ch := whatsapp.New("wa", bin, "", "", zap.NewNop())
	got, err := RouteWhatsAppSend([]tools.Tool{real}, ch)[0].Execute(context.Background(), in)
	if err != nil || got.IsError {
		t.Fatalf("routed tool: %v %v", err, got)
	}
	if !reflect.DeepEqual(got.Output, want.Output) {
		t.Errorf("routed result %v\nwacli tool result %v", got.Output, want.Output)
	}
	if !strings.Contains(got.Output.(map[string]any)["raw"].(string), "3EB0C0FFEE") {
		t.Error("the message id is missing")
	}
}

// wacliTool is wacli's own tool by name, against a wacli API at url.
func wacliTool(t *testing.T, url, name string) tools.Tool {
	t.Helper()
	for _, tl := range FromGoFunctionTools(wacli.All(wacli.New(url))) {
		if tl.Manifest().Name == name {
			return tl
		}
	}
	t.Fatalf("wacli has no tool %s", name)
	return nil
}

// wacliAPI answers every request with status and body, and counts them.
func wacliAPI(t *testing.T, status int, body string) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

func sentRaw(res tools.ToolResult) string {
	m, _ := res.Output.(map[string]any)
	s, _ := m["raw"].(string)
	return s
}

// Live on 19 Dec: an update sent as {to, message} was refused by wacli, and the tool called that a success.
func TestASendWithNothingToSayIsAnError(t *testing.T) {
	url, hits := wacliAPI(t, http.StatusOK, `{"ok":true,"message":{"id":"3EB0AAA"}}`)
	ch := &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{wacliTool(t, url, "whatsapp_send_message")}, ch)[0]
	for _, in := range []map[string]any{
		{"to": "15550100001@s.whatsapp.net"},
		{"to": "15550100001@s.whatsapp.net", "text": "  "},
		{"to": "15550100001@s.whatsapp.net", "reply_to": "m1"},
	} {
		res, err := tool.Execute(context.Background(), in)
		if err != nil || !res.IsError {
			t.Errorf("%v: err %v, result %+v; want an error result", in, err, res)
		}
	}
	if hits.Load() != 0 || len(ch.sent) != 0 {
		t.Errorf("%d wacli requests, %d channel sends; want none", hits.Load(), len(ch.sent))
	}
}

func TestMessageIsTakenAsTheText(t *testing.T) {
	url, _ := wacliAPI(t, http.StatusOK, `{"ok":true,"message":{"id":"3EB0AAA"}}`)
	ch := &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{wacliTool(t, url, "whatsapp_send_message")}, ch)[0]
	res, err := tool.Execute(context.Background(), map[string]any{"to": "15550100001@s.whatsapp.net", "message": "the update"})
	if err != nil || res.IsError {
		t.Fatalf("err %v, result %+v", err, res)
	}
	if len(ch.sent) != 1 || ch.sent[0] != "15550100001@s.whatsapp.net|the update|" {
		t.Errorf("channel sends %q; want the message as its text", ch.sent)
	}
	if !strings.Contains(sentRaw(res), "3EB0AAA") {
		t.Errorf("raw %q carries no message id", sentRaw(res))
	}
}

// wacli's own tool answers a refusal with {"ok":false} and no error; that is a failure, with its detail kept.
func TestWaclisRefusalIsAnErrorThatKeepsItsDetail(t *testing.T) {
	url, hits := wacliAPI(t, http.StatusBadRequest, `{"ok":false,"error":"no matches found for Sam"}`)
	ch := &fakeSender{sendErr: &comms.UnresolvedTargetError{Target: "Sam"}}
	tool := RouteWhatsAppSend([]tools.Tool{wacliTool(t, url, "whatsapp_send_message")}, ch)[0]
	res, err := tool.Execute(context.Background(), map[string]any{"to": "Sam", "text": "hi"})
	if err != nil || !res.IsError {
		t.Fatalf("err %v, result %+v; want an error result", err, res)
	}
	if hits.Load() != 1 || !strings.Contains(res.Error+sentRaw(res), "no matches") {
		t.Errorf("%d requests, error %q, raw %q; want wacli's reason kept", hits.Load(), res.Error, sentRaw(res))
	}
}
