package desk

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

const convID = "7d0c1e2a-4b5f-4a8e-9c3d-1f2e3a4b5c6d"

// fakeAgy is an agy on the login PATH that logs, locks its conversation as agy does, and holds the terminal in cbreak.
func fakeAgy(t *testing.T, d *testDesk) (log string) {
	t.Helper()
	bin := filepath.Join(d.home, "bin")
	os.MkdirAll(bin, 0o755)
	log = filepath.Join(t.TempDir(), "agy.log")
	script := `#!/bin/sh
echo "$PWD|$*" >> '` + log + `'
id=` + convID + `
while [ $# -gt 0 ]; do
	case "$1" in
	--conversation) id=$2; shift ;;
	esac
	shift
done
mkdir -p '` + d.AgyDir + `/presence'
exec 3>'` + d.AgyDir + `/presence/'$id.lock
stty -icanon -echo
echo "fake agy $id"
sleep 600
`
	testexec.WriteScript(t, filepath.Join(bin, "agy"), script)
	os.WriteFile(filepath.Join(d.home, ".profile"), []byte("PATH='"+bin+"':$PATH; export PATH\n"), 0o644)
	return log
}

func (d *testDesk) typeLine(name, line string) {
	d.tmux("send-keys", "-t", "="+name+":", "-l", line)
	d.tmux("send-keys", "-t", "="+name+":", "Enter")
}

// quit ends what the pane's first process started, as a program's own quit does.
func (d *testDesk) quit(name string) {
	d.t.Helper()
	pid, err := strconv.Atoi(d.tmux("display-message", "-p", "-t", "="+name+":", "#{pane_pid}"))
	if err != nil {
		d.t.Fatal(err)
	}
	for _, c := range children(pid) {
		if p, err := os.FindProcess(c); err == nil {
			p.Signal(syscall.SIGTERM)
		}
	}
}

func (d *testDesk) session(name string) fleetapi.DeskSession {
	d.t.Helper()
	for _, s := range d.list(0) {
		if s.Name == name {
			return s
		}
	}
	d.t.Fatalf("no session %s", name)
	return fleetapi.DeskSession{}
}

// record is session name's record, after a look.
func (d *testDesk) record(name string) record {
	d.t.Helper()
	d.list(0)
	for _, r := range d.saved().Sessions {
		if r.Name == name {
			return r
		}
	}
	d.t.Fatalf("no record of %s", name)
	return record{}
}

func logLines(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Fields(strings.TrimSpace(strings.ReplaceAll(string(b), " ", "_")))
}

// Claude Code quit for agy in another directory: a reboot brings agy back there, in its conversation.
func TestWhatRunsNowIsWhatComesBack(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Settle = 100 * time.Millisecond
	agyLog := fakeAgy(t, d)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: "~/code"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	if s := d.session("a"); s.Run != "claude" || s.Status != fleetapi.StatusIdle {
		t.Fatalf("with claude: %+v", s)
	}
	d.quit("a") // claude quits: the shell after it waits
	eventually(t, "the shell", func() bool { return d.session("a").Run == fleetapi.RunShell })
	d.typeLine("a", "cd api")
	d.typeLine("a", "agy --model m1")
	eventually(t, "agy kept", func() bool {
		s := d.session("a")
		r := d.record("a")
		return s.Run == "agy" && r.Run == "agy --model m1" && r.RunID == convID && r.Cwd == filepath.Join(d.home, "code", "api")
	})
	if s := d.session("a"); s.Status != "" || s.Busy || s.Note != nil || s.Peer != "" {
		t.Fatalf("agy read as Claude Code: %+v", s)
	}
	if r := d.record("a"); r.Command != "claude" {
		t.Fatalf("the launch's command changed: %+v", r)
	}

	d.tmux("kill-server")
	os.Truncate(d.claude, 0)
	os.Truncate(agyLog, 0)
	d.boot = "boot-2"
	d.restart()
	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "agy again", func() bool { return len(logLines(agyLog)) == 1 })
	want := filepath.Join(d.home, "code", "api") + "|--model_m1_--conversation_" + convID
	if got := logLines(agyLog)[0]; got != want {
		t.Fatalf("agy came back as %q, want %q", got, want)
	}
	if len(d.starts()) != 0 {
		t.Fatalf("claude came back too: %v", d.starts())
	}
	eventually(t, "it listed", func() bool { return d.session("a").Run == "agy" })
	if r := d.record("a"); r.Run != "agy --model m1" || r.RunID != convID {
		t.Fatalf("after the reboot: %+v", r)
	}
}

// A shell comes back as a shell, in the directory it was last in.
func TestAShellComesBackWhereItWas(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Settle = 100 * time.Millisecond
	d.create(fleetapi.DeskCreate{Name: "sh", Dir: "~", Command: "shell"})
	d.typeLine("sh", "cd code/api")
	api := filepath.Join(d.home, "code", "api")
	eventually(t, "its directory kept", func() bool { return d.record("sh").Cwd == api && d.session("sh").Run == fleetapi.RunShell })
	if r := d.record("sh"); r.Run != fleetapi.RunShell {
		t.Fatalf("kept %+v", r)
	}
	d.tmux("kill-server")
	d.boot = "boot-2"
	d.restart()
	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the shell there", func() bool {
		return d.tmux("display-message", "-p", "-t", "=sh:", "#{pane_current_path}") == api
	})
	if s := d.session("sh"); !s.Running || s.Run != fleetapi.RunShell || s.Cwd != api {
		t.Fatalf("after the reboot: %+v", s)
	}
	if len(d.starts()) != 0 {
		t.Fatalf("a shell started claude: %v", d.starts())
	}
}

// A job (a build) is not kept, nor a program before Settle, though the list says it at once.
func TestOnlyAProgramThatHeldIsKept(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Settle = 100 * time.Millisecond
	fakeAgy(t, d)
	d.create(fleetapi.DeskCreate{Name: "job", Dir: "~", Command: "shell"})
	d.typeLine("job", "sleep 600")
	time.Sleep(300 * time.Millisecond)
	for range 5 {
		if s := d.session("job"); s.Run != "sleep" {
			t.Fatalf("a job read as %q, want it shown running", s.Run)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if r := d.record("job"); r.Run != "" && r.Run != fleetapi.RunShell {
		t.Fatalf("a job was kept: %+v", r)
	}

	d.Settle = time.Hour
	d.create(fleetapi.DeskCreate{Name: "brief", Dir: "~", Command: "shell"})
	d.typeLine("brief", "agy")
	eventually(t, "agy listed", func() bool { return d.session("brief").Run == "agy" })
	if r := d.record("brief"); r.Run != "" {
		t.Fatalf("kept before it held: %+v", r)
	}
}

// A note Claude Code left is not the session's once Claude Code has gone.
func TestClaudeCodesNoteGoesWithIt(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Settle = 100 * time.Millisecond
	fakeAgy(t, d)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: "~/code"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	os.MkdirAll(d.notesDir(), 0o700)
	os.WriteFile(filepath.Join(d.notesDir(), "a"), []byte("notification 1700000000\n{\"message\":\"Claude needs your permission\"}\n"), 0o600)
	if s := d.session("a"); s.Note == nil {
		t.Fatalf("no note while claude runs: %+v", s)
	}
	d.quit("a")
	eventually(t, "the shell", func() bool { return d.session("a").Run == fleetapi.RunShell })
	if s := d.session("a"); s.Note != nil {
		t.Fatalf("claude's note outlived it: %+v", s.Note)
	}
	eventually(t, "the shell kept", func() bool { return d.record("a").Run == fleetapi.RunShell })
	if _, err := os.Stat(filepath.Join(d.notesDir(), "a")); !os.IsNotExist(err) {
		t.Fatalf("the note file stayed: %v", err)
	}
}

// While the shell after Claude Code runs short commands the pane is now and then not seen (a child between
// fork and exec, or just ended): Claude Code, still the kept line until Settle, must not show again, nor its note.
func TestClaudeCodesNoteStaysGoneWhileTheShellWorks(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Settle = time.Hour // the kept line stays claude's throughout
	fakeAgy(t, d)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: "~/code"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	os.MkdirAll(d.notesDir(), 0o700)
	os.WriteFile(filepath.Join(d.notesDir(), "a"), []byte("notification 1700000000\n{\"message\":\"Claude needs your permission\"}\n"), 0o600)
	d.quit("a")
	eventually(t, "the shell", func() bool { return d.session("a").Run == fleetapi.RunShell })
	d.typeLine("a", "while :; do /bin/true; done")
	for i := 0; i < 200; i++ {
		if s := d.session("a"); s.Note != nil || s.Run == "claude" {
			t.Fatalf("read %d: claude came back: run %q, note %+v", i, s.Run, s.Note)
		}
	}
}

// A pane not seen for a moment is what was seen last, not the kept line it is leaving.
func TestAnUnseenPaneIsWhatWasSeenLast(t *testing.T) {
	d := newTestDesk(t)
	r := record{Name: "a", Command: "claude"}
	p := pane{} // no pid: look sees nothing
	d.pending = map[string]pendingRun{"a": {seenRun: seenRun{line: runShell}, since: time.Now()}}
	if d.follow(&r, &p) || p.line != runShell {
		t.Fatalf("seen last was the shell: line %q", p.line)
	}
	delete(d.pending, "a")
	p = pane{}
	if d.follow(&r, &p) || p.line != "" {
		t.Fatalf("nothing seen but the kept line: line %q", p.line)
	}
}

func TestResumeLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ line, id, want string }{
		{"agy", convID, "agy --conversation " + convID},
		{"agy --model m1 -c", convID, "agy --model m1 --conversation " + convID},
		{"agy -r old --mode plan", convID, "agy --mode plan --conversation " + convID},
		{"agy --conversation=old --effort high", convID, "agy --effort high --conversation " + convID},
		{"agy -i 'fix the build' --model m1", convID, "agy --model m1 --conversation " + convID},
		{"agy --model m1 'a prompt'", convID, "agy --model m1 --conversation " + convID},
		{"/opt/agy/bin/agy", convID, "/opt/agy/bin/agy --conversation " + convID},
		{"agy --model m1", "", "agy --model m1"},                   // no conversation held yet
		{"agy", "x; touch /tmp/pwned", "agy"},                      // only an id goes into a line
		{"htop -d 5", convID, "htop -d 5"},                         // any other program runs again
		{"npm run dev && open x", convID, "npm run dev && open x"}, // a line only the shell reads
	} {
		if got := resumeLine(c.line, c.id); got != c.want {
			t.Errorf("resumeLine(%q, %q) = %q, want %q", c.line, c.id, got, c.want)
		}
	}
}

// A claude typed in a shell comes back with its flags, never its prompt or its session's.
func TestATypedClaudeKeepsItsFlagsNotItsPrompt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ args, want []string }{
		{[]string{"--model", "opus"}, []string{"claude", "--model", "opus"}},
		{[]string{"--model", "opus", "fix the build"}, []string{"claude", "--model", "opus"}},
		{[]string{"-r", "old", "--model=sonnet", "-c"}, []string{"claude", "--model=sonnet"}},
		{[]string{"--append-system-prompt", "be brief", "--model", "opus"}, []string{"claude"}},
		{[]string{"--settings", "/x/hooks.json", Dangerous}, []string{"claude", Dangerous}},
		{[]string{"fix it"}, []string{"claude"}},
	} {
		if got := claudeArgv(c.args); !slices.Equal(got, c.want) {
			t.Errorf("claudeArgv(%q) = %q, want %q", c.args, got, c.want)
		}
	}
	const id = "5e0f7a1c-0d6a-4c39-9d43-0b3c9f5e2b3d"
	if got := claudeLine("claude", shellLine(claudeArgv([]string{"--model", "opus", "fix it"})), id, true); got != "'claude' --resume "+id+" "+Dangerous+" --model opus" {
		t.Errorf("its resume: %q", got)
	}
}

func TestProgramIsWhatWasTyped(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ argv, want []string }{
		{[]string{"agy", "--model", "m1"}, []string{"agy", "--model", "m1"}},
		{[]string{"/bin/sh", "/home/op/bin/agy", "-c"}, []string{"agy", "-c"}},
		{[]string{"node", "--no-warnings", "/usr/local/bin/tool", "x"}, []string{"tool", "x"}},
		{[]string{"python3", "-m", "http.server"}, []string{"python3", "-m", "http.server"}},
		{[]string{"bash", "/home/op/run.sh"}, []string{"bash", "/home/op/run.sh"}},
		{[]string{"node", "./server"}, []string{"node", "./server"}},
	} {
		if got := program(slices.Clone(c.argv)); !slices.Equal(got, c.want) {
			t.Errorf("program(%q) = %q, want %q", c.argv, got, c.want)
		}
	}
}

func TestALineKeepsItsWords(t *testing.T) {
	t.Parallel()
	for _, argv := range [][]string{
		{"agy"},
		{"agy", "--model", "m 1", "it's"},
		{"tool", "--x=a,b", "a\"b", ""},
	} {
		line := shellLine(argv)
		got, ok := words(line)
		if !ok || !slices.Equal(got, argv) {
			t.Errorf("%q → %q → %q %v", argv, line, got, ok)
		}
	}
	for _, line := range []string{"a | b", "a; b", "echo $HOME", "ls *.go", "cd ~/x", "a && b", "'open"} {
		if _, ok := words(line); ok {
			t.Errorf("words(%q) took a line the shell must read", line)
		}
	}
	if w, ok := words(`agy --model "m 1" x\ y`); !ok || !slices.Equal(w, []string{"agy", "--model", "m 1", "x y"}) {
		t.Errorf("quoted words: %q %v", w, ok)
	}
}
