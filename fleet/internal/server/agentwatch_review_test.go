package server

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// docs/FLEET-ACCESS.md: what a tool puts out is not shown, and with detail: words
// of a tool only its name and file. The summary of a compacted session has all of it.
func TestReviewACompactedSessionsSummary(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	f.box.say("s1", jl(map[string]any{"type": "user", "uuid": "c1", "isCompactSummary": true, "isVisibleInTranscriptOnly": true, "timestamp": "2026-12-27T10:10:00Z",
		"message": map[string]any{"role": "user", "content": "This session is being continued from a previous conversation. The query put out: ram, 42 orders"}}),
		jl(map[string]any{"type": "user", "uuid": "c2", "timestamp": "2026-12-27T10:11:00Z",
			"message": map[string]any{"role": "user", "content": "<bash-stdout>a line of ls</bash-stdout><bash-stderr></bash-stderr>"}}))
	_, body := readOf(t, m, bobIP, slot2+"/messages")
	for _, bad := range []string{"42 orders", "a line of ls"} {
		if strings.Contains(body, bad) {
			t.Errorf("%q is shown with detail: words", bad)
		}
	}
}

// The container's own keys are blanked in the transcript, not in the question.
func TestReviewAContainersKeyInAQuestion(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	f.ask = &ledger.Question{ID: 41, Task: "20261227-one", Text: "It answers 401 to container-key-77. Which one is right?"}
	if v := watchHeadOf(t, m, bobIP, slot2); v.Question == nil || strings.Contains(v.Question.Questions[0].Text, "container-key-77") {
		t.Errorf("%+v", v.Question)
	}
}

// Another person's task begins in the session between the look at the rights and the read.
func TestReviewATaskBeginsBetweenTheLookAndTheRead(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	mask := f.man.Mask
	var once sync.Once
	f.man.Mask = func() (func(string) string, error) {
		once.Do(func() { // as the daemon does it: the task is on the ledger, then its brief comes
			f.mu.Lock()
			f.had["s1"] = []string{"20261227-one", "20261227-ada"}
			f.mu.Unlock()
			f.at("agent-01:2", "20261227-ada", "s1", "working")
			f.box.say("s1", saysLine("p1", "assistant", "ada's own matter"))
			time.Sleep(300 * time.Millisecond)
		})
		return mask()
	}
	s := streamOf(t, m.h, bobIP, slot2+"/stream", "")
	for _, e := range s.until("that it is private", named("status", `"why":"private"`)) {
		if strings.Contains(e.data, "ada's own matter") {
			t.Errorf("shown to bob: %s", e.data)
		}
	}
}

// One who may only watch takes every place there is on a host.
func TestReviewOneWatcherTakesAHost(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	f.mu.Lock()
	for i := 3; i <= 6; i++ {
		f.rows = append(f.rows, daemon.Row{Agent: fmt.Sprintf("agent-01:%d", i), State: "working", Task: "20261227-one", Session: "s1"})
	}
	f.mu.Unlock()
	for i := 3; i <= 4; i++ {
		s := streamOf(t, m.h, bobIP, fmt.Sprintf("/v1/agents/agent-01%%3A%d/chat/stream", i), "")
		s.until("words", named("message", ""))
	}
	if s := streamOf(t, m.h, bobIP, "/v1/agents/agent-01%3A5/chat/stream", ""); s.code != 429 { // the limit that the repair set
		t.Errorf("a third on the host: %d", s.code)
	}
	if rec := m.do(adaIP, "GET", slot2+"/messages", ""); rec.Code != 200 {
		t.Errorf("an operator reads: %d %s", rec.Code, rec.Body)
	}
}

// The same for one page: with what is read there, the right to see it is asked again.
func TestAPageIsNotSentWhenTheTaskIsAnothersByThen(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	mask := f.man.Mask
	var once sync.Once
	f.man.Mask = func() (func(string) string, error) {
		once.Do(func() {
			f.mu.Lock()
			f.had["s1"] = []string{"20261227-one", "20261227-ada"}
			f.mu.Unlock()
			f.at("agent-01:2", "20261227-ada", "s1", "working")
			f.box.say("s1", saysLine("p1", "assistant", "ada's own matter"))
			time.Sleep(200 * time.Millisecond)
		})
		return mask()
	}
	if rec := m.do(bobIP, "GET", slot2+"/messages", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"why":"private"`) || !strings.Contains(rec.Body.String(), `"messages":[]`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A question that cannot be blanked in full is not shown, and is not said to be answered.
func TestAQuestionWithoutAReader(t *testing.T) {
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	f.ask = &ledger.Question{ID: 41, Task: "20261227-one", Text: "Which one?"}
	s := streamOf(t, m.h, bobIP, slot2+"/stream", "")
	s.until("the question", named("question", "Which one?"))
	f.at("agent-01:2", "20261227-one", "s1", "unreachable")
	s.until("that it is offline", named("status", `"why":"offline"`))
	if v := watchHeadOf(t, m, bobIP, slot2); v.Question != nil {
		t.Errorf("%+v", v.Question)
	}
	f.at("agent-01:2", "20261227-one", "s1", "working")
	for _, e := range s.until("that it is back", named("status", `"status":"working"`)) {
		if e.name == "question" {
			t.Errorf("%+v", e)
		}
	}
}
