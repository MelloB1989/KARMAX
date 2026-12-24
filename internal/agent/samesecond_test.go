package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// engine answers each turn, after doing whatever the test has it do.
type engine func(prompt string) string

func (e engine) Send(_ context.Context, _, _, text string) (HarnessTurn, error) {
	return HarnessTurn{Available: true, Text: e(text)}, nil
}

// answering is an agent whose sends are recorded as comms records them, and
// whose operator writes in the chats op-1 and op-2.
func answering(t *testing.T, e engine) (a *Agent, ask func(chat, text string), sent func() []string) {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a = NewAgent(AgentDef{ID: "a", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
	a.SetOperatorChats([]string{"op-1", "op-2"})
	var mu sync.Mutex
	var out []string
	a.SetCommsSend(func(_, target, content string) error {
		mu.Lock()
		defer mu.Unlock()
		out = append(out, target+": "+content)
		return s.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("out-%d", len(out)), ChannelID: target,
			ChannelType: "whatsapp", Direction: "outbound", Content: content})
	})
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	a.memoryModel, a.summaryModel = nil, nil
	a.SetHarnessBrain(NewHarnessBrain(e, "k", "agent", nil))
	n := 0
	ask = func(chat, text string) {
		n++
		ev := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "karmax_channel_id": "wa",
			"channel_type": "whatsapp", "content": text})
		if err := a.Send(ev); err != nil {
			t.Fatal(err)
		}
	}
	sent = func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), out...) }
	return a, ask, sent
}

// aNewSecond waits for one to begin, so what follows fits inside it.
func aNewSecond() { time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) }

func eventuallySent(t *testing.T, sent func() []string, want ...string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); len(sent()) < len(want) && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // for one too many
	got := sent()
	if len(got) != len(want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sent %q, want %q", got, want)
		}
	}
}

func echoOf(prompt string) string {
	for _, w := range []string{"alpha", "bravo"} {
		if strings.Contains(prompt, w) {
			return "about " + w
		}
	}
	return "about nothing"
}

// The record of sends is kept to the second. A turn that begins in the second
// the last answer went out took that answer for its own, and stayed silent.
func TestTwoTurnsInOneSecondAreBothAnswered(t *testing.T) {
	for name, chats := range map[string][2]string{"one chat": {"op-1", "op-1"}, "two chats": {"op-1", "op-2"}} {
		t.Run(name, func(t *testing.T) {
			_, ask, sent := answering(t, echoOf)
			aNewSecond()
			ask(chats[0], "alpha")
			eventuallySent(t, sent, chats[0]+": about alpha")
			ask(chats[1], "bravo")
			eventuallySent(t, sent, chats[0]+": about alpha", chats[1]+": about bravo")
		})
	}
}

// The turn that did answer through a tool is not answered for again, though
// the answer before it went out in the same second.
func TestAnAnswerSentByAToolIsNotSentAgainInTheSameSecond(t *testing.T) {
	var a *Agent
	a, ask, sent := answering(t, func(prompt string) string {
		if strings.Contains(prompt, "bravo") {
			if err := a.commsSend("wa", "op-1", "bravo, by tool"); err != nil {
				t.Error(err)
			}
			return "I have told them about bravo"
		}
		return echoOf(prompt)
	})
	aNewSecond()
	ask("op-1", "alpha")
	eventuallySent(t, sent, "op-1: about alpha")
	ask("op-1", "bravo")
	eventuallySent(t, sent, "op-1: about alpha", "op-1: bravo, by tool")
}

// The same for a turn that finished after its caller gave up on it.
func TestALateAnswerIsNotWithheldForTheLastTurnsAnswer(t *testing.T) {
	a, _, sent := answering(t, echoOf)
	aNewSecond()
	start := time.Now().Truncate(time.Second)
	_ = a.commsSend("wa", "op-1", "the last answer")
	evt := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "karmax_channel_id": "wa", "content": "q"})
	late := a.lateReplyFor(evt, start, "q", func() bool { return false }, a.sentTo("op-1"))
	late(HarnessTurn{Text: "the late answer"})
	eventuallySent(t, sent, "op-1: the last answer", "op-1: the late answer")
	late(HarnessTurn{Text: "once more"}) // its own answer does count
	eventuallySent(t, sent, "op-1: the last answer", "op-1: the late answer")
}
