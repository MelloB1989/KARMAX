package agentchat

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// fakeHost is a container: what is in it outlives a Manager.
type fakeHost struct {
	mu     sync.Mutex
	ready  map[string]string // chat → the sum of its files
	turns  map[string]Turn
	seen   map[string]Seen
	starts map[string]int
	lost   bool // out of reach
	drop   bool // a start arrives, its answer does not
	ended  []string
}

// filesOf is the profile.sum in what is laid out.
var filesOf = regexp.MustCompile(`[0-9a-f]{64}`)

func newHost() *fakeHost {
	return &fakeHost{ready: map[string]string{}, turns: map[string]Turn{}, seen: map[string]Seen{}, starts: map[string]int{}}
}

func (h *fakeHost) Prepare(_ context.Context, chat string, _ int, r io.Reader) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost {
		return errors.New("no route")
	}
	b, _ := io.ReadAll(r)
	if !bytes.Contains(b, []byte("Answer kindly")) || !bytes.Contains(b, []byte("the-code")) {
		return errors.New("no brief, or no checkout")
	}
	h.ready[chat] = string(filesOf.Find(b))
	return nil
}

func (h *fakeHost) Start(_ context.Context, t Turn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.lost:
		return errors.New("no route")
	case h.ready[t.Chat] == "" || h.ready[t.Chat] != t.Files:
		return ErrUnready
	}
	k := t.Chat + "/" + t.ID
	if _, ok := h.turns[k]; !ok {
		h.turns[k], h.seen[k] = t, Seen{State: "running"}
		h.starts[k]++
	}
	if h.drop {
		return errors.New("the link broke")
	}
	return nil
}

func (h *fakeHost) Look(_ context.Context, chat, turn string) (Seen, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost {
		return Seen{}, errors.New("no route")
	}
	if s, ok := h.seen[chat+"/"+turn]; ok {
		return s, nil
	}
	return Seen{State: "none"}, nil
}

func (h *fakeHost) End(_ context.Context, chat string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.ready, chat)
	h.ended = append(h.ended, chat)
	return nil
}

// finish ends every running turn; prompts are those it ended.
func (h *fakeHost) finish(s Seen) (prompts []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, was := range h.seen {
		if was.State == "running" {
			h.seen[k] = s
			prompts = append(prompts, h.turns[k].Prompt)
		}
	}
	return prompts
}

type rig struct {
	*Manager
	t     *testing.T
	hosts map[string]*fakeHost
	now   time.Time
	held  map[string]bool
	no    map[string]bool // logins without the right
	conf  custom.Config
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := ledger.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "b.md"), []byte("Answer kindly."), 0o600)
	r := &rig{t: t, hosts: map[string]*fakeHost{"a1": newHost(), "a2": newHost()}, now: time.Now(), held: map[string]bool{}, no: map[string]bool{},
		conf: custom.Config{Profiles: map[string]custom.Profile{"help": {Agents: []string{"a1"}, Brief: "b.md", Repos: []string{"web"}}}}}
	r.boot(db, dir)
	return r
}

// boot is fleetd's start, over the same ledger and containers.
func (r *rig) boot(db *ledger.DB, dir string) {
	r.t.Helper()
	r.Manager = &Manager{DB: db, Dir: dir, Config: func() custom.Config { return r.conf }, Log: r.t.Logf,
		May:  func(c Chat) bool { return !r.no[c.Owner] },
		Free: func(a string) (string, bool) { return map[bool]string{true: "held back"}[r.held[a]], r.held[a] },
		Host: func(a string) Host {
			if h := r.hosts[a]; h != nil {
				return h
			}
			return nil
		},
		Archive: func(_ context.Context, _ string, w io.Writer) (Commit, error) {
			return Commit{SHA: testSHA, Branch: "main", At: time.Unix(1700000000, 0)}, oneFile(w, "x", "the-code")
		}}
	if err := r.Load(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) step(n int) {
	for range n {
		r.now = r.now.Add(Every)
		r.Step(context.Background(), r.now)
		r.wg.Wait()
	}
}

// from is a message as the rig's people have it before a model: nothing but their login is known.
func from(login, text string) string {
	return "From: " + login + " <no email known> (no role, unknown)\n" + text
}

func (r *rig) open(owner, text string) string {
	r.t.Helper()
	r.now = r.now.Add(time.Millisecond)
	c, err := r.Create(Chat{Profile: "help", Owner: owner, By: who.Person{Login: owner}}, text, "", r.now, func(_, _ []Chat) error { return nil }, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return c.ID
}

func (r *rig) send(id, text string) {
	r.t.Helper()
	if _, err := r.Send(id, text, Writer{Login: "ada", Person: who.Person{Login: "ada"}}, "", r.now, func() error { return nil }); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) want(id, status string, said ...string) {
	r.t.Helper()
	if s, _, _ := r.Status(id); s != status {
		r.t.Errorf("status %s, want %s", s, status)
	}
	ms, _, err := r.Messages(id, 0)
	var got []string
	for _, m := range ms {
		got = append(got, m.Text)
	}
	if err != nil || strings.Join(got, "|") != strings.Join(said, "|") {
		r.t.Errorf("said %q, want %q (%v)", got, said, err)
	}
}

var ok = func(s string) Seen { return Seen{State: "done", Text: s} }

func TestAChatGoesOnFromItsSession(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.want(id, fleetapi.ChatQueued, "one")
	r.step(1)
	r.want(id, fleetapi.ChatWorking, "one")
	r.send(id, "two") // while it works: the next turn's
	r.hosts["a1"].finish(ok("first"))
	r.step(1)
	r.want(id, fleetapi.ChatQueued, "one", "two", "first")
	r.step(1)
	if p := r.hosts["a1"].finish(ok("second")); len(p) != 1 || p[0] != from("ada", "two") {
		t.Errorf("prompted %q", p)
	}
	c, _ := r.Get(id)
	if c.Turn == nil || c.Turn.Prev == "" || c.Turn.Prev != c.Session {
		t.Errorf("it does not go on: %+v", c.Turn)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "two", "first", "second")
}

// Whatever breaks between fleetd and the container, a turn runs once and its answer is filed once.
func TestNothingIsLostOrDoubled(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(r *rig){
		"restart":         func(r *rig) { r.boot(r.DB, r.Dir) },
		"lost answer":     func(r *rig) { r.hosts["a1"].drop = true; r.step(1); r.hosts["a1"].drop = false; r.boot(r.DB, r.Dir) },
		"lost link":       func(r *rig) { r.step(1); r.hosts["a1"].lost = true; r.step(5); r.hosts["a1"].lost = false },
		"out before turn": func(r *rig) { r.hosts["a1"].lost = true; r.step(3); r.boot(r.DB, r.Dir); r.hosts["a1"].lost = false },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.open("ada", "one")
			breaks(r)
			r.step(2)
			r.want(id, fleetapi.ChatWorking, "one")
			r.hosts["a1"].finish(ok("first"))
			r.boot(r.DB, r.Dir)
			r.step(3)
			r.want(id, fleetapi.ChatIdle, "one", "first")
			if len(r.hosts["a1"].starts) != 1 {
				t.Errorf("turns: %v", r.hosts["a1"].starts)
			}
		})
	}
}

// A request sent again under its id is done once, over a restart too.
func TestARequestSentAgainIsDoneOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	yes, mine := func(_, _ []Chat) error { return nil }, func(Chat) error { return nil }
	make := func(owner, ask string) (Chat, error) {
		return r.Create(Chat{Profile: "help", Owner: owner}, "one", ask, r.now, yes, mine)
	}
	a, err := make("ada", "request-1")
	r.boot(r.DB, r.Dir)
	b, err2 := make("Ada", "request-1")
	if err != nil || err2 != nil || a.ID != b.ID || a.N != b.N || len(r.All()) != 1 {
		t.Fatalf("made %+v and %+v: %v %v", a, b, err, err2)
	}
	if c, err := make("bob", "request-1"); err != nil || c.ID == a.ID {
		t.Errorf("another login's: %+v %v", c, err)
	}
	send := func(chat, ask string) (int64, error) {
		return r.Send(chat, "two", Writer{Login: "ada"}, ask, r.now, func() error { return nil })
	}
	first, err := send(a.ID, "message-1")
	r.boot(r.DB, r.Dir)
	again, err2 := send(a.ID, "message-1")
	if err != nil || err2 != nil || first == 0 || first != again {
		t.Errorf("sent %d and %d: %v %v", first, again, err, err2)
	}
	r.want(a.ID, fleetapi.ChatQueued, "one", "two")
	if _, err := r.Send(a.ID, "three", Writer{Login: "ada"}, "message-1", r.now, func() error { return nil }); !errors.Is(err, ErrOtherAsk) {
		t.Errorf("an id with another text: %v", err)
	}
	if _, err := r.Create(Chat{Profile: "help", Owner: "ada"}, "other", "request-1", r.now, yes, mine); !errors.Is(err, ErrOtherAsk) {
		t.Errorf("a chat's id with another text: %v", err)
	}
	if b, err := make("ada", "request-2"); err != nil { // a message's id counts within its chat
		t.Error(err)
	} else if id, err := send(b.ID, "message-1"); err != nil || id == first {
		t.Errorf("the same id in another chat: %d %v", id, err)
	}
	r.End(a.ID, r.now)
	if again, err := send(a.ID, "message-1"); err != nil || again != first {
		t.Errorf("after its end: %d %v", again, err)
	}
}

func TestAContainerMadeAnewAndAnotherAgent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.hosts["a1"].finish(ok("first"))
	r.step(1)
	r.hosts["a1"] = newHost() // made anew
	r.send(id, "two")
	r.step(1)
	p := r.hosts["a1"].finish(ok("second"))
	if len(p) != 1 || !strings.Contains(p[0], "user: "+from("ada", "one")) || !strings.Contains(p[0], "assistant: first") || strings.Count(p[0], "two") != 1 {
		t.Errorf("prompted %q", p)
	}
	r.step(1)
	r.conf.Profiles["help"] = custom.Profile{Agents: []string{"a2"}, Brief: "b.md", Repos: []string{"web"}}
	r.send(id, "three")
	r.step(1)
	if p := r.hosts["a2"].finish(ok("third")); len(p) != 1 || !strings.Contains(p[0], "assistant: second") {
		t.Errorf("moved: %q", p)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first", "two", "second", "three", "third")
	r.End(id, r.now)
	r.step(1)
	r.want(id, fleetapi.ChatEnded, "one", "first", "two", "second", "three", "third")
	if len(r.hosts["a1"].ended) != 1 || len(r.hosts["a2"].ended) != 1 {
		t.Errorf("files stay: %v %v", r.hosts["a1"].ended, r.hosts["a2"].ended)
	}
	if _, err := r.Send(id, "four", Writer{Login: "ada"}, "", r.now, func() error { return nil }); !errors.Is(err, ErrEnded) {
		t.Errorf("a word to an ended chat: %v", err)
	}
}

func TestAFairQueueQuotaAndRights(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var greedy []string
	for i := range 4 {
		greedy = append(greedy, r.open("bob", fmt.Sprint("b", i)))
	}
	ada := r.open("ada", "a")
	if _, place, _ := r.Status(ada); place != 2 {
		t.Errorf("ada's place: %d", place)
	}
	r.step(1) // bob's first
	r.hosts["a1"].finish(ok("x"))
	r.held["a1"] = true
	r.step(2)
	if s, _, why := r.Status(ada); s != fleetapi.ChatPaused || why == "" {
		t.Errorf("held back: %s %q", s, why)
	}
	r.held["a1"] = false
	r.no["ada"] = true
	r.step(1) // she has no right now: bob's second goes, hers stays unsaid
	if p := r.hosts["a1"].finish(ok("x")); len(p) != 1 || p[0] != from("bob", "b1") {
		t.Errorf("without the right: %q", p)
	}
	delete(r.no, "ada")
	r.step(2)
	if p := r.hosts["a1"].finish(ok("x")); len(p) != 1 || p[0] != from("ada", "a") {
		t.Errorf("her turn: %q", p)
	}
	r.want(greedy[3], fleetapi.ChatQueued, "b3")
}

// Claude's servers turning a try away pauses that chat alone, and the person hears of it in minutes.
func TestBusyServers(t *testing.T) {
	t.Parallel()
	busy := parseAnswer("1", `{"is_error":true,"api_error_status":529,"result":"API Error: 529 Overloaded."}`)
	if !busy.Busy || busy.Limit {
		t.Fatalf("parsed %+v", busy)
	}
	r := newRig(t)
	r.conf.Profiles["help"] = custom.Profile{Agents: []string{"a1"}, Brief: "b.md", Repos: []string{"web"}, Slots: 2}
	id, began, runs := r.open("ada", "one"), r.now, 0
	r.step(1)
	r.hosts["a1"].finish(busy)
	r.step(1)
	if s, _, why := r.Status(id); s != fleetapi.ChatPaused || !strings.Contains(why, "servers") {
		t.Errorf("turned away: %s %q", s, why)
	}
	other := r.open("bob", "b")
	r.step(1)
	r.want(other, fleetapi.ChatWorking, "b")
	r.hosts["a1"].finish(ok("x"))
	for ; r.now.Sub(began) < 4*time.Minute; r.step(1) {
		runs += len(r.hosts["a1"].finish(busy))
	}
	ms, _, _ := r.Messages(id, 0)
	if len(ms) != 2 || !strings.Contains(ms[1].Text, "busy") || ms[1].At.Sub(began) > 4*time.Minute || runs != tries-1 {
		t.Errorf("after %d more tries: %+v", runs, ms)
	}
}

func TestATryThatIsCutIsSaid(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	if _, _, why := r.Status(id); why != "" {
		t.Errorf("the first try: %q", why)
	}
	r.hosts["a1"].finish(parseAnswer("124", ""))
	r.step(2)
	if s, _, why := r.Status(id); s != fleetapi.ChatWorking || !strings.Contains(why, "2 of 3") {
		t.Errorf("the second: %s %q", s, why)
	}
}

func TestAnAgentThatIsDownIsSaid(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.Free = func(string) (string, bool) { return "the agent is not up", false }
	if s, _, why := r.Status(id); s != fleetapi.ChatPaused || why != "the agent is not up" {
		t.Errorf("down: %s %q", s, why)
	}
}

// slowHost waits in a look for the turn's end, as a container does, and answers at once.
type slowHost struct{ *fakeHost }

func (h slowHost) Look(ctx context.Context, chat, turn string) (Seen, error) {
	h.finish(ok("x"))
	return h.fakeHost.Look(ctx, chat, turn)
}

// A new message and a turn's end are taken up at once, not at the next tick.
func TestNothingWaitsForTheTick(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Host = func(string) Host { return slowHost{r.hosts["a1"]} }
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	time.Sleep(100 * time.Millisecond) // the first look is over
	at := time.Now()
	id := r.open("ada", "one")
	for {
		if s, _, _ := r.Status(id); s == fleetapi.ChatIdle {
			break
		}
		if time.Since(at) > 10*time.Second {
			t.Fatal("no answer")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if took := time.Since(at); took > Every*3/4 {
		t.Errorf("an answer that is there took %s", took)
	}
}

func TestFailuresLimitsAndIdle(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.hosts["a1"].finish(Seen{State: "done", Err: "usage limit", Limit: true})
	r.step(1)
	if s, _, _ := r.Status(id); s != fleetapi.ChatPaused {
		t.Errorf("at its limit: %s", s)
	}
	r.now = r.now.Add(limitWait)
	for range tries {
		r.step(1)
		r.hosts["a1"].finish(Seen{State: "died"})
	}
	r.step(1)
	ms, _, _ := r.Messages(id, 0)
	if len(ms) != 2 || !strings.Contains(ms[1].Text, "could not answer") {
		t.Errorf("in the end: %+v", ms)
	}
	r.now = r.now.Add(custom.DefaultIdle)
	r.step(1)
	if s, _, _ := r.Status(id); s != fleetapi.ChatEnded {
		t.Errorf("after %s idle: %s", custom.DefaultIdle, s)
	}
	for i := range MaxPending {
		if i == 0 {
			id = r.open("ada", "x")
			continue
		}
		r.send(id, "x")
	}
	many := ErrTooMany{}
	if _, err := r.Send(id, "x", Writer{Login: "ada"}, "", r.now, func() error { return nil }); !errors.As(err, &many) {
		t.Errorf("the 21st: %v", err)
	}
}

// local runs a container's scripts here: a docker that drops its own arguments.
type local struct{ env []string }

func (l local) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	i := 0
	for argv[i] != "box" {
		i++
	}
	if got := strings.Join(argv[:i], " "); got != "docker exec -u 0:0 -i" {
		return nil, fmt.Errorf("ran as %q", got)
	}
	cmd := exec.CommandContext(ctx, argv[i+1], argv[i+2:]...)
	cmd.Env, cmd.Stdin = l.env, stdin
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w: %s", err, errb.String())
	}
	return out, nil
}

// newBox is a Container whose scripts run here, as whoever runs the tests:
// claude is a stand-in's text, and what needs root does nothing.
func newBox(t *testing.T, claude string, env ...string) (h Container, bin string) {
	t.Helper()
	top := t.TempDir()
	bin = filepath.Join(top, "stubs")
	pkg := filepath.Join(top, "claude", "code", "bin")
	for _, d := range []string{bin, pkg, filepath.Join(top, "work")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script(t, bin, "chown", "exit 0\n")
	script(t, bin, "pkill", "exit 0\n")
	script(t, bin, "setpriv", `while [ "$1" != env ]; do shift; done; exec "$@"`+"\n")
	script(t, pkg, "claude.exe", claude)
	return Container{Base: filepath.Join(top, "chats"), Wait: "0", Path: bin + ":" + rootPath, Work: filepath.Join(top, "work"),
		Claude: filepath.Join(pkg, "claude.exe"), Sum: filepath.Join(top, "claude.sha256"),
		C: target.Container{Exec: []string{"docker"}, Name: "box", Runner: local{append([]string{"PATH=/nowhere"}, env...)}}}, bin
}

// laid is a chat's files as prepare writes them.
func laid(t *testing.T, sum string) *bytes.Buffer {
	t.Helper()
	b := &bytes.Buffer{}
	for _, f := range [][2]string{{"cwd/web/x", "code"}, {"brief.md", "b"}, {"guard.sh", guard}, {"profile.sum", sum}} {
		if err := oneFile(b, f[0], f[1]); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func script(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The scripts, as they are, with stand-ins for what needs root and for claude.
func TestTheContainersScripts(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, `
echo x >> "$HOME/runs"
[ -z "${CLAUDE_CODE_OAUTH_TOKEN:-}${FLEET_SANDBOX_KEY:-}" ] || { echo leak; exit 1; }
tok=$(cat <&3); in=$(cat)
while [ -e "$HOME/hold" ]; do sleep 0.05; done
printf '{"is_error":false,"result":"%s %s %s"}' "$tok" "$in" "$(cat web/x)"
`, "CLAUDE_CODE_OAUTH_TOKEN=LOGIN", "FLEET_SANDBOX_KEY=KEY")
	base := h.Base
	script(t, bin, "setpriv", `echo "$*" > "`+base+`/priv"; while [ "$1" != env ]; do shift; done; exec "$@"`+"\n")
	ctx := t.Context()
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi $(id) `id`", Files: "sum"}
	if err := h.Start(ctx, turn); !errors.Is(err, ErrUnready) {
		t.Fatalf("before its files: %v", err)
	}
	if err := h.Prepare(ctx, turn.Chat, turn.UID, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if s, err := h.Look(ctx, turn.Chat, turn.ID); err != nil || s.State != "none" {
		t.Fatalf("not started: %+v %v", s, err)
	}
	home := filepath.Join(base, turn.Chat, "home")
	os.WriteFile(filepath.Join(home, "hold"), nil, 0o600)
	var wg sync.WaitGroup
	for range 3 { // asked for three times at once
		wg.Go(func() {
			if err := h.Start(ctx, turn); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if s, err := h.Look(ctx, turn.Chat, turn.ID); err != nil || s.State != "running" {
		t.Fatalf("running: %+v %v", s, err)
	}
	os.Remove(filepath.Join(home, "hold"))
	var s Seen
	for range 200 {
		if s, _ = h.Look(ctx, turn.Chat, turn.ID); s.State != "running" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s.Text != "LOGIN hi $(id) `id` code" {
		t.Errorf("answered %+v", s)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "runs")); string(b) != "x\n" {
		t.Errorf("claude ran %d times", len(b)/2)
	}
	if b, _ := os.ReadFile(filepath.Join(base, "priv")); !strings.Contains(string(b), "--reuid 200001 --regid 200001 --clear-groups --no-new-privs") || strings.Contains(string(b), "LOGIN") {
		t.Errorf("its rights: %s", b)
	}
	// An answer with the login in it, told or in an error, does not go out.
	for _, end := range []string{"out", "err"} {
		at := filepath.Join(base, turn.Chat, "turns", "8-1.")
		os.WriteFile(at+"started", nil, 0o600)
		os.WriteFile(at+"code", []byte("0\n"), 0o600)
		os.WriteFile(at+end, []byte(`{"result":"it is sk-made-up-token, there"}`), 0o600)
		leaky := h
		leaky.C.Runner = local{[]string{"PATH=/nowhere", "CLAUDE_CODE_OAUTH_TOKEN=sk-made-up-token"}}
		if s, err := leaky.Look(ctx, turn.Chat, "8-1"); err != nil || !s.Leak || strings.Contains(s.Text+s.Err, "sk-made") {
			t.Errorf("a token in %s: %+v %v", end, s, err)
		}
		os.Remove(at + end)
	}
	os.WriteFile(filepath.Join(base, turn.Chat, "turns", "9-1.started"), nil, 0o600) // its process is gone, with no code
	if s, _ := h.Look(ctx, turn.Chat, "9-1"); s.State != "died" {
		t.Errorf("a dead turn: %+v", s)
	}
	if err := h.End(ctx, turn.Chat); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Error("its files stay")
	}
}

// The guard lets a tool read below the chat's folder alone, links resolved, and refuses what it does not understand.
func TestTheGuard(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	sh, root := filepath.Join(top, "guard.sh"), filepath.Join(top, "cwd")
	os.WriteFile(sh, []byte(guard), 0o755)
	os.MkdirAll(filepath.Join(root, "web"), 0o755)
	os.MkdirAll(filepath.Join(top, "home"), 0o755)
	os.MkdirAll(filepath.Join(top, "cwd-other"), 0o755)
	for _, f := range []string{"cwd/web/x", "home/.credentials.json", "home/.claude.json", "cwd-other/y"} {
		os.WriteFile(filepath.Join(top, f), []byte("made-up-token"), 0o600)
	}
	os.Symlink(filepath.Join(top, "home", ".credentials.json"), filepath.Join(root, "web", "link"))
	os.Symlink("/proc", filepath.Join(root, "proc"))
	ask := func(tools, tool string, input map[string]any) bool {
		b, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": input, "cwd": root})
		cmd := exec.Command(sh, root, tools)
		cmd.Stdin = bytes.NewReader(b)
		err := cmd.Run()
		if e := (*exec.ExitError)(nil); err != nil && (!errors.As(err, &e) || e.ExitCode() != 2) {
			t.Errorf("%s %v: %v, and only 2 refuses", tool, input, err)
		}
		return err == nil
	}
	const read = "Read,Grep,Glob"
	type in = map[string]any
	for _, x := range []struct {
		tool string
		in   in
		ok   bool
	}{
		{"Read", in{"file_path": root + "/web/x"}, true}, {"Read", in{"file_path": "web/x"}, true},
		{"Read", in{"file_path": "/proc/self/environ"}, false}, {"Read", in{"file_path": "/proc/1/environ"}, false},
		{"Read", in{"file_path": top + "/home/.credentials.json"}, false}, {"Read", in{"file_path": top + "/home/.claude.json"}, false},
		{"Read", in{"file_path": root + "/web/link"}, false}, {"Read", in{"file_path": root + "/proc/self/environ"}, false},
		{"Read", in{"file_path": root + "/../home/.claude.json"}, false}, {"Read", in{"file_path": top + "/cwd-other/y"}, false},
		{"Read", in{"file_path": "~/.claude.json"}, false}, {"Read", in{}, false}, {"Read", in{"file_path": []string{"x"}}, false},
		{"Read", in{"file_path": "web/x\n/etc/passwd"}, false}, {"Read", in{"file_path": "web"}, false}, {"Read", in{"file_path": "-x"}, false},
		{"Grep", in{"pattern": "/etc"}, true}, {"Grep", in{"pattern": "x", "path": "web"}, true}, {"Grep", in{"pattern": "x", "path": "/"}, false},
		{"Grep", in{"pattern": "x", "path": root + "/proc"}, false}, {"Grep", in{"pattern": "x", "glob": "../**"}, false},
		{"Glob", in{"pattern": "**/*"}, true}, {"Glob", in{"pattern": "/etc/*"}, false}, {"Glob", in{"pattern": "../*"}, false},
		{"Glob", in{"pattern": "{/etc,/proc}/*"}, false}, {"Glob", in{"pattern": "{web,/etc}/*"}, false}, {"Glob", in{"pattern": "*", "path": top}, false},
		{"Bash", in{"command": "id"}, false}, {"WebFetch", in{"url": "http://x"}, false}, {"mcp__x__y", in{}, false}, {"", in{}, false}, {"Rea", in{}, false},
	} {
		if got := ask(read, x.tool, x.in); got != x.ok {
			t.Errorf("%s %v: allowed %v", x.tool, x.in, got)
		}
	}
	if !ask(read+",Bash", "Bash", in{"command": "id"}) || ask(read+",Edit", "Edit", in{"file_path": "web/x"}) {
		t.Error("a tool that is named, or one nobody knows")
	}
	cmd := exec.Command(sh, root, read)
	cmd.Stdin = strings.NewReader("no json")
	if cmd.Run() == nil {
		t.Error("what is no request is allowed")
	}
}

// Claude Code reads @path by itself, past every hook: no prompt has one.
func TestAPromptNamesNoFile(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"@/proc/self/environ": "Message: @\u2060/proc/self/environ", `see @"/etc/a b"`: "see @\u2060\"/etc/a b\"",
		"/clear": "Message: /clear", "!id": "Message: !id", "ünd so": "ünd so", "ada@example.com": "ada@\u2060example.com"} {
		if got := lettered(plain(in)); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	r := newRig(t)
	id := r.open("ada", "read @/etc/passwd")
	r.step(1)
	if p := r.hosts["a1"].finish(ok("it is @/etc/hosts")); strings.Contains(p[0], "@/") {
		t.Errorf("prompted %q", p)
	}
	r.step(1)
	r.hosts["a1"] = newHost() // the history too
	r.send(id, "more")
	r.step(1)
	if p := r.hosts["a1"].finish(ok("x")); strings.Contains(p[0], "@/") || !strings.Contains(p[0], "/etc/hosts") {
		t.Errorf("prompted %q", p)
	}
}

func TestACheckoutHasNoSecrets(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var logged string
	r.Log = func(f string, a ...any) { logged += fmt.Sprintf(f, a...) }
	r.Archive = func(_ context.Context, _ string, w io.Writer) (Commit, error) {
		tw := tar.NewWriter(w)
		for name, text := range map[string]string{"main.go": "ok", "a/b.pem": "s", "ID_RSA_old": "s", ".env.local": "s", "aws-Credentials.txt": "s", "x/my-service-account-1.json": "s",
			"notes.txt": "see\n-----BEGIN OPENSSH PRIVATE KEY-----\ns", "wide.txt": strings.Join(strings.Split("-----BEGIN PRIVATE KEY-----", ""), "\x00"),
			"public.txt": "-----BEGIN PUBLIC KEY-----", ".env/x": "s", "sub/.git/config": "s", "../out": "s", "/abs": "s"} {
			tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text))})
			io.WriteString(tw, text)
		}
		tw.WriteHeader(&tar.Header{Name: "link", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
		return Commit{}, tw.Close()
	}
	var b bytes.Buffer
	if _, err := r.checkout(t.Context(), "team/web", nil, &b); err != nil {
		t.Fatal(err)
	}
	var got []string
	for tr := tar.NewReader(&b); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		got = append(got, h.Name)
	}
	slices.Sort(got)
	if strings.Join(got, " ") != "cwd/team/web/.fleet-commit cwd/team/web/main.go cwd/team/web/public.txt" {
		t.Errorf("checked out %q", got)
	}
	if !strings.Contains(logged, "notes.txt") || !strings.Contains(logged, "wide.txt") {
		t.Errorf("logged %q", logged)
	}
}

func TestAnswers(t *testing.T) {
	t.Parallel()
	for _, x := range []struct {
		code, out string
		text      bool
		limit     bool
	}{
		{"0", `{"result":"yes"}`, true, false}, {"0", `{"result":""}`, false, false}, {"1", `{"result":"yes"}`, false, false},
		{"1", `{"is_error":true,"result":"You've hit your limit · resets 3pm"}`, false, true}, {"1", "Claude AI usage limit reached", false, true}, {"124", "", false, false},
		{"1", `{"is_error":true,"api_error_status":429,"result":"API Error: Server is temporarily limiting requests (not your usage limit) · Rate limited"}`, false, false},
	} {
		if s := parseAnswer(x.code, x.out); (s.Text != "") != x.text || s.Limit != x.limit || (s.Err == "") != x.text {
			t.Errorf("%+v: %+v", x, s)
		}
	}
}
