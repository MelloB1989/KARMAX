package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// inboxChannel is a chat channel whose messages the test puts in.
type inboxChannel struct{ inbox chan comms.Message }

func (c *inboxChannel) ID() string                                             { return "wa" }
func (c *inboxChannel) Type() string                                           { return "whatsapp" }
func (c *inboxChannel) Start(context.Context) error                            { return nil }
func (c *inboxChannel) Stop() error                                            { return nil }
func (c *inboxChannel) Send(context.Context, string, string) error             { return nil }
func (c *inboxChannel) SendEmbed(context.Context, string, comms.Embed) error   { return nil }
func (c *inboxChannel) SendFile(context.Context, string, string, []byte) error { return nil }
func (c *inboxChannel) IncomingMessages() <-chan comms.Message                 { return c.inbox }

// reviewRevised delivers a message and then its revision through the comms
// manager while the message waits in its lane, and returns the turn's words.
func reviewRevised(t *testing.T, revisions string, kind comms.RevisionKind, text string) string {
	t.Setenv("KARMAX_COMMS_REVISIONS", revisions)
	r := laneAgent(t, "1ns", nil)
	release := r.busyWith()
	b := bus.NewLog(r.st, "", zap.NewNop())
	got := make(chan bus.Event, 4)
	mgr := comms.NewManager(b, r.st, zap.NewNop())
	ch := &inboxChannel{inbox: make(chan comms.Message, 4)}
	mgr.Register(ch, "a")
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go b.Consume(ctx, "review", []bus.EventKind{bus.EventCommsMessage}, func(_ context.Context, e bus.Event) error { got <- e; return nil })
	time.Sleep(200 * time.Millisecond) // the consumer starts at the log's end
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	put := func(m comms.Message) {
		done := make(chan error, 1)
		m.ChannelID, m.ChannelType, m.SenderID, m.Direction, m.Timestamp = operatorChat, "whatsapp", "p-op", comms.Inbound, time.Now()
		m.Audience = comms.AudienceDM
		m.Done = func(err error) { done <- err }
		ch.inbox <- m
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		select { // as the router does, when it was published
		case e := <-got:
			t.Logf("published %s %v of=%v kind=%v mid=%v", e.ID, e.Payload["content"], e.Payload["revision_of"], e.Payload["revision"], e.Payload["message_id"])
			r.send(e)
		case <-time.After(time.Second):
			t.Logf("not published: %s", m.ID)
		}
	}
	put(comms.Message{ID: "m-one", Content: "pay the BLUE bill"})
	r.waitScreened(1)
	put(comms.Message{ID: "m-two", Content: text, Revision: comms.Revision{Kind: kind, Of: "m-one"}})
	if row, ok, err := r.st.ChannelMessageByID(operatorChat, []string{"wa/m-one"}); err != nil || !ok {
		t.Fatal(ok, err)
	} else {
		t.Logf("stored now: %q", row.Content)
	}
	release()
	r.waitIdle()
	h, err := r.st.LoadChatHistory("a", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range h {
		if m.Role == "user" && strings.Contains(m.Content, "bill") {
			t.Logf("kept in the chat history after the revision: %q", m.Content)
		}
	}
	return strings.Join(r.session.turns()[1:], "\n")
}

func TestReviewSwitchesAnEditReachesItsWaitingLane(t *testing.T) {
	for _, on := range []string{"1"} /* off, the adapters drop an edit themselves */ {
		t.Run("revisions="+on, func(t *testing.T) {
			if turn := reviewRevised(t, on, comms.RevisionEdited, "pay the RED bill"); !strings.Contains(turn, "RED") {
				t.Fatalf("the agent never heard of the edit:\n%s", turn)
			}
		})
	}
}

func TestReviewSwitchesADeletionReachesItsWaitingLane(t *testing.T) {
	if turn := reviewRevised(t, "1", comms.RevisionDeleted, ""); strings.Contains(turn, "BLUE") {
		t.Fatalf("the agent was asked to act on a deleted message:\n%s", turn)
	}
}
