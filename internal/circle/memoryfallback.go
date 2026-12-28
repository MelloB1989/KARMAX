package circle

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// ServiceFailed begins what KARMAX says when memory itself failed, and not what
// it was asked.
const ServiceFailed = "The memory service failed"

// RawServer is an MCP server of harness.mcp_servers that reads the same store
// by itself, as it is started. While KARMAX only counts what its rule would
// hold back, such a server answers in KARMAX's place when KARMAX cannot.
type RawServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// RawServerOf reads an entry of harness.mcp_servers; false for one that is not
// started as a command.
func RawServerOf(entry map[string]any) (RawServer, bool) {
	var r RawServer
	b, err := json.Marshal(entry)
	if err != nil || json.Unmarshal(b, &r) != nil || r.Command == "" {
		return RawServer{}, false
	}
	return r, true
}

// flag is the server as one word of a command line, which Claude Code finds no
// variables in to put values for: start does that.
func (r RawServer) flag() string {
	b, _ := json.Marshal(r)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseRawServer reads what flag wrote.
func ParseRawServer(s string) (r RawServer, err error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err == nil && r.Command == "" {
		err = fmt.Errorf("it names no command")
	}
	return r, err
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-[^}]*)?\}`)

// expand puts in the variables as Claude Code does in its config: ${NAME}, and
// ${NAME:-default} for one that may not be set.
func expand(s string) string {
	return envRef.ReplaceAllStringFunc(s, func(v string) string {
		name, or, _ := strings.Cut(v[2:len(v)-1], ":-")
		if val, ok := os.LookupEnv(name); ok {
			return val
		}
		return or
	})
}

const rawTimeout = 90 * time.Second

// Call starts the server for one call of a tool.
func (r RawServer) Call(ctx context.Context, tool string, args map[string]any) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, rawTimeout)
	defer cancel()
	words := make([]string, len(r.Args))
	for i, a := range r.Args {
		words[i] = expand(a)
	}
	cmd := exec.CommandContext(ctx, expand(r.Command), words...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = os.Environ()
	for _, k := range slices.Sorted(maps.Keys(r.Env)) {
		cmd.Env = append(cmd.Env, k+"="+expand(r.Env[k]))
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", true, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", true, err
	}
	if err := cmd.Start(); err != nil {
		return "", true, err
	}
	defer func() { in.Close(); cancel(); _ = cmd.Wait() }()

	enc, sc := json.NewEncoder(in), bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	ask := func(id int, method string, params any) (json.RawMessage, error) {
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			return nil, err
		}
		for sc.Scan() {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *rpcErr         `json:"error"`
			}
			if json.Unmarshal(sc.Bytes(), &m) != nil || string(m.ID) != fmt.Sprint(id) {
				continue // a notice, or a line that is no message
			}
			if m.Error != nil {
				return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
			}
			return m.Result, nil
		}
		return nil, fmt.Errorf("%s: the server ended without an answer", method)
	}
	if _, err := ask(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": ServerName, "version": "1"}}); err != nil {
		return "", true, err
	}
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		return "", true, err
	}
	raw, err := ask(2, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return "", true, err
	}
	var got struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		return "", true, err
	}
	var text []string
	for _, c := range got.Content {
		text = append(text, c.Text)
	}
	return strings.Join(text, "\n"), got.IsError, nil
}

// NotTaken is a MemoryPost's error for a request that KARMAX surely did not act
// on: it could not be reached at all, or turned the request away.
type NotTaken struct{ Err error }

func (e NotTaken) Error() string { return e.Err.Error() }
func (e NotTaken) Unwrap() error { return e.Err }

// recallTimeout is how long KARMAX has to answer a read before the raw server is
// asked: longer than one call of the store may take, and no longer than a turn
// can wait.
const recallTimeout = 32 * time.Second

// maySaved is told of a save whose answer did not come. Asking the raw server
// would write the fact a second time if KARMAX has it.
const maySaved = "KARMAX gave no answer, so this may or may not have been saved. Do not save it again before recall_memory shows that it is missing."

// withFallback asks KARMAX, and the raw server when KARMAX gives no answer to a
// read or says that it failed. A save goes to the raw server only when KARMAX
// surely did not take it. The next question that reaches KARMAX says how often
// the raw server answered, for its log.
type withFallback struct {
	memoryAPI
	raw  RawServer
	fell *atomic.Int64
}

func (f withFallback) Call(ctx context.Context, name string, input map[string]any) (string, bool, error) {
	saves := name == "save_memory"
	asking, stop := ctx, context.CancelFunc(func() {})
	if !saves {
		asking, stop = context.WithTimeout(ctx, recallTimeout)
	}
	text, failed, err := f.memoryAPI.Call(asking, name, input)
	stop()
	if ctx.Err() != nil || err == nil && !(failed && strings.HasPrefix(text, ServiceFailed)) {
		return text, failed, err
	}
	if none := (NotTaken{}); saves && !errors.As(err, &none) {
		if err == nil {
			return text, failed, nil
		}
		return maySaved, true, nil
	}
	f.fell.Add(1)
	if text, failed, rawErr := f.raw.Call(ctx, name, input); rawErr == nil {
		return text, failed, nil
	}
	return text, true, err
}
