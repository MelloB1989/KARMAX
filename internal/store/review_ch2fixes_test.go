package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A compaction writes what it summed up as a system message with no turn: a
// deleted message's words in that summary are never looked for, and the
// model reads the summary on every turn after.
func TestReviewCh2FixesACompactionsSummaryKeepsADeletedMessage(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1") // no deletion is taken, and nothing linked, without
	s := reviewStore(t)
	const id, said = "comms:wa:m41", "my door code is 4471B"
	event, _ := json.Marshal(map[string]string{"channel_id": "C1", "content": said})
	fillTable(t, s, "event_log", "x", map[string]string{"event_id": id, "payload": string(event)})
	if err := s.AppendChatMessage(StoredChatMessage{ID: "u1", AgentID: "a", Role: "user", Content: "Dana: " + said, TurnID: id}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceChatHistory("a", []StoredChatMessage{
		{ID: "s1", AgentID: "a", Role: "system", Content: "## Previous Conversation Summary\n\nDana gave her door code, 4471B."},
		{ID: "u2", AgentID: "a", Role: "user", Content: "Dana: " + said},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{id}, Words: []string{said}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.DB().Query(`SELECT role, content FROM chat_history WHERE agent_id = 'a'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var role, content string
		if err := rows.Scan(&role, &content); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(content, "4471B") {
			t.Errorf("after the deletion the %s message the model reads still holds %q", role, content)
		}
	}
}

// One turn read Dana's message and the operator's together. Dana deletes
// hers: the operator's own words, where they are the same, go with it.
func TestReviewCh2FixesADeletionTakesTheOperatorsSameWordsInItsTurn(t *testing.T) {
	s := reviewStore(t)
	const id, said = "comms:wa:m42", "call me at 5"
	event, _ := json.Marshal(map[string]string{"channel_id": "C1", "content": said})
	fillTable(t, s, "lane_events", "x", map[string]string{"event_id": id, "batch_id": "batch-7", "event_json": string(event)})
	const operator = "ok, call me at 5 too, and book the room"
	if err := s.AppendChatMessage(StoredChatMessage{ID: "u1", AgentID: "a", Role: "user", TurnID: "batch-7",
		Content: "Dana: " + said + "\nOperator: " + operator}); err != nil {
		t.Fatal(err)
	}
	if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{id}, Words: []string{said}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got := reviewText(t, s, `SELECT content FROM chat_history WHERE id = 'u1'`)
	if strings.Contains(got, "Dana: call me at 5") {
		t.Fatalf("Dana's words stayed: %q", got)
	}
	if !strings.Contains(got, operator) {
		t.Errorf("the operator's own words were changed by Dana's deletion: %q", got)
	}
}
