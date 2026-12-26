package agentchat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// fakeHost is a container: what is in it outlives a Manager.
type fakeHost struct {
	mu     sync.Mutex
	ready  map[string]bool
	turns  map[string]Turn
	seen   map[string]Seen
	starts map[string]int
	lost   bool // out of reach
	drop   bool // a start arrives, its answer does not
	ended  []string
}

func newHost() *fakeHost {
	return &fakeHost{ready: map[string]bool{}, turns: map[string]Turn{}, seen: map[string]Seen{}, starts: map[string]int{}}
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
	h.ready[chat] = true
	return nil
}

func (h *fakeHost) Start(_ context.Context, t Turn) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.lost:
		return errors.New("no route")
	case !h.ready[t.Chat]:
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

func (h *fakeHost) End(_ context.Context, chat string, _ int) error {
	h.mu.Lock()
	defer h.mu.Unlock()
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
		Archive: func(_ context.Context, repo, prefix string, w io.Writer) error {
			return oneFile(w, prefix+"x", "the-code")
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

func (r *rig) open(owner, text string) string {
	r.t.Helper()
	r.now = r.now.Add(time.Millisecond)
	c, err := r.Create(Chat{Profile: "help", Owner: owner}, text, r.now, func(_, _ []Chat) error { return nil })
	if err != nil {
		r.t.Fatal(err)
	}
	return c.ID
}

func (r *rig) send(id, text string) {
	r.t.Helper()
	if err := r.Send(id, text, r.now, func() error { return nil }); err != nil {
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
	if p := r.hosts["a1"].finish(ok("second")); len(p) != 1 || p[0] != "two" {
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

func TestAContainerMadeAnewAndAnotherAgent(t *testing.T) {
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.hosts["a1"].finish(ok("first"))
	r.step(1)
	r.hosts["a1"] = newHost() // made anew
	r.send(id, "two")
	r.step(1)
	p := r.hosts["a1"].finish(ok("second"))
	if len(p) != 1 || !strings.Contains(p[0], "user: one") || !strings.Contains(p[0], "assistant: first") || strings.Count(p[0], "two") != 1 {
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
	if err := r.Send(id, "four", r.now, func() error { return nil }); !errors.Is(err, ErrEnded) {
		t.Errorf("a word to an ended chat: %v", err)
	}
}

func TestAFairQueueQuotaAndRights(t *testing.T) {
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
	if p := r.hosts["a1"].finish(ok("x")); len(p) != 1 || p[0] != "b1" {
		t.Errorf("without the right: %q", p)
	}
	delete(r.no, "ada")
	r.step(2)
	if p := r.hosts["a1"].finish(ok("x")); len(p) != 1 || p[0] != "a" {
		t.Errorf("her turn: %q", p)
	}
	r.want(greedy[3], fleetapi.ChatQueued, "b3")
}

func TestFailuresLimitsAndIdle(t *testing.T) {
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
	if err := r.Send(id, "x", r.now, func() error { return nil }); !errors.As(err, &many) {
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

func script(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+text), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The scripts, as they are, with stand-ins for what needs root and for claude.
func TestTheContainersScripts(t *testing.T) {
	bin, base := t.TempDir(), filepath.Join(t.TempDir(), "chats")
	script(t, bin, "chown", "exit 0\n")
	script(t, bin, "pkill", "exit 0\n")
	script(t, bin, "setpriv", `echo "$*" > "`+base+`/priv"; while [ "$1" != env ]; do shift; done; exec "$@"`+"\n")
	script(t, bin, "claude", `
echo x >> "$HOME/runs"
[ -z "${CLAUDE_CODE_OAUTH_TOKEN:-}${FLEET_SANDBOX_KEY:-}" ] || { echo leak; exit 1; }
tok=$(cat <&3); in=$(cat)
while [ -e "$HOME/hold" ]; do sleep 0.05; done
printf '{"is_error":false,"result":"%s %s %s"}' "$tok" "$in" "$(cat web/x)"
`)
	h := Container{C: target.Container{Exec: []string{"docker"}, Name: "box",
		Runner: local{[]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "CLAUDE_CODE_OAUTH_TOKEN=LOGIN", "FLEET_SANDBOX_KEY=KEY"}}}, Base: base}
	ctx := t.Context()
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi $(id) `id`"}
	if err := h.Start(ctx, turn); !errors.Is(err, ErrUnready) {
		t.Fatalf("before its files: %v", err)
	}
	var files bytes.Buffer
	oneFile(&files, "brief.md", "b")
	oneFile(&files, "cwd/web/x", "code")
	if err := h.Prepare(ctx, turn.Chat, turn.UID, &files); err != nil {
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
	os.WriteFile(filepath.Join(base, turn.Chat, "turns", "9-1.started"), nil, 0o600) // its process is gone, with no code
	if s, _ := h.Look(ctx, turn.Chat, "9-1"); s.State != "died" {
		t.Errorf("a dead turn: %+v", s)
	}
	if err := h.End(ctx, turn.Chat, turn.UID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Error("its files stay")
	}
}

func TestAnswers(t *testing.T) {
	for _, x := range []struct {
		code, out string
		text      bool
		limit     bool
	}{
		{"0", `{"result":"yes"}`, true, false}, {"0", `{"result":""}`, false, false}, {"1", `{"result":"yes"}`, false, false},
		{"1", `{"is_error":true,"result":"You've hit your limit · resets 3pm"}`, false, true}, {"1", "Claude AI usage limit reached", false, true}, {"124", "", false, false},
	} {
		if s := parseAnswer(x.code, x.out); (s.Text != "") != x.text || s.Limit != x.limit || (s.Err == "") != x.text {
			t.Errorf("%+v: %+v", x, s)
		}
	}
}
