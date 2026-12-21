package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// jobFleetd serves one job whose log grows by a line each time its state is read, then fails with exit 2.
func jobFleetd(t *testing.T, withLog bool) *httptest.Server {
	t.Helper()
	lines := []string{"compiling\n", "testing\n", "FAIL\n"}
	var log string
	reads := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/jobs/j1/log":
			if !withLog {
				http.Error(w, `{"error":"not found"}`, 404)
				return
			}
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			json.NewEncoder(w).Encode(map[string]any{"text": log[after:], "next": len(log)})
		case r.URL.Path == "/v1/jobs/j1":
			j := fleetapi.Job{ID: "j1", State: "running", Host: "build-1"}
			if reads < len(lines) {
				log += lines[reads]
			} else {
				two := 2
				j.State, j.ExitCode, j.Error = "failed", &two, "exit 2\n--- log tail ---\nFAIL"
			}
			reads++
			json.NewEncoder(w).Encode(j)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestJobRunStreamsTheLogAndExitsWithTheJobsCode(t *testing.T) {
	srv := jobFleetd(t, true)
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := followJob(&client{base: srv.URL}, "j1", &out, &errOut)
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("err = %v", err)
	}
	if out.String() != "compiling\ntesting\nFAIL\n" {
		t.Errorf("log = %q", out.String())
	}
	if strings.Contains(errOut.String(), "log tail") || !strings.Contains(errOut.String(), "job j1 failed: exit 2") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestJobRunOnAFleetdWithoutLogsPrintsTheTailAtTheEnd(t *testing.T) {
	srv := jobFleetd(t, false)
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := followJob(&client{base: srv.URL}, "j1", &out, &errOut)
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "--- log tail ---\nFAIL") {
		t.Fatalf("err = %v, out = %q, stderr = %q", err, out.String(), errOut.String())
	}
}

func TestAJobsCommandIsQuotedOnlyWhenItIsSeveralWords(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"npm ci && npm test"}, "npm ci && npm test"},
		{[]string{"go", "test", "./..."}, "go test ./..."},
		{[]string{"echo", "it's here", "$HOME"}, `echo 'it'\''s here' '$HOME'`},
	} {
		if got := shellJoin(c.argv); got != c.want {
			t.Errorf("shellJoin(%q) = %s, want %s", c.argv, got, c.want)
		}
	}
}
