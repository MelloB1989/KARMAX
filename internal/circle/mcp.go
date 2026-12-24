package circle

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/tools"
)

// The MCP server a confined session reaches KARMAX through (karmax tool mcp):
// newline-delimited JSON-RPC on stdin and stdout, as Claude Code runs a stdio
// server. It shows the model only its circle's tools, and calls them with the
// circle's token, so the daemon judges each call as that circle's again.

// ToolAPI is the daemon's tool routes, as the circle's token sees them.
type ToolAPI interface {
	// List is every tool the token may list.
	List(ctx context.Context) ([]tools.ToolManifest, error)
	// Call runs one; refused or failed, text says why and failed is true.
	Call(ctx context.Context, name string, input map[string]any) (text string, failed bool, err error)
}

// LoginEnv are variables the MCP server must not have: the CLI's login. Its
// process gets the claude process's environment unless the config says not.
var LoginEnv = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}

// ServerName is the MCP server's name: its tools are mcp__karmax__<tool>.
const ServerName = "karmax"

// ToolName is the name Claude Code gives the MCP tool for a KARMAX tool.
func ToolName(name string) string { return "mcp__" + ServerName + "__" + tools.CanonicalName(name) }

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve answers MCP requests until in ends. only are the tools it may show and
// call, by canonical name; the rest do not exist for it.
func Serve(ctx context.Context, in io.Reader, out io.Writer, api ToolAPI, only []string) error {
	allowed := map[string]bool{}
	for _, n := range only {
		allowed[tools.CanonicalName(strings.TrimSpace(n))] = true
	}
	enc := json.NewEncoder(out)
	reply := func(id json.RawMessage, result any, e *rpcErr) error {
		m := map[string]any{"jsonrpc": "2.0", "id": id}
		if e != nil {
			m["error"] = e
		} else {
			m["result"] = result
		}
		return enc.Encode(m)
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m rpcMsg
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			if err := reply(json.RawMessage("null"), nil, &rpcErr{-32700, "parse error"}); err != nil {
				return err
			}
			continue
		}
		if len(m.ID) == 0 {
			continue // a notification: nothing to answer
		}
		var (
			result any
			e      *rpcErr
		)
		switch m.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(m.Params, &p)
			result = map[string]any{
				"protocolVersion": cmpOr(p.ProtocolVersion, "2025-06-18"),
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": ServerName, "version": "1"},
			}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			list, err := api.List(ctx)
			if err != nil {
				e = &rpcErr{-32603, "the tools could not be listed: " + err.Error()}
				break
			}
			shown := []map[string]any{}
			for _, t := range list {
				name := tools.CanonicalName(t.Name)
				if !allowed[name] || slices.ContainsFunc(shown, func(s map[string]any) bool { return s["name"] == name }) {
					continue
				}
				var schema any = map[string]any{"type": "object"}
				if len(t.Parameters) > 0 {
					_ = json.Unmarshal(t.Parameters, &schema)
				}
				shown = append(shown, map[string]any{"name": name, "description": t.Description, "inputSchema": schema})
			}
			result = map[string]any{"tools": shown}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(m.Params, &p); err != nil {
				e = &rpcErr{-32602, "bad parameters"}
				break
			}
			name := tools.CanonicalName(p.Name)
			if !allowed[name] {
				result = textResult(fmt.Sprintf("there is no tool %q here", p.Name), true)
				break
			}
			text, failed, err := api.Call(ctx, name, p.Arguments)
			if err != nil {
				text, failed = "the call did not reach KARMAX: "+err.Error(), true
			}
			result = textResult(text, failed)
		default:
			e = &rpcErr{-32601, "no method " + m.Method}
		}
		if err := reply(m.ID, result, e); err != nil {
			return err
		}
	}
	return sc.Err()
}

func textResult(text string, failed bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": failed}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// MCPConfig is the --mcp-config of a confined session: one server, karmax tool
// mcp, run by bin through env -u so it has none of the CLI's login, reading
// the circle's token from tokenFile and showing only tools.
func MCPConfig(bin, tokenFile, apiURL string, only []string) string {
	args := []string{}
	for _, k := range LoginEnv {
		args = append(args, "-u", k)
	}
	canon := make([]string, 0, len(only))
	for _, n := range only {
		canon = append(canon, tools.CanonicalName(n))
	}
	args = append(args, bin, "tool", "mcp", "--token-file", tokenFile, "--api", apiURL, "--only", strings.Join(canon, ","))
	raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		ServerName: map[string]any{"type": "stdio", "command": "env", "args": args},
	}})
	return string(raw)
}
