package karmahelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/tools"
)

// claudeFake is an Anthropic Messages endpoint that plays scripted replies
// and keeps what it was asked.
type claudeFake struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	replies []func(w http.ResponseWriter, body map[string]any)
	bodies  []map[string]any
	headers []http.Header
}

func newClaudeFake(t *testing.T) *claudeFake {
	f := &claudeFake{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.headers = append(f.headers, r.Header.Clone())
		var reply func(http.ResponseWriter, map[string]any)
		if len(f.replies) > 0 {
			reply, f.replies = f.replies[0], f.replies[1:]
		}
		f.mu.Unlock()
		if reply == nil {
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"nothing scripted"}}`, 400)
			return
		}
		reply(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *claudeFake) cfg() SessionConfig {
	return SessionConfig{Provider: "anthropic", Model: "claude-test", SystemPrompt: "You answer a phone.",
		MaxTokens: 300, MaxRetries: 1, Kind: "voice",
		AnthropicAPIKey: "k-test", AnthropicWorkspace: "wrkspc_test", AnthropicBaseURL: f.srv.URL, Thinking: ThinkingOff}
}

func (f *claudeFake) asked(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.bodies) {
		f.t.Fatalf("only %d requests were made, wanted request %d", len(f.bodies), i)
	}
	return f.bodies[i]
}

func (f *claudeFake) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func sse(w http.ResponseWriter, event string, data any) {
	b, _ := json.Marshal(data)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func startMessage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	sse(w, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-test", "content": []any{},
		"stop_reason": nil, "usage": map[string]any{"input_tokens": 40, "output_tokens": 0, "cache_read_input_tokens": 30}}})
}

func endMessage(w http.ResponseWriter, stop string) {
	sse(w, "message_delta", map[string]any{"type": "message_delta",
		"delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": 7}})
	sse(w, "message_stop", map[string]any{"type": "message_stop"})
}

// says streams text in the given pieces and ends the turn.
func says(pieces ...string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		startMessage(w)
		sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		for _, p := range pieces {
			sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": p}})
		}
		sse(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		endMessage(w, "end_turn")
	}
}

// calls streams a few words and then one tool call.
func calls(lead, tool, input string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		startMessage(w)
		i := 0
		if lead != "" {
			sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
				"content_block": map[string]any{"type": "text", "text": ""}})
			sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": lead}})
			sse(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			i = 1
		}
		sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": i,
			"content_block": map[string]any{"type": "tool_use", "id": "toolu_1", "name": tool, "input": map[string]any{}}})
		sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": i,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": input}})
		sse(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
		endMessage(w, "tool_use")
	}
}

func refuses(status int, message string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error",
			"error": map[string]any{"type": "invalid_request_error", "message": message}})
	}
}

// A reply reaches the caller's ear as it is generated, on the session's own
// key, and is filed in the history once.
func TestADirectSessionStreamsItsReply(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, says("It is ", "three o'clock."))
	s := NewSession(f.cfg(), nil)
	s.SetContext("Now: Monday")
	var mu sync.Mutex
	var heard []string
	s.SetTurnStream(func(p string) { mu.Lock(); heard = append(heard, p); mu.Unlock() })

	out, _, tok, err := s.Chat(context.Background(), "what time is it")
	if err != nil {
		t.Fatal(err)
	}
	if out != "It is three o'clock." || strings.Join(heard, "|") != "It is |three o'clock." {
		t.Fatalf("reply %q, streamed %q", out, heard)
	}
	if tok.InputTokens != 40 || tok.CacheReadTokens != 30 || tok.OutputTokens != 7 {
		t.Errorf("usage %+v", tok)
	}
	h := f.headers[0]
	if h.Get("Authorization") != "Bearer k-test" || h.Get("Anthropic-Workspace-Id") != "wrkspc_test" {
		t.Errorf("the request did not carry the session's key and workspace")
	}
	b := f.asked(0)
	if b["stream"] != true || b["model"] != "claude-test" || b["max_tokens"] != float64(300) {
		t.Errorf("request %v", b)
	}
	for _, k := range []string{"temperature", "top_p", "top_k"} {
		if _, ok := b[k]; ok {
			t.Errorf("sent %s, which current models refuse", k)
		}
	}
	if th, _ := b["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Errorf("thinking %v, want it off for a call", b["thinking"])
	}
	sys, _ := b["system"].([]any)
	if len(sys) != 2 {
		t.Fatalf("system %v, want the prompt and then the turn's context", b["system"])
	}
	if first, _ := sys[0].(map[string]any); first["cache_control"] == nil || first["text"] != "You answer a phone." {
		t.Errorf("the prompt is not the cached block: %v", first)
	}
	if second, _ := sys[1].(map[string]any); second["cache_control"] != nil || second["text"] != "Now: Monday" {
		t.Errorf("the turn's context should follow the cached block, uncached: %v", second)
	}
	msgs := s.GetHistory().Messages
	if len(msgs) != 2 || msgs[1].Role != models.Assistant || msgs[1].Message != out {
		t.Fatalf("history %+v", msgs)
	}
}

// A turn that looks something up runs the tool, tells the model what it
// returned, and files the result and the reply once each.
func TestADirectSessionRunsItsTools(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, calls("One moment.", "memory_lookup", `{"q":"dentist"}`), says("Thursday at four."))
	ft := &fakeTool{name: "memory.lookup", res: tools.SuccessResult(map[string]any{"when": "Thursday 16:00"})}
	s := NewSession(f.cfg(), []tools.Tool{ft})
	var heard strings.Builder
	s.SetTurnStream(func(p string) { heard.WriteString(p) })

	out, recs, _, err := s.Chat(context.Background(), "when is my dentist")
	if err != nil {
		t.Fatal(err)
	}
	if heard.String() != "One moment. Thursday at four." {
		t.Fatalf("spoken %q: the words after the lookup must not run into the words before it", heard.String())
	}
	if out != "One moment. Thursday at four." {
		t.Fatalf("reply %q, want what was said before the lookup and after", out)
	}
	if ft.ran != 1 || len(recs) != 1 || recs[0].Name != "memory.lookup" || recs[0].Input["q"] != "dentist" {
		t.Fatalf("tool ran %d times, records %+v", ft.ran, recs)
	}
	tl, _ := f.asked(0)["tools"].([]any)
	if len(tl) != 1 || tl[0].(map[string]any)["name"] != "memory_lookup" {
		t.Fatalf("tools offered: %v", f.asked(0)["tools"])
	}
	second, _ := f.asked(1)["messages"].([]any)
	last, _ := second[len(second)-1].(map[string]any)
	raw, _ := json.Marshal(last)
	if last["role"] != "user" || !strings.Contains(string(raw), `"tool_result"`) || !strings.Contains(string(raw), "Thursday 16:00") {
		t.Fatalf("the model was not told what the tool returned: %s", raw)
	}
	var texts []string
	for _, m := range s.GetHistory().Messages {
		texts = append(texts, string(m.Role)+": "+m.Message)
	}
	joined := strings.Join(texts, "\n")
	if strings.Count(joined, "Thursday at four.") != 1 || !strings.Contains(joined, "[Tool Result] memory_lookup") {
		t.Fatalf("history after a tool turn:\n%s", joined)
	}

	// The next turn sends that history as alternating turns.
	f.replies = append(f.replies, says("You're welcome."))
	if _, _, _, err := s.Chat(context.Background(), "thanks"); err != nil {
		t.Fatal(err)
	}
	var roles []string
	for _, m := range f.asked(2)["messages"].([]any) {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,user" {
		t.Fatalf("roles sent on the next turn: %v", roles)
	}
}

// Out of passes, the model must answer from what it has: the last pass may
// not call a tool.
func TestTheLastPassAnswersWithoutTools(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, calls("", "memory_lookup", `{"q":"a"}`), says("Here is what I found."))
	cfg := f.cfg()
	cfg.MaxToolPasses = 2
	ft := &fakeTool{name: "memory.lookup", res: tools.SuccessResult("x")}
	s := NewSession(cfg, []tools.Tool{ft})
	if _, _, _, err := s.Chat(context.Background(), "look it up"); err != nil {
		t.Fatal(err)
	}
	if tc, _ := f.asked(0)["tool_choice"].(map[string]any); tc != nil {
		t.Errorf("the first pass was already barred from tools: %v", tc)
	}
	if tc, _ := f.asked(1)["tool_choice"].(map[string]any); tc["type"] != "none" {
		t.Errorf("the last pass could still call tools: %v", f.asked(1)["tool_choice"])
	}
}

// A model that will not run without thinking is asked again with it, and not
// asked the refused way a second time.
func TestAModelThatMustThinkIsAskedAgain(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, refuses(400, "thinking.type: disabled is not supported for this model"), says("Hello."), says("Again."))
	cfg := f.cfg()
	cfg.Model = "claude-must-think"
	t.Cleanup(func() { thinkers.Delete(cfg.Model) })
	s := NewSession(cfg, nil)
	out, _, _, err := s.Chat(context.Background(), "hi")
	if err != nil || out != "Hello." {
		t.Fatalf("reply %q, err %v", out, err)
	}
	if _, ok := f.asked(1)["thinking"]; ok {
		t.Errorf("the second try still set thinking: %v", f.asked(1)["thinking"])
	}
	if _, _, _, err := s.Chat(context.Background(), "hi again"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.asked(2)["thinking"]; ok || f.requests() != 3 {
		t.Errorf("the refusal was not remembered: %d requests, thinking %v", f.requests(), f.asked(2)["thinking"])
	}
	// A new session on that model — a fallback, a turn with lent tools —
	// does not pay for the refusal again.
	f.replies = append(f.replies, says("Fresh."))
	if _, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.asked(3)["thinking"]; ok || f.requests() != 4 {
		t.Errorf("a new session asked the refused way again: %d requests", f.requests())
	}
}

// cutOff streams some text and stops at the output cap.
func cutOff(text string) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, _ map[string]any) {
		startMessage(w)
		sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": text}})
		sse(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		endMessage(w, "max_tokens")
	}
}

// A session that wants its replies whole fails a reply cut at the output
// cap, once: asking again would pay for the same cut.
func TestAWholeSessionRefusesAReplyCutAtTheCap(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, cutOff(`[{"op":"add","fact":"half a`), says("never asked"))
	cfg := f.cfg()
	cfg.Whole, cfg.MaxRetries = true, 2
	out, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "read this batch")
	if !errors.Is(err, ErrCutOff) || out != "" {
		t.Fatalf("reply %q, err %v; want the cut-off error and no reply", out, err)
	}
	if f.requests() != 1 {
		t.Errorf("a cut-off reply was asked for %d times", f.requests())
	}
	// Without it, the cut reply is a reply: a call's short answer is spoken.
	f.replies = []func(http.ResponseWriter, map[string]any){cutOff("One moment")}
	cfg.Whole = false
	if out, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil || out != "One moment" {
		t.Errorf("reply %q, err %v", out, err)
	}
}

// A session may ask the model to think as the question needs, and a model
// that will not take the setting is asked again without it.
func TestAnAdaptiveSessionAsksTheModelToThink(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, says("Done."), refuses(400, "thinking.type: adaptive is not supported for this model"), says("Plain."))
	cfg := f.cfg()
	cfg.Thinking = ThinkingAdaptive
	if out, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil || out != "Done." {
		t.Fatalf("reply %q, err %v", out, err)
	}
	if th, _ := f.asked(0)["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("thinking was sent as %v", f.asked(0)["thinking"])
	}
	cfg.Model = "claude-no-adaptive"
	if out, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil || out != "Plain." {
		t.Fatalf("reply %q, err %v", out, err)
	}
	if _, ok := f.asked(2)["thinking"]; ok {
		t.Errorf("the second try still set thinking: %v", f.asked(2)["thinking"])
	}
	if mustThink(cfg.Model) {
		t.Error("a model that refused adaptive thinking was recorded as one that must think")
	}
}

// A direct call returns what the model wrote, whatever it quotes: a batch of
// somebody's chat can say any of the things a session reads as a failure.
func TestADirectCallReturnsTheReplyAsWritten(t *testing.T) {
	f := newClaudeFake(t)
	reply := `[{"op":"add","fact":"The gateway answered \"I'm Kiro\" and then hit a rate limit; <think> was in the log."}]`
	f.replies = append(f.replies, says(reply), says("never asked"))
	cfg := f.cfg()
	cfg.MaxRetries = 2
	var metered []Usage
	cfg.OnUsage = func(u Usage) { metered = append(metered, u) }
	out, err := AskDirect(context.Background(), cfg, "a batch with <think> in one of its lines")
	if err != nil || out != reply {
		t.Fatalf("reply %q, err %v", out, err)
	}
	if f.requests() != 1 {
		t.Errorf("%d requests for one reply", f.requests())
	}
	raw, _ := json.Marshal(f.asked(0)["messages"])
	var sent []struct {
		Content []struct{ Text string }
	}
	if _ = json.Unmarshal(raw, &sent); len(sent) != 1 || len(sent[0].Content) != 1 || sent[0].Content[0].Text != "a batch with <think> in one of its lines" {
		t.Errorf("the prompt was altered on its way: %s", raw)
	}
	if len(metered) != 1 || metered[0].Kind != "voice" || metered[0].InputTokens == 0 {
		t.Errorf("usage was not metered once: %+v", metered)
	}
}

// A direct call asks again only when the call itself failed, and never for a
// reply cut at the cap.
func TestADirectCallRetriesOnlyAFailedCall(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, refuses(529, "overloaded"), says("Second time."))
	cfg := f.cfg()
	cfg.MaxRetries, cfg.Whole = 1, true
	if out, err := AskDirect(context.Background(), cfg, "hi"); err != nil || out != "Second time." || f.requests() != 2 {
		t.Fatalf("reply %q, err %v, %d requests", out, err, f.requests())
	}
	f.replies = append(f.replies, cutOff("half"), says("never asked"))
	if _, err := AskDirect(context.Background(), cfg, "hi"); !errors.Is(err, ErrCutOff) || f.requests() != 3 {
		t.Errorf("err %v, %d requests; want the cut-off once", err, f.requests())
	}
	cfg.AnthropicAPIKey = ""
	if _, err := AskDirect(context.Background(), cfg, "hi"); err == nil || f.requests() != 3 {
		t.Errorf("a call with no key of its own was made: err %v", err)
	}
}

// A history that opens with the assistant — a call's greeting — is sent with
// the turn before it, and neighbours of one role are one turn.
func TestAGreetingFirstHistoryIsAValidConversation(t *testing.T) {
	h := &models.AIChatHistory{Messages: []models.AIMessage{
		{Role: models.Assistant, Message: "Hey, what do you need?"},
		{Role: models.User, Message: "one"},
		{Role: models.User, Message: "two"},
		{Role: models.Tool, Message: "[Tool Result] x"},
		{Role: models.Assistant, Message: ""},
	}}
	raw, _ := json.Marshal(conversation(h))
	var got []struct {
		Role    string
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	var shape []string
	for _, m := range got {
		shape = append(shape, m.Role+"="+m.Content[0].Text)
	}
	want := "user=(the conversation begins)|assistant=Hey, what do you need?|user=one\n\ntwo|assistant=[Tool Result] x"
	if strings.Join(shape, "|") != want {
		t.Fatalf("conversation:\n%s\nwant:\n%s", strings.Join(shape, "|"), want)
	}
}

// A caller who starts talking again stops the reply being generated.
func TestCancellingATurnStopsTheStream(t *testing.T) {
	f := newClaudeFake(t)
	release := make(chan struct{})
	f.replies = append(f.replies, func(w http.ResponseWriter, _ map[string]any) {
		startMessage(w)
		sse(w, "content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}})
		sse(w, "content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": "Well, "}})
		<-release
	})
	defer close(release)
	s := NewSession(f.cfg(), nil)
	ctx, cancel := context.WithCancel(context.Background())
	s.SetTurnStream(func(string) { cancel() })
	done := make(chan error, 1)
	go func() { _, _, _, err := s.Chat(ctx, "tell me a long story"); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a cancelled turn returned a reply")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the turn outlived its cancelled context")
	}
}

// Warming generates nothing: it opens the connection and writes the cache.
func TestWarmingAsksForNoOutput(t *testing.T) {
	f := newClaudeFake(t)
	f.replies = append(f.replies, func(w http.ResponseWriter, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_w","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":"max_tokens","usage":{"input_tokens":5,"output_tokens":0}}`)
	})
	s := NewSession(f.cfg(), nil)
	prime := s.PrimeTurn("ignored for a direct session")
	if prime == nil {
		t.Fatal("a direct session has nothing to warm")
	}
	if err := prime(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := f.asked(0)
	if b["max_tokens"] != float64(0) || b["stream"] == true {
		t.Errorf("warm request %v", b)
	}
	if len(s.GetHistory().Messages) != 0 {
		t.Error("warming left a turn in the history")
	}
}

// The process's own Anthropic settings point other engines at other places; a
// keyed session ignores them.
func TestADirectSessionIgnoresTheProcessEnvironment(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "someone-elses-token")
	t.Setenv("ANTHROPIC_API_KEY", "someone-elses-key")
	f := newClaudeFake(t)
	f.replies = append(f.replies, says("Hello."))
	cfg := f.cfg()
	cfg.AnthropicWorkspace = "wrkspc_env_test" // a client of its own, built under this environment
	if out, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil || out != "Hello." {
		t.Fatalf("reply %q, err %v", out, err)
	}
	if got := f.headers[0].Get("Authorization"); got != "Bearer k-test" {
		t.Fatalf("the request carried the environment's credential, not the session's")
	}
	if f.headers[0].Get("X-Api-Key") != "" {
		t.Fatal("the environment's API key was sent as well")
	}
}

// Without a key of its own, an anthropic session is karma's, as before.
func TestOnlyAKeyedSessionGoesDirect(t *testing.T) {
	if direct(SessionConfig{Provider: "anthropic"}) || direct(SessionConfig{Provider: "bedrock", AnthropicAPIKey: "k"}) {
		t.Fatal("a session without its own Anthropic key went direct")
	}
	if !direct(SessionConfig{Provider: "anthropic", AnthropicAPIKey: "k"}) {
		t.Fatal("a keyed anthropic session did not go direct")
	}
}
