package server

import (
	"encoding/json"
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
			stands := func(unsure bool) func() bool {
				return func() bool {
					x, _ := c.db.QueuedByID(one.Message)
					return x.Why == fleetapi.WhyStands && (!unsure || x.State == ledger.QueueUnsure)
				}
			}
			c.until("it stands", stands(false))
			c.desk.blocks(fleetapi.WhyBox) // before there is another that could go in
			c.send(writerIP(2), "message-two", "two", true)
			c.until("it stands for as long as it is to", stands(k.unsure))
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
			noOut := func() string {
				q := c.read(k.ip).Queue
				i := slices.IndexFunc(q, func(m fleetapi.QueuedMessage) bool { return m.ID == one.Message })
				if i < 0 || q[i].Out {
					return "offered, or not there"
				}
				return q[i].NoOut
			}
			if got := noOut(); got != fleetapi.NoOutTerminal {
				t.Errorf("with somebody there: %q", got)
			}
			c.desk.mu.Lock()
			c.desk.watched, c.desk.part = false, true
			c.desk.mu.Unlock()
			c.until("only its end shows", func() bool { return noOut() == fleetapi.NoOutPart })
			c.desk.mu.Lock()
			c.desk.part = false
			c.desk.mu.Unlock()
			c.until("it is offered again", func() bool { return offered(k.ip) })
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

// Every right is read again right before the first key: what was withdrawn since the request came takes nothing out.
func TestQueueTakeOutRightsAtTheKey(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		ip       string
		withdraw func(t *testing.T, c *queueRig)
	}{
		"its writer may only read now": {writerIP(1), func(_ *testing.T, c *queueRig) {
			c.yaml(strings.Replace(queueWriters, "w1@example.com, ", "", 1) + "  w1:\n    logins: [w1@example.com]\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n" + queueProfiles)
		}},
		"its writer writes no more": {writerIP(1), func(_ *testing.T, c *queueRig) { c.writers("w2@example.com") }},
		"an admin is none any more": {opIP, func(t *testing.T, c *queueRig) {
			c.d.tag(t, opIP, "")
		}},
		"an admin is a group's member now, who may write": {opIP, func(t *testing.T, c *queueRig) {
			c.writers("w1@example.com", "w2@example.com", tailnetWho[opIP].Login)
			c.d.tag(t, opIP, "")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			c.desk.stuck = true
			_, one := c.send(writerIP(1), "message-one", "the first words", true)
			c.until("it is unsure", func() bool {
				x, _ := c.db.QueuedByID(one.Message)
				return x.State == ledger.QueueUnsure && x.Why == fleetapi.WhyStands
			})
			stuckText := func(ip string) bool {
				return strings.Contains(c.do(ip, "GET", queueChat+"/messages", "").Body.String(), "the first words")
			}
			if !stuckText(k.ip) {
				t.Error("it is not shown to who may take it out")
			}
			asked := false
			c.desk.mu.Lock()
			c.desk.mayOut = func() {
				asked = true
				k.withdraw(t, c)
				time.Sleep(50 * time.Millisecond)
			}
			c.desk.mu.Unlock()
			if rec := c.do(k.ip, "POST", queueChat+"/messages/"+one.Message+"/out", ""); rec.Code != 403 && rec.Code != 404 || !asked {
				t.Errorf("%d %s, asked at the key: %v", rec.Code, rec.Body, asked)
			}
			c.desk.mu.Lock()
			if len(c.desk.takenOut) != 0 {
				t.Errorf("taken out: %q", c.desk.takenOut)
			}
			c.desk.mu.Unlock()
			if x, err := c.db.QueuedByID(one.Message); err != nil || x.State != ledger.QueueUnsure || x.Why != fleetapi.WhyStands {
				t.Errorf("%+v, %v", x, err)
			}
			if k.ip == opIP && stuckText(k.ip) {
				t.Error("who is no admin now still reads another's words that nobody sent")
			}
		})
	}
}

// A session of the same name that began since has another's box: the message of the one before is not taken out there.
func TestQueueTakeOutOfASessionBefore(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.until("it is unsure", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.State == ledger.QueueUnsure })
	c.f.mu.Lock()
	c.f.sessions[4].Created = c.f.sessions[4].Created.Add(time.Hour)
	c.f.mu.Unlock()
	for _, ip := range []string{writerIP(1), opIP} {
		c.until("it is not there", func() bool { return c.do(ip, "POST", queueChat+"/messages/"+one.Message+"/out", "").Code == 404 })
	}
	c.desk.mu.Lock()
	defer c.desk.mu.Unlock()
	if len(c.desk.takenOut) != 0 {
		t.Errorf("taken out: %q", c.desk.takenOut)
	}
}

// An Enter from before was only taken as it was taken out: the transcript has it, so it was sent, and is not called taken back.
func TestQueueTakeOutOfOneThatWentIn(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.stuck = true
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.until("it stands", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.Why == fleetapi.WhyStands })
	c.desk.mu.Lock()
	c.desk.mayOut = func() {
		x, _ := c.db.QueuedByID(one.Message)
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "timestamp": time.Now().UTC(), "message": map[string]any{"content": x.By.Sign("one")}})
		c.f.write("claude-mate", string(line)+"\n")
	}
	c.desk.mu.Unlock()
	if rec := c.do(writerIP(1), "POST", queueChat+"/messages/"+one.Message+"/out", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "it is in the chat") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if x, err := c.db.QueuedByID(one.Message); err != nil || x.State == ledger.QueueBack {
		t.Errorf("%+v, %v", x, err)
	}
}
