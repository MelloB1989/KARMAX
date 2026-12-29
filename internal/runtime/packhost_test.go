package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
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
	a.AddOperatorChats("me", "test", []string{"chat-op"}) // the test channel's operator_chats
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

func setPacks(t *testing.T) {
	t.Setenv("KARMAX_WORK", "on")
	t.Setenv("KARMAX_MEMORY_PACK", "1")
}

// message is a message in a chat, as a channel puts it on the bus.
func message(chat, id, text string) bus.Event {
	return bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, packAgent, map[string]any{"content": text, "channel_type": "test",
		"karmax_channel_id": "me", "channel_id": chat, "sender_id": chat, "message_id": id, comms.PayloadAudience: "dm"}),
		bus.Conversation{Channel: "test", ID: "me/" + chat})
}

// asked journals a message as the runtime does before its turn, and is the task
// that continues it.
func asked(t *testing.T, rt *KarmaxRuntime, id, chat string, change ...func(bus.Event)) store.Task {
	t.Helper()
	evt := message(chat, id, "fix it")
	for _, f := range change {
		f(evt)
	}
	if !rt.openTurn(evt) {
		t.Fatal("the turn is not journalled")
	}
	task, err := rt.store.CreateTask(store.Task{ID: "t-" + id, AgentID: packAgent, Goal: "Fix it.", ChannelID: "me", Target: chat, RequestID: evt.ID})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// itemFor puts an item on record that a task's request was filed under.
func itemFor(t *testing.T, st *store.Store, task store.Task, title, chat string) string {
	t.Helper()
	conv := memory.ChatSource("test", "me", chat, chat, "1", time.Time{}).Conversation
	got, err := work.New(st, work.Options{Mode: work.On}).Create(context.Background(), work.Event{ID: task.RequestID, Title: title, What: "said in " + chat, Audience: conv,
		Arrival: work.Arrival{Chats: []string{work.ChatKey(conv)}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got.Item.ID
}

const packHeading = "# KARMAX memory for this session"

func TestPacksChangeNothingUnlessWorkIsOnAndPacksAreSet(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	task := asked(t, rt, "1", "chat-op")
	itemFor(t, st, task, "The roof", "chat-op")
	for _, env := range [][2]string{{"", ""}, {"on", ""}, {"", "1"}, {"off", "1"}, {"on", "0"}, {"shadow", "1"}} {
		t.Setenv("KARMAX_WORK", env[0])
		t.Setenv("KARMAX_MEMORY_PACK", env[1])
		if got := rt.taskWithPack(context.Background(), task, "go"); got != "go" {
			t.Errorf("%v changed a round: %s", env, got)
		}
	}
	setPacks(t)
	if got := rt.taskWithPack(context.Background(), task, "go"); !strings.Contains(got, "The roof") || !strings.HasSuffix(got, "\n\ngo") {
		t.Errorf("on: %s", got)
	}
}

// Who a task answers is who made the request it continues, and nobody when that
// is not known.
func TestATaskIsToldOnlyWhatItsAskerMaySee(t *testing.T) {
	st, f := packStore(t)
	rt, a := packRig(t, st, f)
	setPacks(t)
	n := 0
	task := func(chat string, change ...func(bus.Event)) store.Task {
		n++
		return asked(t, rt, fmt.Sprint(n), chat, change...)
	}
	inApp := func(operator bool) store.Task {
		n++
		req := agent.NewRequest(fmt.Sprintf("chat-%d", n), agent.RequestChat)
		req.Operator, req.Text = operator, "what is open?"
		if _, err := st.StartAgentTurn(store.AgentTurn{ID: "turn-" + req.ID, AgentID: packAgent, EventID: req.ID, EventKind: req.Kind, EventJSON: req.JSON(), Attempt: 1, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		got, _, err := st.TakeOverRequest(store.Task{RequestID: req.ID, AgentID: packAgent, Goal: "g"}, "long")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	with := func(task store.Task, f func(*store.Task)) store.Task { f(&task); return task }
	set := func(k string, v any) func(bus.Event) { return func(e bus.Event) { e.Payload[k] = v } }
	for name, c := range map[string]struct {
		task store.Task
		item string // the chat its item came from
		want bool
	}{
		"the operator":                {task("chat-op"), "chat-op", true},
		"the operator, another's":     {task("chat-op"), "chat-b", true},
		"the operator, in the app":    {inApp(true), "chat-b", true},
		"the operator, elsewhere":     {with(inApp(true), func(t *store.Task) { t.Workdir = "/src/not-mapped" }), "chat-b", true},
		"a member, in the app":        {inApp(false), "chat-op", false},
		"a person":                    {task("chat-b"), "chat-b", true},
		"a person, another's":         {task("chat-b"), "chat-op", false},
		"nobody vouches":              {task("chat-op", set(comms.PayloadSenderUnverified, true)), "chat-op", false},
		"nobody vouches, elsewhere":   {task("chat-b", set(comms.PayloadSenderUnverified, true)), "chat-b", false},
		"others read it":              {task("chat-op", set(comms.PayloadAudience, "group")), "chat-op", false},
		"who reads it is not known":   {task("chat-op", set(comms.PayloadAudience, "")), "chat-op", false},
		"no request":                  {with(task("chat-op"), func(t *store.Task) { t.RequestID = "" }), "chat-op", false},
		"a request nobody knows":      {with(task("chat-op"), func(t *store.Task) { t.RequestID = "gone" }), "chat-op", false},
		"it reports to another chat":  {with(task("chat-op"), func(t *store.Task) { t.Target = "chat-b" }), "chat-op", false},
		"a session that others share": {with(task("chat-op"), func(t *store.Task) { t.SessionKey = "agent:a" }), "chat-op", false},
	} {
		if c.task.RequestID != "" {
			itemFor(t, st, c.task, "The roof", c.item)
		}
		got := rt.taskWithPack(context.Background(), c.task, "go")
		if strings.Contains(got, "The roof") != c.want || !c.want && got != "go" {
			t.Errorf("%s: %s", name, got)
		}
	}
	// With no operator chat configured, every chat would pass for theirs.
	op := task("chat-op")
	itemFor(t, st, op, "The roof", "chat-b")
	a.SetOperatorChats(nil)
	if got := rt.taskWithPack(context.Background(), op, "go"); got != "go" {
		t.Errorf("no operator is configured: %s", got)
	}
}

// Only what is known to be a task's work is called that.
func TestATaskIsNotToldAGuess(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	setPacks(t)
	first, task := asked(t, rt, "1", "chat-op"), asked(t, rt, "2", "chat-op")
	item := itemFor(t, st, first, "The roof", "chat-op")
	if got := rt.taskWithPack(context.Background(), task, "go"); got != "go" {
		t.Errorf("filed under nothing: %s", got)
	}
	rec := work.New(st, work.Options{Mode: work.On})
	conv := memory.ChatSource("test", "me", "chat-op", "chat-op", "1", time.Time{}).Conversation
	if _, err := rec.AttachTo(context.Background(), work.Event{ID: task.RequestID, What: "and the wall", Audience: conv,
		Arrival: work.Arrival{Chats: []string{work.ChatKey(conv)}}}, item, 0.9); err != nil {
		t.Fatal(err)
	}
	if got := rt.taskWithPack(context.Background(), task, "go"); got != "go" {
		t.Errorf("a judgement: %s", got)
	}
}

// A group listed among the operator's chats has other readers and writers: no
// task it starts is told anything, whoever wrote and however that is decided.
func TestATaskFromAListedGroupIsToldNothing(t *testing.T) {
	st, f := packStore(t)
	rt, a := packRig(t, st, f)
	setPacks(t)
	a.SetOperatorChats([]string{testOperatorDM, testGroup})
	n := 0
	try := func(mode, chat, sender, audience string) string {
		t.Helper()
		p, err := newPeople(func(string) string { return mode }, identity.New("", []string{testOperatorDM}), st, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		rt.people = p
		a.SetPeople(p)
		n++
		evt := bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, packAgent, map[string]any{"content": "fix it", "channel_type": "whatsapp",
			"karmax_channel_id": "me", "channel_id": chat, "sender_id": identity.Bare(sender), "sender_jid": sender, "message_id": fmt.Sprint("g", n),
			comms.PayloadAudience: audience, comms.PayloadAddressedToUs: true}), bus.Conversation{Channel: "whatsapp", ID: "me/" + chat})
		if !rt.openTurn(evt) {
			t.Fatal("the turn is not journalled")
		}
		task, err := st.CreateTask(store.Task{ID: fmt.Sprint("t-g", n), AgentID: packAgent, Goal: "Fix it.", ChannelID: "me", Target: chat, RequestID: evt.ID})
		if err != nil {
			t.Fatal(err)
		}
		conv := memory.SourceOf(evt).Conversation
		if _, err := work.New(st, work.Options{Mode: work.On}).Create(context.Background(), work.Event{ID: evt.ID, Title: "The roof", What: "it leaks", Audience: conv,
			Arrival: work.Arrival{Chats: []string{work.ChatKey(conv)}}}, nil); err != nil {
			t.Fatal(err)
		}
		return rt.taskWithPack(context.Background(), task, "go")
	}
	for _, mode := range []string{"", "on"} {
		for _, sender := range []string{testOutsider, testOperatorDM} {
			if got := try(mode, testGroup, sender, "group"); got != "go" {
				t.Errorf("KARMAX_PEOPLE=%q, %s in a listed group: %s", mode, sender, got)
			}
		}
		if got := try(mode, testOperatorDM, testOperatorDM, "dm"); !strings.Contains(got, "The roof") {
			t.Errorf("KARMAX_PEOPLE=%q, the operator's own chat: %s", mode, got)
		}
	}
	// Judged by its sender, the operator's own chat is not theirs when they did not write.
	if got := try("on", testOperatorDM, testOutsider, "dm"); got != "go" {
		t.Errorf("somebody else in the operator's chat: %s", got)
	}
}

// recordingCLI is a Claude Code that writes down each message it is sent.
func recordingCLI(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	body := "#!/bin/bash\nwhile IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> '" + log + "'\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"Did some.\\nSTATUS: working\"}'\ndone\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func lastSent(t *testing.T, file string) string {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var last string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		last = sc.Text()
	}
	var m struct {
		Message struct {
			Content any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(last), &m); err != nil {
		t.Fatalf("%v: %s", err, last)
	}
	if s, ok := m.Message.Content.(string); ok {
		return s
	}
	return fmt.Sprint(m.Message.Content)
}

// Rounds of a real task session: the pack once, then nothing, then only what
// changed, and the whole again when the session starts over.
func TestATaskIsToldOnceAndThenWhatChanged(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	setPacks(t)
	bin, log := recordingCLI(t)
	rt.policy = policy.Default()
	rt.harness = harness.New(harness.Config{Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 2, Env: os.Environ(),
		Policies: map[string]harness.Policy{"task": {TurnTimeout: 20 * time.Second, Idle: time.Minute}}},
		harnessStore{st}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	t.Cleanup(rt.harness.Shutdown)
	task := asked(t, rt, "1", "chat-op")
	item := itemFor(t, st, task, "The roof", "chat-op")
	round := func() string {
		t.Helper()
		rt.runTaskRound(context.Background(), task)
		return lastSent(t, log)
	}
	first := round()
	if !strings.Contains(first, packHeading) || !strings.Contains(first, "The roof") || !strings.Contains(first, "Fix it.") {
		t.Fatalf("the first round: %s", first)
	}
	for range 3 {
		if got := round(); strings.Contains(got, "KARMAX memory") || !strings.Contains(got, "Fix it.") {
			t.Fatalf("nothing changed: %s", got)
		}
	}
	rec := work.New(st, work.Options{Mode: work.On})
	next := "Call the roofer."
	if _, err := rec.Update(memory.WithEveryMemory(context.Background()), item, work.Actor{Kind: work.Operator}, work.Change{NextStep: &next}); err != nil {
		t.Fatal(err)
	}
	if got := round(); !strings.Contains(got, "Next step: Call the roofer.") || strings.Contains(got, packHeading) || strings.Contains(got, "said in chat-op") {
		t.Fatalf("one thing changed: %s", got)
	}
	if got := round(); strings.Contains(got, "KARMAX memory") {
		t.Fatalf("it was told already: %s", got)
	}
	list, err := rec.Receipts(context.Background(), task.SessionKey, 20)
	n := map[string]int{}
	for _, r := range list {
		n[r.State]++
	}
	if err != nil || n[pack.Sent] != 2 || n[pack.Given] != 2 || len(n) != 2 {
		t.Errorf("receipts: %v %v", n, err)
	}
	rt.harness.Close(task.SessionKey)
	if err := st.DeleteHarnessSession(task.SessionKey); err != nil {
		t.Fatal(err)
	}
	if got := round(); !strings.Contains(got, packHeading) || !strings.Contains(got, "Call the roofer.") {
		t.Fatalf("a session that starts over: %s", got)
	}
}

// A round that does not run has told nothing.
func TestARoundThatDidNotRunIsToldAgain(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	setPacks(t)
	task := asked(t, rt, "1", "chat-op")
	itemFor(t, st, task, "The roof", "chat-op")
	for range 2 {
		if got := rt.taskWithPack(context.Background(), task, "go"); !strings.Contains(got, packHeading) {
			t.Errorf("%s", got)
		}
	}
}

// hungRecord is a record of work whose list never comes.
type hungRecord struct{ *work.Engine }

func (hungRecord) List(ctx context.Context, _ work.Query) ([]work.Item, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A pack that takes too long is left out, and the round goes on.
func TestAPackDoesNotHoldARound(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	setPacks(t)
	task := asked(t, rt, "1", "chat-op")
	rec := rt.workRecord()
	rt.packs.h = &pack.Handler{Work: rec, On: packsOn, Packs: pack.New(hungRecord{rec}, nil, pack.Options{})}
	began := time.Now()
	if got := rt.taskWithPack(context.Background(), task, "go"); got != "go" {
		t.Errorf("%s", got)
	}
	if took := time.Since(began); took > packWait+time.Second {
		t.Errorf("the round waited %s", took)
	}
}

// The API of a daemon that runs: the record of work and the packs of the hooks
// answer when they are switched on, and say "off" when not.
func TestTheRunningDaemonServesWorkAndPacks(t *testing.T) {
	for _, c := range []struct{ work, pack, status, answer string }{
		{"on", "1", `"on"`, `"mode":"on"`}, {"on", "", `"on"`, `"mode":"off"`}, {"shadow", "1", `"shadow"`, `"mode":"off"`}, {"", "1", `"off"`, `"mode":"off"`},
	} {
		st, f := packStore(t)
		rt, _ := packRig(t, st, f)
		t.Setenv("KARMAX_WORK", c.work)
		t.Setenv("KARMAX_MEMORY_PACK", c.pack)
		rt.api = api.New("127.0.0.1:0", 0, "tok", "", rt.agents, st, nil, f, rt.cfg, zap.NewNop())
		rt.startTaskRunner(context.Background())
		ask := func(method, path, body string) string {
			q := httptest.NewRequest(method, path, strings.NewReader(body))
			q.Header.Set("Authorization", "Bearer tok")
			w := httptest.NewRecorder()
			rt.api.Handler().ServeHTTP(w, q)
			return w.Body.String()
		}
		if got := ask("GET", "/api/work/status", ""); !strings.Contains(got, c.status) {
			t.Errorf("%+v: status %s", c, got)
		}
		for _, route := range []string{"pack", "recall"} {
			got := ask("POST", "/api/work/"+route, `{"session":"s","operator":true,"directory":"/src/site","keywords":["roof"]}`)
			if !strings.Contains(got, c.answer) {
				t.Errorf("%+v: %s %s", c, route, got)
			}
		}
	}
}

// The journal says whether the operator or a member asked in the app.
func TestTheJournalSaysWhoAskedInTheApp(t *testing.T) {
	st, f := packStore(t)
	rt, a := packRig(t, st, f)
	rt.harness = harness.New(harness.Config{Binary: "/nonexistent", WorkdirRoot: t.TempDir()}, harnessStore{st}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	rt.loopDefaultAgent = packAgent
	a.SetTaskOwner(rt.requestOwner())
	rt.api = api.New("127.0.0.1:0", 0, "tok", "", rt.agents, st, nil, f, rt.cfg, zap.NewNop())
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop() })
	for body, want := range map[string]bool{`{"message":"hello"}`: true, `{"message":"hello","as":"someone@example.com"}`: false} {
		a.SetHarnessBrain(agent.NewHarnessBrain(&sentTurn{done: make(chan struct{})}, "agent:"+packAgent, "orchestrator", nil))
		q := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
		q.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		rt.api.Handler().ServeHTTP(w, q)
		var row string
		if err := st.DB().QueryRow(`SELECT event_json FROM agent_turns WHERE event_kind = ? ORDER BY rowid DESC LIMIT 1`, agent.RequestChat).Scan(&row); err != nil {
			t.Fatalf("%v; the API said %s", err, w.Body)
		}
		if req, err := agent.RequestFromJSON(row); err != nil || req.Operator != want {
			t.Errorf("%s: %v %s", body, err, row)
		}
	}
	turn, ok, err := st.AgentTurnByEvent(rt.chatRequest(t.Context(), "c1", "hello").ID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if req, err := agent.RequestFromJSON(turn.EventJSON); err != nil || !req.Operator {
		t.Errorf("%v %s", err, turn.EventJSON)
	}
}

func TestKarmaxsOwnSessionsSayWhatTheyAre(t *testing.T) {
	if !slices.Contains(harnessEnviron(), "KARMAX_SESSION=1") {
		t.Error("the operator's hooks cannot tell a session of KARMAX's from theirs")
	}
}
