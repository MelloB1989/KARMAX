package agentchat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

func TestALongAnswerOfACommandReachesTheModel(t *testing.T) {
	t.Parallel()
	list, _ := commandFiles(custom.Profile{Commands: map[string]custom.Command{"say": {Run: []string{"say"}}}})
	if !strings.Contains(list, `"_meta":{"anthropic/maxResultSizeChars":`+fmt.Sprint(maxOutput+1000)+"}") {
		t.Error(list)
	}
}

func TestAContainerThatIsOpenTakesNoChat(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h, _ := newBox(t, "exit 0\n", "FLEET_CODE="+dir)
	open := ErrOpen{}
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); !errors.As(err, &open) || !strings.Contains(err.Error(), dir) {
		t.Fatalf("open: %v", err)
	}
	if os.Getuid() == 0 {
		t.Skip("root opens every folder")
	}
	os.Chmod(dir, 0)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatalf("closed: %v", err)
	}
	x := Turn{Chat: "agent-1", UID: 200001, ID: "1-1", Session: "s", Prompt: "hi", Files: "sum"}
	os.Chmod(dir, 0o711)
	if err := h.Start(t.Context(), x); !errors.As(err, &open) {
		t.Errorf("opened later: %v", err)
	}
	os.Chmod(dir, 0)
	x.UID++ // the chat got another user elsewhere
	if err := h.Start(t.Context(), x); !errors.Is(err, ErrUnready) {
		t.Errorf("another user's folder: %v", err)
	}
	if s, err := h.Look(t.Context(), x.Chat, x.ID); err != nil || s.State != "none" {
		t.Errorf("a refused turn began: %+v %v", s, err)
	}
	x.UID--
	if err := h.Start(t.Context(), x); err != nil {
		t.Fatal(err)
	}
	// The turn goes on by itself and writes into the folder, which goes with the test.
	until(t, "the end", func() bool { s, _ := h.Look(t.Context(), x.Chat, x.ID); return s.State == "done" })
}

type openHost struct{ *poolHost }

func (openHost) Start(context.Context, Turn) error { return ErrUnready }
func (openHost) Prepare(context.Context, string, int, io.Reader) error {
	return ErrOpen{errors.New("/srv/code can be opened")}
}

func TestAnOpenAgentIsPassedOver(t *testing.T) {
	t.Parallel()
	r, hs, order := newPool(t)
	r.Host = func(n string) Host {
		if n == "a2" {
			return hs[n]
		}
		return openHost{hs[n]}
	}
	id := r.open("ada", "one")
	r.step(3)
	r.on(id, "a2")
	hs["a2"].answer(t, r, id, "first")
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "first")
	if u := r.Unfit(); !strings.Contains(u["a1"], "/srv/code") || u["a2"] != "" {
		t.Errorf("unfit %q", u)
	}
	if c, _ := r.Get(id); len(c.Ran) != 1 {
		t.Errorf("one answer counts as %d", len(c.Ran))
	}
	*order = []string{"a1", "a3"}
	r.send(id, "two")
	r.step(4)
	if s, _, why := r.Status(id); s != fleetapi.ChatPaused || !strings.Contains(why, "not closed to chats") {
		t.Errorf("with none left: %s %q", s, why)
	}
}

// A request that was taken by a fleetd that is gone is answered, and not run again.
func TestALostCallIsAnswered(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, "exit 0\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(h.Base, "agent-1", "home", "calls")
	os.Mkdir(calls, 0o700)
	os.WriteFile(filepath.Join(calls, "7-1.req"), []byte(`{"name":"say","args":["x"]}`), 0o600)
	if c, err := h.Call(t.Context(), "agent-1"); err != nil || c.ID != "7-1" || c.lost || c.Name != "say" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err := h.Call(t.Context(), "agent-1")
	if err != nil || c.ID != "7-1" || !c.lost {
		t.Fatalf("asked for again: %+v %v", c, err)
	}
	if err := h.Answer(t.Context(), "agent-1", c.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if c, err := h.Call(t.Context(), "agent-1"); err != nil || c.ID != "" {
		t.Errorf("answered: %+v %v", c, err)
	}
	if s := (&Manager{Config: func() custom.Config { return custom.Config{} }}).call(t.Context(), nil, Chat{}, c); !strings.Contains(s, "may have run") {
		t.Error(s)
	}
}

func TestATurnGoesBeforeTheAgentsOwnWork(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, `cat <&3 > /dev/null; cat > /dev/null; printf '{"is_error":false,"result":"%s"}' "$(cat /proc/self/oom_score_adj)"`+"\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), Turn{Chat: "agent-1", UID: 200001, ID: "1-1", Session: "s", Prompt: "hi", Files: "sum"}); err != nil {
		t.Fatal(err)
	}
	var s Seen
	for end := time.Now().Add(20 * time.Second); s.State != "done" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s, _ = h.Look(t.Context(), "agent-1", "1-1")
	}
	if s.Text != "800" {
		t.Errorf("%+v", s)
	}
}

// again is fleetd started anew, with all it had.
func (r *rig) again() {
	r.t.Helper()
	was := r.Manager
	r.boot(r.DB, r.Dir)
	r.Host, r.Pool, r.Sessions, r.Lend = was.Host, was.Pool, was.Sessions, was.Lend
	if err := r.Load(); err != nil {
		r.t.Fatal(err)
	}
}

func TestARestartKnowsWhatWasLent(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"answer", "session", "gone"} {
		r, hs, _ := newPool(t)
		gone := false
		r.Lend = func(Chat, string) ([]byte, error) {
			if gone {
				return nil, errors.New("no such secret")
			}
			return []byte(secret), nil
		}
		id := r.open("ada", "one")
		r.step(1)
		c, _ := r.Get(id)
		if _, err := r.lend(c, "s"); err != nil {
			t.Fatal(err)
		}
		gone = how == "gone"
		r.again()
		said := "fine"
		if how == "answer" {
			said = "it is " + secret
		}
		hs["a1"].answer(t, r, id, said)
		if how == "session" {
			hs["a1"].sessions[id+"/"+c.Turn.Session] = "a tool said " + secret
		}
		r.step(1)
		ms, _, _ := r.Messages(id, 0)
		if last := ms[len(ms)-1].Text; strings.Contains(last, secret) || (last == "fine") != (how == "session") {
			t.Errorf("%s: answered %q", how, last)
		}
		r.now = r.now.Add(custom.DefaultIdle)
		r.step(3)
		if in := inFiles(t, r.Sessions, secret); len(in) > 0 || len(kept(t, r)) > 0 {
			t.Errorf("%s: kept %q", how, kept(t, r))
		}
		r.send(id, "two")
		r.step(1)
		if next := hs["a1"].answer(t, r, id, "second"); next.Prev != "" {
			t.Errorf("%s: it goes on from the session with the secret", how)
		}
	}
}

func TestWakingCountsAsOpen(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	r.Wake = func(_ Chat, open []Chat) error {
		if len(open) >= 1 {
			return errors.New("too many are open")
		}
		return nil
	}
	var ids []string
	for range 2 {
		id := r.open("ada", "one")
		r.step(1)
		hs["a1"].answer(t, r, id, "first")
		r.step(1)
		r.now = r.now.Add(custom.DefaultIdle)
		r.step(2)
		ids = append(ids, id)
	}
	r.send(ids[0], "two")
	r.send(ids[0], "three") // awake, it is asked nothing
	if _, err := r.Send(ids[1], "two", who.Person{Login: "ada"}, "", r.now, func() error { return nil }); !errors.As(err, new(ErrTooMany)) {
		t.Errorf("a second one woke: %v", err)
	}
	if s, _, _ := r.Status(ids[1]); s != fleetapi.ChatAsleep {
		t.Errorf("it is %s", s)
	}
}

func TestSessionsOfALoginHaveAnEnd(t *testing.T) {
	t.Parallel()
	r, hs, _ := newPool(t)
	r.mostKept = 60 // two of about 30 bytes
	var ids []string
	for _, who := range []string{"ada", "bob", "ada", "Ada"} {
		id := r.open(who, "one")
		r.step(1)
		c, _ := r.Get(id)
		hs[c.Turn.Agent].answer(t, r, id, "0123456")
		r.step(1)
		r.now = r.now.Add(time.Minute)
		ids = append(ids, id)
	}
	for i, want := range []bool{false, true, true, true} {
		if c, _ := r.Get(ids[i]); r.stored(c.ID, c.Session) != want {
			t.Errorf("the session of chat %d is there: %v", i, !want)
		}
	}
}

func TestASpareUserIsNobodyElses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.chats = map[string]*Chat{"a": {N: 7}, "b": {N: 8, UID: firstSpare + 3}}
	if got := r.spareUID(firstUID + 40); got != firstSpare+4 {
		t.Errorf("%d", got)
	}
	if got := r.spareUID(firstSpare + 9); got != firstSpare+10 {
		t.Errorf("%d", got)
	}
}
