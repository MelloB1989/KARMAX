package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const (
	callBegins = `{"type":"assistant","uuid":"a1","timestamp":"2026-01-02T03:04:05Z","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"make test"}}]}}` + "\n"
	callEnds   = `{"type":"user","uuid":"r1","timestamp":"2026-01-02T03:04:08Z","message":{"content":[{"type":"tool_result","is_error":true,"tool_use_id":"toolu_1","content":"it broke"}]}}` + "\n"
)

func TestCallsOfASession(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	call := queueChat + fleetapi.PathChatTools + "/toolu_1"
	if r := c.do(writerIP(1), "GET", call, ""); r.Code != 404 {
		t.Errorf("none yet: %d", r.Code)
	}
	c.f.write("claude-mate", callBegins)
	page := c.read(writerIP(1))
	if len(page.Messages) != 1 || page.Messages[0].Call == nil || page.Messages[0].Call.State != fleetapi.CallStarted || page.Messages[0].Call.Title != "make test" {
		t.Fatalf("begun: %+v", page.Messages)
	}
	c.f.write("claude-mate", callEnds)
	var next, all fleetapi.ChatMessages
	json.Unmarshal(c.do(writerIP(1), "GET", queueChat+"/messages?after="+page.Cursor, "").Body.Bytes(), &next)
	if len(next.Messages) != 0 || len(next.Ended) != 1 || next.Ended[0].State != fleetapi.CallFailed || next.Ended[0].MS != 3000 || next.Ended[0].Title != "make test" {
		t.Errorf("ended after its page: %+v", next)
	}
	for _, q := range []string{"", "?last=5"} {
		all = fleetapi.ChatMessages{}
		json.Unmarshal(c.do(writerIP(1), "GET", queueChat+"/messages"+q, "").Body.Bytes(), &all)
		if len(all.Messages) != 1 || all.Messages[0].Call.State != fleetapi.CallFailed || len(all.Ended) != 0 {
			t.Errorf("read %q: %+v", q, all)
		}
	}
	var whole fleetapi.ToolCallWhole
	r := c.do(writerIP(1), "GET", call, "")
	if json.Unmarshal(r.Body.Bytes(), &whole); r.Code != 200 || !strings.Contains(whole.Input, "make test") || whole.Output != "it broke" || whole.State != fleetapi.CallFailed {
		t.Errorf("whole: %d %s", r.Code, r.Body)
	}
	if r := c.do(outIP, "GET", call, ""); r.Code != 403 && r.Code != 404 {
		t.Errorf("a stranger: %d %s", r.Code, r.Body)
	}
}

func TestAToolsTextHasNoSecret(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.f.write("claude-mate", strings.Replace(callBegins, "make test", "API_TOKEN=abcdefgh12345678 make test", 1))
	ms := c.read(writerIP(1)).Messages
	if len(ms) != 1 || strings.Contains(ms[0].Text+ms[0].Call.Title, "abcdefgh12345678") || !strings.Contains(ms[0].Text, "make test") {
		t.Errorf("read %+v", ms)
	}
	if b := c.do(writerIP(1), "GET", queueChat+"/messages?last=5", "").Body.String(); strings.Contains(b, "abcdefgh12345678") {
		t.Errorf("a page has it: %s", b)
	}
}
