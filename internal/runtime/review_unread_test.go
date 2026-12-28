package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/store"
)

// A request the daemon died during goes on as a task. When what it had sent
// cannot be read, the task must be told so, as one handed over by a turn is
// (agent.handOff), or it sends the invoice again.
func TestReviewATaskIsToldThatTheSendsCouldNotBeRead(t *testing.T) {
	db, path := beforeCrash(t)
	req := agent.NewRequest("ask-crash-unread", agent.RequestAsk)
	req.Text, req.Asked, req.AgentID = "Forward the invoice, then the summary.", "forward both", "nexus"
	if _, err := db.StartAgentTurn(store.AgentTurn{ID: "turn-" + req.ID, AgentID: "nexus", EventID: req.ID,
		EventKind: req.Kind, EventJSON: req.JSON(), Attempt: 1, StartedAt: req.Started}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveChannelMessage(store.StoredChannelMessage{ID: "o1", ChannelID: "a-client", ChannelType: "whatsapp",
		Direction: "outbound", Content: "here is the invoice"}); err != nil {
		t.Fatal(err)
	}
	// A row no reader can take: the list of what was sent fails.
	if _, err := db.DB().Exec(`INSERT INTO channel_messages (id, channel_id, channel_type, direction, content, reply_to_id, created_at)
VALUES ('spoilt', 'another-chat', 'whatsapp', 'outbound', 'x', NULL, datetime('now', '+1 hour'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ListOutboundSince(req.Started, 20); err == nil {
		t.Fatal("the record can be read, so this shows nothing")
	}
	db.Close()
	f := restart(t, path)
	task, found, err := f.db.GetTaskForRequest(req.ID)
	if err != nil || !found {
		t.Fatalf("no task: %v", err)
	}
	if told := fmt.Sprintf("%+v", task); !strings.Contains(told, "could not be read") && !strings.Contains(told, "here is the invoice") {
		t.Errorf("the task is told of no send, nor that nobody could tell: %+v", task)
	}
}
