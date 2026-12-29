package deskwords

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

const (
	claudeA = "11111111-aaaa-4aaa-8aaa-111111111111"
	claudeB = "22222222-bbbb-4bbb-8bbb-222222222222"
)

// box is a made-up host. Each has a session docs, and one of its own.
type box struct {
	*httptest.Server
	mu    sync.Mutex
	ss    []fleetapi.DeskSession
	asked []string // what would change it
	fails string   // "METHOD": answered with a 500
}

func newBox(t *testing.T, own, claude string) *box {
	b := &box{ss: []fleetapi.DeskSession{
		{Name: "docs", Dir: "/home/op/docs", Command: "claude --model opus --resume old-one-1", Claude: claude, Running: true, Status: fleetapi.StatusIdle, Text: "\x1b[31mred\x1b[0m\nlast \x07line\n"},
		{Name: own, Label: "nice " + own, Dir: "/home/op/" + own, Command: fleetapi.RunShell, Run: fleetapi.RunShell, Running: true}}}
	b.Server = httptest.NewServer(b)
	t.Cleanup(b.Close)
	return b
}

func (b *box) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, fleetapi.PathTerm) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		b.note("attach " + strings.TrimPrefix(r.URL.Path, fleetapi.PathTerm) + " force=" + r.URL.Query().Get("force"))
		f, _ := json.Marshal(fleetapi.TermFrame{Type: fleetapi.FrameHello})
		_ = c.Write(r.Context(), websocket.MessageText, f)
		_ = c.Write(r.Context(), websocket.MessageBinary, []byte("its screen"))
		_, _, _ = c.Read(r.Context())
		return
	}
	switch r.URL.Path {
	case "/healthz":
		_, _ = io.WriteString(w, `{"ok":true,"kind":"desk"}`)
		return
	case "/v1/whoami":
		_, _ = io.WriteString(w, `{"scope":"full"}`)
		return
	case "/v1":
		_, _ = io.WriteString(w, `{"routes":[{"route":"GET /v1/desk"},{"route":"GET /v1/whoami"}]}`)
		return
	}
	in, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodGet {
		b.note(strings.TrimSpace(r.Method + " " + r.URL.Path + " " + string(in)))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fails == r.Method {
		w.WriteHeader(500)
		_, _ = io.WriteString(w, `{"error":"it is \u001b[2Jbroken"}`)
		return
	}
	switch {
	case r.Method == http.MethodDelete:
		n := filepath.Base(r.URL.Path)
		b.ss = slices.DeleteFunc(b.ss, func(s fleetapi.DeskSession) bool { return s.Name == n })
		_, _ = io.WriteString(w, `{"ok":true}`)
	case strings.HasSuffix(r.URL.Path, fleetapi.PathDeskTell):
		_, _ = io.WriteString(w, `{"ok":true}`)
	case r.Method == http.MethodPost:
		var c fleetapi.DeskCreate
		_ = json.Unmarshal(in, &c)
		s := fleetapi.DeskSession{Name: c.Name, Dir: c.Dir, Command: c.Command, Running: true}
		if s.Name == "" {
			s.Name = "made"
		}
		b.ss = append(b.ss, s)
		_ = json.NewEncoder(w).Encode(s)
	default:
		_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "h", Version: "1", Sessions: b.ss})
	}
}

func (b *box) note(s string) { b.mu.Lock(); defer b.mu.Unlock(); b.asked = append(b.asked, s) }

func (b *box) took() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.asked
	b.asked = nil
	return out
}

func TestMain(m *testing.M) {
	for k, v := range map[string]string{"FLEETCTL_TAILSCALED": "off", "FLEETCTL_TAILSCALE_CLI": "off"} {
		os.Setenv(k, v)
	}
	os.Exit(m.Run())
}

type rig struct {
	t    *testing.T
	b    *hosts.Book
	a, z *box
	in   io.Reader
}

func newRig(t *testing.T) *rig {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(home, "cfg", "server"))
	put := filepath.Join(home, ".config", "fleetdesk", "host", "owner.token") // this machine's own desk host's
	if err := os.MkdirAll(filepath.Dir(put), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(put, []byte("made-up-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, a: newBox(t, "api", claudeA), z: newBox(t, "infra", claudeB), in: strings.NewReader("")}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for name, x := range map[string]*box{"box-a": r.a, "box-b": r.z} {
		var out bytes.Buffer
		if err := hosts.Cmd(ctx, []string{"add", strings.TrimPrefix(x.URL, "http://"), "--name", name}, &out); err != nil {
			t.Fatalf("add %s: %v %s", name, err, out.String())
		}
	}
	var err error
	if r.b, err = hosts.Open(""); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) do(args ...string) (string, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out, errOut bytes.Buffer
	err := Run(ctx, r.b, Env{Prog: "fleetdesk", From: "operator", In: r.in, Out: &out, Err: &errOut}, args)
	return out.String() + errOut.String(), err
}

func (r *rig) must(want string, args ...string) {
	r.t.Helper()
	if out, err := r.do(args...); err != nil || !strings.Contains(out, want) {
		r.t.Fatalf("%v: %v, %q lacks %q", args, err, out, want)
	}
}

func (r *rig) refused(want string, args ...string) {
	r.t.Helper()
	if out, err := r.do(args...); err == nil || !strings.Contains(err.Error(), want) {
		r.t.Fatalf("%v: %v, %q; want %q", args, err, out, want)
	}
}

// only: box-b took these, and box-a nothing.
func (r *rig) only(want ...string) {
	r.t.Helper()
	if got := r.a.took(); len(got) != 0 {
		r.t.Errorf("box-a was asked: %q", got)
	}
	got := r.z.took()
	if len(got) != len(want) {
		r.t.Fatalf("box-b was asked %q, want %q", got, want)
	}
	for i := range got {
		if !strings.HasPrefix(got[i], want[i]) {
			r.t.Errorf("box-b was asked %q, want %q", got[i], want[i])
		}
	}
}

func TestLs(t *testing.T) {
	r := newRig(t)
	for _, w := range []string{"box-a/docs", "box-a/api", "box-b/docs", "box-b/infra"} {
		r.must(w, "ls")
		r.must(w)
	}
	if out, err := r.do("ls", "--host", "box-b"); err != nil || strings.Contains(out, "box-a") || !strings.Contains(out, "box-b/docs") {
		t.Errorf("%v %s", err, out)
	}
	out, err := r.do("ls", "--json")
	var rows []struct {
		Host     string
		State    string
		Sessions []fleetapi.DeskSession
	}
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || len(rows[0].Sessions) != 2 || rows[0].State != "up" {
		t.Errorf("%v %s", err, out)
	}
	r.a.Close()
	r.must("box-b/docs", "ls")
	r.must("box-a is off", "ls")
}

// Every word that touches a session: the same name on two hosts is refused
// without a host, and with one that host alone is asked.
func TestASessionOfTheSameNameOnTwoHosts(t *testing.T) {
	for _, k := range []struct {
		args []string // without the session
		more []string
		want string
	}{
		{[]string{"tell"}, []string{"look at this"}, `POST /v1/desk/docs/tell {"from":"operator","text":"look at this"}`},
		{[]string{"stop"}, nil, "DELETE /v1/desk/docs"},
		{[]string{"archive"}, nil, "DELETE /v1/desk/docs"},
		{[]string{"attach"}, nil, "attach desk:docs force="},
		{[]string{"attach", "--force"}, nil, "attach desk:docs force=1"},
	} {
		t.Run(strings.Join(k.args, " "), func(t *testing.T) {
			r := newRig(t)
			r.refused("say which, box-", slices.Concat(k.args, []string{"docs"}, k.more)...)
			r.only()
			r.in = strings.NewReader("\x1d")
			r.must("", slices.Concat(k.args, []string{"box-b/docs"}, k.more)...)
			r.only(k.want)
			r.refused("no session box-b/nothing", slices.Concat(k.args, []string{"box-b/nothing"}, k.more)...)
			r.only()
		})
	}
}

func TestAHostMayBeLeftOutWhereOneHasTheName(t *testing.T) {
	r := newRig(t)
	r.must("told box-b/infra", "tell", "infra", "hello")
	r.only("POST /v1/desk/infra/tell")
	r.must("stopped box-b/infra", "stop", "nice infra") // by its label
	r.only("DELETE /v1/desk/infra")
	r.a.Close() // it may have one of that name too
	r.refused("box-a did not answer", "stop", "docs")
	r.only()
	r.must("stopped box-b/docs", "stop", "box-b/docs")
	r.refused("box-a is off", "stop", "box-a/docs")
}

func TestPeekPrintsNoControlCharacters(t *testing.T) {
	r := newRig(t)
	if out, err := r.do("peek", "box-b/docs"); err != nil || out != "red\nlast line\n" {
		t.Errorf("%v %q", err, out)
	}
	r.z.fails = http.MethodDelete
	if _, err := r.do("stop", "box-b/docs"); err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("%q", err)
	}
}

func TestNew(t *testing.T) {
	r := newRig(t)
	r.refused("--host box-", "new", "~/code")
	r.only()
	r.must("started box-b/made", "new", "~/code", "--host", "box-b")
	r.only(`POST /v1/desk {"name":"","dir":"~/code","command":"claude"}`)
	r.must("started box-b/x", "new", "--host", "box-b", "--name", "x", "--branch", "topic", "--shell", "~/code")
	r.only(`POST /v1/desk {"name":"x","dir":"~/code","command":"shell","branch":"topic"}`)
	r.refused("one folder", "new", "--host", "box-b")
	r.refused("one folder", "new", "--host", "box-b", "--shell", "--command", "top", "~/code")
	r.only()
}

func TestAnArchivedSessionComesBack(t *testing.T) {
	r := newRig(t)
	r.refused("no Claude Code session", "archive", "box-b/infra")
	r.only()
	r.must("new --resume box-b/docs", "archive", "box-b/docs")
	r.only("DELETE /v1/desk/docs")
	r.must("box-b/docs", "archive")
	r.refused("no archived session box-a/docs", "new", "--resume", "box-a/docs")
	r.must("started box-b/docs", "new", "--resume", "docs")
	r.only(fmt.Sprintf(`POST /v1/desk {"name":"docs","dir":"/home/op/docs","command":"claude --model opus --resume %s"}`, claudeB))
	r.must("nothing is archived", "archive")
}

func TestAnArchiveThatFails(t *testing.T) {
	r := newRig(t)
	r.z.fails = http.MethodDelete
	r.refused("not known to have ended", "archive", "box-b/docs")
	r.only("DELETE /v1/desk/docs")
	r.refused("it runs already, as box-b/docs", "new", "--resume", "box-b/docs")
	r.only()
	h, _ := r.b.Find("box-b")
	p, _ := r.b.StateFile(h.ID, archiveFile)
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.refused("box-b/docs goes on", "archive", "box-b/docs")
	r.only()
	if b, _ := os.ReadFile(p); string(b) != "not json" {
		t.Error("notes that cannot be read were written over")
	}
}

func TestResumeLine(t *testing.T) {
	for in, want := range map[string]string{
		"claude":                                 "claude --resume ID",
		"claude --model opus":                    "claude --model opus --resume ID",
		"claude --resume x --model opus -c":      "claude --model opus --resume ID",
		"claude --session-id=x --fork-session":   "claude --resume ID",
		"claude -r --model opus":                 "claude --model opus --resume ID",
		"claude --append-system-prompt 'a -r b'": "claude --resume ID",
		"shell":                                  "claude --resume ID",
	} {
		if got := resumeLine(in, "ID"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
