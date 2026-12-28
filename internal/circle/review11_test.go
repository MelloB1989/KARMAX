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

func review11Raw(t *testing.T) (*RawServer, string) {
	dir := t.TempDir()
	script := filepath.Join(dir, "raw")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
read a; echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read b; read c; echo "$c" >> "$1/asked"
echo '{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"raw answer"}]}}'
`), 0o755); err != nil {
		t.Fatal(err)
	}
	return &RawServer{Command: script, Args: []string{dir}}, filepath.Join(dir, "asked")
}

// A save whose answer is lost (a restart, a timeout) may have been done: the raw
// server must not write the fact a second time.
func TestReview11ASaveWithoutAnAnswerIsNotSavedTwice(t *testing.T) {
	raw, asked := review11Raw(t)
	saved := 0
	post := func(context.Context, string, map[string]any) (string, bool, error) {
		saved++ // the daemon files it, then the connection breaks
		return "", true, errors.New("KARMAX is not reachable")
	}
	var out bytes.Buffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"save_memory","arguments":{"fact":"x"}}}` + "\n")
	if err := ServeMemory(t.Context(), in, &out, post, raw); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(asked); saved == 1 && strings.Contains(string(b), "save_memory") {
		t.Error("the fact is saved by KARMAX and by the raw server")
	}
}

// KARMAX says that memory failed (200, failed): with count the raw server is to answer.
func TestReview11AFailedReadFallsBackWithCount(t *testing.T) {
	raw, _ := review11Raw(t)
	post := func(context.Context, string, map[string]any) (string, bool, error) {
		return "The memory service failed: context deadline exceeded", true, nil
	}
	var out bytes.Buffer
	in := strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"recall_memory","arguments":{"query":"x"}}}` + "\n")
	if err := ServeMemory(t.Context(), in, &out, post, raw); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "raw answer") {
		t.Errorf("not answered: %s", out.String())
	}
}
