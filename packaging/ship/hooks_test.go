//go:build linux

package ship

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The hooks that are supplied, tried against commands that only pretend: no
// service, build host or network is touched.

// supplied is a fake service driven through hooks/, with every outside command
// they give written down.
func supplied(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	bin, hooks := filepath.Join(f.dir, "commands"), filepath.Join(f.dir, "supplied")
	for name, body := range map[string]string{
		"systemctl": `case "$2" in
start|stop) exec "$FAKE/hooks/$2";;
show) "$FAKE/hooks/pid" || echo 0;;
esac`,
		"curl": `exec "$FAKE/hooks/healthy"`,
		"ssh":  `for last; do :; done; cd "$FAKE/builder" && exec bash -c "$last"`,
		"go": `case "$1" in
vet) ;;
test) [ ! -e "$FAKE/tests-fail" ];;
build) cp binary "$4";;
version) echo "vcs.revision=$(git rev-parse HEAD)"; echo "vcs.modified=$([ -z "$(git status --porcelain)" ] && echo false || echo true)";;
esac`,
		"tell-me": `printf '%s\n' "$1" >> "$FAKE/told"`,
	} {
		log := `printf '` + name + ` %s\n' "$*" >> "$FAKE/commands.log"`
		write(t, filepath.Join(bin, name), "#!/bin/bash\n"+log+"\n"+body+"\n", 0o755)
	}
	if err := os.MkdirAll(filepath.Join(f.dir, "builder"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-r", "hooks", hooks).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// A fake binary is a script, so /proc/PID/exe is bash.
	write(t, filepath.Join(hooks, "exe"), "#!/bin/bash\necho \"$FAKE/exe\"\n", 0o755)
	f.env = append(f.env, "PATH="+bin+":"+os.Getenv("PATH"), "KARMAX_SHIP_HOOKS="+hooks, "KARMAX_SHIP_UNIT=a-test.service", "KARMAX_SHIP_URL=http://127.0.0.1:1",
		"KARMAX_SHIP_BUILD_HOST=builder", "KARMAX_SHIP_BUILD_DIR=a dir/src", "KARMAX_SHIP_TELL="+filepath.Join(bin, "tell-me"), "KARMAX_SHIP_ASK=5")
	return f
}

func TestTheSuppliedHooksCarryAShip(t *testing.T) {
	t.Parallel()
	f := supplied(t)
	write(t, filepath.Join(f.dir, "outbox"), "2", 0o644)
	rev := f.build("new", good)
	out, code := f.shipEnv([]string{"KARMAX_SHIP_WAIT=0"}, "ship", rev)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, f.file("commands.log"))
	}
	f.want("new", out)
	if got, _ := filepath.Glob(filepath.Join(f.dir, "state/ship-export/*/outbox")); len(got) != 1 {
		t.Errorf("exported %v", got)
	}
	log := f.file("commands.log")
	for _, want := range []string{
		"systemctl --user stop a-test.service",
		"systemctl --user start a-test.service",
		"systemctl --user show --property MainPID --value a-test.service",
		"http://127.0.0.1:1/api/ping",
		"go vet ./...", "go test ./...", "go build -trimpath -o .git/ship-karmax ./cmd/karmax",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("never ran %q:\n%s", want, log)
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
		if strings.HasPrefix(l, "systemctl") && (!strings.HasPrefix(l, "systemctl --user ") || !strings.HasSuffix(l, " a-test.service")) {
			t.Errorf("touches more than its own user service: %s", l)
		}
		if strings.HasPrefix(l, "ssh") && !strings.Contains(l, " builder ") {
			t.Errorf("another host: %s", l)
		}
	}
}

func TestTheSuppliedHooksBringTheOldOneBack(t *testing.T) {
	t.Parallel()
	f := supplied(t)
	out, code := f.ship("ship", f.build("bad", dies))
	if code != 5 || !strings.Contains(f.file("told"), "put back") || !strings.Contains(f.file("state/ship-told.log"), "put back") {
		t.Errorf("exit %d, told %q\n%s", code, f.file("told"), out)
	}
	if err := os.Remove(filepath.Join(f.dir, "state/ship-told.log")); err != nil {
		t.Error(err)
	}
	f.want("old", out)
	write(t, filepath.Join(f.dir, "tests-fail"), "", 0o644)
	if out, code := f.ship("ship", f.build("new", good)); code != 4 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// The hook that tells, set as the program that it calls.
func TestAHookThatIsSetToCallItselfStops(t *testing.T) {
	t.Parallel()
	f := supplied(t)
	tell := filepath.Join(f.dir, "supplied/tell")
	w, err := os.Create(filepath.Join(f.dir, "said"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	code, inTime := alone(5*time.Second, append(f.env, "KARMAX_SHIP_TELL="+tell), w, tell, "hello")
	if code == 0 || !inTime || strings.Count(f.file("state/ship-told.log"), "hello") != 1 || !strings.Contains(f.file("said"), "look at the settings") {
		t.Errorf("exit %d, in time %v, said %q, logged %q", code, inTime, f.file("said"), f.file("state/ship-told.log"))
	}
}

// A checkout that is not exactly the revision is not built from.
func TestABuildFromAChangedCheckoutIsRefused(t *testing.T) {
	t.Parallel()
	f := supplied(t)
	rev := f.build("new", good)
	out := filepath.Join(f.dir, "built")
	run := func() error {
		cmd := exec.Command(filepath.Join(f.dir, "supplied/build"), rev, out)
		cmd.Env = f.env
		return cmd.Run()
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != binary("new", good) {
		t.Errorf("built %q", b)
	}
	write(t, filepath.Join(f.dir, "builder/a dir/src/left.go"), "package main\n", 0o644)
	if run() == nil {
		t.Error("built with a file that is not in the revision")
	}
}

// The unit, the settings and the page name only what is there.
func TestTheUnitAndThePageFitTheFiles(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	settings := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^(KARMAX_\w+)=(.*)$`).FindAllStringSubmatch(read("ship.env.example"), -1) {
		settings[m[1]] = true
		if strings.ContainsAny(m[2], "$~\"' ") {
			t.Errorf("%s: systemd and a shell read %q differently", m[1], m[2])
		}
		if m[1] == "KARMAX_SELFSHIP" && m[2] != "" {
			t.Error("the example turns it on")
		}
	}
	names, _ := filepath.Glob("hooks/*")
	for _, name := range names {
		for _, m := range regexp.MustCompile(`\$\{?(KARMAX_\w+)`).FindAllStringSubmatch(read(name), -1) {
			if !settings[m[1]] && m[1] != "KARMAX_SHIP_HOOK" { // the hooks' own mark
				t.Errorf("%s reads %s, which the example does not have", name, m[1])
			}
		}
	}
	unit, page := read("karmax-ship-recover.service"), read("INSTALL.md")
	if !strings.Contains(unit, "ExecStart=%h/.local/lib/karmax-ship/karmax-ship recover\n") || !strings.Contains(page, "cp -r packaging/ship ~/.local/lib/karmax-ship\n") {
		t.Error("the unit starts what the page does not install")
	}
	if !strings.Contains(unit, "EnvironmentFile=%h/.config/karmax/ship.env\n") || !strings.Contains(page, "~/.config/karmax/ship.env") {
		t.Error("the unit reads settings the page does not install")
	}
	for _, m := range regexp.MustCompile(`packaging/ship/([\w.-]+)`).FindAllStringSubmatch(page, -1) {
		if _, err := os.Stat(m[1]); err != nil {
			t.Error(err)
		}
	}
	// No installer puts any of this anywhere.
	for _, glob := range []string{"../*/install.sh", "../*/install.ps1", "../../scripts/*"} {
		files, _ := filepath.Glob(glob)
		for _, file := range files {
			if b, _ := os.ReadFile(file); strings.Contains(string(b), "karmax-ship") {
				t.Errorf("%s installs karmax-ship", file)
			}
		}
	}
	if verify, err := exec.LookPath("systemd-analyze"); err == nil {
		home := t.TempDir()
		write(t, filepath.Join(home, ".local/lib/karmax-ship/karmax-ship"), "#!/bin/bash\n", 0o755)
		file := filepath.Join(home, "karmax-ship-recover.service")
		write(t, file, strings.ReplaceAll(unit, "%h", home), 0o644)
		cmd := exec.Command(verify, "--user", "--man=no", "--recursive-errors=no", "verify", file)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+home)
		if out, err := cmd.CombinedOutput(); err != nil || strings.Contains(string(out), "recover.service:") {
			t.Errorf("%v\n%s", err, fmt.Sprint(string(out)))
		}
	}
}
