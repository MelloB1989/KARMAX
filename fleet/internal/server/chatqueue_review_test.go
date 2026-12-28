package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// enter is a person at the terminal who presses Enter on the text that stands in the box. The desk took
// its note of the writer back when Say failed, so it does not know whose message that is.
func (d *queueDesk) enter(text string) {
	d.mu.Lock()
	d.stuck, d.typed = false, desk.TypedGone
	d.in = append(d.in, text)
	d.mu.Unlock()
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "at-the-terminal", "timestamp": time.Now().UTC(), "message": map[string]any{"content": text}})
	d.write("claude-mate", string(line)+"\n")
}

// It stands in the box, and somebody at the terminal presses Enter right after the queue saw it there: it is in once.
func TestReviewEnterAtTheTerminal(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	if _, out := c.send(writerIP(1), "message-one", "deploy it", true); out.Why != fleetapi.WhyStands {
		t.Fatalf("%+v", out)
	}
	done := make(chan struct{})
	c.desk.mu.Lock()
	c.desk.mayAt = func(text string) {
		c.desk.mu.Lock()
		c.desk.mayAt = nil
		c.desk.mu.Unlock()
		c.desk.enter(text)
		close(done)
	}
	c.desk.mu.Unlock()
	<-done
	c.until("it is over", func() bool { all, err := c.db.QueueOpen("chat-mate"); return err == nil && len(all) == 0 })
	if got := c.desk.got(); len(got) != 1 {
		t.Errorf("typed in %d times: %q", len(got), got)
	}
}

// The same Enter, between two looks: what went in waits no more in anybody's queue, and is its writer's.
func TestReviewSentAtTheTerminal(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	said := make(chan string, 1)
	c.desk.mayAt = func(text string) {
		select {
		case said <- text:
		default:
		}
	}
	c.send(writerIP(1), "message-one", "deploy it", true)
	all, err := c.db.QueueOpen("chat-mate")
	if err != nil || len(all) != 1 {
		t.Fatal(err, all)
	}
	c.stop() // no look comes between
	c.desk.enter(<-said)
	c.start()
	c.until("it is over", func() bool { all, err := c.db.QueueOpen("chat-mate"); return err == nil && len(all) == 0 })
	got := c.read(writerIP(2))
	if len(got.Queue) != 0 {
		t.Errorf("still in the queue: %+v", got.Queue)
	}
	if len(got.Messages) != 1 || got.Messages[0].ID != all[0].ID || got.Messages[0].By == nil {
		t.Errorf("%+v, want %s of its writer", got.Messages, all[0].ID)
	}
}

// The phone app of today writes to a session on the host without an id, so nothing knows its second try. One whose
// client hung up must not go in later: the app says after 6 s that it failed, and its person sends it again.
func TestReviewOldClientHungUp(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	ctx, hangUp := context.WithCancel(context.Background())
	first := make(chan struct{})
	go func() {
		defer close(first)
		req := httptest.NewRequestWithContext(ctx, "POST", queueChat+"/messages", strings.NewReader(`{"text":"deploy it"}`))
		req.RemoteAddr, req.Host = writerIP(1)+":40000", "100.64.0.1:7878"
		c.h.ServeHTTP(httptest.NewRecorder(), req)
	}()
	c.until("it waits", func() bool { all, _ := c.db.QueueOpen("chat-mate"); return len(all) == 1 })
	hangUp()
	c.until("it is out", func() bool { all, _ := c.db.QueueOpen("chat-mate"); return len(all) == 0 })
	c.desk.blocks("")
	if rec, _ := c.send(writerIP(1), "", "deploy it", false); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	<-first
	if got := c.desk.got(); len(got) != 1 {
		t.Errorf("typed in %d times: %q", len(got), got)
	}
}
