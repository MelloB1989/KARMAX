package tmuxkeys

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// A key arrives whoever is attached, and on whichever session, in a pane someone scrolled back too.
func TestKeysArriveWhoeverWatches(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	watch, write, control := []string{"attach", "-r"}, []string{"attach"}, []string{"-C", "attach", "-r"}
	for name, clients := range map[string][][]string{
		"nobody": nil, "a watcher": {watch}, "a writer": {write}, "a watcher after a writer": {write, watch},
		"a writer after a watcher": {watch, write}, "a watching program": {control},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, err := os.MkdirTemp("", "tk") // a socket's path is short
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			env := append(os.Environ(), "TERM=xterm-256color", "TMUX=")
			tmux := []string{"tmux", "-u", "-f", "/dev/null", "-S", filepath.Join(dir, "s")}
			run := func(argv ...string) string {
				t.Helper()
				cmd := exec.Command(argv[0], argv[1:]...)
				cmd.Env = env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%q: %v: %s", argv, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			tm := func(args ...string) string { t.Helper(); return run(append(tmux[:len(tmux):len(tmux)], args...)...) }
			keys := func(args ...string) {
				t.Helper()
				run(append(append([]string{"/bin/sh", "-c", Sh + `keys "$@"`, "sh"}, tmux...), args...)...)
			}
			got := filepath.Join(dir, "got")
			tm("new-session", "-d", "-s", "x", "-x", "80", "-y", "24", "cat > "+got)
			t.Cleanup(func() { exec.Command(tmux[0], append(tmux[1:], "kill-server")...).Run() })
			tm("new-session", "-d", "-s", "other", "-x", "80", "-y", "24", "sleep 600")
			for i, c := range clients {
				cmd := exec.Command(tmux[0], append(append(tmux[1:len(tmux):len(tmux)], c...), "-t", "=other")...)
				cmd.Env = env
				tty, err := pty.Start(cmd)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tty.Close(); cmd.Process.Kill(); cmd.Wait() })
				go io.Copy(io.Discard, tty)
				until(t, "a client", func() bool { return len(strings.Fields(tm("list-clients", "-F", "#{client_pid}"))) == i+1 })
				time.Sleep(1100 * time.Millisecond) // which client was used last is told by the second, on old ones
			}
			keys("send-keys", "-t", "=x:", "-l", "--", "send-keys -c")
			keys("send-keys", "-t", "=x:", "Enter")
			tm("copy-mode", "-t", "=x:")
			keys("send-keys", "-t", "=x:", "-X", "cancel")
			if in := tm("display-message", "-p", "-t", "=x:", "#{pane_in_mode}"); in != "0" {
				t.Error("still scrolled back")
			}
			keys("send-keys", "-t", "=x:", "o", "k", "Enter")
			until(t, "the keys", func() bool { b, _ := os.ReadFile(got); return string(b) == "send-keys -c\nok\n" })
			cmd := exec.Command("/bin/sh", append(append([]string{"-c", Sh + `keys "$@"`, "sh"}, tmux...), "send-keys", "-t", "=gone:", "Enter")...)
			cmd.Env = env
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "can't find") {
				t.Errorf("a session that is gone: %v: %s", err, out)
			}
		})
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no " + what)
		}
	}
}
