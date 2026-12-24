package circle

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
)

type fakeAPI struct{ called []string }

func (f *fakeAPI) List(context.Context) ([]tools.ToolManifest, error) {
	return []tools.ToolManifest{
		{Name: "memory.retrieve", Description: "search memory", Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)},
		{Name: "comms.send", Description: "send"},
		{Name: "shell.exec", Description: "run a command"},
		{Name: "gmail.read", Description: "read mail"},
	}, nil
}

func (f *fakeAPI) Call(_ context.Context, name string, _ map[string]any) (string, bool, error) {
	f.called = append(f.called, name)
	return "done: " + name, false, nil
}

func rpc(t *testing.T, api ToolAPI, only []string, lines ...string) []map[string]any {
	t.Helper()
	var out strings.Builder
	if err := Serve(context.Background(), strings.NewReader(strings.Join(lines, "\n")+"\n"), &out, api, only); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		got = append(got, m)
	}
	return got
}

// The model of a circle sees only that circle's tools, and cannot call another
// by naming it: not even one the daemon would list.
func TestTheServerShowsAndCallsOnlyTheCirclesTools(t *testing.T) {
	api := &fakeAPI{}
	got := rpc(t, api, []string{"memory.retrieve", "comms_send"},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"shell_exec","arguments":{"command":"cat ~/.ssh/id_rsa"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"gmail.read","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_retrieve","arguments":{"query":"x"}}}`,
	)
	if len(got) != 5 {
		t.Fatalf("%d answers to 5 requests: %v", len(got), got)
	}
	raw, _ := json.Marshal(got[1]["result"])
	listed := string(raw)
	if !strings.Contains(listed, `"memory_retrieve"`) || !strings.Contains(listed, `"comms_send"`) || strings.Contains(listed, "shell") || strings.Contains(listed, "gmail") {
		t.Errorf("listed %s", listed)
	}
	for _, i := range []int{2, 3} {
		if r := got[i]["result"].(map[string]any); r["isError"] != true {
			t.Errorf("answer %d: %v", i, r)
		}
	}
	if strings.Join(api.called, ",") != "memory_retrieve" {
		t.Errorf("the daemon was asked for %v", api.called)
	}
}

// The config runs the server without the CLI's login, with the token's file
// and the circle's tools.
func TestTheServersConfigDropsTheLogin(t *testing.T) {
	raw := MCPConfig("/usr/bin/karmax", "/data/circles/tok", "http://127.0.0.1:9091", []string{"memory.retrieve"})
	var cfg struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	s, ok := cfg.MCPServers[ServerName]
	if !ok || len(cfg.MCPServers) != 1 || s.Command != "env" || len(s.Env) != 0 {
		t.Fatalf("%s", raw)
	}
	args := strings.Join(s.Args, " ")
	for _, want := range []string{"-u CLAUDE_CODE_OAUTH_TOKEN", "-u ANTHROPIC_API_KEY", "/usr/bin/karmax tool mcp", "--token-file /data/circles/tok", "--only memory_retrieve"} {
		if !strings.Contains(args, want) {
			t.Errorf("no %q in %s", want, args)
		}
	}
	if ToolName("memory.retrieve") != "mcp__karmax__memory_retrieve" {
		t.Error(ToolName("memory.retrieve"))
	}
}
