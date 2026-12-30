package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A form of claude that ends at once is a terminal by its command: the shell after it is no surprise.
func TestKindClaudeThatEndsAtOnceIsATerminal(t *testing.T) {
	for _, cmd := range []string{"claude --version", "claude doctor", "claude update", "claude mcp list", "claude -p hi"} {
		if k := (record{Name: "v", Command: cmd}).view().Kind; k != fleetapi.DeskKindTerminal {
			t.Errorf("%q: kind %q", cmd, k)
		}
	}
}

// A Claude Code session left at its shell is a terminal, before a restart and after it (a bare login shell then).
func TestKindRunShellIsATerminal(t *testing.T) {
	for _, run := range []string{runShell, "bash", "vim notes.txt"} {
		if k := (record{Name: "c", Command: "claude", Run: run}).view().Kind; k != fleetapi.DeskKindTerminal {
			t.Errorf("Run %q: kind %q", run, k)
		}
	}
	if k := (record{Name: "c", Command: "claude", Run: "claude --model opus"}).view().Kind; k != "" {
		t.Errorf("back in Claude Code: kind %q", k)
	}
}

// With desk.terminals false, the pane after Claude Code holds no shell, and a restart brings Claude Code back;
// a session that is a terminal by its command keeps its shell (it is refused by the gate anyway).
func TestKindNoTerminalsNoShellAfterClaude(t *testing.T) {
	m := &Manager{Shell: "/bin/bash", Claude: "claude"}
	m.NoTerminals()
	for _, r := range []record{{Name: "a", Dir: "/code/x", Command: "claude"}, {Name: "b", Dir: "/code/x", Command: "claude", User: "builder"}} {
		line := m.paneArgv(r, false)[2]
		if strings.Contains(line, "exec '/bin/bash' -l") || strings.Contains(line, "exec env -u TMUX -u TMUX_PANE /bin/sh -l") || !strings.Contains(line, "desk.terminals: false") {
			t.Errorf("%s: %q", r.Name, line)
		}
	}
	r := record{Name: "c", Dir: "/code/x", Command: "claude", Run: runShell}
	if !m.backToCommand(&r) || r.Run != "" {
		t.Fatalf("restart: %+v", r)
	}
	if argv := m.paneArgv(r, true); len(argv) != 3 || !strings.Contains(argv[2], "'claude'") || r.view().Kind != "" {
		t.Errorf("restarted: %q", argv)
	}
	if line := m.paneArgv(record{Name: "s", Dir: "/code/x", Command: "bash"}, false)[2]; !strings.HasSuffix(line, "; exec '/bin/bash' -l") {
		t.Errorf("a terminal's own pane: %q", line)
	}
	if line := (&Manager{Shell: "/bin/bash", Claude: "claude"}).paneArgv(record{Name: "a", Dir: "/code/x", Command: "claude"}, false)[2]; !strings.HasSuffix(line, "; exec '/bin/bash' -l") {
		t.Errorf("desk.terminals absent: no shell after Claude Code: %q", line)
	}
}

// claudePID is the pid of the fake claude running in session name (it writes its session file, then sleeps).
func (d *testDesk) claudePID(t *testing.T, cwd string) int {
	t.Helper()
	var pid int
	eventually(t, "fake claude's session file", func() bool {
		fs, _ := filepath.Glob(filepath.Join(d.ClaudeDir, "sessions", "*.json"))
		for _, f := range fs {
			b, _ := os.ReadFile(f)
			if strings.Contains(string(b), `"cwd":"`+cwd+`"`) {
				pid, _ = strconv.Atoi(strings.TrimSuffix(filepath.Base(f), ".json"))
				return pid > 0
			}
		}
		return false
	})
	return pid
}

func kindOfSession(d *testDesk, name string) (fleetapi.DeskSession, bool) {
	for _, s := range d.list(0) {
		if s.Name == name {
			return s, true
		}
	}
	return fleetapi.DeskSession{}, false
}

// Claude Code ends in a desk session (its /exit): with desk.terminals absent its shell stays, and the session is a
// terminal from that moment, in the list and to ClaudeHolds; with false, no shell comes, and it stays Claude Code.
func TestKindClaudeThatEndsInAPane(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "off"}[off], func(t *testing.T) {
			d := newTestDesk(t)
			if off {
				d.NoTerminals()
			}
			dir := filepath.Join(d.home, "code", "api")
			s := d.create(fleetapi.DeskCreate{Dir: dir, Command: "claude"})
			pid := d.claudePID(t, dir)
			if now, _ := kindOfSession(d, s.Name); now.Kind != "" {
				t.Fatalf("Claude Code running: %+v", now)
			}
			holds, err := d.ClaudeHolds(context.Background(), s.Name)
			if err != nil {
				t.Fatalf("ClaudeHolds while Claude Code runs: %v", err)
			}
			syscall.Kill(pid, syscall.SIGTERM)
			if off {
				eventually(t, "the line that Claude Code ended", func() bool {
					return strings.Contains(d.tmux("capture-pane", "-p", "-t", "="+s.Name+":"), "Claude Code has ended")
				})
				if now, _ := kindOfSession(d, s.Name); now.Kind != "" || holds() != nil {
					t.Errorf("off: after Claude Code: %+v, %v", now, holds())
				}
				d.tmux("send-keys", "-t", "="+s.Name+":", "echo typed-$((40+2))", "Enter")
				if out := d.tmux("capture-pane", "-p", "-t", "="+s.Name+":"); strings.Contains(out, "typed-42") {
					t.Errorf("off: a shell read keys after Claude Code:\n%s", out)
				}
				return
			}
			eventually(t, "the session as a terminal", func() bool {
				now, _ := kindOfSession(d, s.Name)
				return now.Kind == fleetapi.DeskKindTerminal
			})
			if !errors.Is(holds(), ErrTerminalNow) {
				t.Errorf("ClaudeHolds after Claude Code: %v", holds())
			}
			if _, err := d.ClaudeHolds(context.Background(), s.Name); !errors.Is(err, ErrTerminalNow) {
				t.Errorf("ClaudeHolds asked anew: %v", err)
			}
			d.tmux("send-keys", "-t", "="+s.Name+":", "echo typed-$((40+2))", "Enter")
			eventually(t, "the shell after Claude Code, as today", func() bool {
				return strings.Contains(d.tmux("capture-pane", "-p", "-t", "="+s.Name+":"), "typed-42")
			})
		})
	}
}

// Tell by a label asks the gate of the session the label finds, under the same lock: a terminal is refused, and
// nothing reaches it; a name the same.
func TestKindTellIfAsksOfTheSessionFound(t *testing.T) {
	d := newTestDesk(t)
	d.Types = true
	dir := filepath.Join(d.home, "code", "api")
	s := d.create(fleetapi.DeskCreate{Dir: dir, Command: runShell, Label: "helper"})
	no := errors.New("refused")
	var asked []fleetapi.DeskSession
	may := func(x fleetapi.DeskSession) error {
		asked = append(asked, x)
		if x.Kind == fleetapi.DeskKindTerminal {
			return no
		}
		return nil
	}
	for _, by := range []string{"helper", "HELPER", s.Name} {
		if err := d.TellIf(context.Background(), by, "agent-1", "echo told-$((40+2))", may); !errors.Is(err, no) {
			t.Errorf("tell %q: %v", by, err)
		}
	}
	if len(asked) != 3 || asked[0].Name != s.Name {
		t.Errorf("asked of %+v", asked)
	}
	if out := d.tmux("capture-pane", "-p", "-t", "="+s.Name+":"); strings.Contains(out, "told") {
		t.Errorf("the terminal got the message:\n%s", out)
	}
	if err := d.TellIf(context.Background(), "nobody", "agent-1", "x", may); err == nil || errors.Is(err, no) {
		t.Errorf("no such session: %v", err)
	}
}

// A Claude Code session left at its shell: a restart brings the shell back, a terminal, while desk.terminals is
// absent (as today); with false it brings Claude Code back, and the session is Claude Code again.
func TestKindRestartAtItsShell(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "off"}[off], func(t *testing.T) {
			d := newTestDesk(t)
			d.Settle = 100 * time.Millisecond
			d.create(fleetapi.DeskCreate{Name: "a", Dir: "~/code"})
			eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
			d.quit("a")
			eventually(t, "the shell kept", func() bool { return d.record("a").Run == runShell })
			if k := d.session("a").Kind; k != fleetapi.DeskKindTerminal {
				t.Fatalf("at its shell: kind %q", k)
			}
			d.tmux("kill-server")
			d.boot = "boot-2"
			d.restart()
			if off {
				d.NoTerminals()
			}
			if err := d.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			if off {
				eventually(t, "Claude Code back", func() bool { return len(d.starts()) == 2 })
				if s := d.session("a"); s.Kind != "" {
					t.Errorf("Claude Code back: %+v", s)
				}
				return
			}
			time.Sleep(300 * time.Millisecond)
			if n := len(d.starts()); n != 1 {
				t.Errorf("absent: Claude Code started again (%d starts)", n)
			}
			if s := d.session("a"); s.Kind != fleetapi.DeskKindTerminal {
				t.Errorf("absent: back at its shell: %+v", s)
			}
		})
	}
}

// fakeClaudeBody makes the test desk's claude run body (sh), after writing its session file.
func fakeClaudeBody(t *testing.T, d *testDesk, body string) {
	t.Helper()
	fake := filepath.Join(t.TempDir(), "claude")
	cdir := filepath.Join(d.home, ".claude")
	os.WriteFile(fake, []byte(`#!/bin/sh
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"","cwd":"%s","status":"idle","kind":"interactive","name":"x"}\n' $$ "$PWD" > '`+cdir+`/sessions/'$$.json
`+body+"\n"), 0o755)
	d.Claude = fake
}

// A job-control program in Claude Code's tree that takes the foreground for a while (an interactive shell of
// Claude Code's own) leaves nothing behind: while the wrapper holds the pane the kind is the command's, and once
// the job has ended neither the list nor ClaudeHolds says terminal, though the record followed the job (Run).
func TestKindAForegroundJobOfClaudeLeavesNoTerminal(t *testing.T) {
	d := newTestDesk(t)
	d.Settle = 100 * time.Millisecond
	fakeClaudeBody(t, d, `sleep 1; bash --norc -i -c 'sleep 2' </dev/tty >/dev/tty 2>&1; exec sleep 600`)
	s := d.create(fleetapi.DeskCreate{Dir: filepath.Join(d.home, "code", "api"), Command: "claude"})
	followed := false
	for i := 0; i < 35; i++ {
		if k := d.session(s.Name).Kind; k != "" {
			t.Fatalf("while the job runs in front of Claude Code: kind %q", k)
		}
		followed = followed || d.record(s.Name).Run == runShell
		time.Sleep(100 * time.Millisecond)
	}
	if !followed {
		t.Fatal("the job was never seen: the test shows nothing")
	}
	eventually(t, "the record back at Claude Code", func() bool { return d.record(s.Name).Run != runShell })
	if now := d.session(s.Name); now.Kind != "" {
		t.Errorf("after the job: %+v", now)
	}
	if holds, err := d.ClaudeHolds(context.Background(), s.Name); err != nil || holds() != nil {
		t.Errorf("ClaudeHolds after the job: %v", err)
	}
}
