package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"github.com/MelloB1989/karmax/internal/workroute"
	"go.uber.org/zap"
)

func logChat(t *testing.T, st *store.Store, id, text string, at time.Time) {
	t.Helper()
	e := bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, "agent", map[string]any{
		"provider": "gchat", "channel": "spaces/x", "content": text, "message_id": id, "sender_verified": true,
	}), bus.Conversation{Channel: "gchat", ID: "spaces/x", Person: "Asha"})
	if _, err := st.AppendLogEvent(store.LogEvent{ID: id, Workspace: store.DefaultWorkspace, Kind: string(e.Kind),
		AgentID: e.AgentID, Payload: e.Payload, Meta: e.Meta, CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
}

// gitLoom is a fake one, configured as the daemon's.
func gitLoom(t *testing.T) *worktest.StateServer {
	srv := worktest.NewStateServer(t, time.Now)
	t.Setenv("GITLOOM_API_KEY", worktest.StateKey)
	t.Setenv("GITLOOM_BASE_URL", srv.URL)
	t.Setenv("GITLOOM_NAMESPACE", strings.TrimSuffix(worktest.StateNamespace, "-state"))
	return srv
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal(what)
}

func workRuntime(t *testing.T) *KarmaxRuntime {
	t.Helper()
	t.Setenv("GITLOOM_API_KEY", "") // set by gitLoom, after this
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir = t.TempDir() // the install's id is made there
	return &KarmaxRuntime{store: worktest.Store(t, ":memory:"), cfg: cfg, log: zap.NewNop()}
}

func itemsOf(t *testing.T, st *store.Store) []work.Item {
	t.Helper()
	items, err := work.New(st, work.Options{Mode: work.Shadow}).List(context.Background(), work.Query{})
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func TestWithoutTheSwitchNothingIsBuilt(t *testing.T) {
	t.Setenv("KARMAX_WORK", "")
	os.Unsetenv("KARMAX_WORK")
	rt := workRuntime(t)
	srv := gitLoom(t)
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	time.Sleep(100 * time.Millisecond)
	if _, found, _ := rt.store.KVGet(workGroup, workPlace); found || len(itemsOf(t, rt.store)) != 0 || srv.Puts() != 0 {
		t.Error("something ran")
	}
}

func TestShadowPlacesWhatComesAfterItStarts(t *testing.T) {
	t.Setenv("KARMAX_WORK", "shadow")
	rt := workRuntime(t)
	logChat(t, rt.store, "before", "an old matter", time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	eventually(t, "no place in the log", func() bool { _, found, _ := rt.store.KVGet(workGroup, workPlace); return found })
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	eventually(t, "nothing was placed", func() bool { return len(itemsOf(t, rt.store)) > 0 })
	if items := itemsOf(t, rt.store); len(items) != 1 || items[0].Count != 1 {
		t.Fatalf("%+v", items)
	}
}

func TestTheRecordIsCopiedAndTheRestFollowsAfterSwitchingOff(t *testing.T) {
	rt := workRuntime(t)
	srv := gitLoom(t)
	srv.Down(true)
	t.Setenv("KARMAX_WORK", "shadow")
	ctx, cancel := context.WithCancel(context.Background())
	rt.startWork(ctx)
	eventually(t, "no place in the log", func() bool { _, found, _ := rt.store.KVGet(workGroup, workPlace); return found })
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	eventually(t, "nothing was placed", func() bool { return len(itemsOf(t, rt.store)) > 0 })
	cancel()

	srv.Down(false)
	t.Setenv("KARMAX_WORK", "")
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	(&KarmaxRuntime{store: rt.store, cfg: rt.cfg, log: rt.log}).startWork(ctx) // the daemon, started again
	eventually(t, "the queue was not sent", func() bool { return srv.Puts() > 0 })
}

func TestTheSweepLetsADeadLeaseGo(t *testing.T) {
	e, clock := worktest.New(t)
	p, err := e.Create(t.Context(), work.Event{ID: "e1", Title: "e1", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Claim(t.Context(), work.Claim{Item: p.Item.ID, By: work.Actor{Kind: work.Loop, Session: "l1"}}); err != nil {
		t.Fatal(err)
	}
	clock.Add(24 * time.Hour)
	(&workSweeper{svc: e, log: zap.NewNop()}).sweep(t.Context())
	if it, err := e.Get(t.Context(), p.Item.ID); err != nil || it.Owner.Kind != "" {
		t.Errorf("the lease is still held: %+v %v", it.Owner, err)
	}
}

// The reader is no subscriber, or switching it off would keep the log for ever.
func TestTheReaderDoesNotHoldTheLog(t *testing.T) {
	st := worktest.Store(t, ":memory:")
	w := &workReader{st: st, log: zap.NewNop(), route: func(context.Context, workroute.Event) (workroute.Result, error) { return workroute.Result{}, nil }}
	if err := w.catchUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{workGroup, "work", "routing"} {
		if _, found, _ := st.ConsumerOffset(name, store.DefaultWorkspace); found {
			t.Errorf("%s has an offset", name)
		}
	}
}

func TestTheReaderKeepsItsPlace(t *testing.T) {
	st := worktest.Store(t, ":memory:")
	var got []string
	var fault func(id string) error
	w := &workReader{st: st, log: zap.NewNop(), route: func(_ context.Context, ev workroute.Event) (workroute.Result, error) {
		if fault != nil {
			if err := fault(ev.BusID); err != nil {
				return workroute.Result{}, err
			}
		}
		got = append(got, ev.BusID)
		return workroute.Result{}, nil
	}}
	read := func(ctx context.Context) {
		t.Helper()
		if err := w.catchUp(ctx); err != nil {
			t.Fatal(err)
		}
	}
	bg := context.Background()
	read(bg)
	now := time.Now()
	logChat(t, st, "old", "from a long stop", now.Add(-48*time.Hour))
	for i := range 3 {
		logChat(t, st, fmt.Sprintf("m%d", i), "text", now)
	}

	// Stopped in the middle of m1: it is read again, and m0 is not.
	ctx, cancel := context.WithCancel(bg)
	fault = func(id string) error {
		if id == "m1" {
			cancel()
			return context.Canceled
		}
		return nil
	}
	read(ctx)
	fault = nil
	read(bg)
	if want := []string{"m0", "m1", "m2"}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}

	// One bad event does not hold up the rest.
	got = nil
	fault = func(id string) error {
		switch {
		case strings.HasPrefix(id, "panics"):
			panic("a bad event")
		case strings.HasPrefix(id, "fails"):
			return errors.New("no")
		}
		return nil
	}
	for _, id := range []string{"panics", "fails", "fine"} {
		logChat(t, st, id, "text", now)
	}
	read(bg)
	if !slices.Equal(got, []string{"fine"}) {
		t.Fatalf("%v", got)
	}
}

// While another KARMAX keeps the record it places the events, so this one
// neither tries again nor stops at the first.
func TestEventsOfAnotherInstallArePassedOver(t *testing.T) {
	tried := 0
	w := &workReader{log: zap.NewNop(), route: func(context.Context, workroute.Event) (workroute.Result, error) {
		tried++
		return workroute.Result{}, fmt.Errorf("attach: %w", work.ErrInstall)
	}}
	w.place(t.Context(), store.LogEvent{ID: "e1", CreatedAt: time.Now()}, workroute.Event{}, "")
	if tried != 1 {
		t.Errorf("tried %d times", tried)
	}
}

func TestNobodyToApproveIsRaisedOnlyWithWhatsApp(t *testing.T) {
	t.Setenv("WHATSAPP_WEBHOOK_SECRET", "")
	rt := &KarmaxRuntime{cfg: &config.KarmaxConfig{}}
	rt.cfg.Comms.Channels = []config.ChannelConfig{{ID: "hook", Type: "webhook"}}
	if gap := rt.approvalTrouble(); gap != "" {
		t.Errorf("no WhatsApp channel, and it says %q", gap)
	}
	if rt.approvalGap() == "" {
		t.Error("no WhatsApp channel, and an approval needs no proof")
	}
	rt.cfg.Comms.Channels = append(rt.cfg.Comms.Channels, config.ChannelConfig{ID: "wa", Type: "whatsapp"})
	if gap := rt.approvalTrouble(); !strings.Contains(gap, "WHATSAPP_WEBHOOK_SECRET") {
		t.Errorf("WhatsApp without a secret, and it says %q", gap)
	}
}
