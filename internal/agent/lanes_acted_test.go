package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// What counts as having acted, when a turn fails because the model is down.

type lookTool struct {
	name     string
	readOnly bool
}

func (l *lookTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: l.name, ReadOnly: l.readOnly}
}
func (l *lookTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult("ok"), nil
}

func TestATurnThatOnlyReadWaitsAndOneThatMayHaveActedIsClosed(t *testing.T) {
	for name, c := range map[string]struct {
		calls []string
		sends bool
		waits bool
	}{
		"only tools that say they read":          {calls: []string{"look.up", "look.around"}, waits: true},
		"a tool that failed but does not say":    {calls: []string{"look.up", "do.it"}},
		"a tool nobody here has":                 {calls: []string{"mcp__elsewhere__thing"}},
		"a tool that says it reads, yet it sent": {calls: []string{"look.up"}, sends: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", nil)
			r.a.mu.Lock()
			r.a.allTools = []tools.Tool{&lookTool{name: "look.up", readOnly: true}, &lookTool{name: "look.around", readOnly: true}, &lookTool{name: "do.it"}}
			r.a.mu.Unlock()
			var records []karmahelper.ToolCallRecord
			for _, n := range c.calls {
				rec := karmahelper.ToolCallRecord{Name: n}
				if n == "do.it" {
					rec.Result, rec.Error = tools.ToolResult{IsError: true}, errors.New("refused")
				}
				records = append(records, rec)
			}
			r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
				if c.sends {
					_ = r.a.commsSend("wa", "a-client", "a note")
				}
				return "", records, errors.New("all models failed")
			}}))
			r.failOn("")
			e := says(operatorChat, "what is on today")
			r.send(e)
			if c.waits {
				r.waitOut(true)
				if got := r.statuses([]bus.Event{e}); got[store.TurnFailed] != 0 {
					t.Fatalf("closed though it only read: %v", got)
				}
				r.recovered()
				r.askedAgain()
				r.waitIdle()
				if got := r.statuses([]bus.Event{e}); got[store.TurnOK] != 1 {
					t.Fatalf("after the model is back: %v", got)
				}
				return
			}
			eventually(t, "it is closed", func() bool { return r.statuses([]bus.Event{e})[store.TurnFailed] == 1 })
			r.waitIdle()
			if c.sends {
				if got := r.ledger("a-client"); len(got) != 1 {
					t.Fatalf("the client got %q", got)
				}
			}
		})
	}
}

// A shared turn over seven of the operator's messages sent once, to someone
// else, and failed. Its messages are closed, not run again, and the notice
// says what went out and names those left: five, then how many more.
func TestAFailedSharedTurnNamesWhatItLeft(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		_ = r.a.commsSend("wa", "a-client", "the quote you asked for")
		return "", nil, errors.New("all models failed")
	}}))
	release := r.busyWith()
	var evs []bus.Event
	for i := range 7 {
		evs = append(evs, says(operatorChat, fmt.Sprintf("operator question number %d about the roof and the gutters", i)))
	}
	r.send(evs...)
	r.waitScreened(len(evs))
	r.failOn("operator question")
	release()
	eventually(t, "all closed", func() bool { return r.statuses(evs)[store.TurnFailed] == len(evs) })
	r.waitIdle()
	if n := len(r.ledger("a-client")); n != 1 {
		t.Fatalf("the quote went %d times", n)
	}
	said := h.all()
	if len(said) != 1 {
		t.Fatalf("the operator was told %d things: %q", len(said), said)
	}
	got := said[0]
	for _, want := range []string{"those 7 messages", "the quote you asked for", "operator question number 0 about the roof and…", "operator question number 4", "and 2 more", "do it"} {
		if !strings.Contains(got, want) {
			t.Errorf("the notice lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "number 5") || strings.Contains(got, "gutters") {
		t.Errorf("more than five, or more than their first words:\n%s", got)
	}
}

func TestFirstWords(t *testing.T) {
	for in, want := range map[string]string{
		"short one": "short one",
		"one two three four five six seven eight nine": "one two three four five six seven eight…",
		strings.Repeat("x", 70):                        strings.Repeat("x", 60) + "…",
	} {
		if got := firstWords(in, 8); got != want {
			t.Errorf("firstWords(%q) = %q, want %q", in, got, want)
		}
	}
}

// What a failed turn did, asked directly. A failure that says nothing of its
// tools may have acted; a send recorded in the very millisecond the turn began
// is the turn's.
func TestWhatItDidAtItsEdges(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	started := time.UnixMilli(r.clock.Now().UnixMilli())
	b := &turnBatch{id: "edge-turn"}

	if did, acted := l.whatItDid(b, started, nil, errors.New("no word of its tools")); !acted || did != nil {
		t.Errorf("a failure that says nothing of its tools: acted %v, did %+v", acted, did)
	}

	if err := r.st.BeginTurnSend(store.TurnSend{ID: "edge-send", BatchID: b.id, ChannelID: "wa", Chat: "a-client", Content: "sent as it began", CreatedAt: started}); err != nil {
		t.Fatal(err)
	}
	if err := r.st.EndTurnSend("edge-send", true); err != nil {
		t.Fatal(err)
	}
	did, acted := l.whatItDid(b, started, nil, &turnFailure{err: errors.New("down")})
	if !acted || did == nil || len(did.Sent) != 1 {
		t.Errorf("a send in the turn's first millisecond: acted %v, did %+v", acted, did)
	}
}

// One reply to a chat that sent several of the turn's messages cannot be told
// to answer each: all of them are named. A chat's single message, replied to,
// is not.
func TestOneReplyDoesNotAnswerSeveralMessages(t *testing.T) {
	var h heard
	r := laneAgent(t, "0s", h.listen)
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		_ = r.a.commsSend("wa", operatorChat, "an answer to one of them")
		return "", nil, errors.New("all models failed")
	}}))
	release := r.busyWith()
	evs := []bus.Event{says(operatorChat, "first of mine"), says(operatorChat, "second of mine"), says(operatorChat, "third of mine")}
	r.send(evs...)
	r.waitScreened(len(evs))
	r.failOn("of mine")
	release()
	eventually(t, "all closed", func() bool { return r.statuses(evs)[store.TurnFailed] == len(evs) })
	r.waitIdle()
	said := h.all()
	if len(said) != 1 {
		t.Fatalf("told %q", said)
	}
	for _, w := range []string{"first of mine", "second of mine", "third of mine"} {
		if !strings.Contains(said[0], w) {
			t.Errorf("%q is not named:\n%s", w, said[0])
		}
	}
	d := &turnDid{Sent: []store.TurnSend{{Chat: "a-client", Status: store.SendSent}}}
	if left := r.a.unanswered([]bus.Event{says("a-client", "just this"), says(operatorChat, "and this")}, d); len(left) != 1 || !strings.Contains(left[0], "and this") {
		t.Errorf("left: %q", left)
	}
}
