package opsask_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// One ask goes to fake WhatsApp and fake Google Chat through the real comms
// manager. The operator answers on WhatsApp; Google Chat gets the follow-up in
// the ask's thread, and a later answer there is told it was already decided.
func TestOneAskOnEveryChannelFirstAnswerWins(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	b := bus.NewLog(s, store.DefaultWorkspace, zap.NewNop())
	mgr := comms.NewManager(b, s, zap.NewNop())

	wa := commstest.New("whatsapp", "whatsapp")
	gchat := commstest.NewThreaded("gchat", "webhook:googlechat")
	for _, ch := range []comms.Channel{wa, gchat} {
		if err := mgr.Register(ch, "agent-main"); err != nil {
			t.Fatal(err)
		}
	}
	events := make(chan bus.Event, 8)
	busCtx, stopBus := context.WithCancel(context.Background())
	defer stopBus()
	b.Consume(busCtx, "test", []bus.EventKind{comms.EventCommsMessage}, func(_ context.Context, e bus.Event) error {
		events <- e
		return nil
	})

	svc := opsask.New(s, mgr, opsask.Config{Targets: []opsask.Target{
		{Channel: "whatsapp", From: []string{"15550100001"}},
		{Channel: "gchat", From: []string{"spaces/AAAA"}},
	}}, zap.NewNop())
	defer svc.Close()
	mgr.SetInterceptor(svc.HandleInbound)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}

	ask, err := svc.Create(ctx, opsask.Ask{Kind: opsask.KindMerge, Title: "Merge fleet/agent-01/opsask", From: "agent-01"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(wa.Sent()); n != 1 || !strings.Contains(wa.Sent()[0].Content, ask.Code) {
		t.Fatalf("whatsapp sent %+v, want the ask", wa.Sent())
	}
	gsent := gchat.Sent()
	if len(gsent) != 1 || !strings.Contains(gsent[0].Content, ask.Code) || gsent[0].Thread == "" {
		t.Fatalf("gchat sent %+v, want the ask in a thread of its own", gsent)
	}
	thread := gsent[0].Thread

	wa.Deliver(comms.Message{ID: "wa-1", ChannelID: "15550100001@s.whatsapp.net", SenderID: "15550100001@s.whatsapp.net",
		SenderName: "Operator", Direction: comms.Inbound, Content: "approve " + strings.ToLower(ask.Code),
		Timestamp: time.Now(), Metadata: map[string]any{"is_group": false, "sender_is_operator": true}})

	decided, err := svc.Wait(ctx, ask.ID, 5*time.Second)
	if err != nil || decided.State != opsask.StateDecided || decided.Decision != "approve" || decided.DecidedVia != "whatsapp" || decided.DecidedBy != "Operator" {
		t.Fatalf("after the WhatsApp answer: %+v, %v", decided, err)
	}
	gsent = waitFor(t, gchat, 2)
	if gsent[1].Thread != thread || gsent[1].Content != ask.Code+" approved by Operator via whatsapp: Merge fleet/agent-01/opsask" {
		t.Errorf("gchat follow-up = %+v", gsent[1])
	}

	// A second answer, by code and then in the thread, is rejected and changes nothing.
	gchat.Deliver(comms.Message{ID: "gc-1", ChannelID: "spaces/AAAA", SenderID: "users/1", SenderName: "Operator",
		Direction: comms.Inbound, Content: "deny " + ask.Code + " changed my mind", Timestamp: time.Now()})
	gchat.Deliver(comms.Message{ID: "gc-2", ChannelID: "spaces/AAAA", SenderID: "users/1", SenderName: "Operator",
		Direction: comms.Inbound, Content: "no", ReplyToID: thread, Timestamp: time.Now()})
	gsent = waitFor(t, gchat, 4)
	for _, m := range gsent[2:] {
		if !strings.HasPrefix(m.Content, "Already decided — "+ask.Code+" approved") {
			t.Errorf("second answer got %+v, want already decided", m)
		}
	}
	if gsent[3].Thread != thread {
		t.Errorf("an answer in the ask's thread was answered in %q, want %q", gsent[3].Thread, thread)
	}
	if got, _ := svc.Get(ask.ID); got.Decision != "approve" || got.DecidedVia != "whatsapp" {
		t.Errorf("ask changed after the second answer: %+v", got)
	}
	if n := len(wa.Sent()); n != 2 {
		t.Errorf("whatsapp sent %d, want the ask and the one follow-up", n)
	}

	// Answers are consumed: no agent turn sees them. Ordinary chat still flows.
	gchat.Deliver(comms.Message{ID: "gc-3", ChannelID: "spaces/AAAA", SenderID: "users/1", Direction: comms.Inbound,
		Content: "what's on my calendar", Timestamp: time.Now()})
	select {
	case ev := <-events:
		if ev.Payload["content"] != "what's on my calendar" {
			t.Errorf("an answer reached the bus: %+v", ev.Payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ordinary chat did not reach the bus")
	}
}

func waitFor(t *testing.T, ch *commstest.Threaded, n int) []commstest.Sent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s := ch.Sent(); len(s) >= n {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s sent %+v, want %d messages", ch.ID(), ch.Sent(), n)
	return nil
}
