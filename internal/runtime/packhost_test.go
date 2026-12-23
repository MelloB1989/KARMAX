package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/contextbench"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

const packAgent = "a"

// packRig is a runtime with an agent whose operator is chat-op, a record of
// work and a memory.
func packRig(t *testing.T, st *store.Store, f *memory.ManagerFactory) (*KarmaxRuntime, *agent.Agent) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	log := zap.NewNop()
	reg := agent.NewRegistry(bus.NewLog(st, store.DefaultWorkspace, log), st, log)
	a, err := reg.Register(agent.AgentDef{ID: packAgent, Name: packAgent, Provider: "none", Model: "none",
		Memory: agent.AgentMemoryConfig{Enabled: true, Namespace: packAgent}},
		f.For(packAgent, packAgent), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{"chat-op"})
	cfg := &config.KarmaxConfig{}
	cfg.Agents = []config.AgentDefConfig{{ID: packAgent}}
	cfg.Comms.Channels = []config.ChannelConfig{{ID: "me", Type: "test"}}
	return &KarmaxRuntime{cfg: cfg, log: log, store: st, memory: f, agents: reg}, a
}

func packStore(t *testing.T) (*store.Store, *memory.ManagerFactory) {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	f := memory.NewFactory(t.TempDir(), st, zap.NewNop())
	t.Cleanup(func() { f.StopAll(); st.Close() })
	return st, f
}

func packsOn(t *testing.T) {
	t.Setenv("KARMAX_WORK", "on")
	t.Setenv("KARMAX_MEMORY_PACK", "1")
}

// message is a message in a chat, as a channel puts it on the bus.
func message(chat, id, text string) bus.Event {
	return bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, packAgent, map[string]any{"content": text, "channel_type": "test",
		"karmax_channel_id": "me", "channel_id": chat, "sender_id": chat, "message_id": id, comms.PayloadAudience: "dm"}),
		bus.Conversation{Channel: "test", ID: "me/" + chat})
}

// from is the context of a turn that answers a message in chat.
func from(rt *KarmaxRuntime, chat string, change ...func(bus.Event)) context.Context {
	evt := message(chat, "1", "hello")
	for _, f := range change {
		f(evt)
	}
	rt.packs.watch(rt, func(bus.Event) []tools.Tool { return nil })(evt)
	return memory.WithSource(context.Background(), memory.SourceOf(evt))
}

const turnText = "## Now\n\nIt is Monday.\n\n## Operator profile (summary — the full profile is on disk)\n\nLikes tea.\n\n" +
	"## What memory already holds about this\n\n_Found by searching._\n\n- The roof leaks. (id: m1)\n- The door is red. (id: m2)\n\n"

const userText = "## Recent Context\n\n_What was filed most recently._\n\n[10:00] fact: The cat is grey.\n\n[09:00] fact: The roof leaks.\n\n---\n\n## Current Task\n\nWhat about the roof?"

func TestPacksAreOffUnlessBothSwitchesAreSet(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	for _, env := range [][2]string{{"", ""}, {"on", ""}, {"", "1"}, {"off", "1"}, {"on", "0"}} {
		t.Setenv("KARMAX_WORK", env[0])
		t.Setenv("KARMAX_MEMORY_PACK", env[1])
		ctx := agent.WithTurnContext(from(rt, "chat-op"), turnText)
		if got := rt.turnWithPack(ctx, "agent:"+packAgent, turnText+"\n"+userText); got != turnText+"\n"+userText {
			t.Errorf("%v changed a turn: %s", env, got)
		}
		if got := rt.taskWithPack(context.Background(), store.Task{ID: "t"}, "go"); got != "go" {
			t.Errorf("%v changed a round: %s", env, got)
		}
	}
}

func TestATurnGetsThePackOfWhoItAnswers(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	packsOn(t)
	rec := work.New(st, work.Options{Mode: work.On})
	for _, chat := range []string{"chat-op", "chat-b", "chat-c"} {
		conv := memory.ChatSource("test", "me", chat, chat, "1", time.Time{}).Conversation
		if _, err := rec.Create(context.Background(), work.Event{ID: chat, Title: "Work of " + chat, What: "said in " + chat, Audience: conv,
			Arrival: work.Arrival{Chats: []string{work.ChatKey(conv)}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mem := f.For(packAgent, packAgent)
	for _, e := range []memory.MemoryEntry{
		{ID: "m1", Role: "fact", Content: "The roof leaks.", Tags: []string{pack.TagPinned}, Source: memory.Internal("test")},
	} {
		if err := mem.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(ctx context.Context) string {
		return rt.turnWithPack(agent.WithTurnContext(ctx, turnText), "agent:"+packAgent, turnText+"\n"+userText)
	}

	op := turn(from(rt, "chat-op"))
	for _, want := range []string{"# KARMAX memory for this session", "Work of chat-op", "Work of chat-b", "It is Monday.", "Likes tea.", "The door is red.", "The cat is grey.", "What about the roof?"} {
		if !strings.Contains(op, want) {
			t.Errorf("the operator is not told %q:\n%s", want, op)
		}
	}
	if n := strings.Count(op, "The roof leaks."); n != 1 {
		t.Errorf("a memory is there %d times", n)
	}

	other := turn(from(rt, "chat-b"))
	for _, want := range []string{"# KARMAX memory for this session", "Work of chat-b", "It is Monday.", "What about the roof?"} {
		if !strings.Contains(other, want) {
			t.Errorf("another is not told %q:\n%s", want, other)
		}
	}
	for _, no := range []string{"chat-op", "chat-c", "Likes tea.", "The roof leaks.", "The door is red.", "The cat is grey."} {
		if strings.Contains(other, no) {
			t.Errorf("another is told %q:\n%s", no, other)
		}
	}

	// What the operator asks outside any chat, as in the app, is theirs too. An
	// event nobody asked about is nobody's: it is not taken for the operator's.
	if got := turn(memory.WithSource(context.Background(), memory.Internal("app"))); !strings.Contains(got, "Work of chat-b") {
		t.Errorf("the operator, in the app: %s", got)
	}
	alarm := memory.SourceOf(bus.NewEvent(bus.EventWebhookFired, packAgent, map[string]any{"source": "alarms"}))
	placed := alarm
	placed.Boundary = "acme"
	for name, src := range map[string]memory.Source{"no known company": alarm, "a known company": placed} {
		if got := turn(memory.WithSource(context.Background(), src)); got != turnText+"\n"+userText {
			t.Errorf("an event of %s: %s", name, got)
		}
	}

	// The operator's chat is not the operator when nothing vouches for the
	// sender, when others read it, or when nobody saw the message arrive.
	unseen := memory.WithSource(context.Background(), memory.ChatSource("test", "me", "chat-op", "chat-op", "9", time.Time{}))
	for name, ctx := range map[string]context.Context{
		"unverified":     from(rt, "chat-op", func(e bus.Event) { e.Payload[comms.PayloadSenderUnverified] = true }),
		"a group":        from(rt, "chat-op", func(e bus.Event) { e.Payload[comms.PayloadAudience] = "group" }),
		"no audience":    from(rt, "chat-op", func(e bus.Event) { delete(e.Payload, comms.PayloadAudience) }),
		"never seen":     unseen,
		"without its id": from(rt, "chat-op", func(e bus.Event) { delete(e.Payload, "message_id") }),
	} {
		got := turn(ctx)
		for _, no := range []string{"Work of chat-b", "Work of chat-c", "Likes tea.", "The roof leaks.", "The door is red.", "The cat is grey."} {
			if !strings.Contains(got, "# KARMAX memory for this session") || strings.Contains(got, no) {
				t.Errorf("%s: told %q:\n%s", name, no, got)
			}
		}
	}

	// Whose turn it is is not known: nothing is added, and nothing taken away.
	if got := turn(context.Background()); got != turnText+"\n"+userText {
		t.Errorf("%s", got)
	}
}

// With no operator chat configured, every chat would pass for the operator's.
func TestNoConfiguredOperatorIsNobody(t *testing.T) {
	st, f := packStore(t)
	rt, a := packRig(t, st, f)
	packsOn(t)
	a.SetOperatorChats(nil)
	mem := f.For(packAgent, packAgent)
	if err := mem.Write(memory.MemoryEntry{ID: "m1", Role: "fact", Content: "The roof leaks.", Tags: []string{pack.TagPinned}, Source: memory.Internal("test")}); err != nil {
		t.Fatal(err)
	}
	if got := rt.turnWithPack(from(rt, "chat-x"), "agent:"+packAgent, "hello"); strings.Contains(got, "The roof leaks.") {
		t.Errorf("%s", got)
	}
}

func TestATaskRoundGetsAPack(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	packsOn(t)
	dir := t.TempDir()
	rec := work.New(st, work.Options{Mode: work.On})
	if _, err := rec.SetMapping(context.Background(), work.DirKey(dir), "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := rec.AddNote(context.Background(), work.Note{Boundary: "acme", Text: "The office is shut.", ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	// What the operator asked in the app is a request of its own kind.
	if _, err := st.StartAgentTurn(store.AgentTurn{ID: "turn-1", AgentID: packAgent, EventID: "chat-1", EventKind: agent.RequestChat, EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartAgentTurn(store.AgentTurn{ID: "turn-2", AgentID: packAgent, EventID: "ask-1", EventKind: agent.RequestAsk, EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	mine := store.Task{ID: "t1", AgentID: packAgent, SessionKey: "task:t1", Workdir: dir, RequestID: "chat-1"}
	got := rt.taskWithPack(context.Background(), mine, "Continue this task.")
	if !strings.Contains(got, "The office is shut.") || !strings.HasSuffix(got, "Continue this task.") {
		t.Errorf("%s", got)
	}
	// With nowhere to report and nobody known to have asked, it is nobody's.
	for _, req := range []string{"", "ask-1", "gone"} {
		orphan := mine
		orphan.RequestID = req
		if got := rt.taskWithPack(context.Background(), orphan, "Continue."); got != "Continue." {
			t.Errorf("a task of request %q: %s", req, got)
		}
	}
	theirs := mine
	theirs.ChannelID, theirs.Target = "me", "chat-b"
	if got := rt.taskWithPack(context.Background(), theirs, "Continue this task."); strings.Contains(got, "The office is shut.") {
		t.Errorf("a task for somebody else: %s", got)
	}
	// A task that continues the operator's own request may be told all of it,
	// and one that only names the operator's chat may not.
	asked := message("chat-op", "5", "fix it")
	rt.packs.watch(rt, func(bus.Event) []tools.Tool { return nil })(asked)
	cont := mine
	cont.ChannelID, cont.Target, cont.RequestID = "me", "chat-op", asked.ID
	if got := rt.taskWithPack(context.Background(), cont, "go"); !strings.Contains(got, "every one, each named") {
		t.Errorf("the operator's request: %s", got)
	}
	cont.RequestID = "another"
	if got := rt.taskWithPack(context.Background(), cont, "go"); strings.Contains(got, "every one, each named") || strings.Contains(got, "The office is shut.") {
		t.Errorf("a request nobody vouched for: %s", got)
	}
	rt.packArrived("task:t1")
	list, err := rec.Receipts(context.Background(), "task:t1", 10)
	var states []string
	for _, r := range list {
		states = append(states, r.State)
	}
	if err != nil || !slices.Contains(states, pack.Sent) || !slices.Contains(states, pack.Given) {
		t.Errorf("%v %v", states, err)
	}
}

func TestKarmaxsOwnSessionsSayWhatTheyAre(t *testing.T) {
	if !slices.Contains(harnessEnviron(), "KARMAX_SESSION=1") {
		t.Error("the operator's hooks cannot tell a session of KARMAX's from theirs")
	}
}

// ── measured ────────────────────────────────────────────────────────────────

// sentTurn keeps what a turn would have sent to its session.
type sentTurn struct {
	mu   sync.Mutex
	ctx  context.Context
	text string
	done chan struct{}
}

func (s *sentTurn) Send(ctx context.Context, _, _, text string) (agent.HarnessTurn, error) {
	s.mu.Lock()
	first := s.ctx == nil // not the agent asking again why nothing was done
	if first {
		s.ctx, s.text = context.WithoutCancel(ctx), text
	}
	s.mu.Unlock()
	if first {
		close(s.done)
	}
	return agent.HarnessTurn{Available: true, Text: contextbench.DefaultDecision}, nil
}

// What a turn costs with a pack and without, over the bench's made-up
// organisation: every question of it asked in its chat. Each fact is filed as
// the store files one now: with its source, and tagged with the item it is
// about.
func TestMeasurePackTokens(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every case of the bench")
	}
	set, err := contextbench.FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	st, f := packStore(t)
	rt, a := packRig(t, st, f)
	packsOn(t)
	f.UseScopes(memory.ScopesOn)
	mem := f.For(packAgent, packAgent)
	if err := mem.WriteProfile(set.Profile); err != nil {
		t.Fatal(err)
	}
	chats := map[string]string{}
	for _, p := range set.People {
		chats[p.ID] = p.Chat
	}
	rec := work.New(st, work.Options{Mode: work.On})
	for i, fact := range set.Facts {
		src := memory.Internal("test")
		if fact.Owner != "" {
			src = memory.ChatSource("test", "me", chats[fact.Owner], chats[fact.Owner], "1", time.Time{})
		}
		ev := work.Event{ID: fact.ID, Title: fmt.Sprintf("Item %d", i), What: "Something happened.", Audience: src.Conversation, Arrival: work.Arrival{Accounts: []string{work.AccountKey("test", "me")}}}
		if src.Conversation != "" {
			ev.Arrival.Chats = []string{work.ChatKey(src.Conversation)}
		}
		placed, err := rec.Create(context.Background(), ev, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := mem.Write(memory.MemoryEntry{ID: fact.ID, Role: "fact", Content: fact.Text, Tags: append(fact.Tags, "work:"+placed.Item.ID), Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	a.SetLentTools(rt.packs.watch(rt, func(bus.Event) []tools.Tool { return nil }))
	if err := a.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()

	type sum struct{ turns, before, after, needed, had, has, told, tells int }
	sums := map[bool]*sum{true: {}, false: {}}
	needle := map[string]string{}
	for _, fact := range set.Facts {
		if needle[fact.ID] = fact.Needle; fact.Needle == "" {
			needle[fact.ID] = fact.Text
		}
	}
	for _, c := range set.Cases {
		s := &sentTurn{done: make(chan struct{})}
		a.SetHarnessBrain(agent.NewHarnessBrain(s, "agent:"+packAgent, "orchestrator", nil))
		// Only the operator's messages reach a turn; anyone else's arrives as an
		// event of an account.
		evt, op := message(chats[c.Asker], c.ID, c.Question), chats[c.Asker] == "chat-op"
		if !op {
			evt.Kind = bus.EventWebhookFired
		}
		if err := a.Send(evt); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: no turn", c.ID)
		}
		after := rt.turnWithPack(s.ctx, "agent:"+packAgent, s.text)
		if !strings.Contains(after, "# KARMAX memory for this session") {
			t.Fatalf("%s got no pack", c.ID)
		}
		m := sums[op]
		m.turns++
		m.before += len(s.text) / 4
		m.after += len(after) / 4
		for _, id := range c.MustHave {
			m.needed++
			if strings.Contains(s.text, needle[id]) {
				m.had++
			}
			if strings.Contains(after, needle[id]) {
				m.has++
			}
		}
		for _, id := range c.MustNot {
			if strings.Contains(s.text, needle[id]) {
				m.told++
			}
			if strings.Contains(after, needle[id]) {
				if m.tells++; !op {
					t.Errorf("%s: somebody else is told %s", c.ID, id)
				}
			}
		}
	}
	for op, m := range sums {
		if m.turns == 0 {
			t.Fatalf("no turns, operator %v", op)
		}
		t.Logf("operator %-5v %3d turns: %5d tokens a turn before, %5d with a pack; needed facts %d of %d before, %d with; forbidden %d before, %d with",
			op, m.turns, m.before/m.turns, m.after/m.turns, m.had, m.needed, m.has, m.told, m.tells)
	}
	asked := message("chat-op", "5", "fix it")
	rt.packs.watch(rt, func(bus.Event) []tools.Tool { return nil })(asked)
	round := taskPrompt(store.Task{Goal: "Fix the roof."})
	with := rt.taskWithPack(context.Background(), store.Task{ID: "t1", SessionKey: "task:t1", ChannelID: "me", Target: "chat-op", RequestID: asked.ID}, round)
	t.Logf("a task round: %d tokens before, %d with a pack", len(round)/4, len(with)/4)
}
