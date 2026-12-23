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
		"provider": "gchat", "channel": "spaces/x", "content": text, "message_id": id,
	}), bus.Conversation{Channel: "gchat", ID: "spaces/x", Person: "Asha"})
	if _, err := st.AppendLogEvent(store.LogEvent{ID: id, Workspace: store.DefaultWorkspace, Kind: string(e.Kind),
		AgentID: e.AgentID, Payload: e.Payload, Meta: e.Meta, CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
}

func workRuntime(t *testing.T) *KarmaxRuntime {
	return &KarmaxRuntime{store: worktest.Store(t, ":memory:"), cfg: &config.KarmaxConfig{}, log: zap.NewNop()}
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
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	time.Sleep(100 * time.Millisecond)
	if _, found, _ := rt.store.KVGet(workGroup, workPlace); found || len(itemsOf(t, rt.store)) != 0 {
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
	wait := func(what string, ok func() bool) {
		t.Helper()
		for range 100 {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal(what)
	}
	wait("no place in the log", func() bool { _, found, _ := rt.store.KVGet(workGroup, workPlace); return found })
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	wait("nothing was placed", func() bool { return len(itemsOf(t, rt.store)) > 0 })
	if items := itemsOf(t, rt.store); len(items) != 1 || items[0].Count != 1 {
		t.Fatalf("%+v", items)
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
