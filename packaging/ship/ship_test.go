//go:build linux

package ship

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	return "#!/bin/bash\n# " + name + "\nif [ \"$1\" = probe ]; then " +
		map[bool]string{true: "exit 1", false: "exit 0"}[strings.HasPrefix(run, "probe fails")] + "; fi\n" +
		strings.TrimPrefix(run, "probe fails") + "\n"
}

const (
	good    = `echo ok > "$FAKE/answer"; exec sleep 600`
	noStart = `exit 1`
	dies    = `echo ok > "$FAKE/answer"; sleep 0.7; rm -f "$FAKE/answer"; exit 1`
	hangs   = `echo hang > "$FAKE/answer"; exec sleep 600`
	// Always answers, but is a new process each time it is looked at.
	loops = `echo ok > "$FAKE/answer"; sleep 0.7; setsid "$0" </dev/null >/dev/null 2>&1 & echo $! > "$FAKE/pid"; wait`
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
		"tell":    `printf '%s\n' "$1" >> "$FAKE/told"`,
	} {
		write(t, filepath.Join(hooks, name), "#!/bin/bash\n"+body+"\n", 0o755)
	}
	f.git("init", "-q", "-b", "main")
	f.base = f.commit(map[string]string{"binary": binary("old", good), "internal/bus/bus.go": "package bus\n"})
	write(t, filepath.Join(f.dir, "bin", "karmax"), binary("old", good), 0o755)
	f.env = append(os.Environ(), "FAKE="+f.dir, "KARMAX_SELFSHIP=1", "KARMAX_SHIP_STATE="+filepath.Join(f.dir, "state"),
		"KARMAX_SHIP_HOOKS="+hooks, "KARMAX_SHIP_REPO="+f.repo, "KARMAX_SHIP_BINARY="+filepath.Join(f.dir, "bin", "karmax"),
		"KARMAX_SHIP_WATCH=2", "KARMAX_SHIP_GRACE=2", "KARMAX_SHIP_WAIT=1", "KARMAX_SHIP_POLL=0.1", "KARMAX_SHIP_ASK=0.3")
	if out, code := f.ship("adopt", f.base); code != 0 {
		t.Fatalf("adopt: %d %s", code, out)
	}
	f.hook("start")
	t.Cleanup(func() { f.hook("stop") })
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
	return f.git("rev-parse", "HEAD")
}

func (f *fake) build(name, run string) string {
	f.t.Helper()
	return f.commit(map[string]string{"binary": binary(name, run), "internal/bus/bus.go": "package bus // " + name + "\n"})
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
	cmd := exec.Command(script, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = append(f.env, env...), w, w
	err = cmd.Run()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		f.t.Fatal(err)
	}
	return f.file("log"), cmd.ProcessState.ExitCode()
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
	if len(l) != 1 || l[0].Restored || l[0].Item != "w_1" || l[0].Kind != "code" || l[0].At == 0 || fmt.Sprint(l[0].Files) != "[binary internal/bus/bus.go]" {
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
	for _, p := range []string{"internal/selfcare/check.go", "packaging/ship/protected", "internal/safety/env.go", "cmd/karmax/probe_cmd.go", "internal/work/mapping.go"} {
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
	for _, name := range []string{"mv", "cp", "rm", "sync", "chmod"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(tools, name), `#!/bin/bash
n=$(( $(cat "$CUT_COUNT") + 1 )); echo $n > "$CUT_COUNT"
if [ "$n" = "$CUT_BEFORE" ]; then
  # A copy that was under way leaves half a file.
  [ `+name+` = cp ] && head -c 15 "${@: -2:1}" > "${@: -1}"
  kill -9 "$KARMAX_SHIP_PID" $PPID; exit 1
fi
`+real+` "$@"; code=$?
[ "$n" = "$CUT_AFTER" ] && kill -9 "$KARMAX_SHIP_PID" $PPID
exit $code
`, 0o755)
	}
	return tools
}

// The power goes at every step that changes anything, before it and after it.
// Whatever is on the disk then must be a whole binary with a record of how it
// got there, and recover must bring back a running service.
func TestAPowerCutAtAnyStep(t *testing.T) {
	t.Parallel()
	tools := cutters(t)
	for _, when := range []string{"CUT_BEFORE", "CUT_AFTER"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ {
				if n > 60 {
					t.Fatal("the ship never ends")
				}
				f := newFake(t)
				rev := f.build("new", good)
				count := filepath.Join(f.dir, "count")
				write(t, count, "0", 0o644)
				out, code := f.shipEnv([]string{"PATH=" + tools + ":" + os.Getenv("PATH"), "CUT_COUNT=" + count,
					fmt.Sprintf("%s=%d", when, n), "KARMAX_SHIP_WATCH=0"}, "ship", rev)
				if code == 0 {
					if n < 8 {
						t.Fatalf("only %d steps were cut\n%s", n, out)
					}
					t.Logf("%s: %d steps", when, n-1)
					f.hook("stop")
					break
				}
				at := fmt.Sprintf("%s=%d", when, n)
				f.hook("stop") // the machine is off
				found := f.installed()
				if found != "old" && found != "new" {
					t.Errorf("%s: installed is %q", at, found)
				}
				if found == "new" && len(f.ledger()) == 0 {
					t.Errorf("%s: the new binary is there with no record", at)
				}
				_, jerr := os.Stat(filepath.Join(f.dir, "state/ship-journal"))
				f.hook("start") // and on again
				out, code = f.ship("recover")
				if code != 0 {
					t.Errorf("%s: recover: exit %d\n%s", at, code, out)
				}
				want := "old"
				if jerr != nil {
					want = found // it had ended, or not begun
				}
				f.want(want, at+"\n"+out)
				if out, code := f.ship("recover"); code != 0 {
					t.Errorf("%s: recover again: exit %d\n%s", at, code, out)
				}
				// And the next one works.
				if n%5 == 0 && want == "old" {
					if out, code := f.ship("ship", rev); code != 0 {
						t.Errorf("%s: the next ship: exit %d\n%s", at, code, out)
					}
				}
				f.hook("stop")
			}
		})
	}
}

// And again while the old one is being put back.
func TestAPowerCutWhileRecovering(t *testing.T) {
	t.Parallel()
	tools := cutters(t)
	for n := 1; ; n++ {
		if n > 60 {
			t.Fatal("recovering never ends")
		}
		f := newFake(t)
		rev := f.build("new", good)
		start := f.file("hooks/start")
		write(t, filepath.Join(f.dir, "hooks/start"), "#!/bin/bash\nkill -9 \"$KARMAX_SHIP_PID\"\n", 0o755)
		if out, code := f.ship("ship", rev); code == 0 || f.installed() != "new" {
			t.Fatalf("not cut after the swap: %d %s", code, out)
		}
		write(t, filepath.Join(f.dir, "hooks/start"), start, 0o755)
		count := filepath.Join(f.dir, "count")
		write(t, count, "0", 0o644)
		when := []string{"CUT_BEFORE", "CUT_AFTER"}[n%2]
		out, code := f.shipEnv([]string{"PATH=" + tools + ":" + os.Getenv("PATH"), "CUT_COUNT=" + count, fmt.Sprintf("%s=%d", when, (n+1)/2)}, "recover")
		if code == 0 {
			if n < 16 {
				t.Fatalf("only %d cuts\n%s", n, out)
			}
			t.Logf("%d cuts", n-1)
			return
		}
		f.hook("stop")
		if got := f.installed(); got != "old" && got != "new" {
			t.Errorf("cut %d: installed is %q", n, got)
		}
		f.hook("start") // as a machine does when the power is back
		if out, code = f.ship("recover"); code != 0 {
			t.Errorf("cut %d: exit %d\n%s", n, code, out)
		}
		f.want("old", out)
		if l := f.ledger(); len(l) != 2 || !l[1].Restored {
			t.Errorf("cut %d: ledger %+v", n, l)
		}
	}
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
