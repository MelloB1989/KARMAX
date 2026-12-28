package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
)

// With count a KARMAX that takes the request and does not answer must not hold a
// turn for minutes before the raw server is asked.
func TestReview11AHangingKarmaxDoesNotHoldATurn(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	script := filepath.Join(t.TempDir(), "raw")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nread a; echo '{\"id\":1,\"result\":{}}'\nread b; read c; echo '{\"id\":2,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"raw\"}]}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &httpToolAPI{base: srv.URL, token: "x"}
	done := make(chan string, 1)
	go func() {
		var out bytes.Buffer
		in := strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"recall_memory","arguments":{"query":"x"}}}` + "\n")
		_ = circle.ServeMemory(t.Context(), in, &out, h.memory, &circle.RawServer{Command: script})
		done <- out.String()
	}()
	select {
	case got := <-done:
		if !strings.Contains(got, "raw") {
			t.Error(got)
		}
	case <-time.After(40 * time.Second): // longer than one GitLoom call may take (30s)
		t.Error("no answer after 40s: the raw server is only asked after 3 minutes")
	}
}
