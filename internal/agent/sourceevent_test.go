package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources"
	sourcegh "github.com/MelloB1989/karmax/internal/sources/github"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func calendarEvent() bus.Event {
	return sources.Event{
		Source: "gcal", Account: "rowan@example.test", Type: "event.starting", Key: "ev-9",
		Title: "Design review with Contoso in 15 minutes", Summary: "Agenda: pricing page. Mateo is joining.",
		At: time.Now(), Urgent: true,
		Data: map[string]any{"calendar": "Work", "attendees": []any{"mateo@example.test"}},
	}.BusEvent("nexus")
}

// An event from an account is rendered as what happened and on which account,
// and says it is urgent when the source said so.
func TestASourceEventIsRenderedWithItsAccount(t *testing.T) {
	p := buildPromptFromEvent(calendarEvent(), nil)
	for _, want := range []string{"gcal", "rowan@example.test", "event.starting",
		"Design review with Contoso", "Mateo is joining", "calendar: Work", "URGENT"} {
		if !strings.Contains(p, want) {
			t.Errorf("the turn omits %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "```json") || strings.Contains(p, "raw system state") {
		t.Errorf("a source event was rendered as raw machine state:\n%s", p)
	}
}

// What the GitHub source actually publishes reaches the turn as a GitHub event
// on that login — it used to arrive as raw JSON under "probably nothing to do".
func TestARealGitHubEventIsRenderedForTheAccount(t *testing.T) {
	var n sourcegh.Notification
	n.ID, n.Unread, n.Reason, n.UpdatedAt = "77", true, "review_requested", time.Now().Add(-5*time.Minute)
	n.Subject.Title, n.Subject.Type = "Fix the login redirect", "PullRequest"
	n.Subject.URL = "https://api.example.test/repos/contoso/app/pulls/12"
	n.Repository.FullName = "contoso/app"
	n.Repository.Owner.Login = "contoso"
	evt := sourcegh.Event("octo-work", n, sourcegh.Detail{Author: "dana", State: "open", Number: 12}).BusEvent("nexus")

	p := buildPromptFromEvent(evt, nil)
	for _, want := range []string{"**github**, account **octo-work**", "Fix the login redirect", "contoso/app",
		"URGENT", "goes through THAT account"} {
		if !strings.Contains(p, want) {
			t.Errorf("the turn omits %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "```json") || strings.Contains(p, "raw system state") {
		t.Errorf("a GitHub event was rendered as raw machine state:\n%s", p)
	}
}

// Backlog is told as what it is: from before KARMAX was watching, to be checked
// before anything is done about it.
func TestABacklogItemIsRenderedAsContext(t *testing.T) {
	evt := sources.Event{Source: "github", Account: "octo-work", Title: "Old mention", Urgent: true,
		Backlog: true, At: time.Now().Add(-10 * time.Hour)}.BusEvent("nexus")
	p := buildPromptFromEvent(evt, nil)
	if !strings.Contains(p, "before KARMAX was watching") {
		t.Errorf("a backlog item was not marked as such:\n%s", p)
	}
	if strings.Contains(p, "URGENT —") {
		t.Errorf("a backlog item was presented as urgent news:\n%s", p)
	}
}

// A message from a conversation a memory loop already reads is acted on, not
// filed again: the loop files what is durable in it, and a second copy from
// the turn would be a duplicate fact.
func TestAMemorySyncedEventIsNotFiledAgain(t *testing.T) {
	e := sources.Event{Source: "gchat", Account: "rowan@example.test", Type: "dm",
		Title: "Chat DM from Mateo: can you send the deck?", At: time.Now()}
	plain := buildPromptFromEvent(e.BusEvent("nexus"), nil)
	if !strings.Contains(plain, "File what is durable") {
		t.Fatalf("an ordinary event lost its filing instruction:\n%s", plain)
	}

	e.MemorySynced = true
	p := buildPromptFromEvent(e.BusEvent("nexus"), nil)
	if strings.Contains(p, "File what is durable") {
		t.Errorf("a memory-synced event was told to file what it says:\n%s", p)
	}
	if !strings.Contains(p, "Do not file what this message says") {
		t.Errorf("the turn was not told the conversation is already read into memory:\n%s", p)
	}
	if !strings.Contains(p, "Decide what it needs and do it") {
		t.Errorf("a memory-synced event is still to be acted on:\n%s", p)
	}
}

// An LLM memory retrieval on every account event would spend a model turn per
// notification; the event's subject is searched directly instead.
func TestASourceEventDoesNotSpendAModelOnRetrieval(t *testing.T) {
	evt := calendarEvent()
	if shouldRetrieveMemory(evt, buildPromptFromEvent(evt, nil)) {
		t.Error("a source event triggered the LLM memory retrieval")
	}
}

// The act-evidence guard tells the model "the operator gave you an
// instruction and you did nothing". An account's event carries no instruction,
// and deciding it needs nothing is a correct outcome, not a stall.
func TestAnEventWithNoInstructionIsNotNudgedToAct(t *testing.T) {
	if demandsAction(calendarEvent()) {
		t.Error("an account event was treated as an instruction")
	}
	plain := bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"route": "/fleet", "body": "{}"})
	if demandsAction(plain) {
		t.Error("a raw webhook was treated as an instruction")
	}
	if !demandsAction(bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"content": "book the flight"})) {
		t.Error("an operator message must still be held to acting")
	}
}

// What memory already holds about the event's subject comes with the event,
// found by a direct search rather than a model.
func TestRelatedMemoryComesWithAnEvent(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem := memory.NewManager("nexus", "nexus", filepath.Join(dir, "mem"), db, zap.NewNop())
	if err := mem.Write(memory.MemoryEntry{Content: "The Work calendar is shared with the Contoso team.", Category: "context"}); err != nil {
		t.Fatal(err)
	}
	a := &Agent{memory: mem, log: zap.NewNop()}

	got := a.buildRelatedMemoryContext(context.Background(), calendarEvent())
	if !strings.Contains(got, "shared with the Contoso team") {
		t.Errorf("related memory missing:\n%s", got)
	}
	if a.buildRelatedMemoryContext(context.Background(), bus.NewEvent(bus.EventScheduledJob, "nexus", nil)) != "" {
		t.Error("an event with no subject searched memory")
	}
}

// A webhook's request headers can carry a caller's credentials and say nothing
// about what happened; they do not belong in a model's context.
func TestAWebhookTurnDoesNotCarryRequestHeaders(t *testing.T) {
	evt := bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{
		"route": "/trigger", "method": "POST", "body": `{"deploy":"finished"}`,
		"headers": map[string]any{"Authorization": "Bearer not-a-real-token"},
	})
	p := buildPromptFromEvent(evt, nil)
	if strings.Contains(p, "not-a-real-token") || strings.Contains(p, "Authorization") {
		t.Errorf("request headers reached the turn:\n%s", p)
	}
	if !strings.Contains(p, "deploy") {
		t.Errorf("the body was lost:\n%s", p)
	}
}

// A message carries its related memory too, found by searching for what it
// says; a bare acknowledgement searches for nothing.
func TestRelatedMemoryComesWithAMessage(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mem := memory.NewManager("nexus", "nexus", filepath.Join(dir, "mem"), db, zap.NewNop())
	if err := mem.Write(memory.MemoryEntry{Content: "The Contoso pilot starts on Monday with Mateo.", Category: "project"}); err != nil {
		t.Fatal(err)
	}
	a := &Agent{memory: mem, log: zap.NewNop()}

	msg := bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"content": "Contoso pilot", "channel_id": "x"})
	if got := a.buildRelatedMemoryContext(context.Background(), msg); !strings.Contains(got, "starts on Monday") {
		t.Errorf("related memory missing for a message:\n%s", got)
	}
	// A turn asked for through Chat is about something too: 126 of 126 such
	// turns once ran with no memory at all.
	chat := bus.Event{Kind: chatTurn, AgentID: "nexus", Payload: map[string]any{"content": "Contoso pilot"}}
	if got := a.buildRelatedMemoryContext(context.Background(), chat); !strings.Contains(got, "starts on Monday") {
		t.Errorf("related memory missing for a chat turn:\n%s", got)
	}
	asks := bus.Event{Kind: chatTurn, AgentID: "nexus", Payload: map[string]any{"content": "why did we decide on the Contoso pilot"}}
	if !shouldRetrieveMemory(asks, "") {
		t.Error("a chat turn that asks about a decision should reach the retrieval model")
	}
	ack := bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{"content": "ok thanks", "channel_id": "x"})
	if got := a.buildRelatedMemoryContext(context.Background(), ack); got != "" {
		t.Errorf("an acknowledgement searched memory:\n%s", got)
	}
}

// The recent-memory block is what was filed last, not what this is about, and
// must say so: read as context for the task, it misleads.
func TestRecentMemoryIsLabelledForWhatItIs(t *testing.T) {
	p := buildPromptFromEvent(bus.NewEvent(bus.EventScheduledJob, "nexus", map[string]any{"prompt": "check in"}),
		[]memory.MemoryEntry{{Role: "system", Content: "something filed earlier", CreatedAt: time.Now()}})
	if !strings.Contains(p, "not necessarily") {
		t.Errorf("the recent-memory block is not labelled:\n%s", p)
	}
}
