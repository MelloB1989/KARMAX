package hostlink

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

var spec = Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Port: 2222, Identity: "/home/op/.ssh/fleet_runner",
	Dir: "/state/links/runner-1", DockerSocket: "/var/run/docker.sock",
	Forwards: []config.Forward{{Bind: "172.17.0.1:7879", To: "127.0.0.1:7879"}, {Bind: "172.17.0.1:4318", To: "127.0.0.1:4318"}}}

func TestArgv(t *testing.T) {
	opts := "-F none -o ForwardAgent=no -o ForwardX11=no -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -o ControlPath="
	common := opts + "/state/links/runner-1/ctl -p 2222 -i /home/op/.ssh/fleet_runner -o IdentitiesOnly=yes"
	for _, tc := range []struct {
		name string
		got  []string
		want string
	}{
		{"master", spec.MasterArgv(), "ssh -N -o ControlMaster=yes -o ControlPersist=no " +
			"-o ExitOnForwardFailure=yes -o StreamLocalBindUnlink=yes -o LogLevel=DEBUG1 " + common +
			" -L /state/links/runner-1/docker.sock:/var/run/docker.sock -R 172.17.0.1:7879:127.0.0.1:7879 -R 172.17.0.1:4318:127.0.0.1:4318 fleet@runner-1.example.com"},
		{"check", spec.CheckArgv(), "ssh -O check " + common + " fleet@runner-1.example.com"},
		{"exit", spec.ExitArgv(), "ssh -O exit " + common + " fleet@runner-1.example.com"},
		{"run", spec.RunArgv("git init --bare /c/.mirror/r.git"), "ssh -o ControlMaster=no " + common + " -T fleet@runner-1.example.com -- git init --bare /c/.mirror/r.git"},
		{"plain", Spec{Target: "runner-1", Dir: "/d"}.CheckArgv(), "ssh -O check " + opts + "/d/ctl runner-1"},
	} {
		if g := strings.Join(tc.got, " "); g != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, g, tc.want)
		}
	}
	if g := spec.RunArgv("a b"); g[len(g)-1] != "a b" {
		t.Errorf("run keeps the script one argument: %q", g)
	}
	if g := spec.URL("/c/.mirror/r.git"); g != "fleet@runner-1.example.com:/c/.mirror/r.git" {
		t.Errorf("url = %s", g)
	}
}

const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

// A pinned key is the only one fleetd's known_hosts holds, and checked
// strictly; unpinned, the first key seen is kept there only with
// trust_first_use, and without it the link is refused.
func TestKnownHosts(t *testing.T) {
	dir := t.TempDir()
	kh := filepath.Join(dir, "links", "runner-1.known_hosts")
	for _, tc := range []struct {
		key, check string
		tofu       bool
		refused    bool
	}{{"", "yes", false, true}, {"", "accept-new", true, false}, {"runner-1.example.com " + hostKey + " root@runner-1", "yes", false, false}} {
		s := Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: dir, KnownHosts: kh, HostKey: tc.key, TrustFirstUse: tc.tofu}
		g := strings.Join(s.CheckArgv(), " ")
		for _, o := range []string{"-o UserKnownHostsFile=" + kh, "-o GlobalKnownHostsFile=/dev/null",
			"-o HostKeyAlias=fleet-runner-1", "-o StrictHostKeyChecking=" + tc.check} {
			if !strings.Contains(g, o) {
				t.Errorf("key %q: argv %s lacks %s", tc.key, g, o)
			}
		}
		if err := s.WriteKnownHosts(); tc.refused != errors.Is(err, ErrNoHostKey) || !tc.refused && err != nil {
			t.Fatalf("key %q, trust_first_use %v: %v", tc.key, tc.tofu, err)
		}
	}
	b, err := os.ReadFile(kh)
	if err != nil || string(b) != "fleet-runner-1 "+hostKey+"\n" {
		t.Errorf("known_hosts = %q, %v", b, err)
	}
	if fi, _ := os.Stat(kh); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("known_hosts mode = %v", fi)
	}
	bad := Spec{Host: "runner-1", KnownHosts: kh, HostKey: "ssh-ed25519 ***"}
	if err := bad.WriteKnownHosts(); err == nil {
		t.Error("a bad host key was written")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"ssh": "ssh", "ControlPath=/a/b": "ControlPath=/a/b", "a b": "'a b'", "it's": `'it'\''s'`, "": "''", "$x": "'$x'",
	} {
		if g := Quote(in); g != want {
			t.Errorf("Quote(%q) = %s, want %s", in, g, want)
		}
	}
	if g := (Spec{Target: "h", Dir: "/my dir"}).GitSSH(); g != "ssh -o ControlMaster=no -F none -o ForwardAgent=no -o ForwardX11=no -o BatchMode=yes -o ConnectTimeout=10 "+
		"-o ServerAliveInterval=15 -o ServerAliveCountMax=3 -o 'ControlPath=/my dir/ctl'" {
		t.Errorf("GitSSH = %s", g)
	}
}

func TestSpecFor(t *testing.T) {
	c, err := config.Parse([]byte(`
home: /home/op
relay_listen: :7879
hosts:
  orch: {exec: [docker]}
  runner-1: {link: ssh, ssh: {target: fleet@runner-1.example.com, trust_first_use: true}}
orchestrator: {host: orch, token_env: CLAUDE_TOKEN_KARMAX}
agents:
  agent-01: {host: runner-1, token_env: CLAUDE_TOKEN_AGENT_01}
`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := SpecFor(c, "orch"); ok {
		t.Error("a lan host has a link")
	}
	s, ok := SpecFor(c, "runner-1")
	if !ok || s.Dir != "/home/op/.karmax/fleet/links/runner-1" || len(s.Forwards) != 1 || s.Forwards[0].Bind != "172.17.0.1:7879" {
		t.Errorf("spec = %+v", s)
	}
	set := NewSet(c, nil)
	if _, ok := set.Status("runner-1"); !ok {
		t.Error("no link for runner-1")
	}
	var none *Set
	none.Start(context.Background())
	if _, ok := none.Status("runner-1"); ok {
		t.Error("nil set has a status")
	}
}

// The master comes up, drops, and is restarted after the backoff.
func TestLinkRestarts(t *testing.T) {
	var mu sync.Mutex
	var seen []Status
	got := make(chan struct{}, 16)
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir()}, func(s Status) {
		mu.Lock()
		seen = append(seen, s)
		mu.Unlock()
		got <- struct{}{}
	})
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "sleep 0.3; echo gone >&2; exit 3")
	}
	l.Check = func(context.Context) error { return nil }
	l.MinBackoff, l.MaxBackoff, l.StableAfter = 10*time.Millisecond, 20*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	for range 3 {
		select {
		case <-got:
		case <-time.After(5 * time.Second):
			t.Fatal("no link change")
		}
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	ups := []bool{seen[0].Up, seen[1].Up, seen[2].Up}
	if !slices.Equal(ups, []bool{true, false, true}) {
		t.Fatalf("changes = %+v", seen)
	}
	if !strings.Contains(seen[1].Err, "gone") || seen[2].Restarts != 1 {
		t.Errorf("down %+v, up again %+v", seen[1], seen[2])
	}
}

// A master whose Verify fails is stopped and the link stays down with why.
func TestLinkVerifyRefuses(t *testing.T) {
	var ups atomic.Int32
	downs := make(chan Status, 4)
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir()}, func(s Status) {
		if s.Up {
			ups.Add(1)
		} else {
			downs <- s
		}
	})
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd { return exec.CommandContext(ctx, "sleep", "10") }
	l.Check = func(context.Context) error { return nil }
	l.Verify = func(context.Context) error { return errors.New("code_user and agent_user are one uid") }
	l.MinBackoff = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	select {
	case s := <-downs:
		if !strings.Contains(s.Err, "refused: code_user and agent_user are one uid") || ups.Load() != 0 {
			t.Errorf("down %+v after %d ups", s, ups.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not reported down")
	}
}

// A master that never answers is killed and reported down.
func TestLinkNoAnswer(t *testing.T) {
	downs := make(chan Status, 4)
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir()}, func(s Status) {
		if !s.Up {
			downs <- s
		}
	})
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd { return exec.CommandContext(ctx, "sleep", "10") }
	l.Check = func(context.Context) error { return errors.New("no") }
	l.UpTimeout, l.MinBackoff = 300*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	select {
	case s := <-downs:
		if !strings.Contains(s.Err, "no answer") {
			t.Errorf("err = %q", s.Err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not reported down")
	}
}

// fakeSSH is an ssh for the link: -O exit and -O check answer from the
// control socket (a plain file), and a master makes it, confirms the
// forwards named in $FWD and runs until killed, its parent is gone or 30 s passed.
const fakeSSH = `#!/bin/sh
echo "$*" >> "$SSHLOG"
case " $* " in
  *" -O exit "*) echo exit >> "$SSHLOG"; rm -f "$CTL"; exit 0 ;;
  *" -O check "*) [ -e "$CTL" ]; exit $? ;;
esac
: > "$CTL"
for b in $FWD; do echo "debug1: remote forward success for: listen $b, connect 127.0.0.1:1" >&2; done
echo "debug1: some chatter" >&2
end=$(($(date +%s) + 30))
while kill -0 "$PPID" 2>/dev/null && [ "$(date +%s)" -lt "$end" ]; do sleep 0.05; done
`

func withFakeSSH(t *testing.T, sp Spec, fwd string) (log string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { noFixtures(t, bin) })
	log = filepath.Join(bin, "log")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SSHLOG", log)
	t.Setenv("CTL", sp.ControlPath())
	t.Setenv("FWD", fwd)
	return log
}

// fixtures are the live processes run from dir.
func fixtures(dir string) (pids []string) {
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), dir+"/ssh") {
			pids = append(pids, filepath.Base(filepath.Dir(f)))
		}
	}
	return pids
}

// noFixtures fails the test if a process run from dir outlives it.
func noFixtures(t *testing.T, dir string) {
	t.Helper()
	left := fixtures(dir)
	for end := time.Now().Add(5 * time.Second); len(left) > 0 && time.Now().Before(end); left = fixtures(dir) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(left) > 0 {
		t.Errorf("fixture processes still alive: %v", left)
	}
}

// startLeftover starts a fake master in a process group of its own, stopped with the test.
func startLeftover(t *testing.T) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	cmd := target.Harden(exec.Command("ssh", "-N", "leftover"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = target.KillGroup(cmd)
			<-done
		}
	})
	return cmd, done
}

// runLink runs l until the test ends, and waits for its master to stop.
func runLink(t *testing.T, l *Link) {
	t.Helper()
	l.StopTimeout = 200 * time.Millisecond // the fake master ignores -O exit
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

// TestFixtureHelper is the child of TestFixturesEndWithTest: it stops half-way with two fake masters running.
func TestFixtureHelper(t *testing.T) {
	ready := os.Getenv("HOSTLINK_FIXTURE_READY")
	if ready == "" {
		t.Skip("run by TestFixturesEndWithTest")
	}
	sp := Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: t.TempDir(), Forwards: fwds}
	bin := filepath.Dir(withFakeSSH(t, sp, "172.17.0.1:7879 172.17.0.1:4318"))
	ups := make(chan Status, 4)
	l := New(sp, func(s Status) { ups <- s })
	runLink(t, l)
	select {
	case s := <-ups:
		if !s.Up {
			t.Fatalf("down: %s", s.Err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never up")
	}
	startLeftover(t)
	for end := time.Now().Add(5 * time.Second); len(fixtures(bin)) < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("fixtures = %v, want 2", fixtures(bin))
		}
	}
	if err := os.WriteFile(ready+".new", []byte(bin), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ready+".new", ready); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("HOSTLINK_FIXTURE_END") == "kill" {
		time.Sleep(20 * time.Second)
	}
	t.Fatal("failed mid-way")
}

// No fake ssh outlives its test, whether the test fails half-way or its process is killed.
func TestFixturesEndWithTest(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("needs /proc")
	}
	for _, end := range []string{"fail", "kill"} {
		t.Run(end, func(t *testing.T) {
			ready := filepath.Join(t.TempDir(), "ready")
			var out bytes.Buffer
			cmd := target.Harden(exec.Command(os.Args[0], "-test.run=^TestFixtureHelper$"))
			cmd.Env = append(os.Environ(), "HOSTLINK_FIXTURE_READY="+ready, "HOSTLINK_FIXTURE_END="+end)
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			if end == "kill" {
				for stop := time.Now().Add(15 * time.Second); time.Now().Before(stop); time.Sleep(10 * time.Millisecond) {
					if _, err := os.Stat(ready); err == nil {
						break
					}
				}
				_ = cmd.Process.Kill()
			}
			err := <-done
			bin, rerr := os.ReadFile(ready)
			if rerr != nil {
				t.Fatalf("the helper never got its fixtures up: %s", out.String())
			}
			if err == nil || end == "fail" && !strings.Contains(out.String(), "failed mid-way") {
				t.Errorf("helper: %v: %s", err, out.String())
			}
			if strings.Contains(out.String(), "still alive") {
				t.Errorf("helper: %s", out.String())
			}
			noFixtures(t, string(bin))
		})
	}
}

var fwds = []config.Forward{{Bind: "172.17.0.1:7879", To: "127.0.0.1:7879"}, {Bind: "172.17.0.1:4318", To: "127.0.0.1:4318"}}

// A master left by a fleetd that died is asked to exit and its process
// stopped before a new one starts; the link is up only once ssh confirmed
// every forward.
func TestLeftoverMaster(t *testing.T) {
	sp := Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: t.TempDir(), Forwards: fwds}
	log := withFakeSSH(t, sp, "172.17.0.1:7879 172.17.0.1:4318")
	old, oldDone := startLeftover(t)
	if err := os.WriteFile(sp.PidFile(), []byte(strconv.Itoa(old.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, err := os.Stat(sp.ControlPath()); err != nil; _, err = os.Stat(sp.ControlPath()) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Chmod(sp.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ups := make(chan Status, 4)
	l := New(sp, func(s Status) { ups <- s })
	runLink(t, l)
	select {
	case s := <-ups:
		if !s.Up {
			t.Fatalf("down: %s", s.Err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never up")
	}
	select {
	case <-oldDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the leftover master still runs")
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "-O exit") {
		t.Errorf("no -O exit before the new master: %s", b)
	}
	if fi, err := os.Stat(sp.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("link dir mode = %v, %v; want 0700", fi.Mode().Perm(), err)
	}
	if b, err := os.ReadFile(sp.PidFile()); err != nil || strings.TrimSpace(string(b)) == strconv.Itoa(old.Process.Pid) {
		t.Errorf("pid file = %q, %v", b, err)
	}
}

// A master that answers but never confirms a forward is not up.
func TestForwardsUnconfirmed(t *testing.T) {
	sp := Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Dir: t.TempDir(), Forwards: fwds}
	withFakeSSH(t, sp, "172.17.0.1:7879")
	got := make(chan Status, 4)
	l := New(sp, func(s Status) { got <- s })
	l.UpTimeout, l.MinBackoff = 500*time.Millisecond, time.Hour
	runLink(t, l)
	select {
	case s := <-got:
		if s.Up || !strings.Contains(s.Err, "forwards not confirmed") || !strings.Contains(s.Err, "172.17.0.1:4318") {
			t.Fatalf("status = %+v", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no status")
	}
}

// Restarts wait twice as long each time, up to MaxBackoff.
func TestBackoff(t *testing.T) {
	var mu sync.Mutex
	var starts []time.Time
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir()}, nil)
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		return exec.CommandContext(ctx, "false")
	}
	l.Check = func(context.Context) error { return errors.New("no") }
	l.MinBackoff, l.MaxBackoff, l.StableAfter = 40*time.Millisecond, 160*time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(starts)
		mu.Unlock()
		if n >= 6 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(starts) < 6 {
		t.Fatalf("%d starts", len(starts))
	}
	want := []time.Duration{40, 80, 160, 160, 160}
	for i, w := range want {
		gap := starts[i+1].Sub(starts[i])
		if w *= time.Millisecond; gap < w || gap > w+time.Second { // the upper bound is loose: starting a process is slow under -race on a busy host
			t.Errorf("wait %d = %s, want about %s", i+1, gap, w)
		}
	}
	if st := l.Status(); st.Up || st.Err == "" {
		t.Errorf("status = %+v", st)
	}
}

func TestFingerprint(t *testing.T) {
	if got := Fingerprint("runner-1 " + hostKey); got != "SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU" {
		t.Errorf("Fingerprint = %s", got)
	}
}

// A failed run always says why: stderr, else stdout, else that there was nothing.
func TestRunWhy(t *testing.T) {
	for _, tc := range []struct{ stderr, stdout, want string }{
		{"fleet: mirror refused: /m\n", "x", "fleet: mirror refused: /m"},
		{"", "half done\n", "no stderr; stdout: half done"},
		{" \n", "", "no output from the host"},
		{strings.Repeat("e", 400), "", strings.Repeat("e", 300)},
	} {
		if got := runWhy(tc.stderr, tc.stdout); got != tc.want {
			t.Errorf("runWhy(%q, %q) = %q, want %q", tc.stderr, tc.stdout, got, tc.want)
		}
	}
}

// When fleetd stops, every master is asked to exit (-O exit) and closes by
// itself, so the host ends its session and frees the forwards at once.
func TestSetStopExitsMasters(t *testing.T) {
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone")
	var exits atomic.Int32
	ups := make(chan struct{}, 4)
	l := New(Spec{Host: "runner-1", Target: "x", Dir: filepath.Join(dir, "link")}, func(s Status) {
		if s.Up {
			ups <- struct{}{}
		}
	})
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", `while [ ! -e "$0" ]; do kill -0 "$PPID" 2>/dev/null && [ $((n+=1)) -lt 1500 ] || exit 1; sleep 0.02; done; echo clean > "$0.clean"`, gone)
	}
	l.Check = func(context.Context) error { return nil }
	l.Exit = func(context.Context) error {
		exits.Add(1)
		return os.WriteFile(gone, nil, 0o600)
	}
	s := &Set{links: map[string]*Link{"runner-1": l}}
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	select {
	case <-ups:
	case <-time.After(5 * time.Second):
		t.Fatal("never up")
	}
	exits.Store(0) // the leftover check before the master started
	cancel()
	began := time.Now()
	if !s.Wait(5 * time.Second) {
		t.Fatal("the link did not stop")
	}
	if exits.Load() != 1 {
		t.Errorf("%d -O exit on stop, want 1", exits.Load())
	}
	if b, err := os.ReadFile(gone + ".clean"); err != nil || string(b) != "clean\n" {
		t.Errorf("the master did not close by itself (%v): it was killed", err)
	}
	if d := time.Since(began); d >= l.StopTimeout {
		t.Errorf("stop took %s", d)
	}
}

// A master that does not answer -O exit is killed within StopTimeout.
func TestSetStopKillsLingering(t *testing.T) {
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir()}, nil)
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd { return exec.CommandContext(ctx, "sleep", "30") }
	l.Check = func(context.Context) error { return nil }
	l.Exit = func(context.Context) error { return errors.New("no control socket") }
	l.StopTimeout = 200 * time.Millisecond
	s := &Set{links: map[string]*Link{"runner-1": l}}
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	for !l.Up() {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if !s.Wait(5 * time.Second) {
		t.Fatal("a lingering master held the stop")
	}
}

const ssOut = `self 4100
LISTEN 0      128        172.17.0.1:7879      0.0.0.0:*    users:(("sshd",pid=3001,fd=10))
LISTEN 0      128        172.17.0.1:4318      0.0.0.0:*    users:(("sshd",pid=3001,fd=11))
LISTEN 0      128             [::1]:4318         [::]:*    users:(("sshd-session",pid=3002,fd=9),("sshd-session",pid=3003,fd=9))
LISTEN 0      4096        127.0.0.1:8080      0.0.0.0:*    users:(("sshd",pid=3004,fd=7))
LISTEN 0      4096          0.0.0.0:7879      0.0.0.0:*    users:(("node",pid=3005,fd=20))
LISTEN 0      128           0.0.0.0:7879      0.0.0.0:*    users:(("sshd",pid=4100,fd=3))
LISTEN 0      128           0.0.0.0:22        0.0.0.0:*
`

// Only the sshd sessions on the forwards' ports are stale: not another
// port's, not another program's, and never the listing's own session.
func TestStaleSessions(t *testing.T) {
	ports := map[string]bool{"7879": true, "4318": true}
	for _, tc := range []struct {
		name, out string
		want      []Stale
	}{
		{"stale", ssOut, []Stale{{3001, "sshd", []string{"7879", "4318"}}, {3002, "sshd-session", []string{"4318"}}, {3003, "sshd-session", []string{"4318"}}}},
		{"none", "self 4100\nLISTEN 0 128 0.0.0.0:22 0.0.0.0:*\n", nil},
		{"no self line", strings.SplitN(ssOut, "\n", 2)[1], nil},
		{"empty", "", nil},
	} {
		got := StaleSessions(tc.out, ports)
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i].Pid != tc.want[i].Pid || got[i].Command != tc.want[i].Command || !slices.Equal(got[i].Ports, tc.want[i].Ports) {
				t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
			}
		}
	}
}

// A master the host refuses a forward ("remote port forwarding failed")
// lists the host's listeners without the master and ends only the stale
// sessions, logging what it ended.
func TestFreeForwards(t *testing.T) {
	l := New(Spec{Host: "runner-1", Target: "x", Dir: t.TempDir(), Forwards: fwds}, nil)
	l.Command = func(ctx context.Context, argv []string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'Error: remote port forwarding failed for listen port 7879' >&2; exit 255")
	}
	l.Check = func(context.Context) error { return errors.New("no") }
	l.Exit = func(context.Context) error { return nil }
	l.MinBackoff = time.Hour
	var mu sync.Mutex
	var scripts, logs []string
	ended := make(chan struct{})
	l.Direct = func(_ context.Context, script string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		scripts = append(scripts, script)
		if script == listScript {
			return []byte(ssOut), nil
		}
		return []byte("3001\n3002\n3003\n"), nil
	}
	var once sync.Once
	l.Log = func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		mu.Lock()
		logs = append(logs, msg)
		mu.Unlock()
		if strings.Contains(msg, "ended stale") { // logged after the end script returns
			once.Do(func() { close(ended) })
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("no stale session ended")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(scripts) != 2 || !strings.Contains(scripts[1], "for p in 3001 3002 3003;") {
		t.Fatalf("scripts = %q", scripts)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "sshd pid 3001 on 7879, 4318") || strings.Contains(logs[0], "4100") {
		t.Errorf("logs = %q", logs)
	}
	if st := l.Status(); st.Up || !strings.Contains(st.Err, forwardFailed) {
		t.Errorf("status = %+v", st)
	}
}

// A direct connection never uses the master's control socket.
func TestDirectArgv(t *testing.T) {
	g := strings.Join(spec.DirectArgv("ss -Htlpn"), " ")
	if !strings.HasPrefix(g, "ssh -o ControlMaster=no -o ControlPath=none -F none ") || !strings.HasSuffix(g, " -T fleet@runner-1.example.com -- ss -Htlpn") {
		t.Errorf("direct = %s", g)
	}
	if strings.Contains(g, "-R ") {
		t.Errorf("direct carries forwards: %s", g)
	}
}
