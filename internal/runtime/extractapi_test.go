package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"go.uber.org/zap"
)

// extractAPI is a Messages endpoint that streams one reply, or refuses, and
// keeps what it was asked.
type extractAPI struct {
	srv *httptest.Server

	mu      sync.Mutex
	text    string
	stop    string
	refuse  int
	bodies  []map[string]any
	headers []http.Header
}

func newExtractAPI(t *testing.T, text string) *extractAPI {
	f := &extractAPI{text: text, stop: "end_turn"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies, f.headers = append(f.bodies, body), append(f.headers, r.Header.Clone())
		text, stop, refuse := f.text, f.stop, f.refuse
		f.mu.Unlock()
		if refuse != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(refuse)
			fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"not today"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(name string, data any) {
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-test", "content": []any{},
			"stop_reason": nil, "usage": map[string]any{"input_tokens": 40, "output_tokens": 0}}})
		event("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": text}})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		event("message_delta", map[string]any{"type": "message_delta",
			"delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 7}})
		event("message_stop", map[string]any{"type": "message_stop"})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *extractAPI) asked() (int, map[string]any, http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		return 0, nil, nil
	}
	return len(f.bodies), f.bodies[len(f.bodies)-1], f.headers[len(f.headers)-1]
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// harnessSpy is the harness's extraction, counting its batches.
func harnessSpy(n *int) extractFn {
	return func(context.Context, string, string) (string, error) {
		*n++
		return `[{"op":"add","fact":"read by the harness"}]`, nil
	}
}

// With a model named on the API, a batch is one call there on a key of its
// own, asked to think, and the harness is not started.
func TestABatchIsReadOnTheAPIWithItsOwnKey(t *testing.T) {
	api := newExtractAPI(t, `[{"op":"add","fact":"the review is on Friday"}]`)
	a := newAPIExtract(config.AgentModelConfig{Provider: "anthropic", Model: "claude-test"}, envOf(map[string]string{
		memoryAnthropicKeyEnv: "k-memory", memoryAnthropicWorkspaceEnv: "wrkspc_memory", voiceAnthropicKeyEnv: "k-voice"}))
	a.base = api.srv.URL
	var harness int
	out, err := a.orElse(harnessSpy(&harness), zap.NewNop())(context.Background(), "wa-memory", "the batch")
	if err != nil || out != `[{"op":"add","fact":"the review is on Friday"}]` {
		t.Fatalf("reply %q, err %v", out, err)
	}
	n, body, head := api.asked()
	if n != 1 || harness != 0 {
		t.Fatalf("%d API calls, %d harness batches; want 1 and 0", n, harness)
	}
	if head.Get("Authorization") != "Bearer k-memory" || head.Get("Anthropic-Workspace-Id") != "wrkspc_memory" {
		t.Errorf("the call did not carry memory's own key and workspace")
	}
	if th, _ := body["thinking"].(map[string]any); body["model"] != "claude-test" || th["type"] != "adaptive" {
		t.Errorf("asked model %v with thinking %v", body["model"], body["thinking"])
	}
}

// Memory never borrows the call path's key: with no key of its own, no API
// call is made at all and the harness reads the batch.
func TestExtractionNeverBorrowsTheCallKey(t *testing.T) {
	api := newExtractAPI(t, `[]`)
	a := newAPIExtract(config.AgentModelConfig{Provider: "anthropic", Model: "claude-test"}, envOf(map[string]string{
		voiceAnthropicKeyEnv: "k-voice", voiceAnthropicWorkspaceEnv: "wrkspc_voice"}))
	a.base = api.srv.URL
	var harness int
	if _, err := a.orElse(harnessSpy(&harness), zap.NewNop())(context.Background(), "wa-memory", "the batch"); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := api.asked(); n != 0 || harness != 1 {
		t.Fatalf("%d API calls (want 0) and %d harness batches (want 1)", n, harness)
	}
}

// A batch the API refuses, or cuts off at the output cap, or has no key for,
// is read by the harness: the chat's cursor never moves on half a reply.
func TestABatchTheAPIFailsIsReadByTheHarness(t *testing.T) {
	for name, set := range map[string]func(*extractAPI, map[string]string){
		"refused": func(f *extractAPI, _ map[string]string) { f.refuse = 400 },
		"cut off": func(f *extractAPI, _ map[string]string) { f.stop = "max_tokens" },
		"no key":  func(_ *extractAPI, env map[string]string) { delete(env, memoryAnthropicKeyEnv) },
	} {
		t.Run(name, func(t *testing.T) {
			api := newExtractAPI(t, `[{"op":"add","fact":"half a`)
			env := map[string]string{memoryAnthropicKeyEnv: "k-memory"}
			set(api, env)
			a := newAPIExtract(config.AgentModelConfig{Provider: "anthropic", Model: "claude-test"}, envOf(env))
			a.base = api.srv.URL
			var harness int
			out, err := a.orElse(harnessSpy(&harness), zap.NewNop())(context.Background(), "wa-memory", "the batch")
			if err != nil || harness != 1 || out != `[{"op":"add","fact":"read by the harness"}]` {
				t.Fatalf("reply %q, err %v, %d harness batches", out, err, harness)
			}
		})
	}
}

// Without a model on the API, extraction is the harness's, untouched.
func TestExtractionStaysOnTheHarnessWithoutAnAPIModel(t *testing.T) {
	for _, m := range []config.AgentModelConfig{{}, {Provider: "claude-code", Model: "sonnet"}, {Provider: "anthropic"}} {
		var harness int
		if _, err := newAPIExtract(m, envOf(nil)).orElse(harnessSpy(&harness), zap.NewNop())(context.Background(), "wa-memory", "the batch"); err != nil || harness != 1 {
			t.Errorf("%+v: err %v, %d harness batches", m, err, harness)
		}
	}
}
