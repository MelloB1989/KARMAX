package agentchat

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// stopHost is a fakeHost whose turns can be stopped, and say said until then.
type stopHost struct {
	*fakeHost
	said   string
	refuse bool
	stops  *[]string
}

func (h stopHost) Stop(_ context.Context, chat, turn string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost || h.refuse {
		return errors.New("no route")
	}
	*h.stops = append(*h.stops, turn)
	if s, ok := h.seen[chat+"/"+turn]; ok && s.State == "running" {
		h.seen[chat+"/"+turn] = Seen{State: "done", Err: "claude ended with 143"}
	}
	return nil
}

func (h stopHost) Wrote(_ context.Context, _, _ string, w io.Writer) error {
	_, err := io.WriteString(w, h.said)
	return err
}

func (r *rig) stoppable(said string) *stopHost {
	h := &stopHost{fakeHost: r.hosts["a1"], said: said, stops: &[]string{}}
	r.Host = func(string) Host { return *h }
	return h
}

var bob = who.Person{Login: "bob"}

// stop stops the chat's answer as bob, and has the manager see to it.
func (r *rig) stop(id string) bool {
	r.t.Helper()
	did := make(chan bool, 1)
	go func() {
		ok, err := r.Manager.Stop(context.Background(), id, bob, time.Now())
		if err != nil {
			r.t.Error(err)
		}
		did <- ok
	}()
	for {
		select {
		case ok := <-did:
			return ok
		case <-time.After(5 * time.Millisecond):
			if c, _ := r.Get(id); c.Turn == nil || c.Turn.Stop != nil {
				r.step(1)
			}
		}
	}
}

func (r *rig) last(id string) ledger.ChatMessage {
	r.t.Helper()
	m, err := r.LastMessage(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

func TestAStoppedAnswerKeepsItsWords(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	h := r.stoppable("\n" + begins + says("The first ") + says("half"))
	id := r.open("ada", "one")
	r.step(2)
	if !r.stop(id) {
		t.Fatal("nothing was stopped")
	}
	r.want(id, fleetapi.ChatIdle, "one", "The first half")
	if m := r.last(id); m.Role != fleetapi.TurnAssistant || m.More.Stopped == nil || m.More.Stopped.By.Login != "bob" || m.More.Stopped.At.IsZero() {
		t.Errorf("filed %+v", m)
	}
	if len(*h.stops) == 0 || len(h.ended) != 0 {
		t.Errorf("stopped %q, ended %q: the chat's folder stays", *h.stops, h.ended)
	}
	// A second one finds nothing, and changes nothing.
	if r.stop(id) {
		t.Error("a stop with no answer running says that it stopped one")
	}
	r.want(id, fleetapi.ChatIdle, "one", "The first half")
	// The next message goes on in the same chat, with what was said.
	r.send(id, "two")
	r.step(2)
	got := r.hosts["a1"].finish(ok("done"))
	if len(got) != 1 || !strings.Contains(got[0], "stopped your last answer") || !strings.Contains(got[0], "The first half") || !strings.Contains(got[0], "two") {
		t.Errorf("the next prompt: %q", got)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "The first half", "two", "done")
	if r.last(id).More.Stopped != nil {
		t.Error("the next answer is marked too")
	}
}

func TestAStopLeavesWhatWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stoppable("")
	id := r.open("ada", "one")
	r.step(2)
	r.send(id, "two")
	r.stop(id)
	r.step(2)
	got := r.hosts["a1"].finish(ok("to two"))
	if len(got) != 1 || !strings.Contains(got[0], "two") {
		t.Fatalf("what waited was not asked: %q", got)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "one", "two", fleetapi.ChatStoppedText, "to two")
}

// A stop is no failure: the turn is not tried again, also when fleetd starts anew or the agent is out of reach.
func TestAStopHoldsOverARestart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	h := r.stoppable("")
	id := r.open("ada", "one")
	r.step(2)
	h.refuse = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go r.Manager.Stop(ctx, id, bob, time.Now())
	until(t, "the stop is noted", func() bool { c, _ := r.Get(id); return c.Turn == nil || c.Turn.Stop != nil })
	r.step(2)
	r.want(id, fleetapi.ChatWorking, "one")
	r.boot(r.DB, r.Dir)
	r.Host = func(string) Host { h := *h; h.refuse = false; return h }
	r.step(2)
	r.want(id, fleetapi.ChatIdle, "one", fleetapi.ChatStoppedText)
	if n := len(r.hosts["a1"].turns); n != 1 {
		t.Errorf("%d turns ran", n)
	}
}

// An answer that was whole before the stop is the answer.
func TestAStopThatComesLate(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(2)
	r.stoppable("")
	r.hosts["a1"].finish(ok("whole"))
	r.step(1)
	if r.stop(id) {
		t.Error("it says that it stopped it")
	}
	r.want(id, fleetapi.ChatIdle, "one", "whole")
}

// The script ends the turn's process and no more: the folder is there for the next.
func TestTheStopScript(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, saysClaude)
	turn := Turn{Chat: "agent-1", UID: 200001, ID: "5-1", Session: "s1", Tools: custom.DefaultTools, Prompt: "hi", Files: "sum"}
	if err := h.Stop(t.Context(), turn.Chat, turn.ID); err != nil {
		t.Errorf("one that never began: %v", err)
	}
	if err := h.Prepare(t.Context(), turn.Chat, turn.UID, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), turn); err != nil {
		t.Fatal(err)
	}
	home := h.Base + "/agent-1/home"
	until(t, "claude runs", func() bool { _, err := os.Stat(home + "/say"); return err == nil })
	// Not root here: the chat's user is a name in the stand-ins, and its processes are those with its folder.
	script(t, bin, "stat", `case "$*" in *%u*) echo 200001;; *) exec /usr/bin/stat "$@";; esac`+"\n")
	script(t, bin, "pkill", `echo "$*" >> "`+home+`/../pkill"; /usr/bin/pkill -KILL -f "`+home+`/say"; exec /usr/bin/pkill -KILL -f "`+h.Base+`/bin/claude"`+"\n")
	if err := h.Stop(t.Context(), turn.Chat, turn.ID); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(home + "/../pkill"); !strings.HasPrefix(string(b), "-TERM -U 200001") {
		t.Errorf("pkill was asked %q", b)
	}
	if err := exec.Command("flock", "-n", h.Base+"/agent-1/turns/5-1.lock", "true").Run(); err != nil {
		t.Errorf("the turn still runs: %v", err)
	}
	if err := h.Stop(t.Context(), turn.Chat, turn.ID); err != nil {
		t.Errorf("once more: %v", err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Errorf("the chat's folder: %v", err)
	}
}

// What a stopped turn said is kept whole but for the beginning of a key at its end.
func TestWhatAStoppedTurnSaid(t *testing.T) {
	t.Parallel()
	read := func(lent keys, in ...string) *reader {
		r := &reader{turn: "1-1", tell: func(Live) {}, end: func() {}, lent: func() keys { return lent }}
		io.WriteString(r, madeUpKey+"\n\n"+strings.Join(in, ""))
		return r
	}
	for _, x := range []struct{ got, want string }{
		{read(nil, begins, says("First."), begins, says("And the "), says("second")).said(), "First.\n\nAnd the second"},
		{read(nil, begins, says("It is "+madeUpKey[:9])).said(), "It is"},
		{read(forms("lent secret"), begins, says("It is lent sec")).said(), "It is"},
	} {
		if x.got != x.want {
			t.Errorf("%q, want %q", x.got, x.want)
		}
	}
	if r := read(nil, begins, says(madeUpKey)); !r.leak {
		t.Error("a whole key is not seen")
	}
}
