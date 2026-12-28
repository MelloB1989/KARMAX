package circle

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// raw06 is a raw server that writes down each call and answers "raw".
func raw06(t *testing.T) (RawServer, func() string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "raw")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
read a; echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read b; read c; echo "$c" >> "$1/asked"
echo '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"raw"}]}}'
`), 0o755); err != nil {
		t.Fatal(err)
	}
	return RawServer{Command: script, Args: []string{dir}}, func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "asked"))
		return string(b)
	}
}

// A call without arguments after one that fell back has no map to put the
// number in: the server ends, and with it the session's memory tools.
func TestReview06ACallWithoutArgumentsAfterAFallback(t *testing.T) {
	raw, _ := raw06(t)
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("the server panics: %v", p)
		}
	}()
	up := false
	post := func(context.Context, string, map[string]any) (string, bool, error) {
		if !up {
			up = true
			return "", true, errors.New("away")
		}
		return "karmax", false, nil
	}
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"recall_memory","arguments":{"query":"x"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"recall_memory"}}` + "\n")
	if err := ServeMemory(t.Context(), in, &bytes.Buffer{}, post, &raw); err != nil {
		t.Error(err)
	}
}

// A save whose answer is lost (the client's time is up, the connection breaks)
// may have been made. It is then made a second time by the raw server.
func TestReview06ALostAnswerSavesTwice(t *testing.T) {
	raw, asked := raw06(t)
	saved := 0
	post := func(context.Context, string, map[string]any) (string, bool, error) {
		saved++ // KARMAX has it
		return "", true, context.DeadlineExceeded
	}
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_memory","arguments":{"fact":"The pump is blue."}}}` + "\n")
	if err := ServeMemory(t.Context(), in, &bytes.Buffer{}, post, &raw); err != nil {
		t.Fatal(err)
	}
	if n := saved + strings.Count(asked(), "save_memory"); n != 1 {
		t.Errorf("saved %d times", n)
	}
}

// Claude Code's config also knows ${NAME:-default}; the raw server is then
// started with the words themselves.
func TestReview06ADefaultInTheConfig(t *testing.T) {
	if got := expand("${REVIEW06_NOT_SET:-https://example.com}"); got != "https://example.com" {
		t.Errorf("started with %q", got)
	}
}
