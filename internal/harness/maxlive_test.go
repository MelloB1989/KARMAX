package harness

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
)

// warnings keeps the warnings of a supervisor.
type warnings struct {
	testLog
	mu   sync.Mutex
	said []string
}

func (w *warnings) Warn(msg string, kv ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.said = append(w.said, fmt.Sprint(msg, kv))
}

func (w *warnings) overLimit() (n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.said {
		if strings.Contains(s, "max_live") {
			n++
		}
	}
	return n
}

func chatsKey(n int) string {
	from := memory.ChatSource("whatsapp", "main", fmt.Sprintf("%d@g.us", n), "dana", "m", time.Now())
	return circle.SessionKeyFor("agent:a", from.Asker())
}

func limited(t *testing.T, maxLive int, turn time.Duration) (*Supervisor, *warnings) {
	t.Helper()
	log := &warnings{testLog: testLog{t}}
	sup := New(Config{Binary: writeFakeClaude(t, turn), WorkdirRoot: t.TempDir(), MaxLive: maxLive, Env: os.Environ(),
		Policies: map[string]Policy{"agent": {Idle: time.Hour, TurnTimeout: 20 * time.Second}},
	}, newMemStore(), NewBreaker(0.95, nil), log, nil)
	t.Cleanup(sup.Shutdown)
	return sup, log
}

// burst has the operator and so many chats write at the same moment.
func burst(t *testing.T, sup *Supervisor, chats int) (peak int) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make(chan error, chats+1)
	for i := range chats + 1 {
		key := "agent:a"
		if i > 0 {
			key = chatsKey(i)
		}
		wg.Go(func() {
			_, err := sup.Send(context.Background(), key, "agent", "hello")
			errs <- err
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for {
		peak = max(peak, len(sup.Live()))
		select {
		case <-done:
			close(errs)
			for err := range errs {
				if err != nil {
					t.Errorf("a turn over the limit was lost: %v", err)
				}
			}
			return peak
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// More chats than max_live at one moment all get their turn, with one line in
// the log, and the next look of the reaper brings the sessions down to the
// limit. The operator's own is the last to go, however long it has been quiet.
func TestTheReaperBringsABurstBackUnderTheLimit(t *testing.T) {
	sup, log := limited(t, 2, 500*time.Millisecond)
	if peak := burst(t, sup, 6); peak < 7 {
		t.Fatalf("only %d sessions at the peak, so the limit was not passed", peak)
	}
	if n := log.overLimit(); n != 1 {
		t.Errorf("%d lines say the limit is passed, want one: %q", n, log.said)
	}
	sup.Reap(time.Now())
	if live := sup.Live(); len(live) != 2 || !slices.Contains(live, "agent:a") {
		t.Errorf("up after the reaper: %q, want the operator's and one more", live)
	}
	burst(t, sup, 6)
	if n := log.overLimit(); n != 2 {
		t.Errorf("%d lines after a second burst, want one for each", n)
	}
}

// A new session makes room for itself: it closes as many as are over.
func TestANewSessionClosesAllThatAreOverTheLimit(t *testing.T) {
	sup, _ := limited(t, 2, 500*time.Millisecond)
	burst(t, sup, 6)
	mustSend(t, sup, chatsKey(99), "agent")
	if live := sup.Live(); len(live) != 2 || !slices.Contains(live, "agent:a") || !slices.Contains(live, chatsKey(99)) {
		t.Errorf("up: %q, want the operator's and the new one", live)
	}
}

// The limit holds without anybody else's session too: then the one quiet the
// longest goes first, and the operator's chat with the agent last.
func TestTheAgentsOwnSessionGoesLast(t *testing.T) {
	sup, _ := limited(t, 2, time.Millisecond)
	for _, k := range []string{"agent:a", "loop-summarize/x", "loop-summarize/y"} {
		mustSend(t, sup, k, "agent")
	}
	if live := sup.Live(); len(live) != 2 || !slices.Contains(live, "agent:a") || !slices.Contains(live, "loop-summarize/y") {
		t.Errorf("up: %q", live)
	}
}

// Between two turns of a session the next one is already on its way: the
// session is not closed under it, whatever the limit says.
func TestASessionWithATurnInLineIsNotClosed(t *testing.T) {
	sup, _ := limited(t, 1, time.Millisecond)
	ctx := context.Background()
	first, err := sup.open(ctx, "k", "agent", sup.policy("agent"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	next, err := sup.open(ctx, "k", "agent", sup.policy("agent"), Options{})
	if err != nil || next != first {
		t.Fatal("not the same session", err)
	}
	if _, err := first.Send(ctx, "one", 5*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	mustSend(t, sup, "other", "agent")
	sup.Reap(time.Now().Add(24 * time.Hour))
	if !slices.Contains(sup.Live(), "k") {
		t.Fatal("closed with a turn in line")
	}
	if _, err := next.Send(ctx, "two", 5*time.Second, nil); err != nil {
		t.Errorf("the turn in line was lost: %v", err)
	}
	sup.Reap(time.Now().Add(24 * time.Hour))
	if slices.Contains(sup.Live(), "k") {
		t.Error("still up when nobody waits for it")
	}
}
