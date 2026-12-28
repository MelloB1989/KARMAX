package runtime

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func turnFor(t *testing.T, chatID string, startedAt time.Time) store.AgentTurn {
	t.Helper()
	evt := bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{
		"channel_id": chatID, "text": "set up the daily reminder",
	})
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}
	return store.AgentTurn{
		AgentID: "nexus", EventID: evt.ID, EventKind: string(bus.EventCommsMessage),
		EventJSON: string(raw), StartedAt: startedAt,
	}
}

// saidAt records a message sent to a chat at a time. The store stamps a message
// with the moment it is saved, to the second, whatever time it is given.
func saidAt(t *testing.T, db *store.Store, id, chat, text string, at time.Time) {
	t.Helper()
	if err := db.SaveChannelMessage(store.StoredChannelMessage{
		ID: id, ChannelID: chat, ChannelType: "whatsapp", Direction: string(comms.Outbound), Content: text,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().Exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`,
		at.UTC().Format("2006-01-02 15:04:05"), id); err != nil {
		t.Fatal(err)
	}
}

func runtimeWithStore(t *testing.T) *KarmaxRuntime {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &KarmaxRuntime{store: db, log: zap.NewNop()}
}

// The replay that put four near-identical messages in one chat: the turn had
// already replied before the daemon died.
func TestATurnThatAlreadyRepliedIsNotResumed(t *testing.T) {
	rt := runtimeWithStore(t)
	started := time.Now().Add(-2 * time.Minute)
	turn := turnFor(t, "919999999999@s.whatsapp.net", started)

	saidAt(t, rt.store, "m1", "919999999999@s.whatsapp.net", "on it — setting that up now", started.Add(20*time.Second))
	if !rt.turnAlreadySpoke(turn) {
		t.Error("a turn that replied before the crash must not be replayed")
	}
}

// The chat's history breaks off at an older row: the answer that was read before
// it still counts.
func TestAnAnswerCountsInAHistoryThatBreaksOff(t *testing.T) {
	rt := runtimeWithStore(t)
	chat, started := "919999999999@s.whatsapp.net", time.Now().Add(-2*time.Minute)
	turn := turnFor(t, chat, started)
	if _, err := rt.store.DB().Exec(`INSERT INTO channel_messages (id, channel_id, channel_type, direction, content, reply_to_id, created_at)
VALUES ('spoilt', ?, 'whatsapp', 'inbound', 'x', NULL, datetime('now', '-1 hour'))`, chat); err != nil {
		t.Fatal(err)
	}
	if rt.turnAlreadySpoke(turn) {
		t.Error("nothing shows that it spoke, and it would never be answered")
	}
	saidAt(t, rt.store, "m1", chat, "done, it is set", started.Add(20*time.Second))
	if !rt.turnAlreadySpoke(turn) {
		t.Error("its answer was read before the history broke off, and it would be answered twice")
	}
}

// A turn interrupted before it said anything is exactly what resuming is for.
func TestASilentTurnIsStillResumed(t *testing.T) {
	rt := runtimeWithStore(t)
	turn := turnFor(t, "919999999999@s.whatsapp.net", time.Now().Add(-2*time.Minute))
	if rt.turnAlreadySpoke(turn) {
		t.Error("a turn that never replied must still be resumed — that is the whole point")
	}
}

// An earlier conversation in the same chat is not this turn's work.
func TestAnOlderMessageInTheSameChatDoesNotCount(t *testing.T) {
	rt := runtimeWithStore(t)
	started := time.Now()
	turn := turnFor(t, "919999999999@s.whatsapp.net", started)

	saidAt(t, rt.store, "old", "919999999999@s.whatsapp.net", "this morning's reply", started.Add(-3*time.Hour))
	if rt.turnAlreadySpoke(turn) {
		t.Error("a message sent before this turn began is not evidence this turn spoke")
	}
}

// Inbound messages are not KARMAX speaking.
func TestAnIncomingMessageIsNotEvidenceOfSpeaking(t *testing.T) {
	rt := runtimeWithStore(t)
	started := time.Now().Add(-time.Minute)
	turn := turnFor(t, "919999999999@s.whatsapp.net", started)

	if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{
		ID: "in", ChannelID: "919999999999@s.whatsapp.net", ChannelType: "whatsapp",
		Direction: string(comms.Inbound), Content: "are you there?",
		CreatedAt: started.Add(10 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if rt.turnAlreadySpoke(turn) {
		t.Error("an inbound message must not be read as KARMAX having replied")
	}
}

// Timers and scheduled jobs have no chat, and nobody has heard them: they must
// stay resumable.
func TestNonChatTurnsStayResumable(t *testing.T) {
	rt := runtimeWithStore(t)
	turn := turnFor(t, "919999999999@s.whatsapp.net", time.Now())
	turn.EventKind = string(bus.EventScheduledJob)
	if rt.turnAlreadySpoke(turn) {
		t.Error("a scheduled job must remain resumable")
	}
}

// The slow-turn "on it" goes out six seconds into every long turn. It is not
// an answer: a turn that had only acknowledged when the daemon died is
// resumed, not left unanswered for good.
func TestATurnThatOnlyAcknowledgedIsStillResumed(t *testing.T) {
	rt := runtimeWithStore(t)
	turn := turnFor(t, "919999999999@s.whatsapp.net", time.Now().Add(-2*time.Minute))
	if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{
		ID: "ack", ChannelID: "919999999999@s.whatsapp.net", ChannelType: "whatsapp",
		SenderID: comms.ProducerStatus, Direction: string(comms.Outbound), Content: "👀 on it…",
	}); err != nil {
		t.Fatal(err)
	}
	if rt.turnAlreadySpoke(turn) {
		t.Error("an acknowledgement was taken for the answer, and the request was dropped")
	}
}
