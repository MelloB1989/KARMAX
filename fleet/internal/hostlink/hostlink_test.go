package hostlink

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

var spec = Spec{Host: "runner-1", Target: "fleet@runner-1.example.com", Port: 2222, Identity: "/home/op/.ssh/fleet_runner",
	Dir: "/state/links/runner-1", DockerSocket: "/var/run/docker.sock",
	Forwards: []config.Forward{{Bind: "172.17.0.1:7879", To: "127.0.0.1:7879"}, {Bind: "172.17.0.1:4318", To: "127.0.0.1:4318"}}}

func TestArgv(t *testing.T) {
	common := "-o BatchMode=yes -o ControlPath=/state/links/runner-1/ctl -p 2222 -i /home/op/.ssh/fleet_runner -o IdentitiesOnly=yes"
	for _, tc := range []struct {
		name string
		got  []string
		want string
	}{
		{"master", spec.MasterArgv(), "ssh -N -o ControlMaster=yes -o ControlPersist=no -o ServerAliveInterval=15 -o ServerAliveCountMax=3 " +
			"-o ExitOnForwardFailure=yes -o StreamLocalBindUnlink=yes -o StrictHostKeyChecking=accept-new " + common +
			" -L /state/links/runner-1/docker.sock:/var/run/docker.sock -R 172.17.0.1:7879:127.0.0.1:7879 -R 172.17.0.1:4318:127.0.0.1:4318 fleet@runner-1.example.com"},
		{"check", spec.CheckArgv(), "ssh -O check " + common + " fleet@runner-1.example.com"},
		{"exit", spec.ExitArgv(), "ssh -O exit " + common + " fleet@runner-1.example.com"},
		{"run", spec.RunArgv("git init --bare /c/.mirror/r.git"), "ssh -o ControlMaster=no " + common + " -T fleet@runner-1.example.com -- git init --bare /c/.mirror/r.git"},
		{"plain", Spec{Target: "runner-1", Dir: "/d"}.CheckArgv(), "ssh -O check -o BatchMode=yes -o ControlPath=/d/ctl runner-1"},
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

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"ssh": "ssh", "ControlPath=/a/b": "ControlPath=/a/b", "a b": "'a b'", "it's": `'it'\''s'`, "": "''", "$x": "'$x'",
	} {
		if g := Quote(in); g != want {
			t.Errorf("Quote(%q) = %s, want %s", in, g, want)
		}
	}
	if g := (Spec{Target: "h", Dir: "/my dir"}).GitSSH(); g != "ssh -o ControlMaster=no -o BatchMode=yes -o 'ControlPath=/my dir/ctl'" {
		t.Errorf("GitSSH = %s", g)
	}
}

func TestSpecFor(t *testing.T) {
	c, err := config.Parse([]byte(`
home: /home/op
relay_listen: :7879
hosts:
  orch: {exec: [docker]}
  runner-1: {link: ssh, ssh: {target: fleet@runner-1.example.com}}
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
