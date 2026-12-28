package desk

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	state := t.TempDir()
	made := time.Unix(1790000000, 5)
	m := &Manager{Shell: "/bin/sh", MemoryURL: s.URL, MemorySecret: []byte("test"), HookSettings: filepath.Join(state, hookSettingsFile)}
	key := MemoryKey([]byte("test"), "", "team-1", made)
	in := "" // what the session has in its environment
	run := func(session string) string {
		c := exec.Command("/bin/sh", "-c", memoryHook)
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "FLEET_DESK_SESSION=" + session, MemoryEnv + "=" + in}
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
	in = key + " " + s.URL
	if got := run("team-1"); got != "a note" || head.Get(MemoryKeyHeader) != key || head.Get("X-Fleet-Desk-Session") != "team-1" ||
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
	if got := string(hookSettings("/x", "/y", "", true)); strings.Count(got, "/v1/desk/memory") != 1 || strings.Contains(got, key) {
		t.Errorf("settings: %s", got)
	}
	if m.MemoryURL = ""; m.remembers() || m.memoryLine(record{Name: "team-1", Command: "claude"}) != "" {
		t.Error("a hook without fleetd's address")
	}
}

// A session has the key of its own in its environment. No command line has it, and no file once the session runs.
func TestASessionHasAKeyOfItsOwn(t *testing.T) {
	t.Parallel()
	state, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	log := filepath.Join(state, "sudo.log")
	claude := filepath.Join(bin, "claude")
	if err := os.WriteFile(claude, []byte("#!/bin/sh\nprintf 'has %s of %s\\n' \"$"+MemoryEnv+"\" \"$FLEET_DESK_SESSION\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := &Manager{Shell: "/bin/sh", Claude: claude, Sudo: sudoShim(t, home, bin, log), MemoryURL: "http://192.0.2.1:7878", MemorySecret: []byte("test"),
		HookScript: filepath.Join(state, "desk-hook.sh"), HookSettings: filepath.Join(state, hookSettingsFile)}
	seen := map[string]bool{}
	for _, r := range []record{{Name: "one"}, {Name: "two"}, {Name: "one", Created: time.Unix(1790000000, 0)}, {Name: "one", User: leadUser}, {Name: "two", User: leadUser}} {
		r.Command, r.Dir = "claude", state
		want := MemoryKey([]byte("test"), r.User, r.Name, r.Created)
		if seen[want] {
			t.Errorf("%+v has the key of another", r)
		}
		seen[want] = true
		for _, again := range []bool{false, true} { // a restart lays it out anew
			argv := m.paneArgv(r, again)
			if strings.Contains(strings.Join(argv, " "), want) {
				t.Errorf("%s: the key is in its command line: %q", r.Name, argv)
			}
			line, _, _ := strings.Cut(argv[2], "; exec ") // without the shell that stays
			c := exec.Command(argv[0], "-c", line)
			c.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + state, "FLEET_DESK_SESSION=" + r.Name}
			out, err := c.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "has "+want+" "+m.MemoryURL+" of "+r.Name) {
				t.Errorf("%s of %q, again %v: %v %s\n%s", r.Name, r.User, again, err, out, argv[2])
			}
			for _, dir := range []string{state, home} {
				filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
					if err == nil && !d.IsDir() {
						if b, _ := os.ReadFile(p); strings.Contains(string(b), want) {
							t.Errorf("%s still has the key", p)
						}
					}
					return nil
				})
			}
		}
	}
	if got := strings.Join(m.paneArgv(record{Name: "sh", Command: runShell}, false), " "); strings.Contains(got, MemoryEnv) {
		t.Errorf("a shell: %s", got)
	}
}

// Whoever had a session as an OS user left files there: that is known after its end, and to the next fleetd.
func TestTheOwnersOfAnOSUserAreRemembered(t *testing.T) {
	dir := t.TempDir()
	m := New("none", dir)
	m.loadAll()
	m.st.Sessions = []record{{Name: "a", User: "builder", Owner: "Ada@example.com"}, {Name: "b"}}
	m.save()
	m = New("none", dir) // of a file from before owners were kept
	if got := m.Owners("builder"); !slices.Equal(got, []string{"ada@example.com"}) {
		t.Errorf("builder: %q", got)
	}
	m.st.Sessions = nil
	m.save()
	m = New("none", dir)
	if a, b := m.Owners("builder"), m.Owners(""); !slices.Equal(a, []string{"ada@example.com"}) || !slices.Equal(b, []string{""}) || m.Owners("other") != nil {
		t.Errorf("after the end and a restart: %q, %q", a, b)
	}
}
