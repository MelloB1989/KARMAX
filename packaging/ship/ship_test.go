//go:build linux

package ship

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The service is a shell script in a temporary directory, started and stopped
// by hooks beside it. Nothing here names a real unit.

type fake struct {
	t               *testing.T
	dir, repo, base string
	env             []string
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// binary is a build that says who it is and behaves as told.
func binary(name, run string) string {
	return "#!/bin/bash\n# " + name + `
case "$1 ${2:-}" in
probe*) echo "$TMPDIR" > "$FAKE/probed-in"; [ -e "$FAKE/new-schema" ] && echo "schema changed"; ` +
		map[bool]string{true: "exit 1", false: "exit 0"}[strings.HasPrefix(run, "probe fails")] + `;;
"selfcare approved") sed -n "s/^$3 //p" "$FAKE/approved" | tail -n 1; exit 0;;
"selfcare running") echo 0; exit;;
"selfcare outbox") cat "$FAKE/outbox" 2>/dev/null || echo 0; exit;;
"selfcare export") echo left > "$3/outbox"; exit;;
"selfcare backup") cp "$FAKE/state/ship-paused" "$FAKE/paused-until"; [ ! -e "$FAKE/no-room" ] && echo db > "$3"; exit;;
esac
/bin/ln -f "$0" "$FAKE/exe" # what /proc/PID/exe is for a real one
` +
		strings.TrimPrefix(run, "probe fails") + "\n"
}

const (
	good    = `echo ok > "$FAKE/answer"; exec sleep 600`
	noStart = `exit 1`
	dies    = `echo ok > "$FAKE/answer"; sleep 0.7; rm -f "$FAKE/answer"; exit 1`
	hangs   = `echo hang > "$FAKE/answer"; exec sleep 600`
	// Always answers, but is a new process each time it is looked at. Not for
	// ever: a run that is killed does not stop it.
	loops = `echo x >> "$FAKE/lives"; [ "$(wc -l < "$FAKE/lives")" -lt 60 ] || exit 1; echo ok > "$FAKE/answer"; sleep 0.7; setsid "$0" </dev/null >/dev/null 2>&1 & echo $! > "$FAKE/pid"; wait`
)

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, dir: t.TempDir()}
	f.repo = filepath.Join(f.dir, "repo")
	hooks := filepath.Join(f.dir, "hooks")
	for name, body := range map[string]string{
		"test":    `[ ! -e "$FAKE/tests-fail" ]`,
		"build":   `git -C "$FAKE/repo" show "$1:binary" > "$2" && chmod +x "$2"`,
		"turns":   `if [ -e "$FAKE/turns" ]; then cat "$FAKE/turns"; else echo 0; fi`,
		"outbox":  `if [ -e "$FAKE/outbox" ]; then cat "$FAKE/outbox"; else echo 0; fi`,
		"export":  `echo left > "$1/outbox"`,
		"stop":    `[ -e "$FAKE/pid" ] && kill -9 -- "-$(cat "$FAKE/pid")" 2>/dev/null; rm -f "$FAKE/pid" "$FAKE/answer"; exit 0`,
		"start":   `echo start >> "$FAKE/starts"; setsid "$FAKE/bin/karmax" </dev/null >/dev/null 2>&1 & echo $! > "$FAKE/pid"; sleep 0.1; kill -0 "$(cat "$FAKE/pid")"`,
		"pid":     `p=$(cat "$FAKE/pid") && kill -0 "$p" && echo "$p"`,
		"healthy": `case "$(cat "$FAKE/answer" 2>/dev/null)" in ok) kill -0 "$(cat "$FAKE/pid")";; hang) sleep 60;; *) exit 1;; esac`,
		"exe":     `echo "$FAKE/exe"`,
		"tell":    `printf '%s\n' "$1" >> "$FAKE/told"`,
	} {
		// Not the commands of cutters: only the ship's own steps are cut.
		write(t, filepath.Join(hooks, name), "#!/bin/bash\nPATH=/usr/bin:/bin\n"+body+"\n", 0o755)
	}
	f.git("init", "-q", "-b", "main")
	write(t, filepath.Join(f.dir, "approved"), "", 0o644)
	f.base = f.commit(map[string]string{"binary": binary("old", good), "internal/example/example.go": "package example\n"})
	write(t, filepath.Join(f.dir, "bin", "karmax"), binary("old", good), 0o755)
	f.env = append(os.Environ(), "FAKE="+f.dir, "KARMAX_SHIP_PID=", "KARMAX_SHIP_GUARD=", "KARMAX_SHIP_HOOK=", "CUT_CHAIN=", "KARMAX_SELFSHIP=1", "KARMAX_SHIP_STATE="+filepath.Join(f.dir, "state"),
		"KARMAX_SHIP_HOOKS="+hooks, "KARMAX_SHIP_REPO="+f.repo, "KARMAX_SHIP_BINARY="+filepath.Join(f.dir, "bin", "karmax"),
		"KARMAX_SHIP_WATCH=2", "KARMAX_SHIP_GRACE=5", "KARMAX_SHIP_WAIT=1", "KARMAX_SHIP_SETTLE=1", "KARMAX_SHIP_POLL=0.1", "KARMAX_SHIP_ASK=3")
	if out, code := f.ship("adopt", f.base); code != 0 {
		t.Fatalf("adopt: %d %s", code, out)
	}
	f.hook("start")
	t.Cleanup(func() {
		// The guard may still be at work, and it holds the lock while it is.
		_ = exec.Command("flock", "-w", "20", filepath.Join(f.dir, "state/ship-lock"), "true").Run()
		f.hook("stop")
	})
	return f
}

func (f *fake) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if args[0] == "init" {
		cmd = exec.Command("git", append(args, f.repo)...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fake) commit(files map[string]string) string {
	f.t.Helper()
	for p, body := range files {
		write(f.t, filepath.Join(f.repo, p), body, 0o644)
	}
	f.git("add", "-A")
	f.git("commit", "-q", "-m", "c")
	rev := f.git("rev-parse", "HEAD")
	f.approve(rev)
	return rev
}

// approve is the operator's yes in KARMAX's record.
func (f *fake) approve(rev string) {
	f.t.Helper()
	w, err := os.OpenFile(filepath.Join(f.dir, "approved"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer w.Close()
	fmt.Fprintln(w, rev, time.Now().UnixMilli())
}

// left is what a ship should have taken away with it.
func (f *fake) left() (out []string) {
	for _, dir := range []string{"bin", "state"} {
		files, _ := os.ReadDir(filepath.Join(f.dir, dir))
		for _, e := range files {
			switch e.Name() {
			case "karmax", "ships.jsonl", "ship-lock", "ship-current", "ship-frozen", "ship-export", "ship-db":
			default:
				out = append(out, dir+"/"+e.Name())
			}
		}
	}
	return out
}

func (f *fake) build(name, run string) string {
	f.t.Helper()
	return f.commit(map[string]string{"binary": binary(name, run), "internal/example/example.go": "package example // " + name + "\n"})
}

func (f *fake) hook(name string) {
	cmd := exec.Command(filepath.Join(f.dir, "hooks", name))
	cmd.Env = append(os.Environ(), "FAKE="+f.dir)
	_ = cmd.Run()
}

func (f *fake) ship(args ...string) (string, int) { return f.shipEnv(nil, args...) }

func (f *fake) shipEnv(env []string, args ...string) (string, int) {
	f.t.Helper()
	script, err := filepath.Abs("karmax-ship")
	if err != nil {
		f.t.Fatal(err)
	}
	log := filepath.Join(f.dir, "log")
	w, err := os.Create(log) // a file: a pipe would wait for the service
	if err != nil {
		f.t.Fatal(err)
	}
	defer w.Close()
	code, inTime := alone(2*time.Minute, append(f.env, env...), w, script, args...)
	if !inTime {
		f.t.Fatalf("the ship did not end: %v", args)
	}
	return f.file("log"), code
}

func (f *fake) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func (f *fake) installed() string {
	l := strings.SplitN(f.file("bin/karmax"), "\n", 3)
	if len(l) < 3 {
		return "nothing whole"
	}
	return strings.TrimPrefix(l[1], "# ")
}

type line struct {
	ID       string   `json:"id"`
	At       int64    `json:"at"`
	Kind     string   `json:"kind"`
	Files    []string `json:"files"`
	Item     string   `json:"item"`
	Restored bool     `json:"restored"`
}

func (f *fake) ledger() (out []line) {
	f.t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(f.file("state/ships.jsonl")), "\n") {
		if l == "" {
			continue
		}
		var v line
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			f.t.Fatalf("ledger line %q: %v", l, err)
		}
		out = append(out, v)
	}
	return out
}

func (f *fake) healthy() bool {
	cmd := exec.Command("timeout", "1", filepath.Join(f.dir, "hooks", "healthy"))
	cmd.Env = append(os.Environ(), "FAKE="+f.dir)
	return cmd.Run() == nil
}

// want is how things stand after a ship: which binary, running, and nothing
// left half done.
func (f *fake) want(name, out string) {
	f.t.Helper()
	if got := f.installed(); got != name {
		f.t.Errorf("installed is %q, want %q\n%s", got, name, out)
	}
	if !f.healthy() {
		f.t.Errorf("the service does not run\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "state", "ship-journal")); err == nil {
		f.t.Errorf("a journal is left\n%s", out)
	}
	if left := f.left(); left != nil {
		f.t.Errorf("left behind: %v\n%s", left, out)
	}
}

func TestOffShipsNothing(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	for _, v := range []string{"", "0", "on", "true"} {
		if out, code := f.shipEnv([]string{"KARMAX_SELFSHIP=" + v}, "ship", rev); code != 2 {
			t.Errorf("KARMAX_SELFSHIP=%q: exit %d %s", v, code, out)
		}
	}
	f.want("old", "")
	if f.ledger() != nil || f.file("told") != "" {
		t.Error("it wrote or told something")
	}
}

func TestAGoodBuildIsShippedAndRecorded(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	out, code := f.ship("ship", f.build("new", good), "--item", "w_1")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	f.want("new", out)
	l := f.ledger()
	if len(l) != 1 || l[0].Restored || l[0].Item != "w_1" || l[0].Kind != "code" || l[0].At == 0 || fmt.Sprint(l[0].Files) != "[binary internal/example/example.go]" {
		t.Errorf("ledger %+v", l)
	}
	// The next one is measured from this one.
	if out, code := f.ship("ship", f.build("newer", good)); code != 0 {
		t.Fatalf("a second ship: %d\n%s", code, out)
	}
	f.want("newer", "")
}

func TestABadBuildIsReplacedByTheOldOne(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]string{"will not start": noStart, "starts and then fails": dies, "hangs": hangs, "starts again and again": loops} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			out, code := f.ship("ship", f.build("bad", run))
			if code != 5 {
				t.Errorf("exit %d\n%s", code, out)
			}
			f.want("old", out)
			if l := f.ledger(); len(l) != 2 || l[0].Restored || !l[1].Restored {
				t.Errorf("ledger %+v", l)
			}
			if !strings.Contains(f.file("told"), "put back") {
				t.Errorf("told %q", f.file("told"))
			}
		})
	}
}

func TestWhatFailsBeforeTheSwapTouchesNothing(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*fake) string{
		"tests fail": func(f *fake) string {
			write(f.t, filepath.Join(f.dir, "tests-fail"), "", 0o644)
			return f.build("new", good)
		},
		"the probe does": func(f *fake) string { return f.build("new", "probe fails"+good) },
		"turns run on": func(f *fake) string {
			write(f.t, filepath.Join(f.dir, "turns"), "2", 0o644)
			return f.build("new", good)
		},
		"turns unknown": func(f *fake) string {
			write(f.t, filepath.Join(f.dir, "turns"), "?", 0o644)
			return f.build("new", good)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			out, code := f.ship("ship", prepare(f))
			if code != 4 {
				t.Errorf("exit %d\n%s", code, out)
			}
			f.want("old", out)
			if got := strings.Count(f.file("starts"), "start"); got != 1 || f.ledger() != nil {
				t.Errorf("started %d times, ledger %+v", got, f.ledger())
			}
		})
	}
}

func TestWhatIsLeftInTheOutboxIsExported(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	write(t, filepath.Join(f.dir, "outbox"), "7", 0o644)
	if out, code := f.ship("ship", f.build("new", good)); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if left, _ := filepath.Glob(filepath.Join(f.dir, "state", "ship-export", "*", "outbox")); len(left) != 1 {
		t.Errorf("exported %v", left)
	}
}

func TestItsOwnLimitsAreOutOfReach(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	for _, p := range []string{"internal/selfcare/check.go", "packaging/ship/protected", "internal/safety/env.go", "cmd/karmax/probe_cmd.go", "internal/work/mapping.go",
		"internal/store/work_store.go", "internal/store/migrations_work.go", "internal/store/a_new_file.go", "internal/policy/policy.go", "internal/policy/attention/engine.go",
		"internal/runtime/runtime.go", "cmd/karmax/runtime_cmd.go", "internal/tools/builtin/app_push.go"} {
		f.git("checkout", "-q", "-B", "try", f.base)
		rev := f.commit(map[string]string{"binary": binary("new", good), p: "x"})
		out, code := f.ship("ship", rev)
		if code != 3 || !strings.Contains(out, p) || !strings.Contains(f.file("told"), p) {
			t.Errorf("%s: exit %d\n%s\ntold %q", p, code, out, f.file("told"))
		}
	}
	// Moving one away changes it too.
	f.git("checkout", "-q", "-B", "with", f.base)
	with := f.commit(map[string]string{"internal/safety/scan.go": "package safety\n\n// scan\n"})
	if out, code := f.ship("adopt", with); code != 0 {
		t.Fatal(out)
	}
	if err := os.MkdirAll(filepath.Join(f.repo, "internal/other"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.git("mv", "internal/safety/scan.go", "internal/other/scan.go")
	if out, code := f.ship("ship", f.commit(map[string]string{"binary": binary("new", good)})); code != 3 {
		t.Errorf("moved away: exit %d\n%s", code, out)
	}
	f.want("old", "")
}

// A file that moved would no longer be protected, without anybody noticing.
func TestEverythingProtectedIsThere(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("protected")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		n++
		info, err := os.Stat(filepath.Join("..", "..", l))
		if err != nil || info.IsDir() != strings.HasSuffix(l, "/") {
			t.Errorf("%s: %v", l, err)
		}
	}
	if n < 5 {
		t.Errorf("%d paths", n)
	}
}

func TestThreeADay(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	for i := 0; i < 3; i++ {
		if out, code := f.ship("ship", f.build(fmt.Sprint("new", i), good)); code != 0 {
			t.Fatalf("%d: exit %d\n%s", i, code, out)
		}
	}
	rev := f.build("new3", good)
	if out, code := f.ship("ship", rev); code != 3 {
		t.Errorf("a fourth: exit %d\n%s", code, out)
	}
	// A day later there is room again.
	old := fmt.Sprintf(`"at":%d`, time.Now().Add(-25*time.Hour).UnixMilli())
	l := f.ledger()
	write(t, filepath.Join(f.dir, "state/ships.jsonl"), strings.Replace(f.file("state/ships.jsonl"), fmt.Sprintf(`"at":%d`, l[0].At), old, 1), 0o600)
	if out, code := f.ship("ship", rev); code != 0 {
		t.Errorf("the day after: exit %d\n%s", code, out)
	}
}

func TestTwoRollbacksFreezeIt(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	for i := 0; i < 2; i++ {
		if out, code := f.ship("ship", f.build(fmt.Sprint("bad", i), noStart)); code != 5 {
			t.Fatalf("%d: exit %d\n%s", i, code, out)
		}
	}
	if !strings.Contains(f.file("told"), "frozen") {
		t.Errorf("told %q", f.file("told"))
	}
	out, code := f.ship("ship", f.build("new", good))
	if code != 3 || !strings.Contains(out, "frozen") {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("old", out)
}

func TestABinaryNobodyRecordedIsNotReplaced(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	write(t, filepath.Join(f.dir, "bin/karmax"), binary("by hand", good), 0o755)
	if out, code := f.ship("ship", rev); code != 3 || !strings.Contains(f.file("told"), "record") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if f.installed() != "by hand" {
		t.Errorf("replaced it with %q", f.installed())
	}
}

func TestARevisionThatDropsWhatRunsIsRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	if out, code := f.ship("ship", f.build("new", good)); code != 0 {
		t.Fatal(out)
	}
	f.git("checkout", "-q", "-B", "side", f.base)
	if out, code := f.ship("ship", f.build("side", good)); code != 3 {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("new", "")
}

func TestOnlyOneAtATime(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	lock, err := os.OpenFile(filepath.Join(f.dir, "state/ship-lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	held := exec.Command("flock", "-n", "3")
	held.ExtraFiles = []*os.File{lock}
	if err := held.Run(); err != nil {
		t.Fatal(err)
	}
	if out, code := f.ship("ship", f.build("new", good)); code != 3 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// cutters is a directory of the commands that change anything, each of which
// can be the last thing the ship does.
func cutters(t *testing.T) string {
	t.Helper()
	tools := t.TempDir()
	for _, name := range []string{"mv", "cp", "rm", "sync", "chmod", "cat", "sleep", "timeout", "setsid"} {
		real, err := exec.LookPath(name) // before the PATH is changed
		if err != nil {
			t.Fatal(err)
		}
		if real, err = filepath.Abs(real); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(tools, name), cutter(name, real), 0o755)
	}
	return tools
}

// cutter stands in for the command real. Its directory comes first in PATH, so
// a command it named without a path could be itself, and start itself without
// end. It names none, and refuses when it is in its own chain or that is long.
func cutter(name, real string) string {
	return `#!/bin/bash
case " $CUT_CHAIN " in
*" ` + name + ` "* | *" "*" "*" "*" "*" ") echo "` + name + `: started by itself: $CUT_CHAIN" >&2; exit 99;;
esac
export CUT_CHAIN="${CUT_CHAIN:+$CUT_CHAIN }` + name + `"
cut() {
  if [ -z "$CUT_SHIP_ONLY" ]; then # the machine is off, and the guard with it
    for p in /proc/[0-9]*; do
      { /usr/bin/tr '\0' ' ' < "$p/cmdline" | /usr/bin/grep -qF "guard $KARMAX_SHIP_STATE "; } 2>/dev/null && kill -9 "${p#/proc/}"
    done
  fi
  kill -9 "$KARMAX_SHIP_PID" $PPID
}
read -r n < "$CUT_COUNT"; n=$((n + 1)); echo $n > "$CUT_COUNT"
if [ "$n" = "$CUT_BEFORE" ]; then
  # A copy that was under way leaves half a file.
  [ ` + name + ` = cp ] && /usr/bin/head -c 15 "${@: -2:1}" > "${@: -1}"
  [ ` + name + ` = cat ] && /usr/bin/head -c 15 ${1:+"$1"}
  cut; exit 1
fi
` + real + ` "$@"; code=$?
[ "$n" = "$CUT_AFTER" ] && cut
exit $code
`
}

// alone runs a command in a group of its own, and ends the group at the limit.
func alone(limit time.Duration, env []string, out *os.File, path string, args ...string) (code int, inTime bool) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Env = env
	if out != nil {
		cmd.Stdout, cmd.Stderr = out, out
	}
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		return -1, true
	}
	return cmd.ProcessState.ExitCode(), ctx.Err() == nil
}

// A setting or a hook that starts the ship again would go round for ever.
func TestAHookCannotStartTheShip(t *testing.T) {
	t.Parallel()
	for _, again := range []string{"ship HEAD", "recover", "guard x y"} {
		f := newFake(t)
		rev := f.build("new", good)
		script, err := filepath.Abs("karmax-ship")
		if err != nil {
			t.Fatal(err)
		}
		tell := f.file("hooks/tell")
		write(t, filepath.Join(f.dir, "hooks/tell"), tell+`echo x >> "$FAKE/again"; "`+script+`" `+again+` 2>> "$FAKE/said"`+"\n", 0o755)
		if again == "guard x y" { // as the guard's own hook would
			write(t, filepath.Join(f.dir, "hooks/tell"), tell+`echo x >> "$FAKE/again"; KARMAX_SHIP_GUARD=guard "`+script+`" `+again+` 2>> "$FAKE/said"`+"\n", 0o755)
		}
		write(t, filepath.Join(f.dir, "bin/hand"), binary("by hand", good), 0o755)
		if err := os.Rename(filepath.Join(f.dir, "bin/hand"), filepath.Join(f.dir, "bin/karmax")); err != nil {
			t.Fatal(err)
		}
		f.ship("ship", rev) // refused, and told
		if f.file("again") != "x\n" || !strings.Contains(f.file("said"), "started by karmax-ship itself") {
			t.Errorf("%s: told %q, said %q", again, f.file("again"), f.file("said"))
		}
	}
}

func TestACommandThatStartsItselfIsStoppedAtOnce(t *testing.T) {
	tools := t.TempDir()
	write(t, filepath.Join(tools, "cat"), cutter("cat", "cat"), 0o755) // by its bare name: itself
	count := filepath.Join(t.TempDir(), "count")
	write(t, count, "0\n", 0o644)
	code, inTime := alone(5*time.Second, append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CUT_COUNT="+count, "CUT_CHAIN="), nil, filepath.Join(tools, "cat"), count)
	steps, _ := os.ReadFile(count)
	if code != 99 || !inTime || strings.TrimSpace(string(steps)) != "1" {
		t.Errorf("exit %d, in time %v, %s steps", code, inTime, strings.TrimSpace(string(steps)))
	}
}

// None of these may name a command by its bare name: it would find the one
// beside it, and that one the next, without end.
func TestACutterStartsNoOther(t *testing.T) {
	tools := cutters(t)
	files, err := os.ReadDir(tools)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range files {
		count, some := filepath.Join(t.TempDir(), "count"), filepath.Join(t.TempDir(), "some")
		write(t, count, "0\n", 0o644)
		write(t, some, "x\n", 0o644)
		args := map[string][]string{"mv": {some, some + "2"}, "cp": {some, some + "2"}, "chmod": {"600", some}, "sleep": {"0"}, "timeout": {"1", "/bin/true"},
			"setsid": {"/bin/true"}}[e.Name()]
		if args == nil {
			args = []string{some}
		}
		code, inTime := alone(5*time.Second, append(os.Environ(), "PATH="+tools+":"+os.Getenv("PATH"), "CUT_COUNT="+count, "CUT_CHAIN="), nil,
			filepath.Join(tools, e.Name()), args...)
		steps, _ := os.ReadFile(count)
		if code != 0 || !inTime || strings.TrimSpace(string(steps)) != "1" {
			t.Errorf("%s: exit %d, in time %v, %s steps for one command", e.Name(), code, inTime, strings.TrimSpace(string(steps)))
		}
	}
}

// cutting runs the ship with its step n cut, or, for 0, with none and says how
// many it took.
func (f *fake) cutting(tools, when string, n int, args ...string) (out string, code, steps int) {
	f.t.Helper()
	count := filepath.Join(f.dir, "count")
	write(f.t, count, "0", 0o644)
	out, code = f.shipEnv([]string{"PATH=" + tools + ":" + os.Getenv("PATH"), "CUT_COUNT=" + count,
		fmt.Sprintf("%s=%d", when, n), "KARMAX_SHIP_WATCH=0"}, args...)
	fmt.Sscan(f.file("count"), &steps)
	return out, code, steps
}

// atEveryStep runs check with the ship cut before each step, and after some.
func atEveryStep(t *testing.T, steps int, check func(t *testing.T, when string, n int)) {
	t.Helper()
	if steps < 8 {
		t.Fatalf("only %d steps", steps)
	}
	for n := 1; n <= steps; n++ {
		whens := []string{"CUT_BEFORE", "CUT_AFTER"}
		if n%4 != 0 && n != steps {
			whens = whens[:1] // after this one is all but before the next
		}
		for _, when := range whens {
			t.Run(fmt.Sprintf("%s=%d", when, n), func(t *testing.T) {
				t.Parallel()
				check(t, when, n)
			})
		}
	}
}

// shipSteps is how many a ship takes that nothing cuts.
func shipSteps(t *testing.T, tools string) int {
	t.Helper()
	f := newFake(t)
	out, code, steps := f.cutting(tools, "CUT_NONE", 0, "ship", f.build("new", good))
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	return steps
}

// The power goes at every step that changes anything.
// Whatever is on the disk then must be a whole binary with a record of how it
// got there, and recover must bring back a running service.
func TestAPowerCutAtAnyStep(t *testing.T) {
	t.Parallel()
	tools := cutters(t)
	atEveryStep(t, shipSteps(t, tools), func(t *testing.T, when string, n int) {
		f := newFake(t)
		rev := f.build("new", good)
		out, code, _ := f.cutting(tools, when, n, "ship", rev)
		if code == 0 {
			return // one look fewer than the one that was counted
		}
		f.hook("stop") // the machine is off
		found := f.installed()
		if found != "old" && found != "new" {
			t.Errorf("installed is %q", found)
		}
		if found == "new" && len(f.ledger()) == 0 {
			t.Error("the new binary is there with no record")
		}
		_, jerr := os.Stat(filepath.Join(f.dir, "state/ship-journal"))
		f.hook("start") // and on again
		out, code = f.ship("recover")
		if code != 0 {
			t.Errorf("recover: exit %d\n%s", code, out)
		}
		want := "old"
		if jerr != nil {
			want = found // it had ended, or not begun
		}
		f.want(want, out)
		if out, code := f.ship("recover"); code != 0 {
			t.Errorf("recover again: exit %d\n%s", code, out)
		}
		// And the next one works.
		if n%5 == 0 && want == "old" {
			f.approve(rev)
			if out, code := f.ship("ship", rev); code != 0 {
				t.Errorf("the next ship: exit %d\n%s", code, out)
			}
		}
	})
}

// And again while the old one is being put back.
func TestAPowerCutWhileRecovering(t *testing.T) {
	t.Parallel()
	tools := cutters(t)
	cut := func(t *testing.T) *fake {
		f := newFake(t)
		rev := f.build("new", good)
		start := f.file("hooks/start")
		write(t, filepath.Join(f.dir, "hooks/start"), "#!/bin/bash\n"+powerCut, 0o755)
		if out, code := f.ship("ship", rev); code == 0 || f.installed() != "new" {
			t.Fatalf("not cut after the swap: %d %s", code, out)
		}
		write(t, filepath.Join(f.dir, "hooks/start"), start, 0o755)
		return f
	}
	out, code, steps := cut(t).cutting(tools, "CUT_NONE", 0, "recover")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	atEveryStep(t, steps, func(t *testing.T, when string, n int) {
		f := cut(t)
		if _, code, _ := f.cutting(tools, when, n, "recover"); code == 0 {
			return
		}
		f.hook("stop")
		if got := f.installed(); got != "old" && got != "new" {
			t.Errorf("installed is %q", got)
		}
		f.hook("start") // as a machine does when the power is back
		out, code := f.ship("recover")
		if code != 0 {
			t.Errorf("exit %d\n%s", code, out)
		}
		f.want("old", out)
		if l := f.ledger(); len(l) != 2 || !l[1].Restored {
			t.Errorf("ledger %+v", l)
		}
	})
}

// powerCut, in a hook, ends the ship and its guard.
const powerCut = `for p in /proc/[0-9]*; do
  { tr '\0' ' ' < "$p/cmdline" | grep -qF "guard $KARMAX_SHIP_STATE "; } 2>/dev/null && kill -9 "${p#/proc/}"
done
kill -9 "$KARMAX_SHIP_PID"
`

// Only the ship is killed, at every step it takes: nobody runs recover, and a
// whole binary runs again all the same.
func TestAKilledShipLeavesKarmaxRunning(t *testing.T) {
	t.Parallel()
	tools := cutters(t)
	atEveryStep(t, shipSteps(t, tools), func(t *testing.T, when string, n int) {
		f := newFake(t)
		f.env = append(f.env, "CUT_SHIP_ONLY=1")
		out, code, _ := f.cutting(tools, when, n, "ship", f.build("new", good))
		if code == 0 {
			return
		}
		journal := filepath.Join(f.dir, "state/ship-journal")
		left := func() bool { _, err := os.Stat(journal); return err == nil }
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && (left() || !f.healthy()); {
			time.Sleep(50 * time.Millisecond)
		}
		if !f.healthy() {
			t.Errorf("NO KARMAX RUNS\n%s", out)
		}
		if left() {
			t.Errorf("nobody ended the ship\n%s", out)
		}
		if got := f.installed(); got != "old" && got != "new" {
			t.Errorf("installed is %q", got)
		}
	})
}

// The terminal it was started from is closed.
func TestAHangupBetweenStopAndStart(t *testing.T) {
	t.Parallel()
	for _, sig := range []string{"HUP", "INT", "QUIT", "TERM", "PIPE"} {
		f := newFake(t)
		rev := f.build("new", good)
		stop := f.file("hooks/stop")
		write(t, filepath.Join(f.dir, "hooks/stop"), strings.TrimSuffix(stop, "exit 0\n")+"kill -"+sig+" \"$KARMAX_SHIP_PID\"; exit 0\n", 0o755)
		out, code := f.ship("ship", rev)
		write(t, filepath.Join(f.dir, "hooks/stop"), stop, 0o755)
		if sig == "PIPE" { // only its output is gone
			if code != 0 {
				t.Errorf("%s: exit %d", sig, code)
			}
			f.want("new", out)
			continue
		}
		if code != 5 {
			t.Errorf("%s: exit %d", sig, code)
		}
		f.want("old", sig+"\n"+out)
	}
}

// A ship is cut short, the operator installs a fix by hand, and only then does
// recover run.
func TestRecoverLeavesWhatWasInstalledByHand(t *testing.T) {
	t.Parallel()
	for _, runs := range []bool{true, false} {
		f := newFake(t)
		rev := f.build("new", good)
		start := f.file("hooks/start")
		write(t, filepath.Join(f.dir, "hooks/start"), "#!/bin/bash\n"+powerCut, 0o755)
		f.ship("ship", rev)
		write(t, filepath.Join(f.dir, "hooks/start"), start, 0o755)
		f.hook("stop")
		f.byHand()
		if runs {
			f.hook("start")
		}
		pid := f.file("pid")
		out, code := f.shipEnv([]string{"KARMAX_SELFSHIP="}, "recover")
		if code != 7 || !strings.Contains(f.file("told"), "neither") {
			t.Errorf("exit %d, told %q\n%s", code, f.file("told"), out)
		}
		f.want("hotfix by hand", out)
		if runs && f.file("pid") != pid {
			t.Error("it was restarted")
		}
		// Nothing goes over it until it is adopted.
		f.approve(rev)
		if out, code := f.ship("ship", rev); code != 3 {
			t.Errorf("exit %d\n%s", code, out)
		}
	}
}

func (f *fake) byHand() {
	f.t.Helper()
	write(f.t, filepath.Join(f.dir, "hotfix"), binary("hotfix by hand", good), 0o755)
	if err := os.Rename(filepath.Join(f.dir, "hotfix"), filepath.Join(f.dir, "bin/karmax")); err != nil {
		f.t.Fatal(err)
	}
}

func TestAnInstallByHandDuringTheWatchIsLeft(t *testing.T) {
	t.Parallel()
	for name, install := range map[string]string{
		"and started":     `"$FAKE/hooks/stop"; mv "$FAKE/hotfix" "$FAKE/bin/karmax"; "$FAKE/hooks/start"; sleep 0.1`,
		"but not started": `mv "$FAKE/hotfix" "$FAKE/bin/karmax"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			rev := f.build("new", good)
			write(t, filepath.Join(f.dir, "hotfix"), binary("hotfix by hand", good), 0o755)
			h := f.file("hooks/healthy")
			write(t, filepath.Join(f.dir, "hooks/healthy"), h+`rc=$?
if [ ! -e "$FAKE/did" ] && [ $rc = 0 ] && grep -q '# new' "$FAKE/bin/karmax"; then
  : > "$FAKE/did"; `+install+`
fi
exit $rc
`, 0o755)
			out, code := f.shipEnv([]string{"KARMAX_SHIP_ASK=5"}, "ship", rev)
			if code != 7 {
				t.Errorf("exit %d", code)
			}
			f.want("hotfix by hand", out)
		})
	}
}

// An event is on its way when the turns are counted, and becomes a turn. The
// daemon delivers none while the pause lasts.
func TestATurnThatBeginsAfterTheCountIsNotCut(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	write(t, filepath.Join(f.dir, "hooks/turns"), `#!/bin/bash
# Each look finds what began before it; a turn takes three looks to end.
n=$(cat "$FAKE/turn" 2>/dev/null || echo 0)
echo $(( n > 0 ))
if [ "$n" -gt 0 ]; then echo $((n - 1)) > "$FAKE/turn"
elif [ ! -e "$FAKE/state/ship-paused" ]; then echo 3 > "$FAKE/turn"; fi
`, 0o755)
	stop := f.file("hooks/stop")
	write(t, filepath.Join(f.dir, "hooks/stop"), "#!/bin/bash\n[ \"$(cat \"$FAKE/turn\" 2>/dev/null || echo 0)\" -gt 0 ] && echo cut >> \"$FAKE/cut\"\n"+strings.TrimPrefix(stop, "#!/bin/bash\n"), 0o755)
	out, code := f.shipEnv([]string{"KARMAX_SHIP_WAIT=5", "KARMAX_SHIP_SETTLE=3"}, "ship", rev)
	if code != 0 || f.file("cut") != "" {
		t.Errorf("exit %d, cut %q\n%s", code, f.file("cut"), out)
	}
	f.want("new", out)
}

// The unit runs another file than the one configured here.
func TestShippedMeansThatTheNewFileRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	write(t, filepath.Join(f.dir, "real/karmax"), binary("old", good), 0o755)
	start := `#!/bin/bash
setsid "$FAKE/real/karmax" </dev/null >/dev/null 2>&1 & echo $! > "$FAKE/pid"; sleep 0.1
`
	write(t, filepath.Join(f.dir, "hooks/start"), start, 0o755)
	out, code := f.ship("ship", rev)
	if code != 5 || !strings.Contains(f.file("told"), "another file") {
		t.Errorf("exit %d, told %q\n%s", code, f.file("told"), out)
	}
	f.want("old", out)
	// And when that file differs from the start, nothing is touched at all.
	write(t, filepath.Join(f.dir, "real/karmax"), binary("elsewhere", good), 0o755)
	f.hook("stop")
	f.hook("start")
	f.approve(rev)
	if out, code := f.ship("ship", rev); code != 3 || !strings.Contains(out, "another file") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestAShipNeedsTheOperatorsYesToThatRevision(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	approved := f.file("approved")
	write(t, filepath.Join(f.dir, "approved"), f.base+" 1\n", 0o644)
	if out, code := f.ship("ship", rev); code != 3 || !strings.Contains(out, "not approved") {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("old", "")
	write(t, filepath.Join(f.dir, "approved"), approved, 0o644)
	if out, code := f.ship("ship", rev); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	// Back to the old one by hand: the yes was for one ship.
	write(t, filepath.Join(f.dir, "old"), binary("old", good), 0o755)
	if err := os.Rename(filepath.Join(f.dir, "old"), filepath.Join(f.dir, "bin/karmax")); err != nil {
		t.Fatal(err)
	}
	f.hook("stop")
	f.hook("start")
	if out, code := f.ship("adopt", f.base); code != 0 {
		t.Fatal(out)
	}
	if out, code := f.ship("ship", rev); code != 3 || !strings.Contains(out, "was used") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestWhatShipsLeaveIsBounded(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	write(t, filepath.Join(f.dir, "outbox"), "1", 0o644)
	write(t, filepath.Join(f.dir, "new-schema"), "", 0o644)
	if err := os.MkdirAll(filepath.Join(f.dir, "state/ship-work.dead"), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for i := 0; i < 500; i++ {
		fmt.Fprintf(&lines, "{\"id\":\"ship-%d\",\"at\":%d,\"restored\":false,\"kind\":\"code\",\"files\":[]}\n", i, i+1)
	}
	write(t, filepath.Join(f.dir, "state/ships.jsonl"), lines.String(), 0o600)
	for i := 0; i < 6; i++ {
		out, code := f.shipEnv([]string{"KARMAX_SHIP_WATCH=0", "KARMAX_SHIP_WAIT=0"}, "ship", f.build(fmt.Sprint("new", i), good))
		if code != 0 {
			t.Fatalf("exit %d\n%s", code, out)
		}
		// The day passes.
		old := regexp.MustCompile(`"at":\d{13}`).ReplaceAllString(f.file("state/ships.jsonl"), fmt.Sprintf(`"at":%d`, 1000+i))
		write(t, filepath.Join(f.dir, "state/ships.jsonl"), old, 0o600)
		f.want(fmt.Sprint("new", i), out)
	}
	exports, _ := os.ReadDir(filepath.Join(f.dir, "state/ship-export"))
	kept, _ := os.ReadDir(filepath.Join(f.dir, "state/ship-db"))
	if len(exports) > 4 || len(kept) > 3 || len(f.ledger()) > 201 {
		t.Errorf("%d exports, %d databases, %d lines", len(exports), len(kept), len(f.ledger()))
	}
	if in := strings.TrimSpace(f.file("probed-in")); !strings.Contains(in, "/state/ship-work.") {
		t.Errorf("the probe copied the database to %q, where nobody removes it", in)
	}
}

func TestTheDatabaseIsKeptBeforeItsSchemaChanges(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	if out, code := f.ship("ship", f.build("new", good)); code != 0 {
		t.Fatal(out)
	}
	if kept, _ := filepath.Glob(filepath.Join(f.dir, "state/ship-db/*")); kept != nil {
		t.Errorf("kept %v for a ship that changes no schema", kept)
	}
	write(t, filepath.Join(f.dir, "new-schema"), "", 0o644)
	write(t, filepath.Join(f.dir, "no-room"), "", 0o644)
	if out, code := f.ship("ship", f.build("no room", good)); code != 4 {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("new", "")
	var until int64
	if fmt.Sscan(f.file("paused-until"), &until); until < time.Now().Unix()+1800 {
		t.Error("events could arrive before the copy is made")
	}
	if err := os.Remove(filepath.Join(f.dir, "no-room")); err != nil {
		t.Fatal(err)
	}
	if out, code := f.ship("ship", f.build("bad", noStart)); code != 5 || !strings.Contains(f.file("told"), "ship-db/ship-") {
		t.Errorf("exit %d, told %q\n%s", code, f.file("told"), out)
	}
}

// The disk fills up while a healthy new binary is watched, and while a bad one
// is. On a disk of its own, which needs a user namespace.
func TestAFullDiskNeverLeavesNothingRunning(t *testing.T) {
	if os.Getenv("SHIP_TEST_DISK") == "" {
		t.Parallel()
		cmd := exec.Command("unshare", "-Urm", "bash", "-c", `mount -t tmpfs -o size=24m none "$1" && TMPDIR=$1 SHIP_TEST_DISK=$1 exec "$2" -test.v -test.run="^$3\$"`,
			"bash", t.TempDir(), os.Args[0], t.Name())
		out, err := cmd.CombinedOutput()
		if err != nil && !strings.Contains(string(out), "=== RUN") {
			t.Skipf("no small disk to be had here: %v %s", err, out)
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	for name, tc := range map[string]struct {
		run, want string
		code      int
	}{"a good one": {good, "new", 0}, "a bad one": {dies, "old", 5}} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			rev := f.build("new", tc.run)
			h := f.file("hooks/healthy")
			write(t, filepath.Join(f.dir, "hooks/healthy"), "#!/bin/bash\ngrep -q '^# new' \"$FAKE/bin/karmax\" && cat /dev/zero >> \"$FAKE/fill\" 2>/dev/null\n"+strings.TrimPrefix(h, "#!/bin/bash\n"), 0o755)
			out, code := f.shipEnv([]string{"KARMAX_SHIP_ASK=5"}, "ship", rev)
			if info, err := os.Stat(filepath.Join(f.dir, "fill")); err != nil || info.Size() == 0 {
				t.Fatal("the disk was never full")
			}
			if !f.healthy() {
				t.Errorf("NO KARMAX RUNS\n%s", out)
			}
			if err := os.Truncate(filepath.Join(f.dir, "fill"), 0); err != nil {
				t.Fatal(err)
			}
			if code != tc.code {
				t.Errorf("exit %d\n%s", code, out)
			}
			f.want(tc.want, out)
		})
	}
	// Full from the start, nothing is begun.
	f := newFake(t)
	rev := f.build("new", good)
	write(t, filepath.Join(f.dir, "fill"), strings.Repeat("x", 12<<20), 0o644)
	if out, code := f.ship("ship", rev); code != 4 || !strings.Contains(out, "room") {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("old", "")
}

// Asked to stop while it watches, it does not leave an unproven binary.
func TestStoppedWhileWatchingItPutsTheOldOneBack(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	rev := f.build("new", good)
	write(t, filepath.Join(f.dir, "hooks/healthy"), "#!/bin/bash\n[ -e \"$FAKE/asked\" ] || { : > \"$FAKE/asked\"; kill -TERM \"$KARMAX_SHIP_PID\"; }\nkill -0 \"$(cat \"$FAKE/pid\")\"\n", 0o755)
	out, code := f.ship("ship", rev)
	if code != 5 {
		t.Errorf("exit %d\n%s", code, out)
	}
	f.want("old", out)
}
