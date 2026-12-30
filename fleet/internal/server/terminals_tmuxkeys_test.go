package server

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// recordingClaude is a claude that takes its terminal raw and keeps every byte it reads in typed.
func recordingClaude(t *testing.T, m *desk.Manager) (typed string) {
	dir := t.TempDir()
	path, typed := filepath.Join(dir, "claude"), filepath.Join(dir, "typed")
	os.WriteFile(path, []byte("#!/bin/sh\nstty raw -echo\nexec cat > '"+typed+"'\n"), 0o755)
	m.Claude = path
	return typed
}

func tmuxOut(m *desk.Manager, args ...string) string {
	out, _ := exec.Command(m.Tmux, append([]string{"-L", m.Socket}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out))
}

// A caller without the right to terminals who may type into Claude Code (desk.terminals false here; the
// operator's token from another OS account) gets a read-only tmux client, and their bytes go into Claude Code's
// own pane round it: tmux's prefix key, its command prompt, a new window, a split and the mouse menu give no
// command, window or pane, and every byte reaches Claude Code as it was sent. A session with another window is
// refused them. The operator on the host keeps the real client: tmux's own keys work for them.
func TestTmuxKeysGiveNoShellWithoutTheRight(t *testing.T) {
	m, home, _ := realDesk(t)
	typed := recordingClaude(t, m)
	ops := WithTerminals(WithDesk(&fake{}, m), termOff())
	if _, err := m.Create(context.Background(), fleetapi.DeskCreate{Name: "api", Dir: home, Command: "claude"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for _, err := os.Stat(typed); err != nil; _, err = os.Stat(typed) { // cat has started
		if time.Now().After(deadline) {
			t.Fatal("the fake claude did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	srv := httptest.NewServer(Handler(ops, Tokens{Full: "full"}, nil))
	t.Cleanup(srv.Close)

	owner(t, 1001, nil) // no right to terminals, the right to Claude Code
	s, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatalf("type into Claude Code: %v", err)
	}
	s.until("hello", frameOf(fleetapi.FrameHello))
	time.Sleep(300 * time.Millisecond)
	mark := filepath.Join(t.TempDir(), "ran")
	keys := []string{
		"\x02:", "run-shell 'id > " + mark + "'\r", // C-b : run-shell
		"\x02c", "echo shell-$((40+2)) > " + mark + ".2\r", // C-b c, and a line for the shell it would give
		"\x02\"", "\x02%", // splits
		"\x1b[<2;10;10M\x1b[<2;10;10m", "\x1b[M\"**", // the right button (tmux's menu), SGR and X10
		"\x02s", "\x02w", "\x02(", "\x02)", // choose-tree, and the other sessions
	}
	var want strings.Builder
	for _, k := range keys {
		s.send([]byte(k))
		want.WriteString(string(tmuxsOwn([]byte(k))))
		time.Sleep(150 * time.Millisecond)
	}
	if !strings.Contains(want.String(), "\x02c") || strings.Contains(want.String(), "[<2") {
		t.Fatalf("want %q", want.String())
	}
	deadline = time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(typed)
		if string(b) == want.String() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude Code read %q, want %q", b, want.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, f := range []string{mark, mark + ".2"} {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s: a command ran", filepath.Base(f))
		}
	}
	if w, p := tmuxOut(m, "list-windows", "-t", "=api", "-F", "#{window_id}"), tmuxOut(m, "list-panes", "-s", "-t", "=api", "-F", "#{pane_id}"); strings.Count(w, "\n") != 0 || strings.Count(p, "\n") != 0 {
		t.Errorf("windows %q, panes %q", w, p)
	}
	if c := tmuxOut(m, "list-clients", "-F", "#{client_readonly} #{client_session}"); c != "1 api" {
		t.Errorf("clients: %q", c)
	}
	s.c.Close(websocket.StatusNormalClosure, "")

	tmuxOut(m, "new-window", "-d", "-t", "=api:")
	if _, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type", "full"); err == nil {
		t.Error("a session with another window: typed into without the right")
	}
	tmuxOut(m, "kill-window", "-t", "=api:1")

	owner(t, 1000, nil) // the operator on the host: the real client
	ops2 := WithTerminals(WithDesk(&fake{}, m), nil)
	srv2 := httptest.NewServer(Handler(ops2, Tokens{Full: "full"}, nil))
	t.Cleanup(srv2.Close)
	s2, _, err := dialTerm(t, srv2, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatalf("the operator on the host: %v", err)
	}
	s2.until("hello", frameOf(fleetapi.FrameHello))
	time.Sleep(300 * time.Millisecond)
	s2.send([]byte("\x02c"))
	deadline = time.Now().Add(5 * time.Second)
	for tmuxOut(m, "display-message", "-p", "-t", "=api:", "#{session_windows}") != "2" {
		if time.Now().After(deadline) {
			t.Fatal("the operator's C-b c made no window: not the real client")
		}
		time.Sleep(50 * time.Millisecond)
	}
	s2.c.Close(websocket.StatusNormalClosure, "")
}

// A caller without the right whose session gets a second window while they type is cut off at their next write,
// also when that window is not the one shown.
func TestASecondWindowCutsOffWithoutTheRight(t *testing.T) {
	m, home, _ := realDesk(t)
	typed := recordingClaude(t, m)
	ops := WithTerminals(WithDesk(&fake{}, m), termOff())
	if _, err := m.Create(context.Background(), fleetapi.DeskCreate{Name: "api", Dir: home, Command: "claude"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	srv := httptest.NewServer(Handler(ops, Tokens{Full: "full"}, nil))
	t.Cleanup(srv.Close)
	owner(t, 1001, nil)
	s, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatal(err)
	}
	s.until("hello", frameOf(fleetapi.FrameHello))
	tmuxOut(m, "new-window", "-d", "-t", "=api:") // somebody with the right opens one behind Claude Code's
	s.send([]byte("x"))
	select {
	case <-sockClosed(s):
	case <-time.After(10 * time.Second):
		t.Fatal("still open with a second window")
	}
	if b, _ := os.ReadFile(typed); len(b) > 1 {
		t.Errorf("Claude Code read %q", b)
	}
}

// What the caller's terminal sends for the tmux client (mouse, focus, answers to its questions) is no key for
// Claude Code; keys, Escape and a bracketed paste are.
func TestTmuxsOwnBytes(t *testing.T) {
	for in, want := range map[string]string{
		"abc\r": "abc\r", "\x1b": "\x1b", "\x1b[A\x1bOB": "\x1b[A\x1bOB", "\x1b[200~hi\x1b[201~": "\x1b[200~hi\x1b[201~",
		"\x02c": "\x02c", "\x1b[3~": "\x1b[3~", "\x1b[1;5D": "\x1b[1;5D",
		"a\x1b[<0;10;5Mb\x1b[<0;10;5m": "ab", "\x1b[M\"**x": "x", "\x1b[I\x1b[Ox": "x",
		"\x1b[?1;2c\x1b[>0;95;0cq": "q", "\x1b]11;rgb:0000/0000/0000\x1b\\z": "z", "\x1b]10;rgb:ffff/ffff/ffff\x07z": "z",
		"\x1bP>|xterm(390)\x1b\\z": "z", "\x1b[?2004;1$y": "", "\x1b[<0;1": "", "\x1b]11;rgb": "",
	} {
		if got := string(tmuxsOwn([]byte(in))); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
