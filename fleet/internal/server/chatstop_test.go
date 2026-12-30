package server

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Stop is a desk's: a working session is told, writes so in its transcript, and is idle.
func (d *queueDesk) Stop(_ context.Context, name string, may func() (func(), error)) (bool, error) {
	d.chatFake.mu.Lock()
	i := slices.IndexFunc(d.sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
	s := d.sessions[i]
	d.chatFake.mu.Unlock()
	if s.Status != fleetapi.StatusWorking {
		return false, nil
	}
	if _, err := may(); err != nil {
		return false, err
	}
	d.write(s.Claude, `{"type":"user","uuid":"stop1","timestamp":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`+"\n")
	d.set(name, func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusIdle })
	return true, nil
}

func TestStopOfASession(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	stop := queueChat + fleetapi.PathChatStop
	if r := c.do(writerIP(1), "POST", stop, ""); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"ok":true,"stopped":false}` {
		t.Errorf("an idle one: %d %s", r.Code, r.Body)
	}
	c.f.write("claude-mate", `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"text","text":"The first half"}]}}`+"\n")
	c.f.set("chat-mate", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusWorking })
	if r := c.do(outIP, "POST", stop, ""); r.Code != 403 && r.Code != 404 {
		t.Errorf("a stranger: %d %s", r.Code, r.Body)
	}
	if b := c.do(writerIP(1), "GET", queueChat, "").Body.String(); !strings.Contains(b, `"stop"`) {
		t.Errorf("a client is not told that it can: %s", b)
	}
	if r := c.do(writerIP(2), "POST", stop, "{}"); r.Code != 200 || strings.TrimSpace(r.Body.String()) != `{"ok":true,"stopped":true}` {
		t.Errorf("a working one: %d %s", r.Code, r.Body)
	}
	for range 2 { // after a restart of fleetd too
		ms := c.read(writerIP(1)).Messages
		if len(ms) != 2 || ms[0].Text != "The first half" || ms[1].Role != fleetapi.TurnAssistant || ms[1].Text != fleetapi.ChatStoppedText ||
			ms[1].Stopped == nil || ms[1].Stopped.By.Name != "Writer 2" {
			b, _ := json.Marshal(ms)
			t.Errorf("read %s", b)
		}
		c.stop()
		c.start()
	}
	if b := c.do(writerIP(1), "GET", queueChat, "").Body.String(); strings.Contains(b, `"stop"`) {
		t.Errorf("an idle one can be stopped: %s", b)
	}
	// One that a person stopped at its terminal says nothing, as before.
	c.f.write("claude-mate", `{"type":"user","uuid":"stop2","timestamp":"2026-01-02T03:04:05Z","message":{"content":"[Request interrupted by user]"}}`+"\n")
	if ms := c.read(writerIP(1)).Messages; len(ms) != 2 {
		t.Errorf("a stop at the terminal is a message: %+v", ms)
	}
}

func TestWhoMayStopAnAgentChat(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"one"}`)
	stop := chats + "/" + s.ID + fleetapi.PathChatStop
	m.codes(ramIP, map[string]int{"POST " + stop: 404})
	if b := strings.TrimSpace(m.do(adaIP, "POST", stop, "").Body.String()); b != `{"ok":true,"stopped":false}` {
		t.Errorf("nothing is written yet: %s", b)
	}
	if st, _, _ := man.Status(s.ID); st != fleetapi.ChatQueued {
		t.Errorf("what waits is %s, not queued any more", st)
	}
}
