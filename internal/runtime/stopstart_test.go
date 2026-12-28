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
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	theQuestion = "When does the ferry leave?"
	theAnswer   = "At ten past nine."
	theMail     = "Dana wants a review."
)

// stopStartWorld is what outlives a process: its store, and what the chat got.
type stopStartWorld struct {
	t    *testing.T
	rt   *KarmaxRuntime // only for its directories and store
	mu   sync.Mutex
	got  []string
	hold bool // the question's turn is at work until it is cut
	send func(ctx context.Context, text string) error
	// asked is told when the question's session has been asked.
	asked chan struct{}
	// first is what the question's session does before it waits to be cut.
	first func(ctx context.Context)
	// mailCtx is the context the mail's turn sends in.
	mailCtx func(context.Context) context.Context
}

type stopStartChannel struct {
	plainChannel
	w *stopStartWorld
}

func (c *stopStartChannel) Send(_ context.Context, target, text string) error {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	c.w.got = append(c.w.got, text)
	return nil
}

func (w *stopStartWorld) count(text string) (n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, g := range w.got {
		if g == text {
			n++
		}
	}
	return n
}

// Send is the session of every turn.
func (w *stopStartWorld) Send(ctx context.Context, _, _, text string) (agent.HarnessTurn, error) {
	if from := strings.Index(text, "## Current Task"); from >= 0 {
		text = text[from:]
	}
	if !strings.Contains(text, theQuestion) {
		if err := w.send(w.mailCtx(ctx), theMail); err != nil {
			w.t.Error(err)
		}
		return agent.HarnessTurn{Available: true, Text: "Told them."}, nil
	}
	w.mu.Lock()
	hold := w.hold
	w.mu.Unlock()
	if hold {
		w.first(ctx)
		w.asked <- struct{}{}
		<-ctx.Done()
		return agent.HarnessTurn{}, ctx.Err()
	}
	return agent.HarnessTurn{Available: true, Text: theAnswer}, nil
}

// start is a process on the world's store: its agent, and what it finds left.
func (w *stopStartWorld) start() (rt *KarmaxRuntime, a *agent.Agent, stop func()) {
	w.t.Helper()
	db, log := w.rt.store, zap.NewNop()
	b := bus.NewLog(db, "", log)
	rt = &KarmaxRuntime{store: db, log: log, cfg: w.rt.cfg, memory: w.rt.memory, pending: newPendingTriggers(), loopDefaultAgent: "a", bus: b}
	mgr := comms.NewManager(b, db, log)
	must(w.t, mgr.Register(&stopStartChannel{plainChannel{"wa"}, w}, "a"))
	w.send = func(ctx context.Context, text string) error { return mgr.SendContext(ctx, "wa", "op", text) }
	rt.comms, rt.agents = mgr, agent.NewRegistry(b, db, log)
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, memory.NewManager("a", "a", filepath.Join(w.t.TempDir(), "memory"), db, log), nil, nil)
	must(w.t, err)
	a.SetOperatorChats([]string{"op"})
	a.SetCommsSend(mgr.Send)
	a.SetCommsSendContext(mgr.SendContext)
	a.SetHarnessBrain(agent.NewHarnessBrain(w, "agent:a", "agent", nil))
	ctx, end := context.WithCancel(context.Background())
	must(w.t, a.Start(ctx))
	rt.resumeInterruptedTurns()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			end()
			if err := rt.agents.StopAll(); err != nil {
				w.t.Error(err)
			}
		})
	}
	w.t.Cleanup(stop)
	return rt, a, stop
}

func newStopStart(t *testing.T) *stopStartWorld {
	t.Setenv("KARMAX_COALESCE", "")
	return &stopStartWorld{t: t, rt: loopRuntime(t), hold: true, asked: make(chan struct{}, 9),
		first: func(context.Context) {}, mailCtx: func(ctx context.Context) context.Context { return ctx }}
}

func (w *stopStartWorld) ask(rt *KarmaxRuntime, a *agent.Agent) {
	w.t.Helper()
	q := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": theQuestion})
	q.ID = "question"
	must(w.t, rt.handTo(a, q))
	select {
	case <-w.asked:
	case <-time.After(10 * time.Second):
		w.t.Fatal("the question reached no session")
	}
}

func (w *stopStartWorld) status(id string) string {
	row, _, err := w.rt.store.AgentTurnByEvent(id)
	must(w.t, err)
	return row.Status
}

// A question is being answered, a mail's turn writes to the same chat, and the
// process stops. The next one answers the question, once.
func TestAQuestionIsAnsweredOnceThoughAMailWroteToItsChatBeforeTheStop(t *testing.T) {
	noTurn := func(ctx context.Context) context.Context { return comms.WithTurn(ctx, "") }
	for name, c := range map[string]struct {
		ledger string
		as     func(context.Context) context.Context
		crash  bool // the stop's note is not there
	}{
		"the ledger has it":                       {ledger: "1"},
		"the ledger has it, no note":              {ledger: "1", crash: true},
		"the ledger has it under no turn":         {ledger: "1", as: noTurn},
		"under no turn, no note":                  {ledger: "1", as: noTurn, crash: true},
		"nothing is written down of whose it was": {ledger: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COMMS_SEND_ONCE", c.ledger)
			w := newStopStart(t)
			if c.as != nil {
				w.mailCtx = c.as
			}
			rt, a, stop := w.start()
			w.ask(rt, a)
			mail := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"route": "mail", "body": theMail})
			mail.ID = "mail"
			must(t, rt.handTo(a, mail))
			waitUntil(t, "the mail's turn", func() bool { return w.status("mail") == store.TurnOK })
			stop()
			if got := w.status("question"); got != store.TurnRunning {
				t.Fatalf("the stop left the question %s", got)
			}
			if n := w.count(theMail); n != 1 {
				t.Fatalf("the mail was told of %d times", n)
			}
			if c.crash {
				must(t, w.rt.store.KVDelete("agent.not_answers", "question"))
			}
			w.hold = false
			_, _, stop = w.start()
			waitUntil(t, "the question's end", func() bool { return w.status("question") == store.TurnOK })
			stop()
			_, _, stop = w.start() // and it stays answered
			time.Sleep(50 * time.Millisecond)
			stop()
			if n := w.count(theAnswer); n != 1 {
				t.Errorf("answered %d times: %q", n, w.got)
			}
		})
	}
}

// The question's own answer, sent before a crash that left its row open, stands.
func TestAnAnswerGivenBeforeACrashIsNotGivenAgain(t *testing.T) {
	for _, ledger := range []string{"", "1"} {
		t.Run(fmt.Sprintf("ledger %q", ledger), func(t *testing.T) {
			t.Setenv("KARMAX_COMMS_SEND_ONCE", ledger)
			w := newStopStart(t)
			w.first = func(ctx context.Context) {
				if err := w.send(ctx, theAnswer); err != nil {
					t.Error(err)
				}
			}
			rt, a, stop := w.start()
			w.ask(rt, a)
			stop()
			// As a crash would have left it: open, and with no word of the stop.
			if _, err := w.rt.store.DB().Exec(`UPDATE agent_turns SET status = 'running', finished_at = NULL WHERE event_id = 'question'`); err != nil {
				t.Fatal(err)
			}
			w.hold = false
			_, _, stop = w.start()
			waitUntil(t, "the question's end", func() bool { return w.status("question") == store.TurnOK })
			stop()
			if n := w.count(theAnswer); n != 1 {
				t.Errorf("answered %d times: %q", n, w.got)
			}
		})
	}
}

// After a crash the rows say whose a send may have been.
func TestWhoseASendWasWhenTheProcessDied(t *testing.T) {
	const chat = "919999999999@s.whatsapp.net"
	began := time.Now().Add(-10 * time.Minute)
	at := began.Add(time.Minute)
	other := func(agentID, kind, inChat string, from, to time.Time) func(*testing.T, *store.Store, string) {
		return func(t *testing.T, st *store.Store, _ string) {
			raw, _ := json.Marshal(bus.Event{ID: "other", Kind: bus.EventKind(kind), Payload: map[string]any{"channel_id": inChat}})
			_, err := st.StartAgentTurn(store.AgentTurn{ID: "t-other", AgentID: agentID, EventID: "other", EventKind: kind, EventJSON: string(raw), Attempt: 1, StartedAt: from})
			must(t, err)
			if !to.IsZero() {
				_, err := st.DB().Exec(`UPDATE agent_turns SET status = 'ok', finished_at = ? WHERE event_id = 'other'`, to)
				must(t, err)
			}
		}
	}
	task := func(status string, made, touched time.Time) func(*testing.T, *store.Store, string) {
		return func(t *testing.T, st *store.Store, _ string) {
			_, err := st.CreateTask(store.Task{ID: "k", AgentID: "nexus", Goal: "send it", Status: status})
			must(t, err)
			_, err = st.DB().Exec(`UPDATE tasks SET created_at = ?, updated_at = ? WHERE id = 'k'`, made, touched)
			must(t, err)
		}
	}
	note := func(ids string) func(*testing.T, *store.Store, string) {
		return func(t *testing.T, st *store.Store, event string) {
			must(t, st.KVSet("agent.not_answers", event, ids, time.Hour))
		}
	}
	msg, hook := string(bus.EventCommsMessage), string(bus.EventWebhookFired)
	none := func(*testing.T, *store.Store, string) {}
	for name, c := range map[string]struct {
		turn  string // the ledger's; "-" is not in the ledger, "own" the turn's, "batch" its lane turn's
		left  func(t *testing.T, st *store.Store, event string)
		spoke bool
		off   bool // whether it spoke while sends are not written down
	}{
		"its own":                     {"own", other("nexus", hook, "", began, time.Time{}), true, true},
		"its lane turn's":             {"batch", other("nexus", hook, "", began, time.Time{}), true, true},
		"another turn's":              {"other", none, false, true},
		"no turn's, alone":            {"", none, true, true},
		"not in it, alone":            {"-", none, true, true},
		"no turn's, a turn open":      {"", other("nexus", hook, "", began, time.Time{}), false, true},
		"not in it, a turn open":      {"-", other("nexus", hook, "", began, time.Time{}), false, true},
		"another agent's turn open":   {"", other("b", msg, chat, began, time.Time{}), false, true},
		"another chat's turn open":    {"", other("nexus", msg, "client-1", began, time.Time{}), false, true},
		"the same chat's next waits":  {"", other("nexus", msg, chat, began.Add(30*time.Second), time.Time{}), true, true},
		"a turn over before it":       {"", other("nexus", hook, "", began, at.Add(-10*time.Second)), true, true},
		"a turn begun after it":       {"", other("nexus", hook, "", at.Add(10*time.Second), time.Time{}), true, true},
		"a task in hand":              {"", task(store.TaskWorking, began, began), false, true},
		"a task done since":           {"", task(store.TaskDone, began, at.Add(time.Minute)), false, true},
		"a task done before it":       {"", task(store.TaskDone, began, at.Add(-10*time.Second)), true, true},
		"a task made after it":        {"", task(store.TaskWorking, at.Add(10*time.Second), at.Add(20*time.Second)), true, true},
		"the stop found it another's": {"", note(`["m1"]`), false, false},
		"the stop found others":       {"", note(`["m0"]`), true, true},
	} {
		for _, on := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, ledger %v", name, on), func(t *testing.T) {
				t.Setenv("KARMAX_COMMS_SEND_ONCE", map[bool]string{true: "1"}[on])
				rt := runtimeWithStore(t)
				turn := turnFor(t, chat, began)
				saidAt(t, rt.store, "m1", chat, "At ten past nine.", at)
				if on && c.turn != "-" {
					of := c.turn
					switch of {
					case "own":
						of = turn.EventID
					case "batch":
						ids, _ := json.Marshal([]string{"e0", turn.EventID})
						_, err := rt.store.DB().Exec(`INSERT INTO turn_batches (id, agent_id, lanes, event_ids, status, started_at) VALUES ('batch', 'nexus', '[]', ?, 'open', 1)`, string(ids))
						must(t, err)
					}
					raw, _ := json.Marshal(comms.SendRecord{Target: chat, Text: "At ten past nine.", Turn: of, State: comms.SendSent, At: at})
					must(t, rt.store.KVSet("comms.sends", "k", string(raw), time.Hour))
				}
				c.left(t, rt.store, turn.EventID)
				want := c.off
				if on {
					want = c.spoke
				}
				if got := rt.turnAlreadySpoke(turn); got != want {
					t.Errorf("it counts as having spoken: %v, want %v", got, want)
				}
			})
		}
	}
}
