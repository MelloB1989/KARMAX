package server

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A message that stands in the input box is taken out by its writer or an admin who may write there, and by nobody else.
func TestQueueTakeOut(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		ip     string
		unsure bool // it stood there for long
		anew   bool // and fleetd was started anew
		state  string
		why    string
	}{
		"its writer":                    {writerIP(1), false, false, ledger.QueueBack, ""},
		"its writer, once it is unsure": {writerIP(1), true, false, ledger.QueueBack, ""},
		"an admin":                      {opIP, false, false, ledger.QueueRefused, fleetapi.WhyOut},
		"an admin, once it is unsure":   {opIP, true, false, ledger.QueueRefused, fleetapi.WhyOut},
		"an admin, after a restart":     {opIP, true, true, ledger.QueueRefused, fleetapi.WhyOut},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			c.desk.stuck = true
			_, one := c.send(writerIP(1), "message-one", "one", true)
			c.send(writerIP(2), "message-two", "two", true)
			c.until("it stands", func() bool {
				x, _ := c.db.QueuedByID(one.Message)
				return x.Why == fleetapi.WhyStands && (!k.unsure || x.State == ledger.QueueUnsure)
			})
			c.desk.blocks(fleetapi.WhyBox)
			if k.anew {
				c.stop()
				c.start()
			}
			offered := func(ip string) bool {
				return slices.ContainsFunc(c.read(ip).Queue, func(m fleetapi.QueuedMessage) bool { return m.ID == one.Message && m.Out })
			}
			if !offered(k.ip) || offered(writerIP(2)) {
				t.Errorf("offered to %s: %v; to another writer: %v", name, offered(k.ip), offered(writerIP(2)))
			}
			out := queueChat + "/messages/" + one.Message + "/out"
			for _, ip := range []string{writerIP(2), outIP} {
				if rec := c.do(ip, "POST", out, ""); rec.Code != 404 {
					t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
				}
			}
			c.desk.mu.Lock()
			c.desk.watched = true
			c.desk.mu.Unlock()
			if rec := c.do(k.ip, "POST", out, ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "somebody is at its terminal") {
				t.Errorf("with somebody there: %d %s", rec.Code, rec.Body)
			}
			if !offered(k.ip) {
				t.Error("it still stands there")
			}
			c.desk.mu.Lock()
			c.desk.watched = false
			c.desk.mu.Unlock()
			if rec := c.do(k.ip, "POST", out, ""); rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			c.until("the next is in", func() bool { return slices.Equal(words(c.desk.got()), []string{"two"}) })
			if x, err := c.db.QueuedByID(one.Message); err != nil || x.State != k.state || x.Why != k.why {
				t.Errorf("%s %s, %v", x.State, x.Why, err)
			}
			// Its writer is told of what another did, and not of what they did themselves.
			q := c.read(writerIP(1)).Queue
			l, err := c.db.QueueUntold(time.Hour)
			if told := k.state == ledger.QueueRefused; err != nil || (len(l) == 1) != told || (len(q) == 1 && q[0].Why == fleetapi.WhyOut) != told {
				t.Errorf("to tell: %+v %v; shown: %+v", l, err, q)
			}
			if rec := c.do(k.ip, "POST", out, ""); rec.Code != 409 {
				t.Errorf("again: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// Who may not write there any more takes nothing out, their own neither; one that is gone from the box is not offered again.
func TestQueueTakeOutRefused(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.until("it is unsure", func() bool {
		x, _ := c.db.QueuedByID(one.Message)
		return x.State == ledger.QueueUnsure && x.Why == fleetapi.WhyStands
	})
	out := queueChat + "/messages/" + one.Message + "/out"
	c.writers("w2@example.com")
	c.until("the right is gone", func() bool { code := c.do(writerIP(1), "POST", out, "").Code; return code == 403 || code == 404 })
	c.writers("w1@example.com", "w2@example.com")
	c.desk.mu.Lock()
	if len(c.desk.takenOut) != 0 {
		t.Errorf("taken out: %q", c.desk.takenOut)
	}
	c.desk.typed = desk.TypedGone // sent at the terminal
	c.desk.mu.Unlock()
	c.until("it is refused", func() bool { return c.do(writerIP(1), "POST", out, "").Code == 409 })
	if q := c.read(writerIP(1)).Queue; len(q) != 1 || q[0].State != fleetapi.QueueUnsure || q[0].Out {
		t.Errorf("%+v", q)
	}
	if l, err := c.db.QueueStuck("", time.Now().Add(-time.Hour)); err != nil || len(l) != 0 {
		t.Errorf("the operators are still told: %+v %v", l, err)
	}
}
