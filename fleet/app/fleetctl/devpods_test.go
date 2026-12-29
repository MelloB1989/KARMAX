package fleetctl

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

const podChat = "agent-0123456789abcdef01234567"

// podFleet is as much of docs/DEVPODS.md as a chat in the terminal needs.
type podFleet struct {
	mu     sync.Mutex
	reqs   []string
	state  devpods.State
	noStop bool
	out    chan string // the stream
}

func (f *podFleet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1/chat/sessions/"+podChat)
	f.mu.Lock()
	if what != "GET /stream" && r.Method != "GET" {
		b, _ := io.ReadAll(r.Body)
		f.reqs = append(f.reqs, what+" "+string(b))
	}
	state, noStop := f.state, f.noStop
	f.mu.Unlock()
	session, _ := json.Marshal(devpods.Session{ID: podChat, Status: "idle", Devpod: &state})
	switch what {
	case "GET /v1/chat/profiles":
		io.WriteString(w, `{"profiles":[{"name":"help"},{"name":"dev","devpod":true}],"ids":true}`)
	case "POST /v1/chat/sessions", "GET ":
		w.Write(session)
	case "GET /messages":
		io.WriteString(w, `{"messages":[{"id":"1","role":"user","text":"earlier"},{"id":"2","role":"assistant","text":"it was so"}],"cursor":"2"}`)
	case "POST /stop":
		if noStop {
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"not found"}`)
			return
		}
		io.WriteString(w, `{"ok":true,"stopped":true}`)
	case "GET /stream":
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case e := <-f.out:
				io.WriteString(w, e)
				w.(http.Flusher).Flush()
			}
		}
	default:
		io.WriteString(w, `{"ok":true}`)
	}
}

func (f *podFleet) send(name, data string) { f.out <- "event: " + name + "\ndata: " + data + "\n\n" }

func (f *podFleet) had() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.reqs, "\n")
}

// podScreen is what the terminal was given.
type podScreen struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *podScreen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *podScreen) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func waitText(t *testing.T, from func() string, want string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !strings.Contains(from(), want); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited in vain for %q in:\n%s", want, from())
		}
	}
}

func podTerminal(t *testing.T, f *podFleet, o devpods.Options) (*podTerm, *podScreen, io.Writer) {
	srv := httptest.NewServer(f)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	r, w := io.Pipe()
	out := &podScreen{}
	term := &podTerm{c: &devpods.Client{Base: srv.URL}, in: bufio.NewReader(r), out: out, dir: t.TempDir(), sig: make(chan os.Signal, 2)}
	o.Dir = filepath.Join(term.dir, "devpods")
	o.Confirm = term.confirm
	term.opt = o
	return term, out, w
}

func TestDevpodsOpen(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.None}, out: make(chan string, 99)}
	soon := time.Now().Add(time.Hour)
	term, out, in := podTerminal(t, f, devpods.Options{Access: []devpods.Offered{{Kind: devpods.AWS, Name: "prod", Ask: true}},
		Kinds: map[string]devpods.Kind{devpods.AWS: func(context.Context, devpods.Offered) (devpods.Answer, error) {
			return devpods.Answer{Expires: &soon, Values: map[string]string{"access_key_id": "k", "secret_access_key": "made-up", "session_token": "t"}}, nil
		}}})
	over := make(chan error, 1)
	go func() { over <- term.run("example/shop") }()
	fmt.Fprintln(in, "fix it")
	waitText(t, f.had, "PUT /access")
	if had := f.had(); !strings.Contains(had, `"profile":"dev"`) || !strings.Contains(had, `Work in the repository example/shop`) || !strings.Contains(had, `\n\nfix it"`) {
		t.Errorf("the start: %s", had)
	}

	f.send("message", `{"id":"1","role":"user","text":"Work in the repository example/shop: clone it first if it is not here.\n\nfix it"}`)
	f.send("status", `{"status":"starting","devpod":{"state":"starting"}}`)
	f.send("tool", `{"id":"t1","tool":"Bash","text":"{}","state":"running","call":{"id":"t1","name":"Bash","title":"go test","state":"started"}}`)
	f.send("tool", `{"id":"t1","tool":"Bash","text":"{}","state":"done","call":{"id":"t1","name":"Bash","title":"go test","state":"failed"}}`)
	f.send("delta", `{"id":"answer-1","text":"It is \u001b]0;title\u0007","new":true}`)
	f.send("delta", `{"id":"answer-1","text":"fixed"}`)
	f.send("message", `{"id":"answer-2","role":"assistant","text":"whole"}`)
	waitText(t, out.String, "whole\n")
	got := out.String()
	for _, want := range []string{"2 to 3 minutes", "· Bash go test\n", "· Bash failed: go test\n", "fixed\nwhole\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.ContainsAny(got, "\x1b\x07") || strings.Contains(got, "> Work in") {
		t.Errorf("shown:\n%q", got)
	}

	// A line for the chat, while a question is open, is no yes.
	f.send("access", `{"id":"ask-1","kind":"aws","name":"prod","until":"2099-01-02T03:06:05Z"}`)
	waitText(t, out.String, `Type "yes prod"`)
	fmt.Fprintln(in, "yes")
	waitText(t, f.had, `"text":"yes"`)
	if strings.Contains(f.had(), "made-up") {
		t.Fatal("handed over without a yes")
	}
	fmt.Fprintln(in, "yes prod")
	waitText(t, f.had, "POST /access/ask-1")
	if had := f.had(); !strings.Contains(had, "made-up") || strings.Contains(had, `"text":"yes prod"`) {
		t.Errorf("requests: %s", had)
	}
	f.send("access_over", `{"id":"ask-1","how":"answered"}`)
	waitText(t, out.String, "· aws prod: answered")

	term.sig <- os.Interrupt
	waitText(t, out.String, "Stopped.")
	term.sig <- os.Interrupt
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "--resume "+podChat) || strings.Contains(got, "made-up") {
		t.Errorf("shown:\n%s", got)
	}
}

func TestDevpodsResume(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.Lost, Backup: "sum-2"}, noStop: true, out: make(chan string, 99)}
	term, out, in := podTerminal(t, f, devpods.Options{Chat: podChat})
	over := make(chan error, 1)
	go func() { over <- term.run("") }()
	waitText(t, out.String, "> earlier\nit was so\n")
	fmt.Fprintln(in, "go on")
	waitText(t, out.String, "type /fresh")
	if strings.Contains(f.had(), "POST /messages") {
		t.Fatalf("sent: %s", f.had())
	}
	fmt.Fprintln(in, "/fresh")
	waitText(t, f.had, `"fresh":true`)
	term.sig <- os.Interrupt
	waitText(t, out.String, "cannot stop an answer")
	fmt.Fprintln(in, "/quit")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
}

func TestDevpodsAgree(t *testing.T) {
	dir := t.TempDir()
	ask := func(line string, access ...devpods.Offered) (string, error) {
		out := &podScreen{}
		term := &podTerm{in: bufio.NewReader(strings.NewReader(line)), out: out, dir: dir, opt: devpods.Options{Access: access}}
		err := term.agree()
		return out.String(), err
	}
	gh, dev := devpods.Offered{Kind: devpods.GitHub}, devpods.Offered{Kind: devpods.AWS, Name: "dev"}
	if _, err := ask(""); err != nil {
		t.Errorf("nothing is shared, and it asked: %v", err)
	}
	for _, no := range []string{"", "\n", "n\n"} {
		if _, err := ask(no, gh); err == nil {
			t.Errorf("%q was a yes", no)
		}
	}
	if text, err := ask("y\n", gh); err != nil || strings.Count(text, "\n") != 4 || !strings.Contains(text, "ask this machine for: github.") {
		t.Errorf("%v:\n%s", err, text)
	}
	if text, err := ask("", gh); err != nil || text != "" {
		t.Errorf("asked twice: %v", err)
	}
	if _, err := ask("", gh, dev); err == nil {
		t.Error("more was shared without asking")
	}
	if i, err := os.Stat(filepath.Join(dir, agreedFile)); err != nil || runtime.GOOS != "windows" && i.Mode().Perm() != 0o600 {
		t.Errorf("%v", err)
	}
}

func TestDevpodsLsAndEnd(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/devpods": `{"devpods":[{"chat":"agent-01ab","owner":"ada@example.com","state":"running","account":"acct-1","use":41.6,"since":"2026-01-02T03:04:05Z","last":"2026-01-02T03:04:05Z"},
		{"chat":"agent-02ab","owner":"bob@example.com","state":"starting","account":"","since":"2026-01-02T03:04:05Z","last":"2026-01-02T03:04:05Z"}],"waiting":1}`}}
	out, err := fleetctl(t, f, "devpods", "ls")
	if err != nil || !strings.Contains(out, "ada@example.com") || !strings.Contains(out, "42%") || !strings.Contains(out, "1 waiting") {
		t.Errorf("%v\n%s", err, out)
	}
	if _, err := fleetctl(t, f, "devpods", "end", "agent-01ab"); err != nil || !strings.HasPrefix(f.reqs[1], "DELETE /v1/chat/sessions/agent-01ab ") {
		t.Errorf("%v, %v", err, f.reqs)
	}
	for _, bad := range [][]string{{}, {"end"}, {"end", "../x"}, {"open", "--aws", "a", "--no-aws"}, {"open", "--repo", "a b"}, {"open", "--repo", "a/b", "--resume", "agent-1"}} {
		if _, err := fleetctl(t, f, append([]string{"devpods"}, bad...)...); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if len(f.reqs) != 2 {
		t.Errorf("requests: %q", f.reqs)
	}
}

// The whole command, from its flags to leaving, as a person has it.
func TestDevpodsCommand(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.None}, out: make(chan string, 9)}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer srv.CloseClientConnections()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_STATE_HOME": home, "FLEETD_URL": srv.URL, "FLEET_TOKEN": "made-up",
		"FLEET_NAME": "", "FLEET_AGENT": "", "FLEET_AGENT_KEY": "", "FLEET_SESSION": "", "CLAUDE_CODE_SESSION_ID": "", "FLEET_CONFIG": home + "/none.yaml"} {
		t.Setenv(k, v)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old; r.Close() }()
	over := make(chan error, 1)
	go func() {
		over <- run("devpods", []string{"open", "--repo", "example/shop", "--no-github", "--no-aws"})
	}()
	fmt.Fprintln(w, "hello")
	waitText(t, f.had, `PUT /access {"access":[]}`)
	fmt.Fprintln(w, "/quit")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	w.Close()
	if had := f.had(); !strings.Contains(had, `example/shop`) || !strings.Contains(had, "hello") {
		t.Errorf("requests: %s", had)
	}
}
