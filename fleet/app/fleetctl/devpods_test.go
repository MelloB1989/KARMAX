package fleetctl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	record string      // of what the person's devpod was given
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
	case "GET /v1/whoami":
		io.WriteString(w, `{"name":"ada@example.com"}`)
	case "GET /v1/chat/sessions":
		io.WriteString(w, `{"sessions":[
			{"id":"agent-aa","title":"older","owner":"ada@example.com","status":"asleep","devpod":{"state":"gone"},"last":{"text":"x","time":"2026-01-02T03:04:05Z"}},
			{"id":"agent-bb","title":"not hers","owner":"bob@example.com","status":"idle","devpod":{"state":"running"}},
			{"id":"agent-cc","title":"no devpod","owner":"ada@example.com","status":"idle"},
			{"id":"agent-dd","title":"over","owner":"ada@example.com","status":"ended","devpod":{"state":"gone"}},
			{"id":"`+podChat+`","title":"newer","owner":"Ada@example.com","status":"idle","devpod":{"state":"running"},"last":{"text":"y","time":"2026-02-02T03:04:05Z"}}]}`)
	case "DELETE /v1/chat/sessions/agent-bb", "DELETE /v1/chat/sessions/agent-none", "DELETE /v1/devpods/nobody@example.com":
		w.WriteHeader(404)
		io.WriteString(w, `{"error":"no such session"}`)
	case "POST /v1/chat/sessions", "GET ":
		w.Write(session)
	case "GET /messages":
		io.WriteString(w, `{"messages":[{"id":"1","role":"user","text":"earlier"},{"id":"2","role":"assistant","text":"it was so"}],"cursor":"2"}`)
	case "GET /access":
		io.WriteString(w, `{"client":true,"offer":{"access":[]},"open":[],"record":[`+f.record+`]}`)
	case "DELETE /access":
		how := "wiped"
		if noStop {
			how = "ordered"
		}
		io.WriteString(w, `{"how":"`+how+`"}`)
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

	fmt.Fprintln(in, "/wipe")
	waitText(t, out.String, "Wiped for all of your chats: ")
	term.sig <- os.Interrupt
	waitText(t, out.String, "Stopped.")
	term.sig <- os.Interrupt
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "--resume "+podChat) || !strings.Contains(got, "Your other chats go on") || strings.Contains(got, "made-up") || strings.Contains(got, "already in your devpod") {
		t.Errorf("shown:\n%s", got)
	}
}

func TestDevpodsResume(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.Lost, Backup: "sum-2"}, noStop: true, out: make(chan string, 99),
		record: `{"how":"answered","kind":"github","until":"2099-01-02T03:04:05Z"},{"how":"answered","kind":"aws","name":"dev","until":"2099-01-02T03:04:05Z"}`}
	term, out, in := podTerminal(t, f, devpods.Options{Chat: podChat})
	over := make(chan error, 1)
	go func() { over <- term.run("") }()
	waitText(t, out.String, "> earlier\nit was so\n")
	waitText(t, out.String, "uses your github, aws dev access, already in your devpod")
	fmt.Fprintln(in, "go on")
	waitText(t, out.String, "type /fresh")
	if strings.Contains(f.had(), "POST /messages") {
		t.Fatalf("sent: %s", f.had())
	}
	fmt.Fprintln(in, "/fresh")
	waitText(t, f.had, `"fresh":true`)
	term.sig <- os.Interrupt
	waitText(t, out.String, "cannot stop an answer")
	fmt.Fprintln(in, "/wipe")
	waitText(t, out.String, "Ordered for all of your chats, not done yet")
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
	if text, err := ask("y\n", gh); err != nil || strings.Count(text, "\n") != 4 || !strings.Contains(text, "all of your chats share") || !strings.Contains(text, "ask this machine for: github.") {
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
	r2, w2, err := os.Pipe() // the first chat still reads the other one
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	os.Stdin = r2
	fmt.Fprint(w2, "9\n") // --resume alone asks which
	w2.Close()
	if err := run("devpods", []string{"open", "--resume", "--no-github", "--no-aws"}); err == nil || !strings.Contains(err.Error(), "no chat was chosen") {
		t.Errorf("--resume alone: %v", err)
	}
	if had := f.had(); !strings.Contains(had, `example/shop`) || !strings.Contains(had, "hello") {
		t.Errorf("requests: %s", had)
	}
}

func TestDevpodsWhich(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.Running}, out: make(chan string, 9)}
	for line, want := range map[string]string{"1\n": podChat, "2\n": "agent-aa", "3\n": "", "": "", "x\n": ""} {
		term, out, _ := podTerminal(t, f, devpods.Options{})
		term.in = bufio.NewReader(strings.NewReader(line))
		got, err := term.which(t.Context())
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", line, got, err)
		}
		if s := out.String(); !strings.Contains(s, "newer") || strings.Contains(s, "not hers") || strings.Contains(s, "no devpod") || strings.Contains(s, "over") {
			t.Errorf("shown:\n%s", s)
		}
	}
}

func TestDevpodsWhichSaysWhenABackupGoes(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.Running}, out: make(chan string, 9)}
	for days, want := range map[int]bool{-25: true, -20: false} {
		term, out, _ := podTerminal(t, f, devpods.Options{})
		term.in = bufio.NewReader(strings.NewReader("2\n"))
		at, file := time.Now().AddDate(0, 0, days), filepath.Join(term.opt.Dir, "agent-aa", "backup.tar.gz")
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, nil, 0o600), os.Chtimes(file, at, at)); err != nil {
			t.Fatal(err)
		}
		if _, err := term.which(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s := out.String(); strings.Count(s, "is removed after") != map[bool]int{true: 1}[want] {
			t.Errorf("%d days:\n%s", days, s)
		}
	}
}

func TestDevpodsQuestion(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.Running}, out: make(chan string, 99)}
	term, out, in := podTerminal(t, f, devpods.Options{Chat: podChat})
	over := make(chan error, 1)
	go func() { over <- term.run("") }()
	two := `{"id":"q-1","questions":[{"text":"Which one?","options":[{"label":"Blue","about":"as the logo"},{"label":"Red"}]},{"text":"With what?","multi":true,"options":[{"label":"Cheese"},{"label":"Basil"},{"label":"Nuts"}]}]}`
	f.send("message", `{"id":"3","role":"assistant","text":"Well. IN PLAIN WORDS","said":"Well.","question":`+two+`}`)
	f.send("question", two)
	waitText(t, out.String, "or your own words.\n")
	if s := out.String(); !strings.Contains(s, "Well.\n? Which one?\n  1  Blue: as the logo\n  2  Red\n") || strings.Contains(s, "PLAIN") || strings.Contains(s, "With what") {
		t.Errorf("shown:\n%s", s)
	}
	fmt.Fprintln(in, "7")
	waitText(t, out.String, "no such choice")
	fmt.Fprintln(in, "2")
	waitText(t, out.String, "With what?")
	f.send("question", two) // as after a reconnect: what was chosen stays
	fmt.Fprintln(in, "1, 3")
	waitText(t, f.had, `POST /answer {"answers":[{"choices":["Red"]},{"choices":["Cheese","Nuts"]}],"question":"q-1"}`)
	f.send("question", `{"id":"q-1","answered":true,"by":{"name":"Ada Example"},"answer":"Red; Cheese, Nuts"}`)
	f.send("message", `{"id":"4","role":"user","text":"Red","answers":"q-1"}`)
	waitText(t, out.String, "· answered: Red; Cheese, Nuts (Ada Example)")

	one := func(id string) string {
		return `{"id":"` + id + `","questions":[{"text":"Now ` + id + `?","options":[{"label":"Yes"}]}]}`
	}
	f.send("question", one("q-2"))
	waitText(t, out.String, "Now q-2?")
	fmt.Fprintln(in, "take 2 of them")
	waitText(t, f.had, `{"answers":[{"text":"take 2 of them"}],"question":"q-2"}`)
	f.send("question", one("q-3")) // answered by somebody else: the next line is a message again
	f.send("question", `{"id":"q-3","closed":true}`)
	waitText(t, out.String, "the question is over")
	fmt.Fprintln(in, "1")
	waitText(t, f.had, `POST /messages {"id":`)
	fmt.Fprintln(in, "/quit")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "> Red") {
		t.Errorf("shown twice:\n%s", out.String())
	}
}

func TestDevpodsEndOfAnother(t *testing.T) {
	f := &podFleet{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	c := &devpods.Client{Base: srv.URL}
	if err := devpodsEnd(t.Context(), c, "bob+x@example.com"); err != nil || f.had() != "DELETE /v1/devpods/bob+x@example.com " {
		t.Errorf("%v: %s", err, f.had())
	}
	if err := devpodsEnd(t.Context(), c, "nobody@example.com"); err == nil {
		t.Error("nothing was destroyed, and it says so")
	}
	if err := devpodsEnd(t.Context(), c, "agent-bb"); err == nil || !strings.Contains(err.Error(), "end LOGIN") || strings.Contains(f.had(), "/v1/devpods/agent-bb") {
		t.Errorf("%v: %s", err, f.had())
	}
	if err := devpodsEnd(t.Context(), c, podChat); err != nil || strings.Contains(f.had(), "/v1/devpods/"+podChat) {
		t.Errorf("%v: %s", err, f.had())
	}
}

func TestDevpodsHeld(t *testing.T) {
	now := time.Now()
	later, before := now.Add(time.Hour), now.Add(-time.Minute)
	had := func(kind, name string, until *time.Time) devpods.Record {
		return devpods.Record{How: devpods.Answered, Kind: kind, Name: name, Until: until}
	}
	gh, dev := had("github", "", &later), had("aws", "dev", &later)
	for _, c := range []struct {
		want   string
		record []devpods.Record
	}{
		{"", nil},
		{"github, aws dev", []devpods.Record{gh, dev, gh}},
		{"", []devpods.Record{had("github", "", &before), had("aws", "dev", nil), {How: devpods.Refused, Kind: "aws", Name: "prod", Until: &later}}},
		{"github", []devpods.Record{gh, {How: devpods.Wiped}, dev}},
	} {
		if got := strings.Join(held(c.record, now), ", "); got != c.want {
			t.Errorf("%q, not %q", got, c.want)
		}
	}
}

func TestDevpodsGoogle(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.None}, out: make(chan string, 9)}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer srv.CloseClientConnections()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_STATE_HOME": home, "FLEETD_URL": srv.URL, "FLEET_TOKEN": "made-up",
		"FLEET_NAME": "", "FLEET_AGENT": "", "FLEET_AGENT_KEY": "", "FLEET_SESSION": "", "CLAUDE_CODE_SESSION_ID": "", "FLEET_CONFIG": home + "/none.yaml"} {
		t.Setenv(k, v)
	}
	if err := run("devpods", []string{"open", "--google", " "}); err == nil || !strings.Contains(err.Error(), "--google") {
		t.Errorf("an empty --google: %v", err)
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
		over <- run("devpods", []string{"open", "--repo", "example/shop", "--no-github", "--no-aws", "--google", "made-up-sign-in --json"})
	}()
	fmt.Fprintln(w, "y") // to share it
	fmt.Fprintln(w, "hello")
	waitText(t, f.had, `PUT /access {"access":[{"kind":"google","set":{"drive":"read"}}]}`)
	fmt.Fprintln(w, "/quit")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	w.Close()

	// The kind runs the command as it is, without a shell, and reads what it prints.
	if runtime.GOOS == "windows" {
		return
	}
	bin := t.TempDir()
	said := filepath.Join(bin, "said")
	if err := os.WriteFile(filepath.Join(bin, "made-up-sign-in"), []byte("#!/bin/sh\necho \"$*\" > "+said+"\necho '{\"client_id\":\"x\"}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	_, err = googleKind([]string{"made-up-sign-in", "--json", "$HOME"})(t.Context(), devpods.Offered{Kind: devpods.Google, Set: map[string]string{"drive": "read"}})
	if err == nil || !strings.Contains(err.Error(), "is not complete") {
		t.Errorf("%v", err)
	}
	if b, _ := os.ReadFile(said); string(b) != "--json $HOME\n" {
		t.Errorf("the command was given %q", b)
	}
}

func TestDevpodsGoogleAlso(t *testing.T) {
	f := &podFleet{state: devpods.State{State: devpods.None}, out: make(chan string, 9)}
	srv := httptest.NewServer(f)
	defer srv.Close()
	defer srv.CloseClientConnections()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_STATE_HOME": home, "FLEETD_URL": srv.URL, "FLEET_TOKEN": "made-up",
		"FLEET_NAME": "", "FLEET_AGENT": "", "FLEET_AGENT_KEY": "", "FLEET_SESSION": "", "CLAUDE_CODE_SESSION_ID": "", "FLEET_CONFIG": home + "/none.yaml"} {
		t.Setenv(k, v)
	}
	for _, c := range []struct{ args, want string }{
		{"--google-also mail", "needs --google"},
		{"--google x --google-also photos", "none of chat, calendar and mail"},
		{"--google x --google-also mail,send", "none of chat, calendar and mail"},
	} {
		if err := run("devpods", append([]string{"open"}, strings.Fields(c.args)...)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.args, err)
		}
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
		over <- run("devpods", []string{"open", "--repo", "example/shop", "--no-github", "--no-aws", "--google", "made-up-sign-in", "--google-also", "calendar,mail"})
	}()
	fmt.Fprintln(w, "y") // to share it
	fmt.Fprintln(w, "hello")
	waitText(t, f.had, `PUT /access {"access":[{"kind":"google","set":{"calendar":"read","drive":"read","mail":"read"}}]}`)
	fmt.Fprintln(w, "/quit")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	w.Close()
	if got := shared([]devpods.Offered{{Kind: devpods.Google, Set: map[string]string{"mail": "read", "drive": "read"}}}); !slices.Equal(got, []string{"google drive:read mail:read"}) {
		t.Errorf("what the person agrees to: %v", got)
	}
}
