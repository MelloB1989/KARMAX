package server

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The words of an answer are for those who may read the session, and only as
// long as they may: not in the stream of one whose right went, nor in what one
// who may answer and not read is told, nor in a notification.
func TestReviewTheWordsOfAnAnswerStayWithTheReaders(t *testing.T) {
	const words = "the payroll goes to Vienna"
	const groups = "groups:\n  writers:\n    logins: [mate@example.com, w1@example.com]\n    allow: [{api: desk.view, sessions: [\"*\"]}, {api: desk.send, sessions: [\"*\"]}, {api: desk.answer, sessions: [\"*\"]}]\n" +
		"  blind:\n    logins: [w3@example.com]\n    allow: [{api: desk.answer, sessions: [\"*\"]}]\n"
	const reader = "  readers:\n    logins: [w2@example.com]\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n"
	for name, reads := range map[string]bool{"still reads": true, "reads no more": false} {
		t.Run(name, func(t *testing.T) {
			c := newQueueRig(t)
			c.yaml(groups + reader + queueProfiles)
			c.f.write("claude-mate", `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{}}]}}`+"\n")
			c.f.questions = map[string]*fleetapi.ChatQuestion{}
			c.f.asks("claude-mate", &fleetapi.ChatQuestion{ID: "t1", Questions: []fleetapi.ChatQuestionPart{{Text: "Which?", Options: []fleetapi.ChatOption{{Label: "A"}}}}})
			c.f.set("chat-mate", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusWaiting })
			w, stop := c.stream(writerIP(2))
			defer stop()
			c.until("the question is told", func() bool { return strings.Contains(w.text(), `"text":"Which?"`) })
			if !reads {
				c.yaml(groups + queueProfiles)
			}
			answer := `{"question":"t1","answers":[{"text":"` + words + `"}]}`
			if r := c.do(writerIP(1), "POST", queueChat+"/answer", answer); r.Code != 200 {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
			if reads {
				c.until("the reader hears it", func() bool { return strings.Contains(w.text(), words) })
			} else if time.Sleep(3 * time.Second); strings.Contains(w.text(), words) {
				t.Errorf("one who may not read hears it: %s", w.text())
			}
			for _, ip := range []string{writerIP(1), writerIP(3)} {
				if r := c.do(ip, "POST", queueChat+"/answer", strings.Replace(answer, words, "other", 1)); r.Code == 200 || strings.Contains(r.Body.String(), words) || ip == writerIP(3) && strings.Contains(r.Body.String(), "Writer 1") {
					t.Errorf("%s, too late: %d %s", ip, r.Code, r.Body)
				} else {
					t.Logf("%s, too late: %d %s", ip, r.Code, r.Body)
				}
			}
			if r := c.do(writerIP(3), "GET", queueChat+"/stream", ""); r.Code == 200 {
				t.Errorf("one who may only answer reads the stream: %s", r.Body)
			}
		})
	}
}
