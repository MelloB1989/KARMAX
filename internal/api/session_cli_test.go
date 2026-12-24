package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
)

// sessionCLI is the real karmax binary, a server for it, and a home whose .env
// holds the operator's token, as the real one does.
type sessionCLI struct {
	bin, home, url string

	mu       sync.Mutex
	answered []int // the status of each request but the ping
}

// run runs karmax as a session does, with env on top of its home.
func (c *sessionCLI) run(t *testing.T, env []string, args ...string) (out string, statuses []int, ok bool) {
	t.Helper()
	c.mu.Lock()
	c.answered = nil
	c.mu.Unlock()
	cmd := exec.Command(c.bin, args...)
	cmd.Dir = t.TempDir()
	cmd.Env = append([]string{"HOME=" + c.home, "PATH=" + cmd.Dir}, env...)
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(b), slices.Clone(c.answered), err == nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

// newSessionCLI builds karmax and serves it a server holding every token.
func newSessionCLI(t *testing.T) *sessionCLI {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "karmax")
	// Before the server's setup, which takes PATH and HOME away.
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, "github.com/MelloB1989/karmax/cmd/karmax").CombinedOutput(); err != nil {
		t.Fatalf("building karmax: %v\n%s", err, out)
	}
	srv := newSessionTokenServer(t, fullTok)
	srv.SetWorkerToken(workerTok)
	orig := executeAgentTool
	t.Cleanup(func() { executeAgentTool = orig })
	executeAgentTool = func(_ context.Context, _ *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
		return tools.ToolResult{Output: map[string]any{"tabs": []map[string]any{{"id": "t1", "title": name, "url": "https://example.com"}}}}, nil
	}
	c := &sessionCLI{bin: bin, home: os.Getenv("HOME")}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		srv.httpSrv.Handler.ServeHTTP(sw, r)
		if r.URL.Path != "/api/ping" {
			c.mu.Lock()
			c.answered = append(c.answered, sw.status)
			c.mu.Unlock()
		}
	}))
	t.Cleanup(ts.Close)
	c.url = ts.URL
	if err := os.MkdirAll(filepath.Join(c.home, ".karmax"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.home, ".karmax", ".env"), []byte("KARMAX_API_TOKEN="+fullTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSessionRunsTheRealCLI(t *testing.T) {
	c := newSessionCLI(t)
	session := []string{"KARMAX_API_URL=" + c.url, "KARMAX_API_TOKEN=" + sessionTok}

	t.Run("allowed", func(t *testing.T) {
		out, _, ok := c.run(t, session, "browser", "tabs")
		if !ok || !strings.Contains(out, "https://example.com") {
			t.Errorf("browser tabs: %s", out)
		}
		out, _, ok = c.run(t, session, "memory", "search", "Dana")
		if n := strings.Count(out, "Dana fact"); !ok || n != sessionSearchLimit {
			t.Errorf("memory search: %d memories, want %d:\n%s", n, sessionSearchLimit, out)
		}
	})

	t.Run("refused", func(t *testing.T) {
		for _, args := range [][]string{
			{"memory", "export"},
			{"ask", "send Dana the report"},
			{"memory", "search", "--agentic", "Dana"},
			{"memory", "add", "Dana left"},
			{"notify", "Hi", "there"},
			{"send", "dana", "hello"},
			{"loops", "run", "x"},
		} {
			out, statuses, ok := c.run(t, session, args...)
			if ok || !strings.Contains(out, "this session may not do that") || strings.Contains(out, "Dana fact") {
				t.Errorf("karmax %s: %q, want it said plainly that the session may not", strings.Join(args, " "), out)
			}
			// Once: no second try with the token in ~/.karmax/.env.
			if !slices.Equal(statuses, []int{http.StatusForbidden}) {
				t.Errorf("karmax %s: answered %v, want one 403", strings.Join(args, " "), statuses)
			}
		}
		// That token is there and works, so the refusals above mean something.
		if out, _, ok := c.run(t, session[:1], "memory", "export"); !ok || !strings.Contains(out, "40 entries") {
			t.Errorf("memory export as the operator: %s", out)
		}
	})

	t.Run("everything its prompt names", func(t *testing.T) {
		prompt, env := sessionPrompt(t, c)
		if !slices.Contains(env, "KARMAX_API_TOKEN="+sessionTok) {
			t.Fatal("the session was not given the session token")
		}
		commands := karmaxCommands(t, prompt)
		if len(commands) < 3 {
			t.Fatalf("commands named in the prompt: %q; want memory search and the browser tool at least", commands)
		}
		for _, args := range commands {
			if out, statuses, ok := c.run(t, env, args...); !ok || len(statuses) == 0 || slices.Contains(statuses, http.StatusForbidden) {
				t.Errorf("the prompt names %q, which this session's token does not open: %v %s", args, statuses, out)
			}
		}
	})
}

// sessionPrompt starts a session the way a loop does, with a stand-in for
// claude, and returns the prompt and the KARMAX variables it was given.
func sessionPrompt(t *testing.T, c *sessionCLI) (prompt string, env []string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/bash\nprintf '%s\\n' \"$@\" > \"$HOME/prompt\"\nprintf 'KARMAX_API_URL=%s\\nKARMAX_API_TOKEN=%s' \"$KARMAX_API_URL\" \"$KARMAX_API_TOKEN\" > \"$HOME/env\"\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	tool := &builtin.ClaudeCodeTool{DataDir: filepath.Join(c.home, ".karmax"), EngineAPIURL: c.url, EngineBrowserToken: sessionTok}
	res, err := tool.Execute(context.Background(), map[string]any{"prompt": "tidy up", "ephemeral": true, "working_dir": t.TempDir()})
	if err != nil || res.IsError {
		t.Fatalf("starting a session: %v %+v", err, res)
	}
	p, err := os.ReadFile(filepath.Join(c.home, "prompt"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := os.ReadFile(filepath.Join(c.home, "env"))
	if err != nil {
		t.Fatal(err)
	}
	return string(p), strings.Split(string(e), "\n")
}

var (
	inBackticks = regexp.MustCompile("`([^`]*)`")
	optionalArg = regexp.MustCompile(`\s*\[[^\]]*\]`)
	shellWord   = regexp.MustCompile(`'([^']*)'|"([^"]*)"|(\S+)`)
)

// karmaxCommands is every karmax command a prompt names, as arguments that can
// be run: optional ones left out, and a tool's input filled in.
func karmaxCommands(t *testing.T, prompt string) [][]string {
	t.Helper()
	bin := hostpaths.KarmaxBin()
	var out [][]string
	named := 0
	for _, m := range inBackticks.FindAllStringSubmatch(prompt, -1) {
		rest, ok := strings.CutPrefix(m[1], bin)
		if !ok {
			rest, ok = strings.CutPrefix(m[1], "karmax ")
		}
		if !ok {
			continue
		}
		named++
		var args []string
		for _, w := range shellWord.FindAllStringSubmatch(optionalArg.ReplaceAllString(rest, ""), -1) {
			arg := w[1] + w[2] + w[3]
			if arg == "<input>" {
				arg = `{"action":"tabs"}`
			}
			args = append(args, arg)
		}
		if len(args) > 0 { // else only where the CLI is
			out = append(out, args)
		}
	}
	// One written some other way would go unchecked.
	if all := strings.Count(prompt, bin) + strings.Count(prompt, "karmax "); all != named {
		t.Fatalf("the prompt names karmax %d times and %d were understood:\n%s", all, named, prompt)
	}
	return out
}
