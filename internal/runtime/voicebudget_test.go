package runtime

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karma/models"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/voice"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type fakeSession struct {
	reply string
	err   error
	asked []string
	hist  models.AIChatHistory
}

func (f *fakeSession) Chat(_ context.Context, m string) (string, []karmahelper.ToolCallRecord, karmahelper.TokenInfo, error) {
	f.asked = append(f.asked, m)
	return f.reply, nil, karmahelper.TokenInfo{}, f.err
}
func (f *fakeSession) SetHistory(h models.AIChatHistory)            { f.hist = h }
func (f *fakeSession) GetHistory() models.AIChatHistory             { return f.hist }
func (f *fakeSession) SetContext(string)                            {}
func (f *fakeSession) SetTurnStream(func(string))                   {}
func (f *fakeSession) PrimeTurn(string) func(context.Context) error { return nil }

func newTestBrain(sess voiceSession, l *voiceLedger) *voiceBrain {
	return &voiceBrain{session: sess, ledger: l, notices: make(chan voice.Reply, 4),
		done: make(chan struct{}), late: make(chan []string, 1), log: zap.NewNop()}
}

func TestLedgerAccountsAndKeysByFingerprint(t *testing.T) {
	s := testStore(t)
	l := newVoiceLedger(s, "secret-key", "bedrock", 20, []string{"qwen.qwen3-next-80b-a3b"}, nil, zap.NewNop())
	usd := l.record(karmahelper.Usage{Provider: "bedrock", Model: "qwen.qwen3-next-80b-a3b", InputTokens: 1_000_000, OutputTokens: 1_000_000})
	if usd < 1.34 || usd > 1.36 {
		t.Fatalf("cost = %v, want 1.35", usd)
	}
	if l.record(karmahelper.Usage{Provider: "claude-code", Model: "haiku", InputTokens: 9e6}) != 0 {
		t.Fatal("non-bedrock spend counted against the key")
	}
	got, _ := s.VoiceSpent(keyFingerprint("secret-key"))
	if got != usd {
		t.Fatalf("ledger holds %v, want %v", got, usd)
	}
	if fp := keyFingerprint("secret-key"); strings.Contains(fp, "secret") || len(fp) != 16 {
		t.Fatalf("bad fingerprint %q", fp)
	}
}

// A call on the Anthropic API is metered against its own key: a fallback on
// another engine is not that key's spend, and the Bedrock key is not this one.
func TestACallOnTheAnthropicAPIIsMeteredOnItsOwnKey(t *testing.T) {
	keys := voiceKeys{bedrock: "b-key", anthropic: "a-key", workspace: "w"}
	if key, from := keys.metered("anthropic"); key != "a-key" || from != "anthropic" {
		t.Fatalf("an anthropic call is metered on %q from %q", key, from)
	}
	if key, from := keys.metered("bedrock"); key != "b-key" || from != "bedrock" {
		t.Fatalf("a bedrock call is metered on %q from %q", key, from)
	}
	s := testStore(t)
	l := newVoiceLedger(s, "a-key", "anthropic", 20, []string{"claude-haiku-5-5"}, nil, zap.NewNop())
	usd := l.record(karmahelper.Usage{Provider: "anthropic", Model: "claude-haiku-5-5",
		InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheRead: 1_000_000})
	if usd < 0.609 || usd > 0.611 {
		t.Fatalf("cost = %v, want 0.61 (input 0.10, output 0.50, a cached million 0.01)", usd)
	}
	if l.record(karmahelper.Usage{Provider: "bedrock", Model: "qwen.qwen3-next-80b-a3b", InputTokens: 9e6}) != 0 {
		t.Fatal("another provider's spend counted against the Anthropic key")
	}
	if got, _ := s.VoiceSpent(keyFingerprint("a-key")); got != usd {
		t.Fatalf("ledger holds %v, want %v", got, usd)
	}
}

func TestOverCapTurnHangsUpAndAlertsOnce(t *testing.T) {
	s := testStore(t)
	var alerts []string
	var mu sync.Mutex
	l := newVoiceLedger(s, "k", "bedrock", 1, []string{"qwen.qwen3-next-80b-a3b"}, func(m string) error {
		mu.Lock()
		alerts = append(alerts, m)
		mu.Unlock()
		return nil
	}, zap.NewNop())
	sess := &fakeSession{reply: "hi"}
	b := newTestBrain(sess, l)

	r, err := b.Answer(context.Background(), voice.Utterance{Text: "hello"})
	if err != nil || r.Hangup || len(sess.asked) != 1 {
		t.Fatalf("under cap should answer: %+v %v", r, err)
	}
	l.record(karmahelper.Usage{Provider: "bedrock", Model: "qwen.qwen3-next-80b-a3b", InputTokens: 10_000_000})
	for i := 0; i < 3; i++ {
		r, _ = b.Answer(context.Background(), voice.Utterance{Text: "again"})
		if !r.Hangup || r.Text != voiceBudgetLine {
			t.Fatalf("over cap must speak the budget line and hang up: %+v", r)
		}
	}
	if len(sess.asked) != 1 {
		t.Fatal("the model ran on an over-cap turn")
	}
	if len(alerts) != 1 {
		t.Fatalf("want exactly one alert per crossing, got %d", len(alerts))
	}
	if g := newTestBrain(sess, l); g.Greeting(context.Background(), "p") != "" {
		t.Fatal("greeting should be withheld over the cap")
	}
}

func TestGreetingOverCapQueuesHangup(t *testing.T) {
	s := testStore(t)
	l := newVoiceLedger(s, "k", "bedrock", 0.0001, []string{"qwen.qwen3-next-80b-a3b"}, nil, zap.NewNop())
	b := newTestBrain(&fakeSession{}, l)
	if b.Greeting(context.Background(), "p") != "" {
		t.Fatal("spoke a greeting over the cap")
	}
	if n := <-b.notices; !n.Hangup || n.Text != voiceBudgetLine {
		t.Fatalf("notice = %+v", n)
	}
}

type namedTool struct{ name string }

func (n namedTool) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: n.name} }
func (n namedTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult(nil), nil
}

func TestVoiceCallerIsOperator(t *testing.T) {
	if callIsOperators(voice.Call{}, func(bus.Event) bool { return true }) {
		t.Fatal("empty peer must never be the operator")
	}
	if !callIsOperators(voice.Call{Peer: "op"}, opPeer) || callIsOperators(voice.Call{Peer: "stranger"}, opPeer) {
		t.Fatal("misjudged the peer")
	}
	for provider, want := range map[string]string{"": "whatsapp", "some-line": "phone"} {
		callIsOperators(voice.Call{Peer: "op", Provider: provider}, func(evt bus.Event) bool {
			if got := evt.Payload["channel_type"]; got != want {
				t.Errorf("provider %q was judged on channel %v, want %s", provider, got, want)
			}
			return false
		})
	}
}

// opPeer is FromOperator where "op" is the operator's chat.
func opPeer(evt bus.Event) bool {
	return identity.FromOperator(evt, evt.Payload["channel_id"] == "op", nil)
}

// The judge is told how the call stands, not only the words: how long the
// assistant has been quiet, and that it placed the call. While it is speaking
// the silence is not a fact, and a call it never spoke on has none to give.
func TestTheJudgeIsToldHowLongTheAssistantHasBeenQuiet(t *testing.T) {
	b := newTestBrain(&fakeSession{}, nil)
	now := time.Now()
	if st := b.screenState(voice.Heard{Text: "Hello."}, now); st["seconds_since_assistant_last_spoke"] != nil || st["assistant_placed_this_call"] != nil {
		t.Fatalf("a call with nothing said yet: %v", st)
	}
	b.direction = "outgoing"
	b.noteTalk("assistant", "Should the release go out today?")
	b.noteTalk("caller", "Hello.")
	st := b.screenState(voice.Heard{Text: "Hello."}, now.Add(21*time.Second))
	if q, _ := st["seconds_since_assistant_last_spoke"].(int); q < 20 || q > 22 {
		t.Fatalf("quiet for %v seconds, want about 21: %v", st["seconds_since_assistant_last_spoke"], st)
	}
	if st["assistant_placed_this_call"] != true || st["heard"] != "Hello." {
		t.Fatalf("state = %v", st)
	}
	if st := b.screenState(voice.Heard{Text: "wait", Speaking: true}, now.Add(21*time.Second)); st["seconds_since_assistant_last_spoke"] != nil {
		t.Fatalf("silence reported while the assistant speaks: %v", st)
	}
}

// A reply the caller never heard is not part of the conversation the judge
// reads, and the assistant has been quiet since the reply before it: so a
// "hello?" into that silence is judged against the truth.
func TestAnUnheardReplyIsNotWhatTheJudgeReads(t *testing.T) {
	b := newTestBrain(&fakeSession{}, nil)
	start := time.Now()
	b.noteTalk("assistant", "Should the release go out today?")
	b.talkMu.Lock()
	b.lastSpoke = start.Add(-40 * time.Second) // the opening, heard
	b.talkMu.Unlock()
	b.noteTalk("caller", "what time is it")
	b.noteTalk("assistant", "It is four o'clock.")

	b.ReplyUnheard()
	b.ReplyUnheard() // said twice by the integration: marked once
	talk := b.recentTalk()
	if got := talk[len(talk)-1]; got != unheardTalk+"It is four o'clock." {
		t.Fatalf("the judge still reads the reply as said: %q", got)
	}
	if talk[0] != "assistant: Should the release go out today?" {
		t.Fatalf("a heard reply was marked: %q", talk[0])
	}
	st := b.screenState(voice.Heard{Text: "Hello."}, start)
	if q, _ := st["seconds_since_assistant_last_spoke"].(int); q < 39 || q > 41 {
		t.Fatalf("quiet for %v seconds, want about 40 (since the reply that was heard)", st["seconds_since_assistant_last_spoke"])
	}
	if !b.unheard.Load() {
		t.Fatal("the model's history is not due its correction")
	}
}

// A caller the integration cannot vouch for is never the operator, even on the
// operator's own number: a telephone caller ID is whatever the caller set.
func TestAnUnverifiedCallerIsNeverTheOperator(t *testing.T) {
	isOp := opPeer
	if !callIsOperators(voice.Call{Peer: "op"}, isOp) {
		t.Fatal("the operator's own verified line is the operator")
	}
	if callIsOperators(voice.Call{Peer: "op", Unverified: true, Provider: "telephone"}, isOp) {
		t.Fatal("an unverified line showing the operator's number was taken for the operator")
	}
	if n := notOperatorNote(voice.Call{Unverified: true}); !strings.Contains(n, "not verified") {
		t.Fatalf("the brain is not told the caller ID is unverified: %q", n)
	}
}

// With no integrations listed there is WhatsApp calling through wacli, as
// before; a listed one is built from its kind and its endpoints are mounted
// under its own name; one that cannot be built does not take the others down.
func TestVoiceIntegrationsComeFromConfig(t *testing.T) {
	if got := voiceProviders(&config.KarmaxConfig{}); len(got) != 1 || got[0].Name != "whatsapp" || got[0].Kind != wacliKind {
		t.Fatalf("default = %+v", got)
	}
	voice.RegisterKind("test-mounted", func(s voice.Setup) (voice.Provider, error) {
		if s.Converse == nil {
			t.Error("an integration is not given a way to hold a conversation")
		}
		return mountedProvider{s.Name}, nil
	})
	cfg := &config.KarmaxConfig{}
	cfg.Voice.Providers = []config.VoiceProviderConfig{
		{Name: "Desk-Phone", Kind: "test-mounted"},
		{Name: "broken", Kind: "no-such-kind"},
		{Name: "whatsapp", Kind: wacliKind, Settings: map[string]string{"api_url": "http://127.0.0.1:1"}},
	}
	rt := &KarmaxRuntime{cfg: cfg, log: zap.NewNop(), voice: voice.NewRegistry()}
	var mounted []string
	built := rt.buildVoiceProviders("ws://brain", nil, func(p string, _ http.HandlerFunc) { mounted = append(mounted, p) })
	if len(built) != 2 || strings.Join(rt.voice.Names(), ",") != "desk-phone,whatsapp" {
		t.Fatalf("built %d, registered %v", len(built), rt.voice.Names())
	}
	if len(mounted) != 1 || mounted[0] != "/voice/desk-phone/events" {
		t.Fatalf("mounted = %v", mounted)
	}
	if wa, ok := built[1].(*wacliVoice); !ok || wa.apiURL != "http://127.0.0.1:1" || wa.brainURL != "ws://brain" {
		t.Fatalf("wacli = %+v", built[1])
	}
}

type mountedProvider struct{ name string }

func (m mountedProvider) Name() string                                           { return m.name }
func (m mountedProvider) Place(context.Context, string, voice.CallOptions) error { return nil }
func (m mountedProvider) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{"/events": func(http.ResponseWriter, *http.Request) {}}
}

func TestVoiceTaskCreateForcesOperatorChannel(t *testing.T) {
	s := testStore(t)
	rt := &KarmaxRuntime{store: s, log: zap.NewNop()}
	var notices []string
	tool := &voiceTaskCreateTool{
		inner:     &taskCreateTool{ref: &harnessRef{rt: rt}, agentID: "a"},
		channelID: "wa-1", target: "op-dm",
		notify: func(m string) error { notices = append(notices, m); return nil },
	}
	if strings.Contains(string(tool.Manifest().Parameters), "channel_id") {
		t.Fatal("the model can still choose where a task reports")
	}
	res, err := tool.Execute(context.Background(), map[string]any{"goal": "do x", "title": "X", "channel_id": "evil", "target": "evil"})
	if err != nil || res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	rows, _ := s.ListTasks("", 5)
	if len(rows) != 1 || rows[0].ChannelID != "wa-1" || rows[0].Target != "op-dm" {
		t.Fatalf("task = %+v", rows)
	}
	if len(notices) != 1 || notices[0] != "Task started: X" {
		t.Fatalf("notices = %v", notices)
	}
}

func TestBriefDrivesFirstTurn(t *testing.T) {
	sess := &fakeSession{reply: "Hi, quick check on the deploy, can it go out today?"}
	b := newTestBrain(sess, nil)
	b.callBrief = "ask whether the deploy can go out"
	got := b.Greeting(context.Background(), "p")
	if got != "Hi, quick check on the deploy, can it go out today?" {
		t.Fatalf("greeting = %q", got)
	}
	if len(sess.asked) != 1 || !strings.Contains(sess.asked[0], "ask whether the deploy can go out") {
		t.Fatalf("model not given the brief: %v", sess.asked)
	}
	// Failure falls back to the plain greeting.
	b2 := newTestBrain(&fakeSession{err: errors.New("down")}, nil)
	b2.callBrief = "x"
	if b2.Greeting(context.Background(), "p") == "" {
		t.Fatal("no greeting after a failed brief turn")
	}
	// No brief: the model is not consulted.
	s3 := &fakeSession{}
	if newTestBrain(s3, nil).Greeting(context.Background(), "p") == "" || len(s3.asked) != 0 {
		t.Fatal("plain greeting should not call the model")
	}
}

// A hand-off tells the orchestrator who is asking. Only the operator's own
// line is called the operator; anyone else's request arrives as theirs, with
// the call's purpose, so a stranger's "yes" is never read as the operator's.
func TestAHandOffSaysWhoIsAsking(t *testing.T) {
	b := newTestBrain(&fakeSession{}, nil)
	b.peer, b.peerName, b.direction, b.callBrief = "15550100123@s.whatsapp.net", "Asha", "outgoing", "ask whether the release can go out"
	got := b.handoff("the release should go out today")
	for _, want := range []string{"NOT the operator", "Asha (15550100123@s.whatsapp.net)", "placed this call",
		"ask whether the release can go out", "Request: the release should go out today"} {
		if !strings.Contains(got, want) {
			t.Errorf("a stranger's hand-off lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "The operator asked") {
		t.Fatalf("a stranger was called the operator:\n%s", got)
	}

	b.operator = true
	got = b.handoff("book the 5 pm slot")
	if !strings.Contains(got, "The operator asked") || strings.Contains(got, "NOT the operator") {
		t.Fatalf("the operator's own hand-off:\n%s", got)
	}

	// Nobody identified is nobody trusted.
	if got = newTestBrain(&fakeSession{}, nil).handoff("x"); !strings.Contains(got, "an unidentified caller") || !strings.Contains(got, "NOT the operator") {
		t.Fatalf("an unidentified caller's hand-off:\n%s", got)
	}
}

func TestReportTaskJevGate(t *testing.T) {
	task := store.Task{ID: "t1", Title: "T", Goal: "g", ChannelID: "c", Target: "d"}
	run := func(dec func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error)) []string {
		var sent []string
		rt := &KarmaxRuntime{log: zap.NewNop()}
		rt.taskHooks.decide = dec
		rt.taskHooks.send = func(_, _, text string) error { sent = append(sent, text); return nil }
		rt.reportTask(task, store.TaskWorking, "halfway there")
		return sent
	}
	answer := func(p float64) func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return func(_ context.Context, state any, _ loopkit.Questions) (*loopkit.Decision, error) {
			m := state.(map[string]any)
			if m["goal"] != "g" || m["status"] != store.TaskWorking || m["latest_update"] != "halfway there" {
				t.Errorf("state = %v", m)
			}
			if _, ok := m["minutes_since_last_report"]; !ok {
				t.Error("no minutes_since_last_report")
			}
			return &loopkit.Decision{Answers: map[string]loopkit.Answer{"send_update": {Noul: p}}}, nil
		}
	}
	if got := run(answer(0.9)); len(got) != 1 {
		t.Fatalf("yes verdict: sent %v", got)
	}
	if got := run(answer(0.1)); len(got) != 0 {
		t.Fatalf("no verdict: sent %v", got)
	}
	unavailable := func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return nil, errors.New("jev down")
	}
	if got := run(unavailable); len(got) != 1 {
		t.Fatalf("jev unavailable must fail open: sent %v", got)
	}
}
