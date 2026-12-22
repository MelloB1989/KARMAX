package server

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// An older fleetctl asks rsh for Expect: 100-continue, sends rsync's first
// words, then waits for the reply before it sends more. The reply must come:
// Go's server (1.26.11 on) takes the body's lock to write the header of
// such a request while the command's stdin read holds it.
func TestRshAnswersAnExpectContinueClientThatWaitsForTheReply(t *testing.T) {
	_, h := setup(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/agents/agent-real/rsh?arg=sh&arg=-c&arg=read+x%3B+echo+%22%24x+back%22%3B+cat", pr)
	req.Header.Set("Authorization", "Bearer full")
	req.Header.Set("Expect", "100-continue")
	go func() { _, _ = io.WriteString(pw, "hello\n") }() // and nothing more until the reply
	got := make(chan string, 1)
	go func() {
		tr := &http.Transport{ExpectContinueTimeout: time.Second}
		resp, err := (&http.Client{Transport: tr}).Do(req)
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		got <- line
	}()
	select {
	case line := <-got:
		if line != "hello back\n" {
			t.Fatalf("reply = %q", line)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the reply waited for more of the request body")
	}
}

// A refusal before the stream still comes back as a status to such a client.
func TestRshRefusesAnExpectContinueClientWithAStatus(t *testing.T) {
	_, h := setup(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/v1/agents/agent-real/rsh?arg=cat", pr)
	req.Header.Set("Authorization", "Bearer relay")
	req.Header.Set("Expect", "100-continue")
	done := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- -1
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	select {
	case code := <-done:
		if code != http.StatusForbidden {
			t.Errorf("status = %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the refusal waited for the request body")
	}
}
