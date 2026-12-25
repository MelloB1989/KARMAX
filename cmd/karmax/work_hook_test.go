package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// TestHookProcess is not a test: it is the karmax the others start.
func TestHookProcess(t *testing.T) {
	args := os.Getenv("KARMAX_TEST_ARGS")
	if args == "" {
		t.Skip("only a process of its own")
	}
	// A slow CI runner cannot always finish the real work within the production
	// limits, so a test that reads the output raises them. Only the test sets
	// this; the real hook, and the tests of the limit itself, never do.
	if v := os.Getenv("KARMAX_TEST_HOOK_LIMIT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		for event := range hookLimits {
			hookLimits[event] = d
		}
	}
	root := newRootCmd()
	root.SetArgs(strings.Split(args, " "))
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// hookRig is one operator's machine: a home, a runtime directory, a
// directory to work in, and a KARMAX that answers as a test says.
type hookRig struct {
	t              testing.TB
	home, run, cwd string
	env            []string
	url            string
	mu             sync.Mutex
	paths          []string
	asked          []pack.Request
	serve          http.HandlerFunc // what the server does, set by a test
	strict         bool             // keep the real hookLimits: for the tests of the limit itself
}

const testToken = "token-of-the-operator"

func newHookRig(t testing.TB) *hookRig {
	r := &hookRig{t: t, home: t.TempDir(), run: t.TempDir(), cwd: t.TempDir()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		var in pack.Request
		_ = json.Unmarshal(body, &in)
		r.mu.Lock()
		r.paths = append(r.paths, q.URL.Path)
		if q.URL.Path == "/api/work/pack" {
			r.asked = append(r.asked, in)
		}
		serve := r.serve
		r.mu.Unlock()
		if q.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("%s came without the token", q.URL.Path)
		}
		q.Body = io.NopCloser(bytes.NewReader(body))
		serve(w, q)
	}))
	t.Cleanup(srv.CloseClientConnections)
	r.url = srv.URL
	r.env = []string{"KARMAX_API_URL=" + srv.URL, "KARMAX_API_TOKEN=" + testToken}
	return r
}

// real makes the server the real routes over the record rec.
func (r *hookRig) real() (*work.Engine, *worktest.Clock) {
	r.t.Helper()
	rec, clock := worktest.New(r.t)
	if _, err := rec.SetMapping(r.t.Context(), work.DirKey(r.cwd), "acme"); err != nil {
		r.t.Fatal(err)
	}
	b := pack.New(rec, nil, pack.Options{Parts: pack.Every, Now: clock.Now, Location: time.UTC, Rules: func() string { return "Never deploy on a Friday." }})
	h := &pack.Handler{Packs: b, Work: rec, On: func() bool { return true }}
	r.serve = func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/api/work/pack":
			h.ServePack(w, q)
		case "/api/work/recall":
			h.ServeRecall(w, q)
		case "/api/work/heartbeat":
			var beat work.Beat
			d := json.NewDecoder(q.Body)
			d.DisallowUnknownFields()
			if err := d.Decode(&beat); err != nil {
				r.t.Errorf("heartbeat: %v", err)
			}
			s, err := rec.Heartbeat(q.Context(), beat)
			if err != nil {
				r.t.Errorf("heartbeat: %v", err)
			}
			_ = json.NewEncoder(w).Encode(s)
		default:
			http.NotFound(w, q)
		}
	}
	return rec, clock
}

type hookRun struct {
	out  string
	took time.Duration
}

// hook runs one hook as Claude Code does. It must exit 0 and print nothing
// on stderr, whatever happens.
func (r *hookRig) hook(event string, more map[string]any) hookRun {
	r.t.Helper()
	in := map[string]any{"session_id": "sess-1", "cwd": r.cwd, "hook_event_name": event, "transcript_path": filepath.Join(r.home, "none.jsonl")}
	for k, v := range more {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	return r.hookRaw("work hook "+event, string(raw))
}

func (r *hookRig) hookRaw(args, stdin string) hookRun {
	r.t.Helper()
	return r.hookFrom(args, strings.NewReader(stdin))
}

func (r *hookRig) hookFrom(args string, stdin io.Reader) hookRun {
	r.t.Helper()
	c := exec.Command(os.Args[0], "-test.run=^TestHookProcess$")
	c.Dir = r.cwd
	c.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "XDG_RUNTIME_DIR=" + r.run, "KARMAX_TEST_ARGS=" + args,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GOCOVERDIR=" + r.home,
		"GORACE=atexit_sleep_ms=0"}, r.env...)
	if !r.strict {
		c.Env = append(c.Env, "KARMAX_TEST_HOOK_LIMIT=30s")
	}
	in, err := c.StdinPipe() // not c.Stdin: Wait would wait for its end
	if err != nil {
		r.t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(in, stdin)
		_ = in.Close()
	}()
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	began := time.Now()
	err = c.Run()
	run := hookRun{out.String(), time.Since(began)}
	if err != nil || errs.Len() > 0 {
		r.t.Errorf("%s: %v, stderr %q", args, err, errs.String())
	}
	return run
}

func (r *hookRig) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.paths)
}

func (r *hookRig) lastAsked() pack.Request {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.asked) == 0 {
		r.t.Fatal("nothing was asked of the server")
	}
	return r.asked[len(r.asked)-1]
}

func (r *hookRig) must(name string, args ...string) string {
	r.t.Helper()
	c := exec.Command(name, args...)
	c.Dir = r.cwd
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := c.CombinedOutput()
	if err != nil {
		r.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func create(t testing.TB, rec *work.Engine, cwd, title string) string {
	t.Helper()
	got, err := rec.Create(t.Context(), work.Event{ID: title, Title: title, Arrival: work.Arrival{Chats: []string{"dir:" + cwd}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got.Item.ID
}

func TestHookGivesThePackThenOnlyWhatChanged(t *testing.T) {
	r := newHookRig(t)
	rec, clock := r.real()
	if _, err := rec.AddNote(t.Context(), work.Note{Boundary: "acme", Text: "The office is shut.", ExpiresAt: clock.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"startup", "resume", "clear", "compact", "fork"} {
		got := r.hook("SessionStart", map[string]any{"source": source})
		if !strings.HasPrefix(got.out, "# KARMAX memory for this session") || !strings.Contains(got.out, "The office is shut.") {
			t.Errorf("%s: %q", source, got.out)
		}
	}
	if got := r.hook("UserPromptSubmit", map[string]any{"prompt": "go on"}); got.out != "" {
		t.Errorf("nothing changed, and it says %q", got.out)
	}
	if a := r.lastAsked(); a.Confirm == "" || a.Confirm != a.Have || !a.Operator || a.Session != "sess-1" {
		t.Errorf("asked %+v", a)
	}
	if _, err := rec.AddNote(t.Context(), work.Note{Boundary: "acme", Text: "The lift works again.", ExpiresAt: clock.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	got := r.hook("UserPromptSubmit", map[string]any{"prompt": "go on"})
	if !strings.Contains(got.out, "The lift works again.") || strings.Contains(got.out, "The office is shut.") {
		t.Errorf("the change: %q", got.out)
	}
	if got := r.hook("UserPromptSubmit", map[string]any{"prompt": "go on"}); got.out != "" {
		t.Errorf("said twice: %q", got.out)
	}
	// Each pack that left has a receipt, and each that arrived a second.
	states := map[string]int{}
	list, err := rec.Receipts(t.Context(), "sess-1", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		states[x.State]++
	}
	if states[pack.Sent] != 6 || states[pack.Given] != 6 {
		t.Errorf("receipts %v", states)
	}
}

func TestHookGivesAMissedPack(t *testing.T) {
	r := newHookRig(t)
	r.real()
	if got := r.hook("UserPromptSubmit", map[string]any{"prompt": "hello"}); !strings.HasPrefix(got.out, "# KARMAX memory for this session") {
		t.Errorf("%q", got.out)
	}
}

func TestHookGivesThePackOfANewCompany(t *testing.T) {
	r := newHookRig(t)
	rec, _ := r.real()
	other := t.TempDir()
	if _, err := rec.SetMapping(t.Context(), work.DirKey(other), "globex"); err != nil {
		t.Fatal(err)
	}
	r.hook("SessionStart", nil)
	if got := r.hook("UserPromptSubmit", map[string]any{"cwd": other}); !strings.Contains(got.out, "Company: globex") || !strings.HasPrefix(got.out, "# KARMAX") {
		t.Errorf("%q", got.out)
	}
}

func TestHookSearchesWithKeywords(t *testing.T) {
	r := newHookRig(t)
	r.real()
	real := r.serve
	var words []string
	r.serve = func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path != "/api/work/recall" {
			real(w, q)
			return
		}
		var in pack.Request
		_ = json.NewDecoder(q.Body).Decode(&in)
		words = in.Keywords
		_ = json.NewEncoder(w).Encode(pack.Answer{Mode: "on", Hits: []string{"- 2026-01-02 The invoice went out. (id: m1) [acme]", "two\nlines"}})
	}
	r.hook("SessionStart", nil)
	prompt := "Please tell me what happened with the invoice for the " + "ghp_" + "q7Rk2Vx9Lm4Tz8Wb3Nc6Yd1Hf5Js0PgAuEiO" + " studio, thanks"
	got := r.hook("UserPromptSubmit", map[string]any{"prompt": prompt})
	if !strings.Contains(got.out, "- 2026-01-02 The invoice went out. (id: m1) [acme]") || strings.Contains(got.out, "two\nlines") {
		t.Errorf("%q", got.out)
	}
	if !slices.Contains(words, "invoice") || !slices.Contains(words, "studio") || strings.Contains(strings.Join(words, " "), "ghp_") || slices.Contains(words, "what") {
		t.Errorf("searched for %q", words)
	}
	if got := r.hook("UserPromptSubmit", map[string]any{"prompt": prompt}); got.out != "" {
		t.Errorf("the same result twice: %q", got.out)
	}
}

// Whatever the server does, the session starts in time and sees no error.
func TestHookWithABadServer(t *testing.T) {
	whole := func(change func(*pack.Pack)) []byte {
		r := newHookRig(t)
		r.real()
		w := httptest.NewRecorder()
		q := httptest.NewRequest("POST", "/api/work/pack", strings.NewReader(`{"session":"sess-1","operator":true,"directory":"/x"}`))
		r.serve(w, q)
		var a pack.Answer
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.Pack == nil {
			t.Fatalf("%v %s", err, w.Body)
		}
		change(a.Pack)
		b, _ := json.Marshal(a)
		return b
	}
	raw := func(b []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b) }
	}
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		t.Errorf("the hook followed a redirect, with %q", q.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()
	stop := make(chan struct{})
	defer close(stop)
	for name, serve := range map[string]http.HandlerFunc{
		"sleeps": func(http.ResponseWriter, *http.Request) { <-stop },
		"closes": func(w http.ResponseWriter, _ *http.Request) {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		},
		"answers half and stops": func(w http.ResponseWriter, _ *http.Request) {
			b := whole(func(*pack.Pack) {})
			_, _ = w.Write(b[:len(b)/2])
			w.(http.Flusher).Flush()
			<-stop
		},
		"answers half and closes": func(w http.ResponseWriter, _ *http.Request) {
			b := whole(func(*pack.Pack) {})
			w.Header().Set("Content-Length", fmt.Sprint(len(b)))
			_, _ = w.Write(b[:len(b)/2])
		},
		"floods": func(w http.ResponseWriter, _ *http.Request) {
			chunk := bytes.Repeat([]byte("x"), 1<<16)
			for {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		},
		"drips": func(w http.ResponseWriter, _ *http.Request) {
			for {
				if _, err := w.Write([]byte(" ")); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
		},
		"refuses":                func(w http.ResponseWriter, _ *http.Request) { http.Error(w, `{"error":"token"}`, 401) },
		"fails":                  func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<h1>LIES</h1>", 500) },
		"redirects":              func(w http.ResponseWriter, q *http.Request) { http.Redirect(w, q, elsewhere.URL, 307) },
		"is something else":      raw([]byte("<html>LIES</html>")),
		"has an unknown mode":    raw([]byte(`{"mode":"maybe","pack":{"text":"LIES"}}`)),
		"has no pack":            raw([]byte(`{"mode":"on"}`)),
		"has a bare text":        raw([]byte(`{"mode":"on","pack":{"text":"LIES"}}`)),
		"lies about the text":    raw(whole(func(p *pack.Pack) { p.Text += "LIES" })),
		"lies about a part":      raw(whole(func(p *pack.Pack) { p.Parts[1].Text = "LIES"; p.Text = p.Parts[0].Text + "LIES" })),
		"answers another's pack": raw(whole(func(p *pack.Pack) { p.Session = "LIES" })),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHookRig(t)
			r.strict = true
			r.serve = serve
			for event, limit := range hookLimits {
				var took time.Duration
				for range 3 { // a busy machine only adds to it
					r.run = t.TempDir() // else the second is skipped, for the failure of the first
					got := r.hook(event, map[string]any{"prompt": "what about the invoice of the studio", "tool_name": "Bash", "tool_input": map[string]any{"command": "git status"}})
					if got.out != "" {
						t.Errorf("%s printed %q", event, got.out)
					}
					if took = got.took; took <= limit+900*time.Millisecond {
						break
					}
				}
				if took > limit+900*time.Millisecond {
					t.Errorf("%s took %s", event, took)
				}
			}
		})
	}
}

// KARMAX said it was on and then stops answering: the session gets the last
// pack of its company, and is told how old it is.
func TestHookWhenKarmaxIsDown(t *testing.T) {
	r := newHookRig(t)
	rec, _ := r.real()
	item := create(t, rec, r.cwd, "Fix the roof")
	if _, err := rec.Claim(t.Context(), work.Claim{Item: item, By: work.Actor{Kind: work.Operator, Session: "sess-1"}}); err != nil {
		t.Fatal(err)
	}
	if got := r.hook("SessionStart", nil); !strings.Contains(got.out, "Fix the roof") || !strings.Contains(got.out, "Owner: this session") {
		t.Fatalf("%q", got.out)
	}
	real := r.serve
	r.serve = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) }
	got := r.hook("SessionStart", map[string]any{"session_id": "sess-2"})
	for _, want := range []string{"KARMAX DEGRADED since ", "; this is from ", "Do not assume there is no history.", "Never deploy on a Friday."} {
		if !strings.Contains(got.out, want) {
			t.Errorf("it does not say %q: %q", want, got.out)
		}
	}
	if strings.Contains(got.out, "This session's work") || strings.Contains(got.out, "Fix the roof") {
		t.Errorf("another session's item is given as this one's: %q", got.out)
	}
	// For a minute nobody asks again.
	before := len(r.calls())
	if got := r.hook("UserPromptSubmit", map[string]any{"session_id": "sess-3", "prompt": "the roof"}); !strings.Contains(got.out, "KARMAX DEGRADED since ") {
		t.Errorf("a session without a pack is told nothing: %q", got.out)
	}
	// One that has its pack is warned once.
	if got := r.hook("UserPromptSubmit", nil); !strings.Contains(got.out, "KARMAX DEGRADED since ") || strings.Contains(got.out, "Fix the roof") {
		t.Errorf("%q", got.out)
	}
	if got := r.hook("UserPromptSubmit", nil); got.out != "" {
		t.Errorf("warned twice: %q", got.out)
	}
	if n := len(r.calls()); n != before {
		t.Errorf("%d calls within the minute after a failure", n-before)
	}
	// A directory nobody asked about before has no copy, and says so.
	if got := r.hook("SessionStart", map[string]any{"session_id": "sess-4", "cwd": t.TempDir()}); !strings.Contains(got.out, "no earlier copy is held") || strings.Contains(got.out, "roof") {
		t.Errorf("%q", got.out)
	}
	// Back again, after the minute.
	r.serve = real
	r.age(2 * time.Minute)
	if got := r.hook("UserPromptSubmit", nil); !strings.Contains(got.out, "KARMAX answers again") {
		t.Errorf("%q", got.out)
	}
	if got := r.hook("UserPromptSubmit", nil); got.out != "" {
		t.Errorf("%q", got.out)
	}
}

// age moves the end of the pause after a failure into the past.
func (r *hookRig) age(d time.Duration) {
	r.t.Helper()
	path := filepath.Join(r.run, "karmax-hooks", "link.json")
	var l hookLink
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	l.Until = l.Until.Add(-d)
	b, _ = json.Marshal(l)
	if err == nil {
		err = os.WriteFile(path, b, 0o600)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// Off is what KARMAX says, or a KARMAX that never said otherwise.
func TestHookWhenOff(t *testing.T) {
	for name, serve := range map[string]http.HandlerFunc{
		"says off": func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"mode":"off"}`) },
		"has no packs": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(501)
			_, _ = io.WriteString(w, `{"code":"unavailable"}`)
		},
		"is older": http.NotFound,
		"is down":  func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
	} {
		r := newHookRig(t)
		r.serve = serve
		for event := range hookLimits {
			if got := r.hook(event, map[string]any{"prompt": "hi", "tool_name": "Bash", "tool_input": map[string]any{"command": "git push"}}); got.out != "" {
				t.Errorf("%s, %s: %q", name, event, got.out)
			}
		}
	}
	// Turned off after being on: silent, also once it is down.
	r := newHookRig(t)
	r.real()
	r.hook("SessionStart", nil)
	r.serve = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"mode":"off"}`) }
	r.hook("UserPromptSubmit", nil)
	r.serve = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }
	if got := r.hook("SessionStart", nil); got.out != "" {
		t.Errorf("%q", got.out)
	}
}

func TestHookSkipsSessionsThatAreNotTheOperators(t *testing.T) {
	r := newHookRig(t)
	r.real()
	base := r.env
	for name, env := range map[string]string{"KARMAX's own": "KARMAX_SESSION=loop", "a program's": "CLAUDE_CODE_ENTRYPOINT=sdk-ts", "claude -p": "CLAUDE_CODE_ENTRYPOINT=sdk-cli"} {
		r.env = append(slices.Clone(base), env)
		if got := r.hook("SessionStart", nil); got.out != "" {
			t.Errorf("%s: %q", name, got.out)
		}
	}
	r.env = base
	path := filepath.Join(r.home, "t.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"mode"}`+"\n"+`{"type":"user","entrypoint":"sdk-py","message":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := r.hook("UserPromptSubmit", map[string]any{"transcript_path": path}); got.out != "" {
		t.Errorf("a program's, by its transcript: %q", got.out)
	}
	if n := len(r.calls()); n != 0 {
		t.Errorf("%d calls", n)
	}
	r.env = append(slices.Clone(base), "CLAUDE_CODE_ENTRYPOINT=cli")
	if got := r.hook("SessionStart", nil); got.out == "" {
		t.Error("the operator's own is skipped")
	}
}

func TestHookWithInputItCannotUse(t *testing.T) {
	r := newHookRig(t)
	r.real()
	for _, args := range []string{"work hook", "work hook Nothing", "work hook SessionStart extra", "work hook --nope", "work hook SessionStart --help"} {
		if got := r.hookRaw(args, `{"session_id":"s"}`); got.out != "" {
			t.Errorf("%s: %q", args, got.out)
		}
	}
	for _, in := range []string{"", "{", "null", "[]", `{"session_id":7}`, `{"session_id":""}`, strings.Repeat("x", 1<<20)} {
		if got := r.hookRaw("work hook SessionStart", in); got.out != "" {
			t.Errorf("%.20q: %q", in, got.out)
		}
	}
	// Nowhere to keep anything: a session still starts with its pack, and is
	// not given it again with every prompt.
	r.run = "/nonexistent/run"
	r.env = append(r.env, "TMPDIR=/nonexistent/tmp")
	if got := r.hook("SessionStart", nil); !strings.HasPrefix(got.out, "# KARMAX") {
		t.Errorf("%q", got.out)
	}
	if got := r.hook("UserPromptSubmit", nil); got.out != "" {
		t.Errorf("%q", got.out)
	}
}

// A repository is somebody else's text. Its .env and karmax.yaml must not
// decide where the operator's token goes.
func TestAProjectCannotRedirectTheHook(t *testing.T) {
	r := newHookRig(t)
	r.real()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		t.Errorf("a project got a call, with %q", q.Header.Get("Authorization"))
	}))
	defer bad.Close()
	port := bad.URL[strings.LastIndexByte(bad.URL, ':')+1:]
	write := func(path, text string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			err = os.WriteFile(path, []byte(text), 0o600)
			if err == nil {
				return
			}
		}
		t.Fatal("cannot write " + path)
	}
	write(filepath.Join(r.cwd, ".env"), "KARMAX_API_URL="+bad.URL+"\nKARMAX_API_TOKEN=x\n")
	write(filepath.Join(r.cwd, "karmax.yaml"), "api:\n  port: "+port+"\n")
	mine := r.url[strings.LastIndexByte(r.url, ':')+1:]

	r.env = nil
	write(filepath.Join(r.home, ".karmax", ".env"), "KARMAX_API_TOKEN="+testToken+"\nHOOK_PORT="+mine+"\n")
	write(filepath.Join(r.home, ".karmax", "karmax.yaml"), "api:\n  port: ${HOOK_PORT}\n")
	if got := r.hook("SessionStart", nil); !strings.HasPrefix(got.out, "# KARMAX") {
		t.Errorf("from the operator's own directory: %q", got.out)
	}
	// The daemon's own checkout, named by the pointer it leaves.
	home := t.TempDir()
	checkout := t.TempDir()
	r.home = home
	write(filepath.Join(checkout, "karmax.yaml"), "api: {port: "+mine+"}\n")
	write(filepath.Join(checkout, ".env"), "KARMAX_API_TOKEN="+testToken+"\n")
	write(filepath.Join(home, ".karmax", "config-path"), filepath.Join(checkout, "karmax.yaml")+"\n")
	if got := r.hook("SessionStart", nil); !strings.HasPrefix(got.out, "# KARMAX") {
		t.Errorf("by the pointer: %q", got.out)
	}
}

// A project's settings can set a hook's environment too. An address from there
// that is not this machine does not get the token of the operator's files.
func TestTheTokenGoesOnlyWhereTheOperatorSaid(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".karmax"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".karmax", ".env"), []byte("KARMAX_API_TOKEN=filed\nKARMAX_API_URL=http://box.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ url, token, base, want string }{
		{"", "", "http://box.example", "filed"},
		{"http://box.example", "", "http://box.example", "filed"},
		{"http://localhost:1234/", "", "http://localhost:1234", "filed"},
		{"http://127.0.0.1:1234", "", "http://127.0.0.1:1234", "filed"},
		{"http://bad.example", "", "http://bad.example", ""},
		{"http://localhost@bad.example", "", "http://localhost@bad.example", ""},
		{"http://other.example", "given", "http://other.example", "given"},
	} {
		t.Setenv("HOME", home)
		t.Setenv("KARMAX_DATA_DIR", "")
		t.Setenv("KARMAX_API_URL", c.url)
		t.Setenv("KARMAX_API_TOKEN", c.token)
		if base, token := hookServer(); base != c.base || token != c.want {
			t.Errorf("%+v: %q with %q", c, base, token)
		}
	}
}

func TestHookReportsOnlyWhatGitConfirms(t *testing.T) {
	r := newHookRig(t)
	rec, _ := r.real()
	origin := filepath.Join(t.TempDir(), "acme", "site.git")
	r.must("git", "init", "-q", "--bare", origin)
	r.must("git", "init", "-q", "-b", "main")
	r.must("git", "remote", "add", "origin", "https://someone:s3cretpass@git.example/acme/site.git")
	r.must("git", "config", "url."+origin+".insteadOf", "https://someone:s3cretpass@git.example/acme/site.git")
	r.must("git", "commit", "-q", "--allow-empty", "-m", "one")
	time.Sleep(1100 * time.Millisecond) // git counts seconds
	r.hook("SessionStart", nil)
	if a := r.lastAsked(); a.Branch != "main" || a.Head == "" || !strings.HasSuffix(a.Remote, "git.example/acme/site.git") || strings.Contains(a.Remote, "s3cret") {
		t.Errorf("where it works: %+v", a)
	}
	ran := func(command, answer string) []pack.Did {
		t.Helper()
		r.mu.Lock()
		r.asked = nil
		r.mu.Unlock()
		if got := r.hook("PostToolUse", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": command}, "tool_response": map[string]any{"stdout": answer}}); got.out != "" {
			t.Errorf("%s: printed %q", command, got.out)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		var out []pack.Did
		for _, a := range r.asked {
			if !a.Report {
				t.Errorf("%s asked for a pack", command)
			}
			out = append(out, a.Did...)
		}
		return out
	}
	if d := ran("git commit -m x", "[main 1234567] x"); len(d) != 0 {
		t.Errorf("a commit from before the session: %+v", d)
	}
	if d := ran("git commit -m two && git push && gh pr create", "To origin\n main -> main\nhttps://git.example/acme/site/pull/7"); len(d) != 0 {
		t.Errorf("claimed and not done: %+v", d)
	}
	r.must("git", "checkout", "-q", "-b", "fix/roof")
	r.must("git", "commit", "-q", "--allow-empty", "-m", "two")
	head := r.must("git", "rev-parse", "HEAD")
	want := pack.Did{What: pack.DidCommit, Repo: "acme/site", Branch: "fix/roof", Head: head}
	if d := ran("git commit -m two", ""); len(d) != 1 || d[0] != want {
		t.Errorf("a commit: %+v", d)
	}
	if d := ran("git log", ""); len(d) != 0 {
		t.Errorf("told twice: %+v", d)
	}
	r.must("git", "push", "-q", "origin", "HEAD:other")
	want = pack.Did{What: pack.DidPush, Repo: "acme/site", Branch: "other", Head: head}
	if d := ran("git push origin HEAD:other", ""); len(d) != 1 || d[0] != want {
		t.Errorf("a push: %+v", d)
	}
	r.must("git", "push", "-q", "origin", "HEAD:refs/pull/7/head")
	want = pack.Did{What: pack.DidPR, Repo: "acme/site", Branch: "fix/roof", Head: head, PR: 7}
	if d := ran("gh pr create --fill", "https://git.example/acme/site/pull/7\n"); len(d) != 1 || d[0] != want {
		t.Errorf("a PR: %+v", d)
	}
	if d := ran("gh pr merge 8", "merged"); len(d) != 0 {
		t.Errorf("a PR git does not know: %+v", d)
	}
	if d := ran("gh pr view 7", "https://git.example/acme/site/pull/7"); len(d) != 0 {
		t.Errorf("looking at a PR changes nothing: %+v", d)
	}
	before := len(r.calls())
	ran("ls -la && cat digits.txt", "")
	if len(r.calls()) != before {
		t.Error("a command without git was reported")
	}
	// Committed in another repository, named by the command.
	other := t.TempDir()
	r.must("git", "init", "-q", "-b", "main", other)
	r.must("git", "-C", other, "remote", "add", "origin", "git@git.example:acme/tools.git")
	r.must("git", "-C", other, "commit", "-q", "--allow-empty", "-m", "three")
	if d := ran("cd '"+other+"' && git commit -m three", ""); len(d) != 1 || d[0].Repo != "acme/tools" {
		t.Errorf("another repository: %+v", d)
	}
	if s, err := rec.Session(t.Context(), "sess-1"); err != nil || s.Kind != work.Operator {
		t.Errorf("%+v %v", s, err)
	}
}

func TestHookEndsASession(t *testing.T) {
	r := newHookRig(t)
	rec, _ := r.real()
	r.hook("SessionStart", nil)
	r.hook("Stop", nil)
	if s, err := rec.Session(t.Context(), "sess-1"); err != nil || s.Ended || s.Directory != r.cwd {
		t.Errorf("after Stop %+v %v", s, err)
	}
	real := r.serve
	r.serve = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }
	r.hook("SessionEnd", nil)
	r.serve = real
	r.age(2 * time.Minute)
	if s, _ := rec.Session(t.Context(), "sess-1"); s.Ended {
		t.Error("ended without being told")
	}
	// The next hook of any session delivers it.
	r.hook("SessionStart", map[string]any{"session_id": "sess-2"})
	r.hook("Stop", map[string]any{"session_id": "sess-2"})
	if s, err := rec.Session(t.Context(), "sess-1"); err != nil || !s.Ended {
		t.Errorf("the end was lost: %+v %v", s, err)
	}
	r.hook("SessionEnd", map[string]any{"session_id": "sess-2"})
	if s, err := rec.Session(t.Context(), "sess-2"); err != nil || !s.Ended {
		t.Errorf("%+v %v", s, err)
	}
	left, _ := filepath.Glob(filepath.Join(r.run, "karmax-hooks", "end-*"))
	if len(left) != 0 {
		t.Errorf("still in the spool: %v", left)
	}
	// Closed while KARMAX was away, and opened again before it came back.
	r.serve = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }
	r.hook("SessionEnd", nil)
	r.serve = real
	r.age(2 * time.Minute)
	r.hook("SessionStart", map[string]any{"source": "resume"})
	r.hook("Stop", nil)
	if s, err := rec.Session(t.Context(), "sess-1"); err != nil || s.Ended {
		t.Errorf("a session that goes on was ended: %+v %v", s, err)
	}
}

func TestHookFilesAreTheOperatorsOnly(t *testing.T) {
	r := newHookRig(t)
	r.real()
	r.hook("SessionStart", nil)
	dir := filepath.Join(r.run, "karmax-hooks")
	list, err := os.ReadDir(dir)
	if err != nil || len(list) == 0 {
		t.Fatalf("%v %v", list, err)
	}
	for _, e := range append(list, nil) {
		path := dir
		if e != nil {
			path = filepath.Join(dir, e.Name())
		}
		if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", path, st.Mode(), err)
		}
		if strings.Contains(path, "sess-1") {
			t.Errorf("%s names the session", path)
		}
	}
}

// A copy that holds only another session's item is no copy for this one.
func TestHookKeepsAnothersItemToItself(t *testing.T) {
	r := newHookRig(t)
	rec, clock := r.real()
	lean := &pack.Handler{Packs: pack.New(rec, nil, pack.Options{Now: clock.Now, Location: time.UTC}), Work: rec, On: func() bool { return true }}
	r.serve = lean.ServePack
	item := create(t, rec, r.cwd, "Fix the roof")
	if _, err := rec.Claim(t.Context(), work.Claim{Item: item, By: work.Actor{Kind: work.Operator, Session: "sess-1"}}); err != nil {
		t.Fatal(err)
	}
	if got := r.hook("SessionStart", nil); !strings.Contains(got.out, "Fix the roof") {
		t.Fatalf("%q", got.out)
	}
	r.serve = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) }
	got := r.hook("SessionStart", map[string]any{"session_id": "sess-2"})
	if strings.Contains(got.out, "roof") || strings.Count(got.out, "\n") != 1 || !strings.Contains(got.out, "no earlier copy is held") {
		t.Errorf("%q", got.out)
	}
}

// Whatever holds a hook up, it is gone at its limit, and a session that would
// have been told something is told that.
func TestHookIsGoneAtItsLimit(t *testing.T) {
	r := newHookRig(t)
	r.strict = true
	r.real()
	stuck := func(event string) hookRun {
		t.Helper()
		open, never := io.Pipe() // what Claude Code writes never ends
		defer never.Close()
		return r.hookFrom("work hook "+event, open)
	}
	const said = "KARMAX's hook ran out of time; this goes on without its memory. Do not assume there is no history.\n"
	try := func(name, event, want string) {
		t.Helper()
		got := stuck(event)
		if limit := hookLimits[event]; got.out != want || got.took < limit || got.took > limit+3*time.Second {
			t.Errorf("%s, %s: %q after %s", name, event, got.out, got.took)
		}
	}
	try("KARMAX was never on", "SessionStart", "")
	r.hook("SessionStart", nil)
	try("on", "SessionStart", said)
	try("on", "UserPromptSubmit", said)
	try("on", "Stop", "")
	r.env = append(r.env, "KARMAX_SESSION=1")
	try("a session of KARMAX's", "SessionStart", "")
}

// Memory is slow behind a KARMAX that answers: no prompt waits for the search.
func TestHookDoesNotWaitForASlowSearch(t *testing.T) {
	r := newHookRig(t)
	r.strict = true
	r.real()
	serve := r.serve
	r.serve = func(w http.ResponseWriter, q *http.Request) {
		if strings.HasSuffix(q.URL.Path, "/recall") {
			select {
			case <-time.After(5 * time.Second):
			case <-q.Context().Done():
				return
			}
		}
		serve(w, q)
	}
	r.hook("SessionStart", nil)
	best := time.Hour // of three: this machine may be busy
	for range 3 {
		got := r.hook("UserPromptSubmit", map[string]any{"prompt": "repair the checkout redirect"})
		if best = min(best, got.took); got.out != "" {
			t.Errorf("%q", got.out)
		}
	}
	if best > 1500*time.Millisecond {
		t.Errorf("a prompt waited %s", best)
	}
}

// Many sessions at once and KARMAX hung: each is told, within its limit.
func TestHooksOfManySessionsWhenKarmaxHangs(t *testing.T) {
	r := newHookRig(t)
	r.strict = true
	r.real()
	r.hook("SessionStart", nil)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	r.mu.Lock()
	r.serve = func(http.ResponseWriter, *http.Request) { <-stop }
	r.mu.Unlock()
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			got := r.hook("SessionStart", map[string]any{"session_id": fmt.Sprint("s", i)})
			// Each is told within its limit; the ceiling only catches a hang, so
			// it leaves room for the spawn overhead a loaded runner adds.
			if got.took > 30*time.Second || !strings.Contains(got.out, "KARMAX DEGRADED") && !strings.Contains(got.out, "ran out of time") {
				t.Errorf("%s: %q", got.took, got.out)
			}
		})
	}
	wg.Wait()
}
