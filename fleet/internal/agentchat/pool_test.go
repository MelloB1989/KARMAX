package agentchat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// poolHost is a fakeHost that has sessions and commands.
type poolHost struct {
	*fakeHost
	sessions map[string]string // chat/session → its text
	refuse   bool              // takes no session
	asks     chan Call
	answers  chan string
	ran      func(env map[string][]byte, argv []string) (Output, error)
}

func (h *poolHost) End(ctx context.Context, chat string) error {
	h.mu.Lock()
	if !h.lost {
		for k := range h.sessions {
			if strings.HasPrefix(k, chat+"/") {
				delete(h.sessions, k)
			}
		}
	}
	h.mu.Unlock()
	return h.fakeHost.End(ctx, chat)
}

func (h *poolHost) Session(_ context.Context, chat, session string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s, ok := h.sessions[chat+"/"+session]; ok {
		return []byte(s), nil
	}
	return nil, errors.New("there is no such session")
}

func (h *poolHost) Restore(_ context.Context, chat, session string, size int64, r io.Reader) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ready[chat] == "" {
		return ErrUnready
	}
	if h.refuse {
		return errors.New("no")
	}
	b, err := io.ReadAll(r)
	if int64(len(b)) != size {
		return errors.New("in part")
	}
	h.sessions[chat+"/"+session] = string(b)
	return err
}

func (h *poolHost) Call(ctx context.Context, _ string) (Call, error) {
	select {
	case c := <-h.asks:
		return c, nil
	case <-ctx.Done():
		return Call{}, ctx.Err()
	case <-time.After(20 * time.Millisecond):
		return Call{}, nil
	}
}

func (h *poolHost) Command(_ context.Context, _, _ string, env map[string][]byte, argv []string) (Output, error) {
	return h.ran(env, argv)
}

func (h *poolHost) Answer(_ context.Context, _, _, text string) error { h.answers <- text; return nil }

// answer ends the chat's turn as Claude Code would: its session has what the last had, and this.
func (h *poolHost) answer(t *testing.T, r *rig, id, text string) Turn {
	t.Helper()
	c, _ := r.Get(id)
	if c.Turn == nil {
		t.Fatal("no turn")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	k := id + "/" + c.Turn.ID
	turn, ok := h.turns[k]
	if !ok {
		t.Fatalf("its turn %s is not here, but on %s", c.Turn.ID, c.Turn.Agent)
	}
	before, ok := h.sessions[id+"/"+turn.Prev]
	if turn.Prev != "" && !ok {
		t.Errorf("turn %s goes on from a session that is not here", c.Turn.ID)
	}
	h.sessions[id+"/"+turn.Session] = before + "[tool result for " + text + "]"
	h.seen[k] = Seen{State: "done", Text: text}
	return turn
}

// newPool is a rig of three agents and a profile over all of them, best first.
func newPool(t *testing.T) (*rig, map[string]*poolHost, *[]string) {
	r := newRig(t)
	hs, order := map[string]*poolHost{}, &[]string{"a1", "a2", "a3"}
	r.hosts["a3"] = newHost()
	for n, h := range r.hosts {
		hs[n] = &poolHost{fakeHost: h, sessions: map[string]string{}, asks: make(chan Call), answers: make(chan string, 1)}
	}
	r.Host = func(n string) Host {
		if h, ok := hs[n]; ok {
			return h
		}
		return nil
	}
	r.Sessions = filepath.Join(t.TempDir(), "sessions")
	r.Pool = func(custom.Profile, bool) []string { return *order }
	p := r.conf.Profiles["help"]
	p.Agents = []string{"*"}
	r.conf.Profiles["help"] = p
	t.Cleanup(func() { // what serves the commands of a turn ends with it
		for _, c := range r.All() {
			r.End(c.ID, time.Now())
		}
		r.calls.Wait()
	})
	return r, hs, order
}

func (r *rig) on(id, agent string) {
	r.t.Helper()
	if c, _ := r.Get(id); c.Turn == nil || c.Turn.Agent != agent {
		r.t.Fatalf("its turn is %+v, want one on %s", c.Turn, agent)
	}
}

func kept(t *testing.T, r *rig) (names []string) {
	t.Helper()
	fs, _ := os.ReadDir(r.Sessions)
	for _, f := range fs {
		if fi, _ := f.Info(); fi.Mode() != 0o600 {
			t.Errorf("%s is %v", f.Name(), fi.Mode())
		}
		names = append(names, f.Name())
	}
	return names
}

func TestASessionGoesToTheNextAgent(t *testing.T) {
	t.Parallel()
	r, hs, order := newPool(t)
	id := r.open("ada", "one")
	r.step(1)
	r.on(id, "a1")
	first := hs["a1"].answer(t, r, id, "first")
	r.step(1)
	if k := kept(t, r); len(k) != 1 || k[0] != id+"."+first.Session+".jsonl" {
		t.Fatalf("kept %q", k)
	}

	*order = []string{"a2", "a1", "a3"} // more room elsewhere is no reason to move while its own has some
	r.send(id, "two")
	r.step(1)
	r.on(id, "a1")
	second := hs["a1"].answer(t, r, id, "second")
	r.step(1)

	r.held["a1"] = true
	r.send(id, "three")
	r.step(1)
	r.on(id, "a2")
	third := hs["a2"].answer(t, r, id, "third")
	if third.Prev != second.Session || third.Prompt != from("ada", "three") {
		t.Errorf("it goes on from %q, want %q, asked %q", third.Prev, second.Session, third.Prompt)
	}
	if s := hs["a2"].sessions[id+"/"+third.Session]; !strings.Contains(s, "result for first") || !strings.Contains(s, "result for second") {
		t.Errorf("its session has %q", s)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first", "two", "second", "three", "third")

	// Back where an older session of it is: that is not the one it goes on from.
	r.held["a1"], r.held["a2"] = false, true
	*order = []string{"a1"}
	r.send(id, "four")
	r.step(1)
	if back := hs["a1"].answer(t, r, id, "fourth"); back.Prev != third.Session {
		t.Errorf("back on a1 from %q, want %q", back.Prev, third.Session)
	}
	r.step(1)
	if k := kept(t, r); len(k) != 1 {
		t.Errorf("kept %q", k)
	}
	r.End(id, r.now)
	if k := kept(t, r); len(k) != 0 {
		t.Errorf("after its end: %q", k)
	}
}

func TestWithoutItsSessionAChatGoesOnFromWhatWasSaid(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"gone", "refused by the container", "refused by claude"} {
		r, hs, order := newPool(t)
		id := r.open("ada", "one")
		r.step(1)
		hs["a1"].answer(t, r, id, "first")
		r.step(1)
		*order = []string{"a2"}
		switch how {
		case "gone":
			r.dropSessions(id, "")
		case "refused by the container":
			hs["a2"].refuse = true
		}
		r.send(id, "two")
		r.step(1)
		if how == "refused by claude" {
			hs["a2"].finish(Seen{State: "done", Err: "claude ended with 1: No conversation found with session ID"})
			r.step(2)
		}
		got := hs["a2"].answer(t, r, id, "second")
		if got.Prev != "" || !strings.Contains(got.Prompt, "user: "+from("ada", "one")) || !strings.Contains(got.Prompt, "assistant: first") {
			t.Errorf("%s: from %q, asked %q", how, got.Prev, got.Prompt)
		}
		r.step(1)
		r.want(id, fleetapi.ChatIdle, "one", "first", "two", "second")
	}
}

// Every account but the last runs out in the middle of the turn.
func TestAQuotaThatEndsInTheMiddle(t *testing.T) {
	t.Parallel()
	r, hs, order := newPool(t)
	*order = []string{"a1", "a2", "a3", "a4", "a5"}
	for _, n := range []string{"a4", "a5"} {
		hs[n] = &poolHost{fakeHost: newHost(), sessions: map[string]string{}}
	}
	id := r.open("ada", "one")
	r.step(1)
	first := hs["a1"].answer(t, r, id, "first")
	r.step(1)
	r.send(id, "two")
	r.step(1)
	for _, n := range []string{"a1", "a2", "a3", "a4"} {
		r.on(id, n)
		hs[n].finish(Seen{State: "done", Limit: true, Err: "claude ended with 1: You've hit your usage limit"})
		r.step(1)
		if s, _, why := r.Status(id); s != fleetapi.ChatQueued || why != "" {
			t.Errorf("after %s the person sees %s %q", n, s, why)
		}
		r.step(1)
	}
	r.on(id, "a5")
	if got := hs["a5"].answer(t, r, id, "second"); got.Prev != first.Session || got.Prompt != from("ada", "two") {
		t.Errorf("tried again from %q, asked %q", got.Prev, got.Prompt)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first", "two", "second")
	if c, _ := r.Get(id); len(c.Ran) != 2 || c.Moves != 0 || c.Tries != 0 {
		t.Errorf("two answers count as %d, %d moves and %d tries are left", len(c.Ran), c.Moves, c.Tries)
	}
}

func TestATurnThatFailsIsTriedOnAnother(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	id := r.open("ada", "one")
	r.step(1)
	r.on(id, "a1")
	hs["a1"].finish(Seen{State: "done", Err: "claude ended with 1"})
	r.step(2)
	r.on(id, "a2")
	hs["a2"].answer(t, r, id, "first")
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first")
}

func TestAsleepAndAwake(t *testing.T) {
	t.Parallel()
	r, hs, order := newPool(t)
	id := r.open("ada", "one")
	r.step(1)
	first := hs["a1"].answer(t, r, id, "first")
	r.step(1)
	r.now = r.now.Add(custom.DefaultIdle)
	r.step(2)
	r.want(id, fleetapi.ChatAsleep, "one", "first")
	if c, _ := r.Get(id); len(hs["a1"].ended) != 1 || len(c.Used) != 0 || c.On != "" || c.Agent != "" {
		t.Errorf("a1 cleaned %q, the chat has %+v", hs["a1"].ended, c)
	}
	open := func() (n int) {
		_, err := r.Create(Chat{Profile: "help", Owner: "ada"}, "", "", r.now, func(o, _ []Chat) error { n = len(slices.DeleteFunc(o, Chat.Sleeps)); return errors.New("only asked") }, nil)
		if err == nil {
			t.Error("made")
		}
		return n
	}
	if n := open(); n != 0 {
		t.Errorf("asleep it counts as %d open", n)
	}

	before := r.Manager
	r.boot(r.DB, r.Dir) // fleetd starts anew meanwhile
	r.Host, r.Pool, r.Sessions = before.Host, before.Pool, before.Sessions
	*order = []string{"a3", "a2", "a1"}
	r.now = r.now.Add(30 * 24 * time.Hour)
	r.step(1)
	r.want(id, fleetapi.ChatAsleep, "one", "first")
	r.send(id, "two")
	r.want(id, fleetapi.ChatQueued, "one", "first", "two")
	if n := open(); n != 1 {
		t.Errorf("awake it counts as %d open", n)
	}
	r.step(1)
	r.on(id, "a3")
	if got := hs["a3"].answer(t, r, id, "second"); got.Prev != first.Session || got.Prompt != from("ada", "two") {
		t.Errorf("awake from %q, asked %q", got.Prev, got.Prompt)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first", "two", "second")

	// A file that is broken for a while, with no profile in it, ends nothing.
	was := r.conf.Profiles
	r.conf.Profiles = nil
	r.now = r.now.Add(80 * 24 * time.Hour)
	r.step(2)
	r.want(id, fleetapi.ChatAsleep, "one", "first", "two", "second")
	r.conf.Profiles = was
	r.now = r.now.Add(11 * 24 * time.Hour)
	r.step(2)
	r.want(id, fleetapi.ChatEnded, "one", "first", "two", "second")
	if k := kept(t, r); len(k) != 0 {
		t.Errorf("after its end: %q", k)
	}
}

func TestSessionsOfNoChatGoAtTheStart(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	id := r.open("ada", "one")
	r.step(1)
	hs["a1"].answer(t, r, id, "first")
	r.step(1)
	mine := kept(t, r)
	for _, n := range []string{"agent-gone.x.jsonl", id + ".old.jsonl", id + ".part-1"} {
		os.WriteFile(filepath.Join(r.Sessions, n), nil, 0o600)
	}
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	if k := kept(t, r); !slices.Equal(k, mine) {
		t.Errorf("kept %q, want %q", k, mine)
	}
}

const secret = "lent-made-up/token+0123456789"

func TestASecretIsLentForOneTurn(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	p := r.conf.Profiles["help"]
	p.Lend = []string{"gh-read"}
	p.Commands = map[string]custom.Command{"github": {Run: []string{"gh", "api", "--method", "GET"}, Secret: map[string]string{"GH_TOKEN": "gh-read"}, Args: `repos/acme/[a-z/]+`}}
	r.conf.Profiles["help"] = p
	var mu sync.Mutex
	var log []string
	r.Log = func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); log = append(log, fmt.Sprintf(f, a...)) }
	opened := 0
	r.Lend = func(c Chat, name string) ([]byte, error) {
		opened++
		if name != "gh-read" || c.Turn == nil {
			t.Errorf("asked for %q for %+v", name, c.Turn)
		}
		return []byte(secret + "\n"), nil
	}
	h := hs["a1"]
	h.ran = func(env map[string][]byte, argv []string) (Output, error) {
		if string(env["GH_TOKEN"]) != secret || strings.Contains(strings.Join(argv, " "), secret) {
			t.Errorf("run with %q %q", env, argv)
		}
		return Output{Text: strings.Join(argv, " ") + " says " + secret, Code: "0"}, nil
	}
	ask := func(name string, args ...string) string {
		t.Helper()
		h.asks <- Call{ID: "1-1", Name: name, Args: args}
		return <-h.answers
	}
	// follow serves the commands of a live turn; here it looks once.
	id := r.open("ada", "one")
	r.step(2)
	if turn := h.turns[id+"/"+"1-1"]; !slices.Contains(turn.Tools, "mcp__fleet__github") {
		t.Errorf("tools %q", turn.Tools)
	}
	for _, bad := range [][]string{{"user"}, {"repos/acme/web", "--method=POST"}, {"-X"}, {"repos/acme/../../user"}, {}, {"repos/acme/web\n"}} {
		if s := ask("github", bad...); !strings.HasPrefix(s, "Refused") {
			t.Errorf("%q: %q", bad, s)
		}
	}
	if s := ask("other"); !strings.HasPrefix(s, "Refused") {
		t.Errorf("a command that is not there: %q", s)
	}
	if opened != 0 {
		t.Error("a refused command opened the secret")
	}
	for range 2 {
		if s := ask("github", "repos/acme/web"); s != "gh api --method GET repos/acme/web says "+blanked {
			t.Errorf("answered %q", s)
		}
	}
	if opened != 1 {
		t.Errorf("opened %d times in one turn", opened)
	}
	// Told all the same, it goes no further: not in the answer, and not in the kept session.
	k := r.keysOf(id)
	if !k.in("x"+secret) || k.safe("so: "+secret[:9]) != 4 {
		t.Error("a stream would show it")
	}
	h.answer(t, r, id, "it is "+secret)
	r.step(1)
	if len(r.keysOf(id)) != 0 || len(r.lent) != 0 {
		t.Error("it is held after the turn")
	}
	if len(kept(t, r)) != 0 {
		t.Error("the session was kept")
	}
	ms, _, _ := r.Messages(id, 0)
	mu.Lock()
	defer mu.Unlock()
	if all := fmt.Sprint(ms, log); strings.Contains(all, secret) || len(ms) != 2 {
		t.Errorf("said or logged: %s", all)
	}
}

// The turn ends while a command of it runs: what that prints reaches nobody.
func TestACommandThatOutlivesItsTurn(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	p := r.conf.Profiles["help"]
	p.Commands = map[string]custom.Command{"say": {Run: []string{"say"}, Secret: map[string]string{"K": "s"}}}
	r.conf.Profiles["help"] = p
	r.Lend = func(Chat, string) ([]byte, error) { return []byte(secret), nil }
	id := r.open("ada", "one")
	r.step(1)
	c, _ := r.Get(id)
	h := hs["a1"]
	h.ran = func(map[string][]byte, []string) (Output, error) {
		r.End(id, r.now)
		return Output{Text: secret, Code: "0"}, nil
	}
	if s := r.call(t.Context(), h, c, Call{ID: "1-1", Name: "say"}); s != blanked {
		t.Errorf("told %q", s)
	}
	if len(r.lent) != 0 {
		t.Error("it is held after the turn")
	}
}

func TestAShortSecretIsNotLent(t *testing.T) {
	t.Parallel()
	r, _, _ := newPool(t)
	r.Lend = func(Chat, string) ([]byte, error) { return []byte("abc"), nil }
	id := r.open("ada", "one")
	r.step(1)
	c, _ := r.Get(id)
	if _, err := r.lend(c, "x"); err == nil {
		t.Error("lent")
	}
	r.Lend = func(Chat, string) ([]byte, error) { return []byte(secret), nil }
	r.End(id, r.now)
	if _, err := r.lend(c, "x"); err == nil || len(r.lent) != 0 {
		t.Errorf("lent to a turn that is over: %v", err)
	}
}
