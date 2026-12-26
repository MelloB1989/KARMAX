package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// unanswered is a word the fake decision model never answers about.
const unanswered = "zulu"

// slowFor is how long the slow decision model takes to answer: longer than
// the quiet time of the tests that use it, within the client's timeout.
const slowFor = 1500 * time.Millisecond

// fakeModel is the decision model behind a real reflex client. As it is set:
// "down", every call fails; "mixed", a message with the word unanswered gets
// no answer and any other is new work; "back", every message joins the first
// item it is shown; "slow", no answer of use, after slowFor.
type fakeModel struct {
	mu   sync.Mutex
	mode string
}

func (m *fakeModel) set(mode string) {
	m.mu.Lock()
	m.mode = mode
	m.mu.Unlock()
}

func (m *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State     json.RawMessage            `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.mu.Lock()
	mode := m.mode
	m.mu.Unlock()
	var st struct {
		New struct {
			Says string `json:"says"`
		} `json:"new_event"`
	}
	_ = json.Unmarshal(req.State, &st)
	if mode == "slow" { // an answer of no use, which is no outage
		time.Sleep(slowFor)
		http.Error(w, "no use", http.StatusBadRequest)
		return
	}
	if mode == "down" || mode == "mixed" && strings.Contains(st.New.Says, unanswered) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	join := mode == "back" && req.Questions["A"] != nil
	answers := jev.Answers{}
	for id := range req.Questions {
		switch {
		case id == "item" && join:
			answers[id] = jev.Answer{Type: jev.TypeChoice, Choice: "A", Confidence: 0.95, Probabilities: map[string]float64{"A": 0.95, "new": 0.05}}
		case id == "item":
			answers[id] = jev.Answer{Type: jev.TypeChoice, Choice: "new", Confidence: 0.95, Probabilities: map[string]float64{"new": 0.95}}
		case id == "A" && join:
			answers[id] = jev.Answer{Type: jev.TypeNoul, Noul: 0.95}
		default:
			answers[id] = jev.Answer{Type: jev.TypeNoul, Noul: 0.02}
		}
	}
	body, _ := json.Marshal(jev.Result{Model: "jev-test", Answers: answers})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// burst is the real router, record of work (one actor, claims enforced) and
// one agent, with the decision model as model says: "no key" (none set), or
// a fakeModel's mode.
type burst struct {
	rt    *KarmaxRuntime
	s     *hookSender
	model *fakeModel
	a     *agent.Agent
	end   context.CancelFunc
	ids   map[string]string // by text
	// routing is held while the first start's router hands an event over;
	// stop takes it, as a process that ends has no router left.
	routing sync.Mutex
}

func newBurst(t *testing.T, model string) *burst {
	t.Helper()
	return newBurstOf(t, "on", model)
}

// newBurstOf is newBurst with KARMAX_WORK as mode.
func newBurstOf(t *testing.T, mode, model string) *burst {
	t.Helper()
	t.Setenv("KARMAX_COALESCE", "2s")
	t.Setenv("KARMAX_WORK_SESSIONS", "2")
	b := &burst{rt: newClaims(t, mode, "1").rt, s: &hookSender{in: make(chan struct{}, 50)}, ids: map[string]string{}}
	if model != "no key" {
		b.model = &fakeModel{mode: model}
		srv := httptest.NewServer(b.model)
		t.Cleanup(srv.Close)
		ev, err := reflex.New(reflex.Config{Enabled: true, APIKey: "test-key", BaseURL: srv.URL, Timeout: 2 * time.Second}, zap.NewNop())
		must(t, err)
		b.rt.reflex = ev
	}
	b.rt.routedKinds = []bus.EventKind{bus.EventCommsMessage}
	b.start(t)
	return b
}

// start is a start of KARMAX: its agent, the record's router and the agents'.
func (b *burst) start(t *testing.T) {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	b.end = end
	b.rt.agents = agent.NewRegistry(b.rt.bus, b.rt.store, zap.NewNop())
	a, err := b.rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"},
		memory.NewManager("a", "a", filepath.Join(t.TempDir(), "memory"), b.rt.store, zap.NewNop()), nil, nil)
	must(t, err)
	a.SetHarnessBrain(agent.NewHarnessBrain(b.s, "agent:a", "orchestrator", nil))
	b.a = a
	b.rt.startWork(ctx)
	must(t, a.Start(ctx))
	t.Cleanup(func() { _ = a.Stop() })
	b.rt.announceAtStart()
	b.rt.bus.Consume(ctx, bus.SubAgentRouter, b.rt.routedKinds, func(ctx context.Context, evt bus.Event) error {
		b.routing.Lock()
		defer b.routing.Unlock()
		if err := ctx.Err(); err != nil {
			return err // ended: left unread for the next start
		}
		return b.rt.routeToAgent(evt)
	})
}

// startInOrder is start as KarmaxRuntime.Start does it: the router's
// starting point is reserved, then after late the agents start through
// startAgents, which Start calls too (agent "a"; "b" never starts). The
// agents' router is not running before.
func (b *burst) startInOrder(t *testing.T, late time.Duration) {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	b.end = end
	b.rt.arrivals.mu.Lock() // a new process knows of no announcement
	b.rt.arrivals.decided, b.rt.arrivals.done, b.rt.arrivals.failed = nil, nil, nil
	b.rt.arrivals.mu.Unlock()
	b.rt.bus.Reserve(bus.SubAgentRouter)
	b.rt.agents = agent.NewRegistry(b.rt.bus, b.rt.store, zap.NewNop())
	for _, id := range []string{"a", "b"} {
		a, err := b.rt.agents.Register(agent.AgentDef{ID: id, Name: id, Provider: "none", Model: "none",
			Triggers: agent.AgentTriggers{RunOnStart: id == "a"}},
			memory.NewManager(id, id, filepath.Join(t.TempDir(), "memory"), b.rt.store, zap.NewNop()), nil, nil)
		must(t, err)
		if id == "a" {
			b.a = a
			t.Cleanup(func() { _ = a.Stop() })
		}
	}
	time.Sleep(late)
	b.rt.startAgents(ctx, func() {}, func() {
		for _, a := range b.rt.agents.List() {
			a.SetHarnessBrain(agent.NewHarnessBrain(b.s, "agent:"+a.Def().ID, "orchestrator", nil))
		}
	})
}

// deadLetters is how many events the agents' router gave up on.
func (b *burst) deadLetters(t *testing.T) int {
	t.Helper()
	var n int
	must(t, b.rt.store.DB().QueryRow(`SELECT COUNT(*) FROM event_dead_letters WHERE subscriber = ?`, bus.SubAgentRouter).Scan(&n))
	return n
}

// leave publishes messages while no router runs, as the process before left
// them in the log.
func (b *burst) leave(t *testing.T, texts ...string) {
	t.Helper()
	b.rt.bus.OnPublish(nil)
	for _, text := range texts {
		b.say(t, "p1", "p1", text)
	}
}

// stop ends the process: its agent, then its router, which hands nothing
// over once stop returns. A router that went on would hand an event to the
// stopped agent after the next start read what it left.
func (b *burst) stop(t *testing.T) {
	t.Helper()
	must(t, b.a.Stop())
	b.end()
	b.routing.Lock()
	b.routing.Unlock() //nolint:staticcheck // waits out the hand-over in progress
}

var burstN int

// say publishes a message of one person in one chat, a group when the chat is
// not the person's own.
func (b *burst) say(t *testing.T, chat, who, text string) {
	t.Helper()
	b.sayTo(t, "a", chat, who, text)
}

// sayTo is say, to the agent id.
func (b *burst) sayTo(t *testing.T, id, chat, who, text string) {
	t.Helper()
	burstN++
	audience := comms.AudienceDM
	if chat != who {
		audience = comms.AudienceGroup
	}
	e := bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, id, map[string]any{
		"karmax_channel_id": "wa", "channel_type": "whatsapp", "channel_id": chat, "is_group": chat != who,
		"sender_id": who, "sender_name": who, "content": text, "message_id": fmt.Sprintf("m%d", burstN),
		comms.PayloadAccount: "wa", comms.PayloadAudience: string(audience),
	}), bus.Conversation{Channel: "whatsapp", ID: "wa/" + chat, Person: who})
	b.ids[text] = e.ID
	must(t, b.rt.bus.Publish(e))
}

// turns waits until no turn has started for quiet, and returns them all.
func (b *burst) turns(t *testing.T, quiet time.Duration) []string {
	t.Helper()
	for {
		select {
		case <-b.s.in:
		case <-time.After(quiet):
			b.s.mu.Lock()
			defer b.s.mu.Unlock()
			return append([]string(nil), b.s.turns...)
		}
	}
}

// heldAs checks the turns are these groups of messages: each group one turn
// of its own (one batch) and nothing else, and every message done with: its
// turn ended well and its lane holds nothing open.
func (b *burst) heldAs(t *testing.T, turns []string, groups ...[]string) {
	t.Helper()
	if len(turns) != len(groups) {
		t.Errorf("%d turns, want %d", len(turns), len(groups))
	}
	seen := map[string]int{} // a batch, by the group it holds
	for i, g := range groups {
		for _, text := range g {
			id := b.ids[text]
			var batch string
			var open int
			must(t, b.rt.store.DB().QueryRow(`SELECT batch_id, status = 'open' FROM lane_events WHERE event_id = ?`, id).Scan(&batch, &open))
			if open != 0 || batch == "" {
				t.Errorf("%q is still open in its lane (batch %q)", text, batch)
			}
			if j, ok := seen[batch]; ok && j != i {
				t.Errorf("%q is in the turn of group %d, want group %d", text, j, i)
			}
			seen[batch] = i
			if tn, found, err := b.rt.store.AgentTurnByEvent(id); err != nil || !found || tn.Status != store.TurnOK {
				t.Errorf("%q: its turn is %q (found %v, %v)", text, tn.Status, found, err)
			}
		}
	}
	if len(seen) != len(groups) {
		t.Errorf("the messages are in %d turns, want %d", len(seen), len(groups))
	}
}

// Three quick messages of one person while the decision model does not
// answer: each is put on an item of its own, as nothing says they are one
// matter, yet they are one turn, as they are with the record of work off.
// When the model is back and puts them on one item later, nobody answers
// them again.
func TestAModelThatDoesNotAnswerSplitsNoBurst(t *testing.T) {
	for _, model := range []string{"no key", "down"} {
		t.Run(model, func(t *testing.T) {
			b := newBurst(t, model)
			texts := []string{"the alpha part", "the bravo part", "the charlie part"}
			for _, text := range texts {
				b.say(t, "p1", "p1", text)
				time.Sleep(300 * time.Millisecond)
			}
			b.heldAs(t, b.turns(t, 6*time.Second), texts)
			if b.model == nil {
				return
			}
			b.model.set("back")
			b.heldAs(t, b.turns(t, 45*time.Second), texts)
		})
	}
}

// What the model did put on other work keeps a turn of its own; a message it
// did not answer about parts no burst, before or after one it did. The first
// message of a chat with no work open is put on new work without a question,
// so one comes before, in a turn of its own.
func TestOnlyADecidedMessageHasATurnOfItsOwn(t *testing.T) {
	undecided := func(s string) string { return s + " " + unanswered }
	for name, c := range map[string]struct {
		texts  []string
		groups [][]string
	}{
		"undecided, then decided": {[]string{undecided("the alpha part"), "the bravo part"},
			[][]string{{undecided("the alpha part"), "the bravo part"}}},
		"decided, then undecided": {[]string{"the alpha part", undecided("the bravo part")},
			[][]string{{"the alpha part", undecided("the bravo part")}}},
		"decided, undecided, decided": {[]string{"the alpha part", undecided("the bravo part"), "the charlie part"},
			[][]string{{"the alpha part", undecided("the bravo part")}, {"the charlie part"}}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBurst(t, "mixed")
			b.say(t, "p1", "p1", "the zero part")
			b.turns(t, 4*time.Second)
			for _, text := range c.texts {
				b.say(t, "p1", "p1", text)
				time.Sleep(300 * time.Millisecond)
			}
			b.heldAs(t, b.turns(t, 6*time.Second), append([][]string{{"the zero part"}}, c.groups...)...)
		})
	}
}

// Two people writing at once in one group while the model does not answer:
// no turn holds both, and their messages make the turns they make with the
// record of work off. Each is a member of the directory: without that the
// lanes cannot tell people of one group apart, the record on or off.
func TestTwoPeopleInOneGroupWithoutTheModelAsWithoutTheRecord(t *testing.T) {
	batches := map[string][]string{}
	for _, mode := range []string{"off", "on"} {
		b := newBurstOf(t, mode, "down")
		for _, who := range []string{"p1", "p2"} {
			must(t, b.rt.store.MapMember(store.Member{ExternalKind: "whatsapp", ExternalID: who, Member: "member-" + who, Org: "org", Name: who}))
		}
		texts := []string{"the alpha part", "the bravo part", "the charlie part", "the delta part"}
		for i, text := range texts {
			b.say(t, "group-1", []string{"p1", "p2"}[i%2], text)
			time.Sleep(300 * time.Millisecond)
		}
		b.turns(t, 6*time.Second)
		ids := map[string]int{}
		for _, text := range texts {
			var batch string
			must(t, b.rt.store.DB().QueryRow(`SELECT batch_id FROM lane_events WHERE event_id = ?`, b.ids[text]).Scan(&batch))
			if _, ok := ids[batch]; !ok {
				ids[batch] = len(ids)
			}
			batches[mode] = append(batches[mode], fmt.Sprint(ids[batch]))
		}
		b.stop(t)
	}
	for i, b := range batches["on"] {
		for j := i + 1; j < len(batches["on"]); j += 2 {
			if batches["on"][j] == b {
				t.Errorf("two people's messages %d and %d share a turn", i, j)
			}
		}
	}
	if fmt.Sprint(batches["on"]) != fmt.Sprint(batches["off"]) {
		t.Errorf("the turns of each message: %v, with the record off %v", batches["on"], batches["off"])
	}
}

// A burst that a restart cuts in two, while the model does not answer: what
// came before the stop and what came after are one turn, answered once.
func TestABurstAcrossARestartWithoutTheModelIsAnsweredOnce(t *testing.T) {
	b := newBurst(t, "down")
	b.say(t, "p1", "p1", "the alpha part")
	time.Sleep(300 * time.Millisecond)
	b.stop(t)
	b.start(t)
	b.say(t, "p1", "p1", "the bravo part")
	time.Sleep(300 * time.Millisecond)
	b.say(t, "p1", "p1", "the charlie part")
	b.heldAs(t, b.turns(t, 6*time.Second), []string{"the alpha part", "the bravo part", "the charlie part"})
}

// Messages the process before left unread, and one of the same burst that
// comes while the agents take 10s to start, as in KARMAX's own start: the
// model takes longer than the quiet time to place each. None is given up on,
// and the burst is one turn.
func TestMessagesLeftInTheLogWaitForAgentsThatStartSlowly(t *testing.T) {
	b := newBurst(t, "back")
	b.say(t, "p1", "p1", "the zero part")
	b.turns(t, 4*time.Second)
	b.stop(t)
	b.model.set("slow")
	t.Setenv("KARMAX_COALESCE", "1s")
	texts := []string{"the alpha part", "the bravo part", "the charlie part"}
	b.leave(t, texts...)
	go func() { // comms run before the agents; within the quiet time of the last
		time.Sleep(500 * time.Millisecond)
		b.say(t, "p1", "p1", "the delta part")
	}()
	b.startInOrder(t, 10*time.Second)
	b.heldAs(t, b.turns(t, 12*time.Second), []string{"the zero part"}, append(texts, "the delta part")) // placing them takes 6s
	if n := b.deadLetters(t); n != 0 {
		t.Errorf("%d given up on", n)
	}
	if n := b.rt.announced(); n != 0 {
		t.Errorf("%d announcements left behind", n)
	}
}

// Messages left for an agent that never starts come first in the log: the
// router gives them up, and the agent that runs still has its burst as one
// turn, none of it given up on.
func TestAnAgentThatNeverStartsHoldsNoOneUp(t *testing.T) {
	b := newBurst(t, "no key")
	b.say(t, "p1", "p1", "the zero part")
	b.turns(t, 4*time.Second)
	b.stop(t)
	b.rt.bus.OnPublish(nil)
	for _, text := range []string{"for b one", "for b two"} {
		b.sayTo(t, "b", "p2", "p2", text)
	}
	texts := []string{"the alpha part", "the bravo part", "the charlie part"}
	b.leave(t, texts...)
	b.startInOrder(t, 0)
	within(t, time.Minute, "all routed", func() bool { return b.rt.reviewRouted(bus.SubAgentRouter) >= b.seqOf(t, "the charlie part") })
	b.heldAs(t, b.turns(t, 6*time.Second), []string{"the zero part"}, texts)
	if n := b.deadLetters(t); n != 2 {
		t.Errorf("%d given up on, want b's 2", n)
	}
	if n := b.rt.announced(); n != 0 {
		t.Errorf("%d announcements left behind", n)
	}
}

// A router that has never run, as on a new install, starts where its
// starting point was reserved: what comes before the agents run reaches them.
func TestARouterNeverRunBeforeMissesNothingWhileTheAgentsStart(t *testing.T) {
	b := newBurst(t, "no key")
	b.stop(t)
	b.rt.bus.OnPublish(nil)
	_, err := b.rt.store.DB().Exec(`DELETE FROM event_offsets WHERE subscriber = ?`, bus.SubAgentRouter)
	must(t, err)
	go func() {
		time.Sleep(time.Second) // after the reservation, before the router
		b.say(t, "p1", "p1", "the first part")
	}()
	b.startInOrder(t, 3*time.Second)
	b.heldAs(t, b.turns(t, 6*time.Second), []string{"the first part"})
}

// seqOf is where the message with text is in the log.
func (b *burst) seqOf(t *testing.T, text string) int64 {
	t.Helper()
	var seq int64
	must(t, b.rt.store.DB().QueryRow(`SELECT seq FROM event_log WHERE event_id = ?`, b.ids[text]).Scan(&seq))
	return seq
}

// A burst the process stops in while the router, the model slower than the
// quiet time, is still placing it: the messages announced and not routed
// are routed after the restart, and the burst is one turn, answered once.
func TestARestartBetweenAnnouncingAndRoutingAnswersTheBurstOnce(t *testing.T) {
	b := newBurst(t, "back")
	b.say(t, "p1", "p1", "the zero part")
	b.turns(t, 4*time.Second)
	b.model.set("slow")
	t.Setenv("KARMAX_COALESCE", "1s")
	texts := []string{"the alpha part", "the bravo part", "the charlie part"}
	for _, text := range texts {
		b.say(t, "p1", "p1", text)
	}
	if b.rt.announced() == 0 {
		t.Fatal("nothing announced: the router was not behind")
	}
	b.stop(t)
	b.rt.bus.OnPublish(nil)
	b.startInOrder(t, 0)
	got := b.turns(t, 6*time.Second)
	b.heldAs(t, got, []string{"the zero part"}, texts)
	if n := b.rt.announced(); n != 0 {
		t.Errorf("%d announcements left behind", n)
	}
}

// More messages left unread than are announced at a start: those past the
// first unreadAtStart are routed unannounced. None of them is left
// announced, none is in two turns, and none lingers open.
func TestABurstOverTheUnreadAnnouncedAtAStart(t *testing.T) {
	b := newBurst(t, "no key")
	b.stop(t)
	var texts []string
	for i := range unreadAtStart + 44 {
		texts = append(texts, fmt.Sprintf("part %d", i))
	}
	b.leave(t, texts...)
	b.startInOrder(t, 0)
	last := b.seqOf(t, texts[len(texts)-1])
	within(t, 2*time.Minute, "all routed", func() bool { return b.rt.reviewRouted(bus.SubAgentRouter) >= last })
	b.turns(t, 6*time.Second)
	if n := b.rt.announced(); n != 0 {
		t.Errorf("%d announcements left behind", n)
	}
	for _, text := range texts {
		var open, turns int
		must(t, b.rt.store.DB().QueryRow(`SELECT COUNT(*) FROM lane_events WHERE event_id = ? AND status = 'open'`, b.ids[text]).Scan(&open))
		must(t, b.rt.store.DB().QueryRow(`SELECT COUNT(DISTINCT batch_id) FROM lane_events WHERE event_id = ?`, b.ids[text]).Scan(&turns))
		if open != 0 || turns != 1 {
			t.Errorf("%q: %d open, in %d turns", text, open, turns)
		}
	}
}

func within(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never: " + what)
		}
	}
}

// A burst split over a restart longer than the lanes' longest wait: the turn
// of the first part waits from when the lanes let it go, not from when it
// came, and the second part is in it.
func TestABurstSplitOverALongRestartIsAnsweredOnce(t *testing.T) {
	for _, mode := range []string{"", "on"} {
		t.Run("KARMAX_WORK="+mode, func(t *testing.T) {
			b := newBurstOf(t, mode, "no key")
			b.say(t, "p1", "p1", "the alpha part")
			within(t, 5*time.Second, "alpha routed", func() bool { return b.rt.reviewRouted(bus.SubAgentRouter) >= b.seqOf(t, "the alpha part") })
			b.stop(t)
			b.leave(t, "the bravo part")
			b.startInOrder(t, 22*time.Second) // the longest wait is 20s
			b.heldAs(t, b.turns(t, 6*time.Second), []string{"the alpha part", "the bravo part"})
		})
	}
}

// Start, with no harness to wire, still lets the lane holds run out from
// when the unread are announced, not from the fallback for a gate never
// opened.
func TestAStartWithoutAHarnessOpensTheLaneHolds(t *testing.T) {
	b := newBurst(t, "no key")
	b.say(t, "p1", "p1", "the zero part")
	b.turns(t, 4*time.Second)
	b.stop(t)
	b.rt.bus.OnPublish(nil)
	b.rt.agents = agent.NewRegistry(b.rt.bus, b.rt.store, zap.NewNop())
	ctx, end := context.WithCancel(t.Context())
	defer end()
	b.rt.startAgents(ctx, func() {}, func() {})
	if !b.rt.agents.LaneHoldsOpen() {
		t.Error("the lane holds were not opened at the start")
	}
}
