package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestTheShortFormOfAnAnswer(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`{"question":"q","choice":"Blue"}`:                 "[{[Blue] }]",
		`{"question":"q","text":"green"}`:                  "[{[] green}]",
		`{"question":"q","answers":[{"choices":["Red"]}]}`: "[{[Red] }]",
		`{"question":"q"}`:                                 "[]",
	} {
		var a fleetapi.ChatAnswer
		if json.Unmarshal([]byte(in), &a); fmt.Sprint(a.Parts()) != want {
			t.Errorf("%s: %v", in, a.Parts())
		}
	}
}

func TestAnswerOfAnAgentChat(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	path := chats + "/" + s.ID + fleetapi.PathChatAnswer
	m.codes(ramIP, map[string]int{"POST " + path: 404})
	for body, code := range map[string]int{`{"question":"q-1","choice":"Blue"}`: 409, `{"question":"q-1"}`: 400, `{"choice":"Blue"}`: 400,
		`{"question":"q-1","text":"` + strings.Repeat("x", fleetapi.ChatAnswerText+1) + `"}`: 400} {
		if r := m.do(adaIP, "POST", path, body); r.Code != code {
			t.Errorf("%.40s: %d %s", body, r.Code, r.Body)
		}
	}
}

// askingHost's turn asks once.
type askingHost struct {
	*sayingHost
	asks chan string
	told chan string
}

func (h askingHost) Session(context.Context, string, string) ([]byte, error) { return nil, nil }
func (h askingHost) Restore(context.Context, string, string, int64, io.Reader) error {
	return nil
}
func (h askingHost) Command(context.Context, string, string, map[string][]byte, []string) (agentchat.Output, error) {
	return agentchat.Output{}, nil
}
func (h askingHost) Answer(_ context.Context, _, _, text string) error { h.told <- text; return nil }
func (h askingHost) Call(ctx context.Context, _ string) (agentchat.Call, error) {
	select {
	case q := <-h.asks:
		return agentchat.Call{ID: "1-1", Name: agentchat.AskTool, Args: []string{q}}, nil
	case <-ctx.Done():
		return agentchat.Call{}, ctx.Err()
	}
}

// A question is asked in all clients, and what one of them answers is told to all.
func TestAQuestionInTwoClients(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	h := askingHost{&sayingHost{more: make(chan struct{}), seen: agentchat.Seen{State: "running"}}, make(chan string, 1), make(chan string, 1)}
	man.Host = func(string) agentchat.Host { return h }
	h.asks <- `{"question":"Which one?","choices":[{"label":"Blue","suggested":true,"why":"it is nearer"},{"label":"Red"}]}`
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"question"}`)
	one := chats + "/" + s.ID
	turn(t, man, s.ID, func(c agentchat.Chat) bool { return c.Turn != nil && c.Turn.Ask != nil })
	if told := <-h.told; !strings.HasPrefix(told, "Asked.") {
		t.Fatal(told)
	}
	a, b := streamOf(t, m.h, adaIP, one+"/stream", ""), streamOf(t, m.h, adaIP, one+"/stream", "")
	h.end(agentchat.Seen{State: "done", Text: "I need to know."})
	turn(t, man, s.ID, func(c agentchat.Chat) bool { return c.Turn == nil })
	h.end(agentchat.Seen{State: "running"})
	for _, x := range []*sse{a, b} {
		x.until("the question", named("question", `"label":"Blue","suggested":true,"why":"it is nearer"`))
		x.until("that it asks", named("status", "asking"))
	}
	var now struct {
		fleetapi.ChatSession
		Question *fleetapi.ChatQuestion `json:"question"`
	}
	json.Unmarshal(m.do(adaIP, "GET", one, "").Body.Bytes(), &now)
	if now.Question == nil || now.State != fleetapi.ChatAsking || !strings.Contains(fmt.Sprint(now.Can), "answer") {
		t.Fatalf("alone: %+v", now)
	}
	if r := m.do(adaIP, "POST", one+"/answer", `{"question":"`+now.Question.ID+`","choice":"Blue"}`); r.Code != 200 {
		t.Fatal(r.Code, r.Body)
	}
	if r := m.do(adaIP, "POST", one+"/answer", `{"question":"`+now.Question.ID+`","choice":"Red"}`); r.Code != 409 || !strings.Contains(r.Body.String(), "Blue") {
		t.Errorf("a second answer: %d %s", r.Code, r.Body)
	}
	for _, x := range []*sse{a, b, streamOf(t, m.h, adaIP, one+"/stream", "")} {
		x.until("the answer", named("message", `"answers":"`+now.Question.ID))
	}
	a.until("that it is over", named("question", `"answered":true`))
	b.until("that it is over", named("question", `"answer":"Blue"`))
	var ms fleetapi.ChatMessages
	json.Unmarshal(m.do(adaIP, "GET", one+"/messages", "").Body.Bytes(), &ms)
	if len(ms.Messages) != 3 || ms.Messages[1].Question == nil || !ms.Messages[1].Question.Answered || ms.Messages[1].Said != "I need to know." || ms.Messages[2].Answers != now.Question.ID {
		t.Errorf("history: %+v", ms.Messages)
	}
}
