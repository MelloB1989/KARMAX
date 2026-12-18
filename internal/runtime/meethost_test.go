package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/voice"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func meetCfg() *config.KarmaxConfig {
	return &config.KarmaxConfig{Voice: config.VoiceConfig{Providers: []config.VoiceProviderConfig{
		{Name: "meet", Kind: "gmeet", Settings: map[string]string{"budget_usd": "0.25"}},
	}}}
}

func TestAMeetingIsRecognisedByItsIntegration(t *testing.T) {
	cfg := meetCfg()
	for _, prov := range []string{"gmeet", "meet", "MEET"} {
		if _, ok := meetingProvider(cfg, voice.Call{Provider: prov}); !ok {
			t.Errorf("provider %q is a meeting", prov)
		}
	}
	for _, prov := range []string{"", "whatsapp", "phone"} {
		if _, ok := meetingProvider(cfg, voice.Call{Provider: prov}); ok {
			t.Errorf("provider %q is not a meeting", prov)
		}
	}
	p, _ := meetingProvider(cfg, voice.Call{Provider: "gmeet"})
	if meetBudgetOf(p) != 0.25 || meetAPIOf(p) != "http://127.0.0.1:8791" {
		t.Errorf("budget %v api %s", meetBudgetOf(p), meetAPIOf(p))
	}
	if meetBudgetOf(config.VoiceProviderConfig{}) != defaultMeetingBudgetUSD {
		t.Error("an unset meeting budget must fall back to the default")
	}
}

func TestMeetingDirStaysInsideTheMeetingsFolder(t *testing.T) {
	t.Setenv("KARMAX_MEETINGS_DIR", "/tmp/m")
	for _, id := range []string{"../../etc", "a/b", ".."} {
		d := meetingDir(nil, id)
		if !strings.HasPrefix(d, "/tmp/m/") || strings.Contains(strings.TrimPrefix(d, "/tmp/m/"), "/") {
			t.Errorf("meetingDir(%q) = %s", id, d)
		}
	}
}

// screening brain for a meeting, with a judge that answers or fails as told.
func meetingBrain(judge func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)) *voiceBrain {
	return &voiceBrain{meeting: &meetingInfo{capUSD: 0.1}, voiceName: "Ada", names: []string{"KARMAX", "Ada"},
		group: true, screen: judge, respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.6, amendAbove: 0.5, log: zap.NewNop()}
}

func TestAMeetingAnswersOnlyItsNameWhenTheJudgeIsDown(t *testing.T) {
	down := func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return nil, errors.New("jev unreachable")
	}
	for _, b := range []*voiceBrain{meetingBrain(down), meetingBrain(nil)} {
		if v := b.Screen(context.Background(), voice.Heard{Text: "Priya: let's ship it on Friday"}); v.Respond {
			t.Error("answered talk between participants with no judge")
		}
		if v := b.Screen(context.Background(), voice.Heard{Text: "Priya: Ada, what's the CI status?"}); !v.Respond {
			t.Error("did not answer its own name")
		}
	}
}

func TestTheMeetingJudgeIsAskedTheMeetingQuestion(t *testing.T) {
	var asked loopkit.Questions
	var state map[string]any
	b := meetingBrain(func(_ context.Context, s any, qs loopkit.Questions) (*loopkit.Decision, error) {
		asked, state = qs, s.(map[string]any)
		return nil, errors.New("no decision in this test")
	})
	b.Screen(context.Background(), voice.Heard{Text: "Asha: Ada can you check the build"})
	if asked == nil || state["meeting"] != true {
		t.Fatal("the judge was not asked about a meeting")
	}
	if _, ok := asked["respond"]; !ok {
		t.Fatal("no respond question")
	}
}

func TestAMeetingCapSilencesTheAssistantOnce(t *testing.T) {
	b := meetingBrain(nil)
	b.worstTurn = 0.01
	if b.overCallCap() {
		t.Fatal("capped before spending anything")
	}
	b.spent = 0.095
	if !b.overCallCap() {
		t.Fatal("not capped when the next turn could cross the cap")
	}
	if r := b.meetingCapReply(); r.Text != meetingBudgetLine || r.Hangup {
		t.Fatalf("first capped reply = %+v", r)
	}
	if r := b.meetingCapReply(); r.Text != "" {
		t.Fatalf("the budget line was said twice: %+v", r)
	}
	if b.ledger.blocked() {
		t.Fatal("a nil ledger blocks nothing")
	}
}

func TestAMeetingCountsEverySpend(t *testing.T) {
	b := meetingBrain(nil)
	b.addSpend(karmahelper.Usage{Provider: "anthropic", Model: "claude-haiku-5-5", InputTokens: 1_000_000})
	if b.spent < 0.09 || b.spent > 0.11 {
		t.Fatalf("spent = %v, want about 0.10", b.spent)
	}
}

func TestLinksFromAHandOffGoToTheChat(t *testing.T) {
	spoken, links := splitLinks("Filed it as issue 42.\nLINK: https://github.com/example-org/x/issues/42\n")
	if spoken != "Filed it as issue 42." || len(links) != 1 || links[0] != "https://github.com/example-org/x/issues/42" {
		t.Fatalf("spoken %q links %v", spoken, links)
	}
}

func TestTheMeetingHandOffNamesNoOperator(t *testing.T) {
	b := meetingBrain(nil)
	b.meeting.title = "Standup"
	got := b.handoff("Priya asked: file an issue for the flaky login test")
	for _, want := range []string{"Google Meet", "Standup", "nobody in it is the operator", "Request: Priya asked"} {
		if !strings.Contains(got, want) {
			t.Errorf("hand-off lacks %q:\n%s", want, got)
		}
	}
}

func TestAutoJoinOnlyInternalInvitesAtTheirStart(t *testing.T) {
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	base := gcal.Event{ID: "e1", Summary: "Standup", Meet: "https://meet.google.com/abc-defg-hij", Start: start,
		End: start.Add(30 * time.Minute), Organizer: "priya@example.com", MyResponse: "accepted",
		Attendees: []gcal.Attendee{{Email: "priya@example.com"}, {Email: "ada@example.com", Self: true}, {Email: "room@resource.calendar.google.com"}}}
	early, late := 30*time.Second, 10*time.Minute
	if ok, why := autoJoinVerdict(base, "example.com", start.Add(-10*time.Second), early, late); !ok {
		t.Fatalf("an internal invite at its start was not joined: %s", why)
	}
	cases := map[string]func(*gcal.Event) time.Time{
		"external organiser": func(e *gcal.Event) time.Time { e.Organizer = "x@other.com"; return start },
		"external guest": func(e *gcal.Event) time.Time {
			e.Attendees = append(e.Attendees, gcal.Attendee{Email: "client@other.com"})
			return start
		},
		"declined":         func(e *gcal.Event) time.Time { e.MyResponse = "declined"; return start },
		"not invited":      func(e *gcal.Event) time.Time { e.MyResponse = ""; return start },
		"no link":          func(e *gcal.Event) time.Time { e.Meet = ""; return start },
		"cancelled":        func(e *gcal.Event) time.Time { e.Status = "cancelled"; return start },
		"too early":        func(e *gcal.Event) time.Time { return start.Add(-5 * time.Minute) },
		"too late":         func(e *gcal.Event) time.Time { return start.Add(11 * time.Minute) },
		"lookalike domain": func(e *gcal.Event) time.Time { e.Organizer = "priya@notexample.com"; return start },
	}
	for name, mutate := range cases {
		ev := base
		ev.Attendees = append([]gcal.Attendee(nil), base.Attendees...)
		now := mutate(&ev)
		if ok, _ := autoJoinVerdict(ev, "example.com", now, early, late); ok {
			t.Errorf("%s: joined", name)
		}
	}
}

type memKV struct {
	mu sync.Mutex
	m  map[string]string
}

func (k *memKV) KVGet(g, key string) (string, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.m[g+"/"+key]
	return v, ok, nil
}
func (k *memKV) KVSet(g, key, v string, _ time.Duration) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.m[g+"/"+key] = v
	return nil
}

func TestAutoJoinJoinsOnceAndNotWhileBusy(t *testing.T) {
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	ev := gcal.Event{ID: "e1", Summary: "Standup", Meet: "https://meet.google.com/abc-defg-hij", Start: start,
		End: start.Add(time.Hour), Organizer: "priya@example.com", MyResponse: "needsAction",
		Attendees: []gcal.Attendee{{Email: "priya@example.com"}, {Email: "ada@example.com", Self: true}}}
	var launched [][]string
	busy := false
	j := &meetAutoJoin{domain: "example.com", command: "meet-join", early: 30 * time.Second, late: 10 * time.Minute,
		events: func(context.Context, string, gcal.Query) (gcal.Page, error) {
			return gcal.Page{Events: []gcal.Event{ev}}, nil
		},
		emails: func(context.Context) []string { return []string{"someone@gmail.com", "ada@example.com"} },
		kv:     &memKV{m: map[string]string{}},
		launch: func(name string, args ...string) error { launched = append(launched, args); return nil },
		busy:   func(context.Context) bool { return busy },
		now:    func() time.Time { return start }, log: zap.NewNop()}
	busy = true
	_ = j.tick(context.Background())
	if len(launched) != 0 {
		t.Fatal("joined while already in a meeting")
	}
	busy = false
	_ = j.tick(context.Background())
	_ = j.tick(context.Background())
	if len(launched) != 1 {
		t.Fatalf("launched %d times, want once", len(launched))
	}
	if launched[0][0] != "join" || launched[0][1] != ev.Meet || !strings.Contains(strings.Join(launched[0], " "), "--organizer priya@example.com") {
		t.Fatalf("join args %v", launched[0])
	}
}

func TestTheSummaryRequestEmailsNobody(t *testing.T) {
	in := meetingSummaryRequest(&meetingInfo{title: "Standup"}, voice.Call{}, "", "Priya: hi")
	if !strings.Contains(in, "Do NOT email") || !strings.Contains(in, "Action items") || !strings.Contains(in, "\"Standup\"") {
		t.Errorf("request:\n%s", in)
	}
}

func TestTheNotesGoToEveryInternalParticipantOnly(t *testing.T) {
	to, outside := meetingRecipients("Priya@example.com", []string{"omar@example.com", "priya@example.com", "ada@example.com",
		"guest@other.com", "room-1@resource.calendar.google.com", ""}, "example.com", "ada@example.com")
	if strings.Join(to, ",") != "omar@example.com,priya@example.com" {
		t.Errorf("to = %v", to)
	}
	if strings.Join(outside, ",") != "guest@other.com" {
		t.Errorf("outside = %v", outside)
	}
	// A meeting of the assistant's own: the notes still go somewhere, to itself.
	to, _ = meetingRecipients("ada@example.com", nil, "example.com", "ada@example.com")
	if strings.Join(to, ",") != "ada@example.com" {
		t.Errorf("own meeting to = %v", to)
	}
	// Nobody internal and the assistant outside the domain: nobody.
	if to, _ = meetingRecipients("x@other.com", nil, "example.com", ""); len(to) != 0 {
		t.Errorf("external-only to = %v", to)
	}
}

func TestTheNotesAreEmailedOnceWithTheTranscript(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "transcript.md"), []byte("**Priya:** hi\n**Omar:** ship it Friday\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(
		`{"ts":"2026-12-13T07:00:00Z","speaker":"Priya","text":"hello"}`+"\n"+
			`{"ts":"2026-12-13T07:00:02Z","speaker":"Priya","text":"I read the plan"}`+"\n"+
			`{"ts":"2026-12-13T07:00:09Z","speaker":"Omar","text":"ship it Friday"}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "meta.json"), []byte(
		`{"title":"Standup","organizer":"priya@example.com","attendees":["omar@example.com","x@other.com"],"created_at":"2026-12-13T07:00:00Z"}`), 0o600)
	rt := &KarmaxRuntime{log: zap.NewNop()}
	var sent []googleacct.Outgoing
	var asked string
	d := notesDeps{
		ask: func(_ context.Context, req string) (string, error) {
			asked = req
			return "## Summary\n- shipping Friday", nil
		},
		send:    func(_ context.Context, _ string, o googleacct.Outgoing) error { sent = append(sent, o); return nil },
		account: "ada@example.com", loc: time.UTC,
	}
	info := &meetingInfo{dir: dir, callID: "x"}
	rt.meetingNotes(info, voice.Call{}, "example.com", d)
	rt.meetingNotes(info, voice.Call{}, "example.com", d) // a second conversation of the same meeting
	if len(sent) != 1 {
		t.Fatalf("sent %d emails", len(sent))
	}
	o := sent[0]
	if strings.Join(o.To, ",") != "omar@example.com,priya@example.com" {
		t.Errorf("to = %v", o.To)
	}
	for _, want := range []string{"shipping Friday", "[07:00:00] Priya: hello I read the plan", "[07:00:09] Omar: ship it Friday", "not attached"} {
		if !strings.Contains(o.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, o.Body)
		}
	}
	if !strings.Contains(o.Subject, "Standup") || !strings.Contains(asked, "Priya: hello I read the plan") {
		t.Errorf("subject %q, asked %q", o.Subject, asked)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.md")); err != nil {
		t.Error("no summary.md")
	}
}

func TestGarbledNamesStillCallTheAssistant(t *testing.T) {
	aliases := []string{"Aida", "Ida"}
	for _, s := range []string{"Priya: Aida, can you check", "Priya: hey ida what's up",
		"Priya: Ada's take?", "Priya: okay Ada"} {
		if !meetingNamed(s, "Ada", aliases) {
			t.Errorf("%q should call Ada", s)
		}
	}
	for _, s := range []string{"Priya: the idaho office", "Adana: hello", "Priya: let's ship"} {
		if meetingNamed(s, "Ada", aliases) {
			t.Errorf("%q should not call Ada", s)
		}
	}
	if meetingNamed("Priya: Aida, can you check", "Ada", nil) {
		t.Error("an alias counted without being configured")
	}
}

func TestTheMeetingIdentityComesFromConfig(t *testing.T) {
	cfg := &config.KarmaxConfig{}
	cfg.Voice.Name = "Ada"
	cfg.Org = config.OrgConfig{Name: "Acme", Domain: "example.com"}
	cfg.Meet.NameAliases = []string{"Aida", " "}
	who := meetIdentity(cfg)
	if who.name != "Ada" || who.org != "Acme" || len(who.aliases) != 1 || meetDomain(cfg) != "example.com" {
		t.Fatalf("who = %+v, domain %q", who, meetDomain(cfg))
	}
	if d := meetingDisclosure(who); !strings.HasPrefix(d, "Ada (AI) from Acme here.") || !strings.Contains(d, "Say 'Ada, leave'") {
		t.Errorf("disclosure: %s", d)
	}
	if p := meetingCallPrompt(who); !strings.Contains(p, "You are Ada, an AI assistant working for Acme,") || !strings.Contains(p, "Aida") {
		t.Errorf("prompt: %s", p)
	}
	none := meetIdentity(&config.KarmaxConfig{})
	if none.name != defaultAssistantName || none.org != "" || meetDomain(&config.KarmaxConfig{}) != "" {
		t.Fatalf("defaults: %+v", none)
	}
	if d := meetingDisclosure(none); !strings.HasPrefix(d, defaultAssistantName+" (AI) here.") {
		t.Errorf("disclosure with no org: %s", d)
	}
	if e := notesEmail(none, "Standup", time.Now(), "notes", "t", []string{"x@other.com"}); !strings.HasSuffix(e, "\n\n"+defaultAssistantName+" (AI)\n") {
		t.Errorf("signature with no org: %q", e)
	}
}

func TestOneOtherPersonIsAlwaysAddressed(t *testing.T) {
	low := func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{"respond": {Noul: 0.07}, "done": {Noul: 0.9}}}, nil
	}
	b := meetingBrain(low)
	if v := b.Screen(context.Background(), voice.Heard{Text: "Priya: Hello"}); v.Respond {
		t.Error("answered a low-scored line with the room size unknown")
	}
	b.SetParticipants(2)
	if v := b.Screen(context.Background(), voice.Heard{Text: "Priya: Hello"}); !v.Respond {
		t.Error("ignored the only other person in the meeting")
	}
	b.SetParticipants(3)
	if v := b.Screen(context.Background(), voice.Heard{Text: "Priya: Hello"}); v.Respond {
		t.Error("answered a low-scored line in a group")
	}
	b2 := meetingBrain(nil)
	b2.SetParticipants(2)
	if v := b2.Screen(context.Background(), voice.Heard{Text: "Priya: Hello"}); !v.Respond {
		t.Error("with no judge, ignored the only other person")
	}
}

func TestTheReplyBrainSeesTheMeetingSoFar(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "transcript.md"), []byte("[10:00:01] **Priya:** we ship Friday\n"), 0o600)
	b := meetingBrain(nil)
	b.meeting.dir = dir
	if c := b.turnContext(nil); !strings.Contains(c, "The meeting so far") || !strings.Contains(c, "we ship Friday") {
		t.Errorf("context:\n%s", c)
	}
}

func TestTooLittleSaidIsNotSummarised(t *testing.T) {
	if n := humanLines("# Meeting\n\n**Ada (AI):** hello\n**Priya:** hi\n"); n != 1 {
		t.Fatalf("human lines = %d", n)
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "transcript.md"), []byte("**Priya:** hi\n"), 0o600)
	rt := &KarmaxRuntime{log: zap.NewNop()}
	// No agent is needed: it returns before asking one.
	rt.meetingSummary(nil, &meetingInfo{dir: dir, callID: "x"}, voice.Call{})
	if _, err := os.Stat(filepath.Join(dir, "summary.md")); err == nil {
		t.Fatal("summarised a meeting where almost nothing was said")
	}
}
