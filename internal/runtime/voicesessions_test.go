package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/voice"
)

// fakeDesk is a desk of made-up sessions; states is what "build" reports on each look, the last one for good.
type fakeDesk struct {
	mu      sync.Mutex
	states  []string
	told    []string
	tellErr error
}

func (d *fakeDesk) Sessions(context.Context) ([]deskSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state := "idle"
	if len(d.states) > 0 {
		state = d.states[0]
		if len(d.states) > 1 {
			d.states = d.states[1:]
		}
	}
	return []deskSession{
		{Name: "build", Label: "Release build", Workspace: "Shop", Status: state, Title: "Fix the checkout tests"},
		{Name: "docs", Workspace: "Shop", Status: "waiting", Title: "Rewrite the install guide", Needs: "needs your permission"},
		{Name: "docs-2", Workspace: "Blog", Status: "idle", Title: "Draft the launch post"},
		{Name: "sh", Workspace: "Blog"},
	}, nil
}

func (d *fakeDesk) Screen(_ context.Context, name string, _ int) (string, error) {
	return "\n\n  ● All 14 checkout tests pass now.   \n\n> \n", nil
}

func (d *fakeDesk) Tell(_ context.Context, name, from, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tellErr != nil {
		return d.tellErr
	}
	d.told = append(d.told, name+"|"+from+"|"+text)
	return nil
}

func sessionBrain() *voiceBrain {
	return &voiceBrain{notices: make(chan voice.Reply, 4), done: make(chan struct{}), log: zap.NewNop()}
}

func TestTheFleetsSessionListIsRead(t *testing.T) {
	got, err := parseDesk([]byte(`{"host":"box","workspaces":[{"id":"w1","name":"Shop"}],"sessions":[
		{"name":"build","dir":"/src/shop","running":true,"workspace":"w1","label":"Release build","title":"Fix the checkout tests",
		 "status":"waiting","cwd":"/src/shop/api","branch":"fix-tests","note":{"kind":"needs","text":"needs your permission"}},
		{"name":"sh","dir":"/src","running":true,"workspace":"w1","note":{"kind":"done","text":"finished its turn"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := deskSession{Name: "build", Label: "Release build", Workspace: "Shop", Status: "waiting", Dir: "/src/shop/api",
		Branch: "fix-tests", Title: "Fix the checkout tests", Needs: "needs your permission", Running: true}
	if len(got) != 2 || got[0] != want {
		t.Fatalf("got %+v", got)
	}
	if got[1].Needs != "" || got[1].Dir != "/src" {
		t.Errorf("a finished turn is not a need, and a session without a cwd is where it was started: %+v", got[1])
	}
}

func TestASessionIsFoundByNameOrByWhatItIsCalled(t *testing.T) {
	all, _ := (&fakeDesk{}).Sessions(context.Background())
	for ref, want := range map[string]string{"build": "build", "release": "build", "checkout tests": "build", "docs": "docs", "launch post": "docs-2", "DOCS-2": "docs-2"} {
		if s, err := pickDeskSession(all, ref); err != nil || s.Name != want {
			t.Errorf("%q -> %q, %v; want %q", ref, s.Name, err, want)
		}
	}
	if _, err := pickDeskSession(all, "shop"); err == nil || !strings.Contains(err.Error(), "build, docs") {
		t.Errorf("two sessions in one workspace must be told apart: %v", err)
	}
	if _, err := pickDeskSession(all, "payroll"); err == nil {
		t.Error("a session that is not there was found")
	}
}

func TestAScreenIsGivenWithoutItsPadding(t *testing.T) {
	res, err := (&sessionPeekTool{&fakeDesk{}}).Execute(context.Background(), map[string]any{"session": "release"})
	if err != nil {
		t.Fatal(err)
	}
	out := fmt.Sprint(res)
	if !strings.Contains(out, "● All 14 checkout tests pass now.\n>") {
		t.Errorf("screen not tidied: %q", out)
	}
	long := strings.Repeat("line of output\n", 1000)
	if got := screenTail(long); len(got) > screenChars || !strings.HasPrefix(got, "line of output") {
		t.Errorf("a long screen must be cut at a line, to %d bytes; got %d", screenChars, len(got))
	}
}

func TestAMessageToASessionIsDeliveredAndItsAnswerAnnounced(t *testing.T) {
	d := &fakeDesk{states: []string{"idle", "working", "working", "idle"}}
	b := sessionBrain()
	tool := &sessionTellTool{brain: b, desk: d, from: "helper", poll: 5 * time.Millisecond, settle: time.Hour}
	if _, err := tool.Execute(context.Background(), map[string]any{"session": "release", "message": "run the tests again"}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-b.notices:
		if n.Text != "Release build has answered." {
			t.Fatalf("announced %q", n.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the answer was never announced")
	}
	d.mu.Lock()
	told := append([]string(nil), d.told...)
	d.mu.Unlock()
	if len(told) != 1 || !strings.HasPrefix(told[0], "build|helper|") || !strings.HasSuffix(told[0], "run the tests again") {
		t.Fatalf("told %q", told)
	}
	b.runningMu.Lock()
	kept := strings.Join(b.finished, "\n")
	b.runningMu.Unlock()
	if !strings.Contains(kept, "All 14 checkout tests pass now.") || !strings.Contains(kept, "run the tests again") {
		t.Errorf("the answer is not kept for the next turn: %q", kept)
	}
	for _, line := range b.recentTalk() {
		if strings.Contains(line, "checkout tests pass") {
			t.Errorf("a screen went into the conversation the judge reads: %q", line)
		}
	}
}

func TestAMessageThatCannotBeDeliveredIsSaidSo(t *testing.T) {
	d := &fakeDesk{tellErr: fmt.Errorf("its session is restarting")}
	b := sessionBrain()
	tool := &sessionTellTool{brain: b, desk: d, from: "helper", poll: 5 * time.Millisecond}
	if _, err := tool.Execute(context.Background(), map[string]any{"session": "build", "message": "stop"}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-b.notices:
		if !strings.Contains(n.Text, "couldn't get that to Release build") || !strings.Contains(n.Text, "restarting") {
			t.Fatalf("announced %q", n.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the failure was never said")
	}
}

func TestASessionWithoutClaudeCodeTakesNoMessage(t *testing.T) {
	d := &fakeDesk{}
	res, _ := (&sessionTellTool{brain: sessionBrain(), desk: d, from: "helper"}).Execute(context.Background(),
		map[string]any{"session": "sh", "message": "hello"})
	if !strings.Contains(fmt.Sprint(res), "no Claude Code") || len(d.told) != 0 {
		t.Errorf("a shell was sent a message: %v", res)
	}
}

func TestOnlyTheOperatorsCallReachesSessions(t *testing.T) {
	if got := voiceSessionTools(sessionBrain(), nil, "helper"); got != nil {
		t.Errorf("tools without a desk: %v", got)
	}
	if got := voiceSessionTools(sessionBrain(), &fakeDesk{}, ""); len(got) != 2 {
		t.Errorf("without a name to answer to there is nothing to tell with: %d tools", len(got))
	}
	if got := voiceSessionTools(sessionBrain(), &fakeDesk{}, "helper"); len(got) != 3 {
		t.Errorf("%d tools, want list, peek and tell", len(got))
	}
}

func TestASessionThatNeverPicksTheMessageUpHasNotAnswered(t *testing.T) {
	d := &fakeDesk{states: []string{"idle"}}
	b := sessionBrain()
	tool := &sessionTellTool{brain: b, desk: d, from: "helper", poll: 5 * time.Millisecond, settle: 40 * time.Millisecond}
	if _, err := tool.Execute(context.Background(), map[string]any{"session": "build", "message": "are you there"}); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-b.notices:
		if !strings.Contains(n.Text, "has not picked it up yet") {
			t.Fatalf("announced %q", n.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing was said")
	}
	b.runningMu.Lock()
	defer b.runningMu.Unlock()
	if strings.Contains(strings.Join(b.finished, "\n"), "checkout tests pass") {
		t.Error("a screen that was there before the message was kept as its answer")
	}
}
