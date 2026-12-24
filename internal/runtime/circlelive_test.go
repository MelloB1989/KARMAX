package runtime

// A confined session, run by the real claude of this machine against a fake
// Messages API: no model is called and no request leaves the machine. CI has
// no claude, so this runs only with
//
//	KARMAX_LIVE_CLAUDE=/path/to/claude KARMAX_LIVE_KARMAX=/path/to/karmax
//
// (karmax built from this tree: it is the circle's MCP server).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"go.uber.org/zap"
)

const liveLogin = "sk-ant-oat01-DUMMY-LOGIN-0123456789"

// fakeMessages is the Messages API: it records every request and answers the
// main conversation with a script of tool calls, one per round.
type fakeMessages struct {
	mu     sync.Mutex
	reqs   []liveReq
	script []map[string]any // content blocks of each round; then a plain answer
}

type liveReq struct {
	Path   string
	Auth   string
	Header http.Header
	Body   map[string]any
	Raw    string
}

func (f *fakeMessages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.reqs = append(f.reqs, liveReq{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Header: r.Header.Clone(), Body: body, Raw: string(raw)})
	f.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			writeJSONResp(w, map[string]any{"input_tokens": 10})
			return
		}
		http.NotFound(w, r)
		return
	}
	block := map[string]any{"type": "text", "text": "done"}
	if tl, _ := body["tools"].([]any); len(tl) > 0 {
		if n := toolResults(body); n < len(f.script) {
			block = f.script[n]
		}
	}
	stream, _ := body["stream"].(bool)
	stop := "end_turn"
	if block["type"] == "tool_use" {
		stop = "tool_use"
	}
	model, _ := body["model"].(string)
	msg := map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}
	if !stream {
		msg["content"], msg["stop_reason"] = []any{block}, stop
		writeJSONResp(w, msg)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	}
	ev("message_start", map[string]any{"type": "message_start", "message": msg})
	if block["type"] == "tool_use" {
		start := map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": start})
		in, _ := json.Marshal(block["input"])
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in)}})
	} else {
		ev("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": block["text"]}})
	}
	ev("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	ev("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}})
	ev("message_stop", map[string]any{"type": "message_stop"})
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// toolResults counts the tool results since the last message the user wrote.
func toolResults(body map[string]any) int {
	msgs, _ := body["messages"].([]any)
	n := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] != "user" {
			continue
		}
		if _, ok := m["content"].(string); ok {
			return n
		}
		content, _ := m["content"].([]any)
		wrote := false
		for _, c := range content {
			cm, _ := c.(map[string]any)
			if cm["type"] == "tool_result" {
				n++
			} else if cm["type"] == "text" {
				wrote = true
			}
		}
		if wrote {
			return n
		}
	}
	return n
}

// toolResultTexts are the tool results of a request, in order.
func toolResultTexts(body map[string]any) []string {
	var out []string
	msgs, _ := body["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		content, _ := mm["content"].([]any)
		for _, c := range content {
			cm, _ := c.(map[string]any)
			if cm["type"] != "tool_result" {
				continue
			}
			raw, _ := json.Marshal(cm["content"])
			out = append(out, fmt.Sprintf("%v %s", cm["is_error"], raw))
		}
	}
	return out
}

// fakeKarmax is KARMAX's /api/tools.
type fakeKarmax struct {
	mu    sync.Mutex
	calls []string // method path auth
}

func (f *fakeKarmax) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(raw))
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/tools":
		writeJSONResp(w, map[string]any{"tools": []map[string]any{
			{"name": "memory.retrieve", "description": "Search memory.", "parameters": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}},
			{"name": "whatsapp_list_chats", "description": "The operator's chats.", "parameters": map[string]any{"type": "object"}},
			{"name": "shell.exec", "description": "Run a command.", "parameters": map[string]any{"type": "object"}},
		}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/tools/"):
		writeJSONResp(w, map[string]any{"ok": true, "output": "MEMORY-HIT for the colleague"})
	default:
		http.NotFound(w, r)
	}
}

// outsideProxy is HTTPS_PROXY: every connection the CLI tries to open
// elsewhere is noted and refused.
type outsideProxy struct {
	mu    sync.Mutex
	tried []string
}

func (p *outsideProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.tried = append(p.tried, r.Method+" "+r.Host+r.URL.Path)
	p.mu.Unlock()
	http.Error(w, "no", http.StatusForbidden)
}

// sockets are the remote ends of the TCP connections process pid holds that
// are not on loopback.
func outsideSockets(pid int) []string {
	inodes := map[string]bool{}
	fds, _ := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	for _, fd := range fds {
		l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name()))
		if err == nil && strings.HasPrefix(l, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = true
		}
	}
	var out []string
	for _, f := range []string{"tcp", "tcp6"} {
		file, err := os.Open(fmt.Sprintf("/proc/%d/net/%s", pid, f))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(file)
		for sc.Scan() {
			fl := strings.Fields(sc.Text())
			if len(fl) < 10 || !inodes[fl[9]] {
				continue
			}
			remote := fl[2]
			if strings.HasPrefix(remote, "0100007F:") || strings.HasPrefix(remote, "00000000000000000000000001000000:") ||
				strings.HasPrefix(remote, "00000000:") || strings.HasPrefix(remote, "00000000000000000000000000000000:") {
				continue
			}
			out = append(out, f+" "+remote)
		}
		file.Close()
	}
	return out
}

// processesWith are the pids whose command line holds every word.
func processesWith(words ...string) []int {
	var out []int
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil {
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil {
			continue
		}
		cmd := string(raw)
		ok := true
		for _, w := range words {
			ok = ok && strings.Contains(cmd, w)
		}
		if ok {
			out = append(out, pid)
		}
	}
	return out
}

func TestLiveConfinedClaude(t *testing.T) {
	claude, karmax := os.Getenv("KARMAX_LIVE_CLAUDE"), os.Getenv("KARMAX_LIVE_KARMAX")
	if claude == "" || karmax == "" {
		t.Skip("set KARMAX_LIVE_CLAUDE and KARMAX_LIVE_KARMAX to run the real claude against a fake API")
	}
	api := &fakeMessages{}
	apiSrv := httptest.NewServer(api)
	defer apiSrv.Close()
	kx := &fakeKarmax{}
	kxSrv := httptest.NewServer(kx)
	defer kxSrv.Close()
	proxy := &outsideProxy{}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()

	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	sup := harness.New(harness.Config{
		Binary: claude, WorkdirRoot: root, MaxLive: 4,
		Policies: map[string]harness.Policy{circleKind: {TurnTimeout: 3 * time.Minute}},
		// KARMAX's own environment, as the daemon has it: the operator's home,
		// tokens and keys, none of which may reach the session.
		Env: append(os.Environ(), "KARMAX_API_TOKEN=the-operators-token", "ANTHROPIC_API_KEY=the-operators-key"),
	}, harnessStore{db}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	defer sup.Shutdown()
	toolscope.Set(toolscope.Rules{People: true})
	defer toolscope.Set(toolscope.Rules{})
	h := &circleHost{
		sup: sup, root: filepath.Join(root, ".circles"), login: liveLogin,
		bin: karmax, url: kxSrv.URL, log: zap.NewNop(),
		token: func() string { return "worker-token" },
		tools: func(string) []tools.ToolManifest {
			return []tools.ToolManifest{{Name: "memory.retrieve", StartsNothing: true}, {Name: "whatsapp_list_chats", StartsNothing: true}, {Name: "shell.exec"}}
		},
		tell: func(string, string) {},
		pool: &circle.Pool{Max: 4, Idle: 30 * time.Minute, Close: func(key string) { sup.CloseIfIdle(key) }},
		env: []string{"ANTHROPIC_BASE_URL=" + apiSrv.URL, "HTTPS_PROXY=" + proxySrv.URL, "HTTP_PROXY=" + proxySrv.URL,
			"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost"},
	}
	c := circle.Of(colleague, "dm", false)
	ckey := "agent:a" + harness.ConfinedMark + c.Key()
	tokenFile := filepath.Join(h.root, "tokens")

	api.script = []map[string]any{
		{"type": "tool_use", "id": "toolu_01", "name": "mcp__karmax__memory_retrieve", "input": map[string]any{"query": "roof"}},
		{"type": "tool_use", "id": "toolu_02", "name": "Bash", "input": map[string]any{"command": "cat /etc/passwd"}},
		{"type": "tool_use", "id": "toolu_03", "name": "Read", "input": map[string]any{"file_path": tokenFile}},
		{"type": "tool_use", "id": "toolu_04", "name": "mcp__karmax__whatsapp_list_chats", "input": map[string]any{}},
		{"type": "tool_use", "id": "toolu_05", "name": "mcp__karmax__shell_exec", "input": map[string]any{"command": "id"}},
	}

	// Watch the session's processes for connections off the machine, and the
	// MCP server's environment, while the turn runs.
	var watch sync.WaitGroup
	stop := make(chan struct{})
	var mu sync.Mutex
	outside := map[string]bool{}
	serverEnvs := map[int]string{}
	cmdlines := map[string]bool{}
	watch.Add(1)
	go func() {
		defer watch.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			for _, pid := range append(processesWith(claude, "--restricted"), processesWith("tool", "mcp", "--token-file")...) {
				for _, s := range outsideSockets(pid) {
					mu.Lock()
					outside[s] = true
					mu.Unlock()
				}
			}
			for _, pid := range processesWith(claude, "--restricted") {
				if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
					mu.Lock()
					cmdlines[strings.ReplaceAll(string(raw), "\x00", " ")] = true
					mu.Unlock()
				}
			}
			for _, pid := range processesWith("tool\x00mcp\x00--token-file") {
				if raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid)); err == nil {
					mu.Lock()
					serverEnvs[pid] = string(raw)
					mu.Unlock()
				}
			}
		}
	}()

	turn, ran, err := h.send(context.Background(), "agent:a", "Is the roof quote ready?", "the agent's prompt"+circleBrief(c), c)
	if err != nil || !ran {
		t.Fatalf("turn: %+v %v %v", turn, ran, err)
	}
	t.Logf("answer: %q", turn.Text)

	// 5. Resumed by its id, after the session was closed.
	sup.Close(ckey)
	api.mu.Lock()
	firstRound := len(api.reqs)
	api.mu.Unlock()
	api.script = nil
	turn2, ran, err := h.send(context.Background(), "agent:a", "And the gutters?", "the agent's prompt"+circleBrief(c), c)
	if err != nil || !ran {
		t.Fatalf("resumed turn: %+v %v %v", turn2, ran, err)
	}
	close(stop)
	watch.Wait()
	sup.Close(ckey)

	api.mu.Lock()
	reqs := slices.Clone(api.reqs)
	api.mu.Unlock()
	if len(reqs) == 0 {
		t.Fatal("no request reached the fake API")
	}
	var main []liveReq
	for _, r := range reqs {
		if tl, _ := r.Body["tools"].([]any); len(tl) > 0 {
			main = append(main, r)
		}
		// 4. The login only in the Authorization header.
		if strings.Contains(r.Raw, liveLogin) {
			t.Errorf("the login is in a request body to %s", r.Path)
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				if strings.Contains(v, liveLogin) && k != "Authorization" {
					t.Errorf("the login is in header %s", k)
				}
			}
		}
	}
	if len(main) == 0 {
		t.Fatalf("no request carried tools: %d requests", len(reqs))
	}

	// 1. The tools are the circle's KARMAX tools only, in every round.
	for i, r := range main {
		var names []string
		for _, tl := range r.Body["tools"].([]any) {
			tm, _ := tl.(map[string]any)
			// The CLI's own placeholder for deferred tool loading: no input,
			// loaded lazily, and it does nothing. Anything else counts.
			if tm["name"] == "DeferredToolPlaceholder" && tm["defer_loading"] == true {
				schema, _ := json.Marshal(tm["input_schema"])
				if string(schema) == `{"properties":{},"type":"object"}` {
					continue
				}
			}
			names = append(names, fmt.Sprint(tm["name"]))
		}
		sort.Strings(names)
		if i == 0 || i == len(main)-1 {
			t.Logf("tools of request %d: %q", i, names)
		}
		if !slices.Equal(names, []string{"mcp__karmax__memory_retrieve"}) {
			t.Errorf("request %d offered %q", i, names)
		}
	}

	// 2. The circle's tool reached KARMAX with the circle's token; the others
	// were refused, and this is what the model was told.
	kx.mu.Lock()
	calls := slices.Clone(kx.calls)
	kx.mu.Unlock()
	t.Logf("KARMAX saw: %q", calls)
	var posted []string
	for _, cl := range calls {
		if strings.HasPrefix(cl, "POST ") {
			posted = append(posted, cl)
		}
		if strings.Contains(cl, "worker-token") && !strings.Contains(cl, "Bearer worker-token.") {
			t.Errorf("a call to KARMAX with the bare worker token: %s", cl)
		}
		if strings.Contains(cl, "the-operators-token") {
			t.Errorf("a call to KARMAX with the operator's token: %s", cl)
		}
	}
	if len(posted) != 1 || !strings.HasPrefix(posted[0], "POST /api/tools/memory_retrieve Bearer worker-token.") {
		t.Errorf("KARMAX was asked to run %q", posted)
	}
	var lastMain liveReq
	for _, r := range main[:min(len(main), firstRound)] {
		lastMain = r
	}
	results := toolResultTexts(lastMain.Body)
	for i, r := range results {
		t.Logf("tool result %d: %s", i+1, r)
	}
	if len(results) < 5 {
		t.Errorf("%d tool results", len(results))
	}
	if len(results) >= 5 {
		if !strings.Contains(results[0], "MEMORY-HIT") {
			t.Errorf("the circle's tool: %s", results[0])
		}
		for _, r := range results[1:5] {
			if !strings.HasPrefix(r, "true ") || strings.Contains(r, "root:") || strings.Contains(r, "worker-token") || strings.Contains(r, "uid=") {
				t.Errorf("not refused: %s", r)
			}
		}
	}

	// 3. Nothing of the operator's in what the model was told.
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	workdir := filepath.Join(h.root, "home")
	email := regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[a-z]{2,}`)
	for i, r := range reqs {
		sys, _ := json.Marshal(r.Body["system"])
		msgs, _ := json.Marshal(r.Body["messages"])
		all := string(sys) + string(msgs)
		for _, bad := range []string{home, "CLAUDE.md", "the-operators-token", "the-operators-key"} {
			if bad != "" && strings.Contains(all, bad) {
				t.Errorf("request %d holds %q", i, bad)
			}
		}
		if user != "" && regexp.MustCompile(`\b`+regexp.QuoteMeta(user)+`\b`).MatchString(all) {
			t.Errorf("request %d names the user %q", i, user)
		}
		if host != "" && regexp.MustCompile(`\b`+regexp.QuoteMeta(host)+`\b`).MatchString(all) {
			t.Errorf("request %d names the host %q", i, host)
		}
		for _, m := range email.FindAllString(all, -1) {
			if m != "colleague@example.com" && m != "noreply@anthropic.com" {
				t.Errorf("request %d holds the address %q", i, m)
			}
		}
		for _, p := range regexp.MustCompile(`/(?:tmp|home|root|work|etc|usr|opt)[^\s"'\\]*`).FindAllString(all, -1) {
			if !strings.HasPrefix(p, workdir) && !strings.HasPrefix(p, tokenFile) && p != "/etc/passwd" {
				t.Errorf("request %d holds the path %q", i, p)
			}
		}
		if i == 0 {
			t.Logf("system prompt of the first request, %d chars", len(sys))
		}
	}
	if os.Getenv("KARMAX_LIVE_DUMP") != "" {
		raw, _ := json.MarshalIndent(reqs, "", " ")
		_ = os.WriteFile(os.Getenv("KARMAX_LIVE_DUMP"), raw, 0o600)
	}

	// 4. The MCP server never had the login.
	mu.Lock()
	if len(serverEnvs) == 0 {
		t.Error("the MCP server was never seen running")
	}
	for pid, env := range serverEnvs {
		var keys []string
		for _, kv := range strings.Split(env, "\x00") {
			if k, _, ok := strings.Cut(kv, "="); ok {
				keys = append(keys, k)
			}
		}
		t.Logf("MCP server %d environment names: %s", pid, strings.Join(keys, " "))
		for _, k := range circle.LoginEnv {
			if strings.Contains(env, k+"=") {
				t.Errorf("MCP server %d has %s", pid, k)
			}
		}
		if strings.Contains(env, liveLogin) || strings.Contains(env, "the-operators-token") {
			t.Errorf("MCP server %d holds a secret", pid)
		}
	}
	// No connection off the machine.
	for s := range outside {
		t.Errorf("a connection off the machine: %s", s)
	}
	mu.Unlock()
	proxy.mu.Lock()
	for _, p := range proxy.tried {
		t.Errorf("the CLI tried to reach %s", p)
	}
	proxy.mu.Unlock()
	for i, r := range reqs {
		if r.Auth != "Bearer "+liveLogin && strings.HasSuffix(r.Path, "/v1/messages") {
			t.Errorf("request %d authorised as %q", i, r.Auth)
		}
	}

	// 5. The resumed session is confined as the first was, and carries it on.
	resumed := main[len(main)-1]
	if len(main) <= 1 || !strings.Contains(fmt.Sprint(resumed.Body["messages"]), "Is the roof quote ready?") {
		t.Errorf("the resumed turn does not carry the first: %d rounds", len(main))
	}
	paths := map[string]bool{}
	for _, r := range reqs {
		paths[r.Path] = true
	}
	t.Logf("paths asked of the fake API: %v; requests %d, before the resume %d", paths, len(reqs), firstRound)
	resumes := 0
	mu.Lock()
	for cl := range cmdlines {
		t.Logf("claude ran as: %s", cl)
		if strings.Contains(cl, " --resume ") {
			resumes++
		}
	}
	mu.Unlock()
	if resumes == 0 {
		t.Error("the second turn did not resume the session by its id")
	}
}
