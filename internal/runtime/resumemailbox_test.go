package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// killWordsN is n words, none of them inside another: w01, w02 and so on.
func killWordsN(n int) []string {
	words := make([]string, n)
	for i := range words {
		words[i] = fmt.Sprintf("w%02d", i+1)
	}
	return words
}

// withKillWords makes the kill sessions answer about these words for one test.
func withKillWords(t *testing.T, words []string) {
	old := killWords
	killWords = words
	t.Cleanup(func() { killWords = old })
}

// killMessages are the messages of one chat, one per word, a millisecond
// apart, as the router would hand them over.
func killMessages(words []string, at time.Time) []bus.Event {
	var evs []bus.Event
	for i, w := range words {
		id := fmt.Sprintf("m%d", i+1)
		e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{
			"channel_id": killChat, "karmax_channel_id": "wa", "channel_type": "whatsapp", "sender_id": "p-" + killChat,
			"sender_name": "P", "content": "tell me about " + w, "message_id": id, "id": id, "audience": "dm",
		})
		e.ID = "ev-" + id
		e.Timestamp = at.Add(time.Duration(i) * time.Millisecond)
		evs = append(evs, e)
	}
	return evs
}

// mailboxRuntime is a runtime with one agent, "a", whose session answers what
// it is asked about (killSender) and whose sends are listed in order.
func mailboxRuntime(t *testing.T) (*KarmaxRuntime, *agent.Agent, func() []string) {
	t.Helper()
	for _, d := range []string{"KARMAX_LOOPS_DIR", "KARMAX_RECIPES_DIR", "KARMAX_DATA_DIR"} {
		t.Setenv(d, t.TempDir())
	}
	t.Setenv("KARMAX_COALESCE", "")
	dir := t.TempDir()
	s, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	rt := &KarmaxRuntime{store: s, log: zap.NewNop(), cfg: &config.KarmaxConfig{},
		memory: memory.NewFactory(t.TempDir(), s, zap.NewNop()), pending: newPendingTriggers(),
		loopDefaultAgent: "a", bus: bus.NewLog(s, "", zap.NewNop())}
	rt.agents = agent.NewRegistry(rt.bus, s, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, memory.NewManager("a", "a", filepath.Join(dir, "memory"), s, zap.NewNop()), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{killChat})
	var mu sync.Mutex
	var sent []string
	a.SetCommsSend(func(_, target, content string) error {
		mu.Lock()
		sent = append(sent, content)
		mu.Unlock()
		return s.SaveChannelMessage(store.StoredChannelMessage{ID: fmt.Sprintf("out-%d", time.Now().UnixNano()), ChannelID: target,
			ChannelType: "whatsapp", Direction: "outbound", Content: content})
	})
	a.SetHarnessBrain(agent.NewHarnessBrain(killSender{}, "agent:a", "agent", nil))
	return rt, a, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

// cutTurns journals events as turns a killed process left running.
func cutTurns(t *testing.T, s *store.Store, evs []bus.Event) {
	t.Helper()
	for _, e := range evs {
		raw, _ := json.Marshal(e)
		if _, err := s.StartAgentTurn(store.AgentTurn{ID: "t-" + e.ID, AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
			EventJSON: string(raw), Attempt: 1, StartedAt: e.Timestamp}); err != nil {
			t.Fatal(err)
		}
	}
}

// answeredInOrder waits until every word has an answer, and says what is
// missing, repeated or out of order.
func answeredInOrder(t *testing.T, sent func() []string, words []string, within time.Duration) {
	t.Helper()
	var got []string
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got = sent(); len(got) >= len(words) {
			break
		}
	}
	time.Sleep(100 * time.Millisecond) // anything more that comes
	got = sent()
	want := make([]string, len(words))
	for i, w := range words {
		want[i] = "about " + w
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("answered %d of %d: %q", len(got), len(words), got)
	}
}

// More cut turns of one chat than its mailbox holds (32): the rest wait their
// turn, in order, rather than being marked failed with no word to anyone.
func TestMoreCutTurnsThanAMailboxHoldsAreAllTakenUpInOrder(t *testing.T) {
	// All 46 words are known before the agent starts: its session reads them.
	words := killWordsN(46)
	withKillWords(t, words)
	rt, a, sent := mailboxRuntime(t)
	cutTurns(t, rt.store, killMessages(words[:45], time.Now().Add(-time.Minute)))
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(dumpTables(rt.store, "agent_turns"))
		}
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	began := time.Now()
	rt.resumeInterruptedTurns()
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the start waited %v for the cut turns", took)
	}
	// A message that comes now, as the router hands it over, waits behind them.
	late := killMessages(words, time.Now())[45]
	if !rt.openTurn(late) {
		t.Fatal("the new message's turn was not opened")
	}
	if err := a.Send(late); err != nil {
		t.Fatalf("a new message was refused behind turns a restart took up: %v", err)
	}
	answeredInOrder(t, sent, words, time.Minute) // slow under -race
	var failed int
	if err := rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status <> 'ok'`).Scan(&failed); err != nil || failed != 0 {
		t.Errorf("%d turns not ok (%v):\n%s", failed, err, dumpTables(rt.store, "agent_turns"))
	}
}

// heldSender answers as killSender does once it is let go.
type heldSender struct{ hold chan struct{} }

func (h heldSender) Send(ctx context.Context, sys, user, text string) (agent.HarnessTurn, error) {
	select {
	case <-h.hold:
	case <-ctx.Done():
		return agent.HarnessTurn{}, ctx.Err()
	}
	return killSender{}.Send(ctx, sys, user, text)
}

// A cut turn waiting its turn is still the restart's in the journal: another
// kill now takes it up again, as often as before, and in the order its
// messages came, though the one at work when it struck began later.
func TestACutTurnWaitingItsTurnSurvivesAnotherKill(t *testing.T) {
	words := killWordsN(40)
	withKillWords(t, words)
	rt, a, _ := mailboxRuntime(t)
	cutTurns(t, rt.store, killMessages(words, time.Now().Add(-time.Minute)))
	hold := make(chan struct{})
	defer close(hold)
	a.SetHarnessBrain(agent.NewHarnessBrain(heldSender{hold}, "agent:a", "agent", nil))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	rt.resumeInterruptedTurns()
	var running int
	for end := time.Now().Add(5 * time.Second); running == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		_ = rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status = 'running'`).Scan(&running)
	}
	var waiting, bumped int
	_ = rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status = 'interrupted'`).Scan(&waiting)
	_ = rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status = 'interrupted' AND attempt <> 1`).Scan(&bumped)
	if running != 1 || waiting != 39 || bumped != 0 {
		t.Fatalf("%d running, %d waiting (%d of them counted as tried again); want 1, 39 and 0:\n%s",
			running, waiting, bumped, dumpTables(rt.store, "agent_turns"))
	}
	// Killed now: the next start finds every one, in order.
	again, err := rt.store.ReapStaleTurns(time.Now(), maxTurnAttemptsOff)
	if err != nil {
		t.Fatal(err)
	}
	inOrder(again)
	if len(again) != 40 {
		t.Fatalf("the next start found %d of 40", len(again))
	}
	for i, tr := range again {
		if want := fmt.Sprintf("ev-m%d", i+1); tr.EventID != want || tr.Status != store.TurnInterrupted {
			t.Fatalf("the next start's turn %d is %s (%s), want %s", i, tr.EventID, tr.Status, want)
		}
	}
}

// A cut turn the agent cannot take is not dropped without a word.
func TestACutTurnThatCannotBeHandedOnIsToldOf(t *testing.T) {
	words := killWordsN(2)
	withKillWords(t, words)
	rt, _, _ := mailboxRuntime(t) // never started
	cutTurns(t, rt.store, killMessages(words, time.Now().Add(-time.Minute)))
	rt.resumeInterruptedTurns()
	notes, err := rt.store.ListNotifications(10)
	if err != nil {
		t.Fatal(err)
	}
	told := strings.Join(noteBodies(notes), "\n")
	if !strings.Contains(told, "could not take them up again") || !strings.Contains(told, "w01") || !strings.Contains(told, "w02") {
		t.Fatalf("the operator was told: %q", told)
	}
}

// A message its agent refuses (a chat too far behind) is handed over again by
// the bus; that is not another attempt at a turn that never began, and three
// refusals do not leave it to be given up at the next restart.
func TestARefusedMessageIsNotCountedAsTriedAgain(t *testing.T) {
	words := killWordsN(1)
	withKillWords(t, words)
	rt, a, _ := mailboxRuntime(t)
	e := killMessages(words, time.Now())[0]
	for range 3 {
		if err := rt.handTo(a, e); err == nil {
			t.Fatal("an agent that is not running took a message")
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	hold := make(chan struct{})
	defer close(hold)
	a.SetHarnessBrain(agent.NewHarnessBrain(heldSender{hold}, "agent:a", "agent", nil))
	if err := rt.handTo(a, e); err != nil {
		t.Fatal(err)
	}
	var attempt int
	if err := rt.store.DB().QueryRow(`SELECT attempt FROM agent_turns WHERE event_id = ?`, e.ID).Scan(&attempt); err != nil || attempt != 1 {
		t.Fatalf("attempt %d (%v) after three refusals and one turn; want 1", attempt, err)
	}
}

// resumeStarted is resumeInterruptedTurns as the daemon calls it, with its
// agents running (they start first), and waits until what it handed on has
// been taken up.
func resumeStarted(t *testing.T, rt *KarmaxRuntime) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	for _, a := range rt.agents.List() {
		a.SetHarnessBrain(agent.NewHarnessBrain(killSender{}, "agent:"+a.Def().ID, "agent", nil))
		if err := a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Stop() })
	}
	t.Cleanup(stop)
	rt.resumeInterruptedTurns()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		var open int
		_ = rt.store.DB().QueryRow(`SELECT COUNT(*) FROM agent_turns WHERE status IN ('interrupted', 'running')`).Scan(&open)
		if open == 0 {
			return
		}
	}
}

// reachedLane says an event was handed to the lanes, whose turns count their
// own attempts in its row.
func reachedLane(t *testing.T, rt *KarmaxRuntime, id string) bool {
	t.Helper()
	var n int
	if err := rt.store.DB().QueryRow(`SELECT COUNT(*) FROM lane_events WHERE event_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}
