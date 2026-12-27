package desk

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The hook as Claude Code runs it: the message on standard input, and what it
// prints is what the session is told.
func TestTheMemoryHookAsksFleetd(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	var head http.Header
	var body string
	status := 200
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		head, body = r.Header, string(b)
		w.WriteHeader(status)
		io.WriteString(w, "a note")
	}))
	defer s.Close()
	home := t.TempDir()
	m := &Manager{Home: home, MemoryURL: s.URL, MemorySecret: []byte("test")}
	run := func(session string) string {
		c := exec.Command("/bin/sh", "-c", memoryHook)
		c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "FLEET_DESK_SESSION=" + session}
		c.Stdin = strings.NewReader(`{"prompt":"it's $(id) \"quoted\""}`)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Errorf("the hook failed: %v", err)
		}
		return string(out)
	}
	if got := run("team-1"); got != "" || head != nil {
		t.Errorf("without a key: %q", got)
	}
	if !m.memoryKey("") {
		t.Fatal("no key was written")
	}
	if fi, err := os.Stat(filepath.Join(home, MemoryKeyFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the key's file: %v %v", fi, err)
	}
	if got := run("team-1"); got != "a note" || head.Get(MemoryKeyHeader) != MemoryKey([]byte("test"), "") || head.Get("X-Fleet-Desk-Session") != "team-1" ||
		body != `{"prompt":"it's $(id) \"quoted\""}` {
		t.Errorf("%q, sent %v %q", got, head, body)
	}
	status = 500
	if got := run("team-1"); got != "" {
		t.Errorf("fleetd's error is told: %q", got)
	}
	s.Close()
	if got := run("team-1"); got != "" {
		t.Errorf("fleetd is away: %q", got)
	}
	if (&Manager{Home: home}).memoryKey("") {
		t.Error("a hook without fleetd's address")
	}
	if got := string(hookSettings("/x", "/y", "", true)); strings.Count(got, "/v1/desk/memory") != 1 || strings.Contains(got, MemoryKey([]byte("test"), "")) {
		t.Errorf("settings: %s", got)
	}
}
