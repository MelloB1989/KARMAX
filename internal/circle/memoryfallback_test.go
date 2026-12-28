package circle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The raw server answers only when KARMAX does not; the next question says so,
// once, and without a raw server a failure stays one.
func TestTheRawServerAnswersOnlyWhenKarmaxDoesNot(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "raw")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
read a; echo '{"jsonrpc":"2.0","method":"notifications/message","params":{}}'; echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read b; read c; echo "$c" > "$1/asked"
printf '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"raw %s"}]}}\n' "$WORD"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MADE_UP_DIR", dir)
	raw, ok := RawServerOf(map[string]any{"command": script, "args": []string{"${MADE_UP_DIR}"}, "env": map[string]any{"WORD": "answer"}})
	if !ok {
		t.Fatal("no command")
	}
	raw, err := ParseRawServer(raw.flag())
	if err != nil {
		t.Fatal(err)
	}
	up := []bool{true, false, false, true, true}
	call := func(raw *RawServer) (texts []string, fell []any) {
		n := 0
		post := func(_ context.Context, _ string, body map[string]any) (string, bool, error) {
			i := n
			n++
			if !up[i] {
				return "", true, errors.New("away")
			}
			fell = append(fell, body["fell_back"])
			return "karmax", false, nil
		}
		var in, out bytes.Buffer
		for range up {
			in.WriteString(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"recall_memory","arguments":{"query":"x"}}}` + "\n")
		}
		if err := ServeMemory(t.Context(), &in, &out, post, raw); err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			var m struct {
				Result struct{ Content []struct{ Text string } }
			}
			if err := json.Unmarshal([]byte(l), &m); err != nil || len(m.Result.Content) != 1 {
				t.Fatalf("%v: %s", err, l)
			}
			texts = append(texts, m.Result.Content[0].Text)
		}
		return texts, fell
	}
	texts, fell := call(&raw)
	if got := strings.Join(texts, "|"); got != "karmax|raw answer|raw answer|karmax|karmax" {
		t.Errorf("answers %q", got)
	}
	if len(fell) != 3 || fell[0] != nil || fell[1] != int64(2) || fell[2] != nil {
		t.Errorf("told of %v", fell)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "asked")); !strings.Contains(string(b), `"recall_memory"`) || !strings.Contains(string(b), `"query":"x"`) {
		t.Errorf("the raw server is asked %s", b)
	}
	if texts, _ = call(nil); strings.Contains(strings.Join(texts, "|"), "raw") || !strings.Contains(texts[1], "did not reach KARMAX") {
		t.Errorf("without a raw server: %q", texts)
	}
}
