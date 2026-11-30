package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/voice"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

type toolSession struct {
	fakeSession
	calls []karmahelper.ToolCallRecord
}

func (s *toolSession) Chat(ctx context.Context, m string) (string, []karmahelper.ToolCallRecord, karmahelper.TokenInfo, error) {
	r, _, ti, err := s.fakeSession.Chat(ctx, m)
	return r, s.calls, ti, err
}

type promiseProbe struct {
	mu       sync.Mutex
	states   []map[string]any
	requests []string
	release  chan struct{}
}

func promiseBrain(sess voiceSession, p float64) (*voiceBrain, *promiseProbe) {
	probe := &promiseProbe{}
	b := newTestBrain(sess, nil)
	b.promiseAbove = 0.6
	b.promise = func(_ context.Context, state map[string]any) (float64, error) {
		probe.mu.Lock()
		probe.states = append(probe.states, state)
		probe.mu.Unlock()
		return p, nil
	}
	b.delegate = func(_ context.Context, request string) (string, error) {
		probe.mu.Lock()
		probe.requests = append(probe.requests, request)
		release := probe.release
		probe.mu.Unlock()
		if release != nil {
			<-release
		}
		return "Your story is the login bug, and it's done.", nil
	}
	return b, probe
}

func (p *promiseProbe) snapshot() ([]map[string]any, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.states...), append([]string(nil), p.requests...)
}

func TestEmptyPromiseIsHandedToKarmax(t *testing.T) {
	b, probe := promiseBrain(&fakeSession{reply: "I'm checking YouTrack now, give me a sec."}, 0.95)
	if _, err := b.Answer(context.Background(), voice.Utterance{Text: "just check it in the tracker"}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-b.notices:
		if !strings.Contains(n.Text, "login bug") {
			t.Fatalf("notice = %q, want the outcome", n.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the promised work was never done")
	}
	_, reqs := probe.snapshot()
	if len(reqs) != 1 || !strings.Contains(reqs[0], "just check it in the tracker") || !strings.Contains(reqs[0], "I'm checking YouTrack") {
		t.Fatalf("requests = %q, want the call so far", reqs)
	}
	if ctx := b.turnContext(nil); !strings.Contains(ctx, "login bug") {
		t.Fatalf("the model is not told what came back:\n%s", ctx)
	}
}

func TestHandoffToolSkipsThePromiseCheck(t *testing.T) {
	sess := &toolSession{fakeSession: fakeSession{reply: "On it."}, calls: []karmahelper.ToolCallRecord{{Name: "task.create"}}}
	b, probe := promiseBrain(sess, 0.95)
	if _, err := b.Answer(context.Background(), voice.Utterance{Text: "fix the bug"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if states, reqs := probe.snapshot(); len(states) != 0 || len(reqs) != 0 {
		t.Fatalf("checked %d, handed off %d after task.create", len(states), len(reqs))
	}
}

func TestAnswerWithoutPromiseHandsNothingOff(t *testing.T) {
	b, probe := promiseBrain(&fakeSession{reply: "It's ten past one."}, 0.05)
	if _, err := b.Answer(context.Background(), voice.Utterance{Text: "what time is it"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if states, reqs := probe.snapshot(); len(states) != 1 || len(reqs) != 0 {
		t.Fatalf("checked %d, handed off %d", len(states), len(reqs))
	}
}

func TestRunningWorkIsKnownToJevAndTheModel(t *testing.T) {
	b, probe := promiseBrain(&fakeSession{reply: "I'm checking now."}, 0.95)
	probe.release = make(chan struct{})
	defer close(probe.release)
	if _, err := b.Answer(context.Background(), voice.Utterance{Text: "check my story"}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); len(b.runningWork()) == 0; {
		if time.Now().After(end) {
			t.Fatal("hand-off never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(b.turnContext(nil), "still running") {
		t.Fatal("the model is not told the work is running")
	}
	b.keepPromise("did you check it?", "Still on it.", nil)
	states, _ := probe.snapshot()
	if _, ok := states[len(states)-1]["already_underway"]; !ok {
		t.Fatalf("Jev was not told what is underway: %v", states[len(states)-1])
	}
}

func TestScreeningAsksWithTheAssistantsNames(t *testing.T) {
	b := newTestBrain(&fakeSession{}, nil)
	b.names = []string{"KARMAX", "Jean"}
	b.respondAbove, b.doneAbove, b.stopAbove = 0.5, 0.25, 0.65
	var got loopkit.Questions
	b.screen = func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
		got = qs
		return &loopkit.Decision{}, nil
	}
	b.Screen(context.Background(), voice.Heard{Text: "Jean, wait", Speaking: true})
	for _, k := range []string{"respond", "stop"} {
		raw, _ := json.Marshal(got[k])
		if !strings.Contains(string(raw), "KARMAX or Jean") {
			t.Fatalf("%s question does not name the assistant: %s", k, raw)
		}
	}
}
