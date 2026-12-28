package tmuxkeys

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// A stand-in for tmux counts its calls: whatever it answers, the keys are pressed
// once or, when it refuses, not at all, and every argument arrives as it was.
func TestReviewKeysArePressedOnce(t *testing.T) {
	odd := []string{"-u", "-S", "a b'c\"$HOME", "send-keys", "-t", "=it's; $(x) *:", "-l", "--", "send-keys\n -c `x` \\ \n"}
	for name, c := range map[string]struct {
		says    string // to a -c
		always  bool   // the same without it
		pressed int
		fails   bool
	}{
		"takes -c":               {"", false, 1, false},
		"unknown flag":           {"command send-keys: unknown flag -c", false, 1, false},
		"usage":                  {"usage: send-keys [-lXRM] [-N repeat-count] [-t target-pane] key ...", false, 1, false},
		"refuses unknown client": {"can't find client: nobody", true, 0, true},
		"read-only all the same": {"client is read-only", true, 0, true},
		"no server":              {"no server running on /tmp/x", true, 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			fake := filepath.Join(dir, "tmux")
			body := `#!/bin/sh
c=
for a; do [ "$a" != nobody ] || c=1; done
if [ -n "$SAYS" ] && { [ -n "$c" ] || [ -n "$ALWAYS" ]; }; then echo "$SAYS" >&2; exit 1; fi
printf '%s\036' "$@" >>"$GOT"; printf '\037' >>"$GOT"
`
			if err := os.WriteFile(fake, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			got := filepath.Join(dir, "got")
			cmd := exec.Command("/bin/sh", append([]string{"-c", Sh + `keys "$@"`, "sh", fake}, odd...)...)
			cmd.Env = append(os.Environ(), "GOT="+got, "SAYS="+c.says)
			if c.always {
				cmd.Env = append(cmd.Env, "ALWAYS=1")
			}
			out, err := cmd.CombinedOutput()
			if (err != nil) != c.fails {
				t.Errorf("err %v, says %q", err, out)
			}
			if c.fails && !strings.Contains(string(out), c.says) {
				t.Errorf("the reason is lost: %q", out)
			}
			b, _ := os.ReadFile(got)
			if n := strings.Count(string(b), "\037"); n != c.pressed {
				t.Fatalf("pressed %d times, want %d", n, c.pressed)
			}
			if c.pressed == 1 {
				want := strings.Join(odd, "\036") + "\036\037"
				if have := strings.Replace(string(b), "\036-c\036nobody\036", "\036", 1); have != want {
					t.Errorf("arguments changed:\n%q\nwant\n%q", have, want)
				}
			}
		})
	}
}

// The real tmux: only a watcher is there, and a session with an odd name gets
// each key exactly once, scrolled back or not.
func TestReviewAWatchedPaneGetsEachKeyOnce(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	dir, err := os.MkdirTemp("", "tk")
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
	const name = "it's a; nobody" // no $: tmux 3.4 itself changes one in a name
	got := filepath.Join(dir, "got")
	tm("new-session", "-d", "-s", name, "-x", "80", "-y", "24", "cat > "+got)
	t.Cleanup(func() { exec.Command(tmux[0], append(tmux[1:], "kill-server")...).Run() })
	cmd := exec.Command(tmux[0], append(tmux[1:len(tmux):len(tmux)], "attach", "-r", "-t", "="+name)...)
	cmd.Env = env
	tty, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tty.Close(); cmd.Process.Kill(); cmd.Wait() })
	go func() {
		b := make([]byte, 4096)
		for {
			if _, err := tty.Read(b); err != nil {
				return
			}
		}
	}()
	until(t, "a client", func() bool { return tm("list-clients", "-F", "#{client_pid}") != "" })
	pane := "=" + name + ":"
	want := ""
	for _, scrolled := range []bool{false, true} {
		if scrolled {
			tm("copy-mode", "-t", pane)
			keys("send-keys", "-t", pane, "-X", "cancel")
		}
		for range 5 {
			keys("send-keys", "-t", pane, "-l", "--", "-c; $HOME 'x'")
			keys("send-keys", "-t", pane, "Enter")
			want += "-c; $HOME 'x'\n"
		}
	}
	read := func() string { b, _ := os.ReadFile(got); return string(b) }
	until(t, "the keys", func() bool { return len(read()) >= len(want) })
	time.Sleep(200 * time.Millisecond)
	if read() != want {
		t.Errorf("got %q\nwant %q", read(), want)
	}
}
