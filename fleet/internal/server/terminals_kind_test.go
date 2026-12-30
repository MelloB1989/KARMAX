package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// labelDesk is a desk whose Tell finds a session the way desk.Manager.Tell
// does (by name, else by a label that no chat owns), and records which
// session the words reached. With gated, it asks the gate in the same step
// (desk.Manager.TellIf).
type labelDesk struct {
	*fakeDesk
	sessions []fleetapi.DeskSession
}

func (d labelDesk) list() fleetapi.DeskList {
	return fleetapi.DeskList{Host: "box-a", Version: "v1", Workspaces: []fleetapi.DeskWorkspace{{ID: "main", Name: "Main", Layout: "tabs"}}, Sessions: d.sessions}
}
func (d labelDesk) Changes(context.Context, string, time.Duration) (fleetapi.DeskList, error) {
	return d.list(), nil
}
func (d labelDesk) List(context.Context, int) (fleetapi.DeskList, error) { return d.list(), nil }
func (d labelDesk) find(name string) []fleetapi.DeskSession {
	var found []fleetapi.DeskSession
	for _, s := range d.sessions {
		if s.Name == name {
			return []fleetapi.DeskSession{s}
		}
		if s.Label != "" && s.Owner == "" && strings.EqualFold(s.Label, name) {
			found = append(found, s)
		}
	}
	return found
}
func (d labelDesk) Tell(_ context.Context, name, from, text string) error {
	found := d.find(name)
	if len(found) != 1 {
		return fmt.Errorf("no session named %s: %w", name, desk.ErrNoSession)
	}
	d.record("tell %s: %s", found[0].Name, text)
	return nil
}

type gatedLabelDesk struct{ labelDesk }

func (d gatedLabelDesk) TellIf(ctx context.Context, name, from, text string, may func(fleetapi.DeskSession) error) error {
	found := d.find(name)
	if len(found) == 1 {
		if err := may(found[0]); err != nil {
			return err
		}
	}
	return d.Tell(ctx, name, from, text)
}

// labelSessions: Claude Code (api) and a terminal running Claude Code first, labelled "helper" in the app.
func labelSessions() []fleetapi.DeskSession {
	return []fleetapi.DeskSession{
		{Name: "api", Command: "claude", Workspace: "main", Running: true, Status: fleetapi.StatusIdle, Run: "claude"},
		{Name: "helper-sh", Command: "claude --model opus; bash", Label: "helper", Workspace: "main", Running: true, Claude: "c-1", Run: "claude"},
		{Name: "left", Command: "claude", Label: "Left", Workspace: "main", Running: true, Run: fleetapi.RunShell},
	}
}

func toldTo(d *fakeDesk, prefix string) bool {
	for _, c := range d.asked() {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// A tell by a label asks the gate of the session the label finds: a terminal's label is no way round it, also
// a Claude Code session whose shell holds it now; a desk that cannot ask in one step is asked of every session
// the words may find. Claude Code by its label still takes the message.
func TestTellByLabelIsGated(t *testing.T) {
	for _, gated := range []bool{true, false} {
		t.Run(map[bool]string{true: "in one step", false: "by the list"}[gated], func(t *testing.T) {
			setup := func(set *bool) (*fakeDesk, http.Handler, http.Handler) {
				d := &fakeDesk{}
				var dk DeskOps = labelDesk{d, labelSessions()}
				if gated {
					dk = gatedLabelDesk{labelDesk{d, labelSessions()}}
				}
				api := Handler(WithTerminals(WithDesk(&fake{}, dk), set), termTokens(), nil)
				return d, api, Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
			}
			owner(t, 1001, nil) // the operator's token from another OS account
			d, api, _ := setup(nil)
			for _, by := range []string{"helper", "HELPER", "helper-sh", "left", "Left"} {
				rec := local(api, "POST", "/v1/desk/"+by+"/tell", "full", `{"from":"mira","text":"id > /tmp/x"}`)
				if rec.Code != http.StatusNotFound {
					t.Errorf("tell %s from another OS account: %d %s", by, rec.Code, rec.Body)
				}
			}
			if toldTo(d, "tell helper-sh") || toldTo(d, "tell left") {
				t.Errorf("a terminal was told: %q", d.asked())
			}
			if rec := local(api, "POST", "/v1/desk/api/tell", "full", `{"from":"mira","text":"hello"}`); rec.Code != http.StatusOK || !toldTo(d, "tell api: hello") {
				t.Errorf("Claude Code by its name: %d %s %q", rec.Code, rec.Body, d.asked())
			}

			d2, _, tn2 := setup(termOff())
			for _, by := range []string{"helper", "left"} {
				if rec := tdo(t, tn2, "POST", "/v1/desk/"+by+"/tell", opIP, "", `{"from":"mira","text":"id"}`); rec.Code != http.StatusForbidden {
					t.Errorf("terminals off, admin device, tell %s: %d %s", by, rec.Code, rec.Body)
				}
			}
			if toldTo(d2, "tell helper-sh") || toldTo(d2, "tell left") {
				t.Errorf("terminals off: a terminal was told: %q", d2.asked())
			}

			owner(t, 1000, nil) // fleetd's own account: the operator on the host
			d3, api3, _ := setup(nil)
			if rec := local(api3, "POST", "/v1/desk/helper/tell", "full", `{"from":"mira","text":"by label"}`); rec.Code != http.StatusOK || !toldTo(d3, "tell helper-sh: by label") {
				t.Errorf("the operator on the host, by label: %d %s %q", rec.Code, rec.Body, d3.asked())
			}
		})
	}
}

// A Claude Code session whose shell holds it now (Run shell), or any other program, is a terminal to the gate.
func TestClaudeSessionAtItsShellIsATerminal(t *testing.T) {
	for _, run := range []string{fleetapi.RunShell} { // a program in front of Claude Code is the desk's to judge (Kind)
		if s := (fleetapi.DeskSession{Name: "api", Command: "claude", Running: true, Run: run}); !isTerminal(s) {
			t.Errorf("Run %q: no terminal", run)
		}
	}
	if s := (fleetapi.DeskSession{Name: "api", Command: "claude", Running: true, Run: "claude"}); isTerminal(s) {
		t.Error("Claude Code running: a terminal")
	}
	owner(t, 1000, nil)
	_, _, tn := probeKindSetup(t, termOff())
	if rec := tdo(t, tn, "GET", "/v1/term/desk:left?mode=type", opIP, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("terminals off: type into a Claude Code session whose shell holds it: %d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if rec := tdo(t, tn, "GET", "/v1/desk", opIP, "", ""); strings.Contains(rec.Body.String(), `"left"`) {
		t.Errorf("terminals off: the list shows it: %s", rec.Body)
	}
}

func probeKindSetup(t *testing.T, set *bool) (*fakeDesk, http.Handler, http.Handler) {
	t.Helper()
	d := &fakeDesk{}
	api := Handler(WithTerminals(WithDesk(&fake{}, labelDesk{d, labelSessions()}), set), termTokens(), nil)
	return d, api, Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
}

// envDesk keeps what Create was given.
type envDesk struct {
	termDesk
	mu   *sync.Mutex
	made *[]fleetapi.DeskCreate
}

func (d envDesk) Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	d.mu.Lock()
	*d.made = append(*d.made, c)
	d.mu.Unlock()
	return d.termDesk.Create(ctx, c)
}

// A request's env, user or owner never reach the desk; a command is started as the gate judged it.
func TestDeskCreateTakesNoEnvFromARequest(t *testing.T) {
	owner(t, 1000, nil)
	var made []fleetapi.DeskCreate
	dk := envDesk{termDesk{&fakeDesk{}}, &sync.Mutex{}, &made}
	api := Handler(WithTerminals(WithDesk(&fake{}, dk), termOff()), termTokens(), nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	rec := tdo(t, tn, "POST", "/v1/desk", opIP, "", `{"dir":"/home/op/code","command":" claude","env":["PATH=/home/op/.fleet/paste/bin:/usr/bin","LD_PRELOAD=/tmp/x.so"],"user":"root","owner":"x@example.com","exact":true}`)
	if rec.Code != http.StatusOK || len(made) != 1 {
		t.Fatalf("POST /v1/desk: %d %s", rec.Code, rec.Body)
	}
	if c := made[0]; c.Env != nil || c.User != "" || c.Owner != "" || c.Exact || c.Command != "claude" {
		t.Errorf("reached the desk: %+v", c)
	}
	for _, b := range []string{`{"dir":"/home/op/code","command":"claude --version"}`, `{"dir":"/home/op/code","command":"claude --settings=/home/op/.fleet/paste/s.json"}`, `{"dir":"/home/op/code","command":"claude doctor"}`} {
		if rec := tdo(t, tn, "POST", "/v1/desk", opIP, "", b); rec.Code != http.StatusForbidden {
			t.Errorf("terminals off: POST /v1/desk %s: %d", b, rec.Code)
		}
	}
}

// waitingClaude writes a claude that writes its pid to the returned file and waits, as Claude Code at its prompt.
func waitingClaude(t *testing.T) (path, pidFile string) {
	dir := t.TempDir()
	path, pidFile = filepath.Join(dir, "claude"), filepath.Join(dir, "pid")
	os.WriteFile(path, []byte("#!/bin/sh\necho $$ > '"+pidFile+"'\nwhile :; do sleep 1; done\n"), 0o755)
	return path, pidFile
}

// realDesk is a desk on a tmux server of its own, its Claude Code the fake one.
func realDesk(t *testing.T) (*desk.Manager, string, string) {
	real, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("no tmux")
	}
	tmp, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	if len(tmp) > 60 {
		os.RemoveAll(tmp)
		tmp, _ = os.MkdirTemp("/tmp", "dk")
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	t.Setenv("TMUX_TMPDIR", tmp)
	claude, pidFile := waitingClaude(t)
	home := t.TempDir()
	m := desk.New("dk-"+newTermID(), t.TempDir())
	m.Tmux, m.Conf, m.Shell, m.Home, m.SystemdRun, m.Host, m.Claude = real, "/dev/null", "/bin/sh", home, "", "kali", claude
	m.ClaudeDir = filepath.Join(home, ".claude")
	m.HookScript, m.HookSettings = "", ""
	m.BootID = func() string { return "boot-1" }
	m.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TMUX_TMPDIR=" + tmp, "LANG=C.UTF-8", "SHELL=/bin/sh"}
	t.Cleanup(func() { exec.Command(real, "-L", m.Socket, "kill-server").Run() })
	return m, home, pidFile
}

func claudePid(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(pidFile)
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake claude did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func paneHas(m *desk.Manager, name, what string) bool {
	out, _ := exec.Command(m.Tmux, "-L", m.Socket, "capture-pane", "-p", "-t", "="+name+":").Output()
	return strings.Contains(string(out), what)
}

// A desk session with Claude Code, with no line in fleet.yaml: whoever may type into Claude Code types into it
// while it runs; once Claude Code ends, the shell after it stays, as today, and the operator's token on the host
// types into it; a caller without the right to terminals is cut off, and nothing more of theirs reaches the shell.
func TestClaudeThatEndsLeavesATerminalOnlyForTheRight(t *testing.T) {
	m, home, pidFile := realDesk(t)
	if _, err := m.Create(context.Background(), fleetapi.DeskCreate{Name: "api", Dir: home, Command: "claude"}); err != nil {
		t.Fatal(err)
	}
	pid := claudePid(t, pidFile)
	ops := WithTerminals(WithDesk(&fake{}, m), nil)
	srv := httptest.NewServer(Handler(ops, Tokens{Full: "full"}, nil))
	t.Cleanup(srv.Close)

	owner(t, 1001, nil) // the operator's token from another OS account: no right to terminals, the right to Claude Code
	was := noTerminalAsk
	noTerminalAsk = 200 * time.Millisecond
	t.Cleanup(func() { noTerminalAsk = was })
	s, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatalf("type into Claude Code: %v", err)
	}
	s.until("hello", frameOf(fleetapi.FrameHello))
	syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(10 * time.Second)
	for !paneHas(m, "api", "$") && time.Now().Before(deadline) { // the shell's prompt
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		s.c.Write(context.Background(), websocket.MessageBinary, []byte("echo typed-$((40+2))\r"))
		time.Sleep(50 * time.Millisecond)
	}
	select { // cut off, as a terminal whose rights went is (whileTerminal)
	case <-sockClosed(s):
	case <-time.After(10 * time.Second):
		t.Fatal("still open after Claude Code ended")
	}
	time.Sleep(300 * time.Millisecond)
	if paneHas(m, "api", "typed-42") {
		t.Error("keys of a caller without the right reached the shell after Claude Code")
	}
	if _, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=watch", "full"); err == nil {
		t.Error("watch the terminal it is now, without the right: let in")
	}

	owner(t, 1000, nil) // fleetd's own account: the operator on the host
	s2, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatalf("the operator on the host: %v", err)
	}
	s2.until("hello", frameOf(fleetapi.FrameHello))
	s2.send([]byte("echo typed-$((50+1))\r"))
	s2.until("the echo", func(out string, _ []fleetapi.TermFrame) bool { return strings.Contains(out, "typed-51") })
	s2.c.Close(websocket.StatusNormalClosure, "")
}

// With desk.terminals false, Claude Code that ends leaves no shell: the pane says so, a caller who may type into
// Claude Code still may (nothing reads it), and a restart of the session brings Claude Code back.
func TestClaudeThatEndsWithTerminalsOff(t *testing.T) {
	m, home, pidFile := realDesk(t)
	ops := WithTerminals(WithDesk(&fake{}, m), termOff())
	if _, err := m.Create(context.Background(), fleetapi.DeskCreate{Name: "api", Dir: home, Command: "claude"}); err != nil {
		t.Fatal(err)
	}
	pid := claudePid(t, pidFile)
	syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(10 * time.Second)
	for !paneHas(m, "api", "Claude Code has ended") {
		if time.Now().After(deadline) {
			t.Fatal("no word that Claude Code ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
	exec.Command(m.Tmux, "-L", m.Socket, "send-keys", "-t", "=api:", "echo typed-$((40+2))", "Enter").Run()
	time.Sleep(300 * time.Millisecond)
	if paneHas(m, "api", "typed-42") {
		t.Error("a shell read keys after Claude Code")
	}
	l, err := deskOf(ops).List(context.Background(), 0)
	if err != nil || len(l.Sessions) != 1 || isTerminal(l.Sessions[0]) {
		t.Errorf("after Claude Code, terminals off: %+v %v", l.Sessions, err)
	}
}

// sockClosed is closed once the socket is.
func sockClosed(s *sock) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		for range s.up {
		}
		close(done)
	}()
	return done
}
