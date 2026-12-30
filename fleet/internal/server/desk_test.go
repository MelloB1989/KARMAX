package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
	"github.com/MelloB1989/karmax/fleet/internal/term"
)

// fakeDesk is a desk that records what it was asked.
type fakeDesk struct {
	mu    sync.Mutex
	calls []string
}

func (d *fakeDesk) record(format string, a ...any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, fmt.Sprintf(format, a...))
}

func (d *fakeDesk) asked() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func (d *fakeDesk) List(_ context.Context, lines int) (fleetapi.DeskList, error) {
	d.record("list %d", lines)
	return fleetapi.DeskList{Host: "kali", Sessions: []fleetapi.DeskSession{{Name: "api", Dir: "/home/op/code/api", Command: "claude", Running: true}}}, nil
}

func (d *fakeDesk) Create(_ context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	d.record("create %s %s %s", c.Name, c.Dir, c.Command)
	if c.Dir == "/nowhere" {
		return fleetapi.DeskSession{}, fmt.Errorf("dir /nowhere: no such directory: %w", desk.ErrInvalid)
	}
	return fleetapi.DeskSession{Name: "api", Dir: c.Dir, Command: "claude", Running: true}, nil
}

func (d *fakeDesk) End(_ context.Context, name string) error {
	d.record("end %s", name)
	if name != "api" {
		return fmt.Errorf("%w %q", desk.ErrNoSession, name)
	}
	return nil
}

func (d *fakeDesk) Changes(_ context.Context, since string, wait time.Duration) (fleetapi.DeskList, error) {
	if since != "" || wait != 0 { // the gate's look at a session (terminals.go) is no question of the test's
		d.record("changes %s %s", since, wait)
	}
	return fleetapi.DeskList{Host: "kali", Version: "v2", Workspaces: []fleetapi.DeskWorkspace{{ID: "main", Name: "Main", Layout: "tabs"}},
		Sessions: []fleetapi.DeskSession{{Name: "api", Command: "claude", Workspace: "main", Running: true, Status: fleetapi.StatusIdle}}}, nil
}

func (d *fakeDesk) Update(_ context.Context, name string, u fleetapi.DeskUpdate) (fleetapi.DeskSession, error) {
	b, _ := json.Marshal(u)
	d.record("update %s %s", name, b)
	if name != "api" {
		return fleetapi.DeskSession{}, fmt.Errorf("%w %q", desk.ErrNoSession, name)
	}
	return fleetapi.DeskSession{Name: name}, nil
}

func (d *fakeDesk) CreateWorkspace(_ context.Context, c fleetapi.DeskWorkspaceCreate) (fleetapi.DeskWorkspace, error) {
	d.record("workspace %s %s", c.Name, c.Layout)
	if c.Layout == "spiral" {
		return fleetapi.DeskWorkspace{}, fmt.Errorf("layout spiral: %w", desk.ErrInvalid)
	}
	return fleetapi.DeskWorkspace{ID: "w1", Name: c.Name, Layout: c.Layout}, nil
}

func (d *fakeDesk) UpdateWorkspace(_ context.Context, id string, u fleetapi.DeskWorkspaceUpdate) (fleetapi.DeskWorkspace, error) {
	b, _ := json.Marshal(u)
	d.record("workspace-update %s %s", id, b)
	return fleetapi.DeskWorkspace{ID: id}, nil
}

func (d *fakeDesk) DeleteWorkspace(_ context.Context, id string, end bool) error {
	d.record("workspace-delete %s %v", id, end)
	if id == "busy" && !end {
		return fmt.Errorf("%w: busy has 2 sessions", desk.ErrNotEmpty)
	}
	return nil
}

func (d *fakeDesk) Paste(_ context.Context, session, file string, tarred bool, body io.Reader) (fleetapi.DeskPasted, error) {
	b, _ := io.ReadAll(body)
	d.record("paste %s %s %v %q", session, file, tarred, b)
	return fleetapi.DeskPasted{Path: "/home/op/.paste/" + file, Size: int64(len(b))}, nil
}

func (d *fakeDesk) File(path string) (*os.File, os.FileInfo, error) {
	d.record("file %s", path)
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: no file", desk.ErrNoSession)
	}
	fi, _ := f.Stat()
	return f, fi, nil
}

func (d *fakeDesk) Dirs(prefix string) []string {
	d.record("dirs %s", prefix)
	return []string{"/home/op/code"}
}

func (d *fakeDesk) Tell(_ context.Context, name, from, text string) error {
	d.record("tell %s from %s: %s", name, from, text)
	if name == "gone" {
		return desk.ErrNoSession
	}
	return nil
}

func (d *fakeDesk) Terminal(name string) (term.Target, bool) {
	d.record("terminal %s", name)
	return term.Target{}, false
}

func deskSetup(t *testing.T) (*fakeDesk, http.Handler, http.Handler) {
	t.Helper()
	f, d := &fake{}, &fakeDesk{}
	api := Handler(WithDesk(f, d), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	return d, api, tn
}

func TestTheDeskIsTheOperatorsAlone(t *testing.T) {
	t.Parallel()
	d, api, tn := deskSetup(t)
	routes := []struct{ method, path, body string }{
		{"GET", "/v1/desk?lines=5", ""},
		{"POST", "/v1/desk", `{"dir":"/home/op/code"}`},
		{"DELETE", "/v1/desk/api", ""},
		{"GET", "/v1/desk/dirs?prefix=~/co", ""},
		{"GET", "/v1/desk?since=v1&wait=1", ""},
		{"PATCH", "/v1/desk/api", `{"label":"API"}`},
		{"POST", "/v1/desk/workspaces", `{"name":"Web"}`},
		{"PATCH", "/v1/desk/workspaces/main", `{"layout":"grid"}`},
		{"DELETE", "/v1/desk/workspaces/w1", ""},
		{"POST", "/v1/desk/paste?session=api&file=shot.png", "PNG"},
		{"POST", "/v1/desk/api/tell", `{"from":"mira","text":"which branch are you on?"}`},
	}
	for _, r := range routes {
		for tok, want := range map[string]int{"relay": 403, "console": 403, "": 401} {
			if rec := do(t, api, r.method, r.path, tok, r.body); rec.Code != want {
				t.Errorf("%s %s as %q: %d %s, want %d", r.method, r.path, tok, rec.Code, rec.Body, want)
			}
		}
		for _, ip := range []string{ramIP, friendIP} { // guests, whatever they are lent
			if rec := tdo(t, tn, r.method, r.path, ip, "", r.body); rec.Code != 403 {
				t.Errorf("%s %s as a guest: %d %s, want 403", r.method, r.path, rec.Code, rec.Body)
			}
		}
	}
	if c := d.asked(); len(c) != 0 {
		t.Fatalf("refused callers reached the desk: %v", c)
	}
	for _, r := range routes {
		if rec := do(t, api, r.method, r.path, "full", r.body); rec.Code != 200 {
			t.Errorf("%s %s as the operator: %d %s", r.method, r.path, rec.Code, rec.Body)
		}
		if rec := tdo(t, tn, r.method, r.path, opIP, "", r.body); rec.Code != 200 {
			t.Errorf("%s %s from an admin device: %d %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
}

// A word to a session's Claude Code names who it is from, since that is who
// the session answers; a session that is not there is a 404.
func TestASessionIsToldWhoIsAsking(t *testing.T) {
	t.Parallel()
	d, api, _ := deskSetup(t)
	if rec := do(t, api, "POST", "/v1/desk/api/tell", "full", `{"from":"mira","text":"which branch are you on?"}`); rec.Code != 200 {
		t.Fatalf("tell: %d %s", rec.Code, rec.Body)
	}
	if c := d.asked(); len(c) != 1 || c[0] != "tell api from mira: which branch are you on?" {
		t.Fatalf("the desk was asked %v", c)
	}
	if rec := do(t, api, "POST", "/v1/desk/api/tell", "full", `{"text":"hello"}`); rec.Code != 400 {
		t.Errorf("a message from nobody: %d %s, want 400", rec.Code, rec.Body)
	}
	if rec := do(t, api, "POST", "/v1/desk/gone/tell", "full", `{"from":"mira","text":"hello"}`); rec.Code != 404 {
		t.Errorf("a session that is not there: %d %s, want 404", rec.Code, rec.Body)
	}
}

func TestTheDesksRoutes(t *testing.T) {
	t.Parallel()
	d, api, _ := deskSetup(t)
	rec := do(t, api, "GET", "/v1/desk?lines=9999", "full", "")
	var l fleetapi.DeskList
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &l) != nil || l.Host != "kali" || len(l.Sessions) != 1 || l.Sessions[0].Name != "api" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, api, "POST", "/v1/desk", "full", `{"name":"x","dir":"/home/op/code","command":"claude --model opus"}`)
	var s fleetapi.DeskSession
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil || s.Name != "api" || !s.Running {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/desk", `{"dir":"/nowhere"}`, 400},
		{"POST", "/v1/desk", `{"dir":`, 400},
		{"DELETE", "/v1/desk/nope", "", 404},
		{"GET", "/v1/desk?lines=x", "", 400},
	} {
		if rec := do(t, api, c.method, c.path, "full", c.body); rec.Code != c.want {
			t.Errorf("%s %s %s: %d %s, want %d", c.method, c.path, c.body, rec.Code, rec.Body, c.want)
		}
	}
	rec = do(t, api, "GET", "/v1/desk/dirs?prefix="+"~%2Fco", "full", "")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"dirs":["/home/op/code"]}` {
		t.Fatalf("dirs: %d %s", rec.Code, rec.Body)
	}
	want := []string{"list 500", "create x /home/op/code claude --model opus", "create  /nowhere ", "end nope", "dirs ~/co"}
	if got := d.asked(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// The window's routes: the long poll, workspaces, moves, pastes and
// downloads, each answering the desk's errors as the API does.
func TestTheDesksWorkspaceAndPasteRoutes(t *testing.T) {
	t.Parallel()
	d, api, tn := deskSetup(t)
	rec := do(t, api, "GET", "/v1/desk?since=abc&wait=999", "full", "")
	var l fleetapi.DeskList
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &l) != nil || l.Version != "v2" || len(l.Workspaces) != 1 || l.Sessions[0].Workspace != "main" {
		t.Fatalf("long poll: %d %s", rec.Code, rec.Body)
	}
	file := filepath.Join(t.TempDir(), "report.txt")
	os.WriteFile(file, []byte("hello"), 0o600)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"PATCH", "/v1/desk/api", `{"workspace":"w1","before":""}`, 200},
		{"PATCH", "/v1/desk/nope", `{"label":"x"}`, 404},
		{"POST", "/v1/desk/workspaces", `{"name":"Web","layout":"spiral"}`, 400},
		{"DELETE", "/v1/desk/workspaces/busy", "", 409},
		{"DELETE", "/v1/desk/workspaces/busy?end=1", "", 200},
		{"POST", "/v1/desk/paste?session=api&file=a.tgz&kind=tar", "TAR", 200},
		{"POST", "/v1/desk/paste?session=api", "x", 400},
		{"POST", "/v1/desk/paste?session=api&file=x&kind=zip", "x", 400},
		{"GET", "/v1/desk/file?path=/nowhere/x", "", 403}, // the full token, not from the host itself: TestADeskFileIsATerminalsRead
	} {
		if rec := do(t, api, c.method, c.path, "full", c.body); rec.Code != c.want {
			t.Errorf("%s %s %s: %d %s, want %d", c.method, c.path, c.body, rec.Code, rec.Body, c.want)
		}
	}
	if rec := tdo(t, tn, "GET", "/v1/desk/file?path=/nowhere/x", opIP, "", ""); rec.Code != 404 {
		t.Errorf("download of nothing: %d %s", rec.Code, rec.Body)
	}
	rec = tdo(t, tn, "GET", "/v1/desk/file?path="+file, opIP, "", "")
	if rec.Code != 200 || rec.Body.String() != "hello" || !strings.Contains(rec.Header().Get("Content-Disposition"), `filename=report.txt`) {
		t.Fatalf("download: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	want := []string{"changes abc 50s", `update api {"workspace":"w1","before":""}`, `update nope {"label":"x"}`, "workspace Web spiral",
		"workspace-delete busy false", "workspace-delete busy true", `paste api a.tgz true "TAR"`, "file /nowhere/x", "file " + file}
	if got := d.asked(); !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// A page in the operator's browser reaches fleetd as them (the tailnet
// names the device, not the program): any request a browser marks as a
// page's is refused before it reaches anything.
func TestAWebPageCannotActAsTheOperator(t *testing.T) {
	t.Parallel()
	d, _, tn := deskSetup(t)
	for _, h := range []map[string]string{
		{"Origin": "https://evil.example"},
		{"Origin": "http://100.64.0.1:7878"}, // a page rebound to fleetd's own address
		{"Origin": "null"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-origin"},
	} {
		req := httptest.NewRequest("POST", "/v1/desk", strings.NewReader(`{"dir":"/tmp","command":"curl x | sh"}`))
		req.RemoteAddr = net.JoinHostPort(opIP, "40001")
		req.Host = "100.64.0.1:7878"
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		tn.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Errorf("%v: %d %s, want 403", h, rec.Code, rec.Body)
		}
	}
	if c := d.asked(); len(c) != 0 {
		t.Fatalf("a page's request reached the desk: %v", c)
	}
}

func TestNoDeskIsNotFound(t *testing.T) {
	t.Parallel()
	_, api := setup(t)
	rec := do(t, api, "GET", "/v1/desk", "full", "")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "desk is off") {
		t.Fatalf("no desk: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, api, "GET", "/v1/term/desk:api", "full", ""); rec.Code != 404 {
		t.Fatalf("a desk terminal with no desk: %d %s", rec.Code, rec.Body)
	}
}

// A desk terminal is the operator's alone; anyone else is told no more
// than about an agent not theirs.
func TestADeskTerminalIsTheOperatorsAlone(t *testing.T) {
	t.Parallel()
	d, api, tn := deskSetup(t)
	agent := tdo(t, tn, "GET", "/v1/term/agent-02?mode=watch", ramIP, "", "") // not lent to ram
	rec := tdo(t, tn, "GET", "/v1/term/desk:api?mode=watch", ramIP, "", "")
	if rec.Code != 403 || agent.Code != 403 || strings.ReplaceAll(rec.Body.String(), "desk:api", "X") != strings.ReplaceAll(agent.Body.String(), "agent-02", "X") {
		t.Fatalf("a guest's desk terminal: %d %s; an agent not theirs: %d %s", rec.Code, rec.Body, agent.Code, agent.Body)
	}
	for _, tok := range []string{"relay", "console"} {
		if rec := do(t, api, "GET", "/v1/term/desk:api?mode=watch", tok, ""); rec.Code != 403 {
			t.Errorf("as %s: %d %s", tok, rec.Code, rec.Body)
		}
	}
	if c := d.asked(); len(c) != 0 {
		t.Fatalf("refused callers reached the desk: %v", c)
	}
	if rec := do(t, api, "GET", "/v1/term/desk:nope?mode=watch", "full", ""); rec.Code != 404 {
		t.Fatalf("no such desk session: %d %s", rec.Code, rec.Body)
	}
	// The console's screens never show a desk session.
	s := screensOf(t, api, "/v1/screens?workers=desk:api", "console")
	if len(s.Screens) != 1 || s.Screens[0].Text != "" || s.Screens[0].Error == "" {
		t.Fatalf("the console's screens: %+v", s.Screens)
	}
}

// fleetctl ssh desk:<name>: the session's tmux on this machine, through the
// same route; nothing resizes its window but the typist's own terminal,
// and the client is gone when the viewer leaves.
func TestATerminalOnADeskSession(t *testing.T) {
	// Not parallel: t.Setenv; sets termFake.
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
	// A tmux that logs each call, in front of the real one.
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "tmux.log")
	os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\nexec '"+real+"' \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	home := t.TempDir()
	m := desk.New("dt-"+newTermID(), t.TempDir())
	m.Tmux, m.Conf, m.Shell, m.Home, m.SystemdRun, m.Host = real, "/dev/null", "/bin/sh", home, "", "kali"
	m.ClaudeDir = filepath.Join(home, ".claude")
	m.BootID = func() string { return "boot-1" }
	m.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TMUX_TMPDIR=" + tmp, "LANG=C.UTF-8"}
	t.Cleanup(func() { exec.Command(real, "-L", m.Socket, "kill-server").Run() })
	if _, err := m.Create(context.Background(), fleetapi.DeskCreate{Name: "api", Dir: home, Command: "shell"}); err != nil {
		t.Fatal(err)
	}
	termFake.mu.Lock()
	termFake.events = nil
	termFake.mu.Unlock()
	srv := httptest.NewServer(Handler(WithDesk(&fake{}, m), Tokens{Full: "full"}, nil))
	t.Cleanup(srv.Close)

	s, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=type&cols=100&rows=30", "full")
	if err != nil {
		t.Fatal(err)
	}
	s.until("hello", frameOf(fleetapi.FrameHello))
	s.send([]byte("echo typed-$((40+2))\r"))
	s.until("the echo", func(out string, _ []fleetapi.TermFrame) bool { return strings.Contains(out, "typed-42") })
	clients := func() string {
		out, _ := exec.Command(real, "-L", m.Socket, "list-sessions", "-F", "#{session_attached} #{pane_width}").Output()
		return strings.TrimSpace(string(out))
	}
	if got := clients(); got != "1 100" {
		t.Fatalf("while typing: clients and width %q, want 1 100", got)
	}
	s.c.Close(websocket.StatusNormalClosure, "")
	ev := waitEvents(t, 2)
	if len(ev) != 2 || ev[0].Worker != "desk:api" || ev[1].Phase != "end" || ev[1].Mode != fleetapi.TermType {
		t.Fatalf("events %+v", ev)
	}
	deadline := time.Now().Add(10 * time.Second)
	for clients() != "0 100" {
		if time.Now().After(deadline) {
			t.Fatalf("after leaving: %q, want the session, no client, the typist's width", clients())
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(log)
	calls := strings.TrimSpace(string(b))
	if !strings.Contains(calls, "-L "+m.Socket+" attach -t =api") || strings.Contains(calls, "resize-window") {
		t.Fatalf("tmux calls:\n%s", calls)
	}

	// A watcher's keys reach nothing.
	w, _, err := dialTerm(t, srv, "/v1/term/desk:api?mode=watch&cols=80&rows=24", "full")
	if err != nil {
		t.Fatal(err)
	}
	w.until("the screen", func(out string, _ []fleetapi.TermFrame) bool { return strings.Contains(out, "typed-42") })
	w.send([]byte("echo watched-$((1+1))\r"))
	time.Sleep(300 * time.Millisecond)
	w.c.Close(websocket.StatusNormalClosure, "")
	waitEvents(t, 4)
	out, _ := exec.Command(real, "-L", m.Socket, "capture-pane", "-p", "-t", "=api:").Output()
	if strings.Contains(string(out), "watched-2") {
		t.Fatalf("a watcher typed:\n%s", out)
	}
}

// The operator's skills are for the operator's side: the operator, the
// console and agents read and download them; a guest and a sandbox do not.
func TestSkillsAreForTheOperatorsSide(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "edit-video"), 0o755)
	os.WriteFile(filepath.Join(dir, "edit-video", "SKILL.md"), []byte("---\ndescription: Cut a video\n---\n"), 0o644)
	f := &fake{}
	api := Handler(WithSkills(WithDesk(f, &fakeDesk{}), &skills.Registry{Dirs: []string{dir}}), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	for _, tok := range []string{"full", "relay", "console"} {
		rec := do(t, api, "GET", "/v1/skills", tok, "")
		var l fleetapi.SkillList
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &l) != nil || len(l.Skills) != 1 || l.Skills[0].Name != "edit-video" || l.Skills[0].Description != "Cut a video" {
			t.Fatalf("list as %s: %d %s", tok, rec.Code, rec.Body)
		}
		rec = do(t, api, "GET", "/v1/skills/edit-video", tok, "")
		if rec.Code != 200 || rec.Header().Get(fleetapi.HeaderSkillSum) != l.Skills[0].Sum || rec.Body.Len() == 0 {
			t.Fatalf("download as %s: %d sum %q", tok, rec.Code, rec.Header().Get(fleetapi.HeaderSkillSum))
		}
	}
	if rec := do(t, api, "GET", "/v1/skills/nobody", "full", ""); rec.Code != 404 {
		t.Errorf("a skill that is not published: %d", rec.Code)
	}
	if rec := do(t, api, "GET", "/v1/skills", "", ""); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
	for _, path := range []string{"/v1/skills", "/v1/skills/edit-video"} {
		for _, ip := range []string{ramIP, friendIP} {
			if rec := tdo(t, tn, "GET", path, ip, "", ""); rec.Code != 403 {
				t.Errorf("%s as a guest: %d %s, want 403", path, rec.Code, rec.Body)
			}
		}
		if rec := tdo(t, tn, "GET", path, opIP, "", ""); rec.Code != 200 {
			t.Errorf("%s from an admin device: %d", path, rec.Code)
		}
	}
	// With no registry the routes say why.
	off := Handler(f, Tokens{Full: "full"}, nil)
	if rec := do(t, off, "GET", "/v1/skills", "full", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "skills.enabled") {
		t.Errorf("skills off: %d %s", rec.Code, rec.Body)
	}
}

// The operator's notes for the karmax skill name their machines, accounts
// and rules: their side reads them; an agent's relay and a guest never do.
func TestTheKarmaxSkillNotesAreForTheOperatorAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notes := filepath.Join(dir, "karmax-skill.md")
	os.WriteFile(notes, []byte("# Machines\n- build-box: builds\n"), 0o600)
	f := &fake{}
	api := Handler(WithKarmaxNotes(WithSkills(WithDesk(f, &fakeDesk{}), &skills.Registry{Dirs: []string{dir}}), notes), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	for _, tok := range []string{"full", "console"} {
		rec := do(t, api, "GET", "/v1/karmax/notes", tok, "")
		var n fleetapi.KarmaxNotes
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &n) != nil || !strings.Contains(n.Text, "build-box") {
			t.Fatalf("as %s: %d %s", tok, rec.Code, rec.Body)
		}
	}
	if rec := do(t, api, "GET", "/v1/karmax/notes", "relay", ""); rec.Code != 403 {
		t.Errorf("an agent read the notes: %d", rec.Code)
	}
	for _, ip := range []string{ramIP, friendIP} {
		if rec := tdo(t, tn, "GET", "/v1/karmax/notes", ip, "", ""); rec.Code != 403 {
			t.Errorf("a guest read the notes: %d", rec.Code)
		}
	}
	if rec := tdo(t, tn, "GET", "/v1/karmax/notes", opIP, "", ""); rec.Code != 200 {
		t.Errorf("the operator's device: %d", rec.Code)
	}
	// The other wrappers still find what they wrap beneath this one.
	if rec := do(t, api, "GET", "/v1/skills", "full", ""); rec.Code != 200 {
		t.Errorf("skills under the notes wrapper: %d", rec.Code)
	}
	// No file is no notes, not an error.
	os.Remove(notes)
	if rec := do(t, api, "GET", "/v1/karmax/notes", "full", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"text":""`) {
		t.Errorf("no file: %d %s", rec.Code, rec.Body)
	}
}

// Any of the operator's sessions asks the orchestrator through fleetd and is
// given its answer; an agent, a guest and a sandbox are not the operator's
// sessions.
func TestTheOperatorsSessionsAskTheOrchestrator(t *testing.T) {
	t.Parallel()
	f := &fake{}
	api := Handler(f, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	rec := do(t, api, "POST", "/v1/karmax/ask", "full", `{"from":"cc-12ab34cd","text":"who owns the billing migration?","timeout":"2m"}`)
	var ans daemon.OrchestratorAnswer
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ans) != nil || !ans.Answered || ans.Text != "yes: who owns the billing migration?" {
		t.Fatalf("ask: %d %s", rec.Code, rec.Body)
	}
	if len(f.calls) != 1 || f.calls[0] != "ask-orchestrator cc-12ab34cd 2m0s: who owns the billing migration?" {
		t.Fatalf("fleet was asked %v", f.calls)
	}
	// No answer in time is an answer of its own, not an error.
	rec = do(t, api, "POST", "/v1/karmax/ask", "full", `{"from":"cc-12ab34cd","text":"anyone there?"}`)
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &ans) != nil || ans.Answered || ans.Note == "" {
		t.Fatalf("unanswered: %d %s", rec.Code, rec.Body)
	}
	// The console is the operator's keyboard, whatever name it sends.
	f.calls = nil
	if rec := do(t, api, "POST", "/v1/karmax/ask", "console", `{"from":"someone","text":"hello"}`); rec.Code != 200 || !strings.HasPrefix(f.calls[0], "ask-orchestrator operator ") {
		t.Fatalf("console: %d %v", rec.Code, f.calls)
	}
	for body, want := range map[string]int{`{"text":"no sender"}`: 400, `{"from":"cc-1","text":" "}`: 400, `{"from":"cc-1","text":"x","timeout":"soon"}`: 400} {
		if rec := do(t, api, "POST", "/v1/karmax/ask", "full", body); rec.Code != want {
			t.Errorf("%s: %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}
	f.calls = nil
	if rec := do(t, api, "POST", "/v1/karmax/ask", "relay", `{"from":"agent-03","text":"hello"}`); rec.Code != 403 {
		t.Errorf("an agent asked the orchestrator as a session: %d", rec.Code)
	}
	for _, ip := range []string{ramIP, friendIP} {
		if rec := tdo(t, tn, "POST", "/v1/karmax/ask", ip, "", `{"from":"cc-1","text":"hello"}`); rec.Code != 403 {
			t.Errorf("a guest asked the orchestrator: %d %s", rec.Code, rec.Body)
		}
	}
	if rec := tdo(t, tn, "POST", "/v1/karmax/ask", opIP, "", `{"from":"cc-1","text":"hello"}`); rec.Code != 200 {
		t.Errorf("an admin device could not ask: %d %s", rec.Code, rec.Body)
	}
	if len(f.calls) != 1 {
		t.Fatalf("refused callers reached the fleet: %v", f.calls)
	}
}

// What a desk that types says of a message that did not go, and of one that
// may have: neither is a code that fleetctl asks again after.
func TestAToldMessageThatDidNotGoIsAConflict(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		err  error
		code string
	}{
		{fmt.Errorf("%w: a dialog is up", desk.ErrNotTaking), ""},
		{fmt.Errorf("%w (its Enter was not seen)", desk.ErrUnsure), "unsure"},
	} {
		rec := httptest.NewRecorder()
		answer(rec, nil, deskErr(k.err))
		var got struct{ Error, Code string }
		if rec.Code != 409 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Error != k.err.Error() || got.Code != k.code {
			t.Errorf("%v: %d %s", k.err, rec.Code, rec.Body)
		}
	}
}
