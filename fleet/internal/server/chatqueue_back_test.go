package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The answer to a message is lost, its person takes it back, and the client tries again by itself: nothing goes in.
func TestQueueTakenBackStaysSo(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	again := func(what, id, text string) {
		t.Helper()
		for _, stays := range []bool{true, false} {
			rec, _ := c.send(writerIP(1), id, text, stays)
			var said struct{ Error, Code string }
			if json.Unmarshal(rec.Body.Bytes(), &said); rec.Code != 409 || said.Code != fleetapi.CodeTakenBack || said.Error == "" {
				t.Errorf("%s, queue %v: %d %s", what, stays, rec.Code, rec.Body)
			}
		}
	}
	back := func(id string) {
		t.Helper()
		if rec := c.do(writerIP(1), "DELETE", queueChat+"/messages/"+id, ""); rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	c.desk.blocks(fleetapi.WhyBox)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	back(one.Message)
	again("taken back", "message-one", "one")

	// One that did not go, and was put away.
	_, two := c.send(writerIP(1), "message-two", "two", true)
	if is, err := c.db.QueueMove(two.Message, ledger.QueueExpired, "", time.Now(), ledger.QueueWaiting); !is || err != nil {
		t.Fatal(is, err)
	}
	back(two.Message)
	again("put away", "message-two", "two")

	c.desk.blocks("")
	time.Sleep(50 * time.Millisecond)
	if in := c.desk.got(); len(in) != 0 {
		t.Fatalf("it went in: %q", in)
	}

	// One that stood in the box, and was taken out by its writer.
	c.desk.mu.Lock()
	c.desk.stuck = true
	c.desk.mu.Unlock()
	_, three := c.send(writerIP(1), "message-three", "three", true)
	c.until("it stands", func() bool { x, _ := c.db.QueuedByID(three.Message); return x.Why == fleetapi.WhyStands })
	if rec := c.do(writerIP(1), "POST", queueChat+"/messages/"+three.Message+"/out", ""); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	c.desk.mu.Lock()
	c.desk.stuck, c.desk.typed = false, desk.TypedNot
	c.desk.mu.Unlock()
	again("taken out", "message-three", "three")

	// The same words anew.
	if rec, _ := c.send(writerIP(1), "message-four", "one", true); rec.Code != 200 {
		t.Errorf("under a new id: %d %s", rec.Code, rec.Body)
	}
	c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
	if got := words(c.desk.got()); got[0] != "one" {
		t.Errorf("in: %q", got)
	}
}

// With a session go the words that fleetd kept of it, but for what did not go, which its writer is still to see.
func TestQueueWordsGoWithTheSession(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(c *queueRig){
		"ended here": func(c *queueRig) {
			if rec := c.do(opIP, "DELETE", queueChat, ""); rec.Code != 200 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		},
		"ended on the desk": func(c *queueRig) {
			if rec := tdo(c.t, c.api, "DELETE", fleetapi.PathDesk+"/chat-mate", "", "full", ""); rec.Code != 200 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		},
		"gone while fleetd was stopped": func(c *queueRig) {
			c.stop()
			c.f.mu.Lock()
			c.f.sessions = append(c.f.sessions[:4:4], c.f.sessions[5:]...)
			c.f.mu.Unlock()
			c.start()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			s := c.f.sessions[4]
			_, sent := c.send(writerIP(1), "message-one", "one", true)
			c.until("it is sent", func() bool { x, _ := c.db.QueuedByID(sent.Message); return x.State == ledger.QueueSent })
			c.desk.blocks(fleetapi.WhyBox)
			_, waits := c.send(writerIP(2), "message-two", "two", true)
			for _, of := range []string{s.Name, "another"} {
				if err := c.db.Answered(of, deskAt(s).Of, "t1", who.Person{Name: "Writer 1"}, "the answer", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			end(c)
			c.until("its words are gone", func() bool {
				x, _ := c.db.QueuedByID(sent.Message)
				_, words, err := c.db.AnsweredBy(s.Name, deskAt(s).Of, "t1")
				return x.Text == "" && words == "" && err == nil
			})
			c.until("the other did not go", func() bool { x, _ := c.db.QueuedByID(waits.Message); return x.State == ledger.QueueRefused })
			if rec := c.do(writerIP(2), "GET", chats, ""); !strings.Contains(rec.Body.String(), `"text":"two"`) {
				t.Errorf("its writer sees %s", rec.Body)
			}
		})
	}
}
