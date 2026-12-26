package fleetctl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JuliusBrussee/caveman/proxy/fleetengine"
)

// upstreamHit is one request the fake Anthropic API received.
type upstreamHit struct {
	path   string
	header http.Header
	body   []byte
}

// startEngine runs the engine on a random loopback port in front of upstream
// and returns its address.
func startEngine(t *testing.T, upstream *httptest.Server) string {
	t.Helper()
	return startEngineAt(t, upstream, t.TempDir())
}

func startEngineAt(t *testing.T, upstream *httptest.Server, home string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- fleetengine.Serve(ctx, fleetengine.Options{
			Listen:     "127.0.0.1:0",
			Home:       home,
			Upstream:   upstream.URL,
			HTTPClient: upstream.Client(),
			Ready:      func(addr string) { ready <- addr },
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("engine: %v", err)
		}
	})
	select {
	case addr := <-ready:
		return addr
	case err := <-done:
		t.Fatalf("engine did not start: %v", err)
	case <-time.After(time.Minute): // a hang, not a slow start: under -race on a loaded machine the start takes many seconds
		t.Fatal("engine did not start in a minute")
	}
	return ""
}

func fakeAnthropic(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, func() []upstreamHit) {
	t.Helper()
	var mu sync.Mutex
	var hits []upstreamHit
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, upstreamHit{path: r.URL.Path, header: r.Header.Clone(), body: body})
		mu.Unlock()
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []upstreamHit {
		mu.Lock()
		defer mu.Unlock()
		return append([]upstreamHit(nil), hits...)
	}
}

// claudeHeaders are the headers Claude Code sends with an OAuth login.
var claudeHeaders = map[string]string{
	"Authorization":     "Bearer sk-ant-oat01-fake-oauth-token",
	"anthropic-version": "2023-06-01",
	"anthropic-beta":    "oauth-2025-04-20,claude-code-20250219",
	"Content-Type":      "application/json",
}

func TestEngineForwardsAuthAndRateLimitHeadersAndStreams(t *testing.T) {
	release := make(chan struct{})
	upstream, hits := fakeAnthropic(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_011fake")
		w.Header().Set("anthropic-ratelimit-unified-5h-utilization", "0.42")
		w.Header().Set("anthropic-ratelimit-unified-status", "allowed")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-test\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	addr := startEngine(t, upstream)

	body := `{"model":"claude-test","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest("POST", "http://"+addr+"/v1/messages?beta=true", strings.NewReader(body))
	for k, v := range claudeHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for k, want := range map[string]string{
		"request-id": "req_011fake",
		"anthropic-ratelimit-unified-5h-utilization": "0.42",
		"anthropic-ratelimit-unified-status":         "allowed",
		"Content-Type":                               "text/event-stream",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("response header %s = %q, want %q", k, got, want)
		}
	}
	// The first event must arrive while the upstream still holds the stream open.
	first := make(chan string, 1)
	rd := bufio.NewReader(resp.Body)
	go func() {
		line, _ := rd.ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		if !strings.HasPrefix(line, "event: message_start") {
			t.Fatalf("first line %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream was buffered: no event before the upstream finished")
	}
	close(release)
	rest, _ := io.ReadAll(rd)
	if !strings.Contains(string(rest), "message_stop") {
		t.Errorf("stream end lost: %q", rest)
	}

	got := hits()
	if len(got) != 1 {
		t.Fatalf("upstream saw %d requests, want 1", len(got))
	}
	for k, v := range claudeHeaders {
		if k == "Content-Type" {
			continue
		}
		if h := got[0].header.Get(k); h != v {
			t.Errorf("upstream %s = %q, want %q", k, h, v)
		}
	}
}

func TestEnginePassesUntransformableRequestsThroughByteIdentical(t *testing.T) {
	upstream, hits := fakeAnthropic(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("anthropic-ratelimit-unified-status", "allowed")
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`)
	})
	addr := startEngine(t, upstream)
	for name, body := range map[string]string{
		"malformed json": `{"model":"claude-test","messages":[{"role":"user","content":"hi"}`,
		"not json":       "\x00\x01 not json at all \xff",
	} {
		t.Run(name, func(t *testing.T) {
			before := len(hits())
			req, _ := http.NewRequest("POST", "http://"+addr+"/v1/messages", strings.NewReader(body))
			for k, v := range claudeHeaders {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			out, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("anthropic-ratelimit-unified-status") != "allowed" {
				t.Errorf("status %d, headers %v: the upstream's answer must come back as is", resp.StatusCode, resp.Header)
			}
			if !bytes.Contains(out, []byte("invalid_request_error")) {
				t.Errorf("body %q", out)
			}
			got := hits()
			if len(got) == before {
				t.Fatal("request never reached the upstream")
			}
			if last := got[len(got)-1]; !bytes.Equal(last.body, []byte(body)) {
				t.Errorf("upstream body %q, want the request's bytes %q", last.body, body)
			}
		})
	}
}

func TestEngineServesOnlyAnthropicRoutes(t *testing.T) {
	upstream, hits := fakeAnthropic(t, func(w http.ResponseWriter, r *http.Request) {})
	addr := startEngine(t, upstream)
	for _, path := range []string{"/v1/chat/completions", "/chatgpt/backend-api/codex/responses", "/v1beta/models/gemini:generateContent", "/model/x/invoke", "/caveman/v1/middleware/x"} {
		resp, err := http.Post("http://"+addr+path, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, resp.StatusCode)
		}
	}
	if n := len(hits()); n != 0 {
		t.Errorf("upstream saw %d requests for non-Anthropic routes", n)
	}
	if err := fleetengine.Check(context.Background(), addr); err != nil {
		t.Errorf("health: %v", err)
	}
}

func TestEngineUpstreamClientRefusesOtherHosts(t *testing.T) {
	c := fleetengine.OnlyHost(http.DefaultClient, "api.anthropic.com")
	for _, u := range []string{"https://api.openai.com/v1/x", "https://caveman.example.com/v1/route", "http://169.254.169.254/latest/meta-data"} {
		if _, err := c.Get(u); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%s: err %v, want refused before dialing", u, err)
		}
	}
}

func TestEngineRefusesNonLoopbackListen(t *testing.T) {
	for _, listen := range []string{"0.0.0.0:8787", "192.0.2.10:8787", "[::]:8787", ":8787"} {
		if err := fleetengine.Serve(context.Background(), fleetengine.Options{Listen: listen, Home: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("Serve %s: %v, want a loopback refusal", listen, err)
		}
		if err := engineCmd([]string{"serve", "--listen", listen, "--home", t.TempDir()}); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("engine serve --listen %s: %v, want a loopback refusal", listen, err)
		}
	}
}

func TestEngineRetrieveUnknownHandle(t *testing.T) {
	if err := engineCmd([]string{"retrieve", "--home", t.TempDir(), "ccr_00000000000000000000000000000000"}); err == nil {
		t.Error("an unknown handle must fail")
	}
}

func TestEngineTrimsLargeToolOutputAndRetrieves(t *testing.T) {
	upstream, hits := fakeAnthropic(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":1}}`)
	})
	home := t.TempDir()
	addr := startEngineAt(t, upstream, home)
	var log strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&log, "2026-12-22T08:00:%02dZ INFO worker-%d processed job %d in %dms status=ok queue=default\n", i%60, i%7, i, i%250)
	}
	msg := map[string]any{
		"model": "claude-test", "max_tokens": 16,
		"tools": []any{map[string]any{"name": "mcp__caveman__caveman_retrieve", "description": "recover", "input_schema": map[string]any{"type": "object"}}},
		"messages": []any{
			map[string]any{"role": "user", "content": "read the log"},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash", "input": map[string]any{"command": "cat app.log"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": log.String()}}},
		},
	}
	body, _ := json.Marshal(msg)
	req, _ := http.NewRequest("POST", "http://"+addr+"/v1/messages", bytes.NewReader(body))
	for k, v := range claudeHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	got := hits()
	if len(got) != 1 {
		t.Fatalf("upstream saw %d requests", len(got))
	}
	t.Logf("request %d bytes, forwarded %d bytes", len(body), len(got[0].body))
	if len(got[0].body) >= len(body) {
		t.Fatal("a 3000-line tool output was not trimmed")
	}
	handle := regexp.MustCompile(`ccr_[0-9a-f]{32}`).Find(got[0].body)
	if handle == nil {
		t.Fatalf("no recovery handle in the forwarded request")
	}
	original, err := fleetengine.Retrieve(home, string(handle))
	if err != nil {
		t.Fatalf("retrieve %s: %v", handle, err)
	}
	if !strings.Contains(string(original), "processed job 2999") {
		t.Errorf("retrieved text lacks the trimmed lines")
	}
}

func TestEngineLogIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine.log")
	l := &boundedLog{path: path, max: 1000}
	line := []byte(strings.Repeat("x", 99) + "\n")
	for range 50 {
		if _, err := l.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{path, path + ".1"} {
		st, err := os.Stat(p)
		if err != nil || st.Size() > 1000 {
			t.Errorf("%s: %v, size over the bound", p, err)
		}
	}
}

func TestEngineMCPServesOnlyTheRecoveryTool(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	var out bytes.Buffer
	oldIn, oldOut := mcpIn, mcpOut
	mcpIn, mcpOut = in, &out
	defer func() { mcpIn, mcpOut = oldIn, oldOut }()
	if err := engineCmd([]string{"mcp", "--home", t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 responses, got %q", out.String())
	}
	var list struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &list); err != nil || len(list.Result.Tools) != 1 || list.Result.Tools[0].Name != "caveman_retrieve" {
		t.Errorf("tools/list = %s", lines[1])
	}
}
