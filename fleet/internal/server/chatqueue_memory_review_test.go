package server

import (
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// One message stands in the input box, somebody else writes on behind it at the
// terminal and presses Enter: one paste with the words of two. Both count.
func TestReviewTheMemoryOfAPasteOfTwo(t *testing.T) {
	const w2 = "  second:\n    logins: [mate@example.com, w2@example.com]\n    allow: [{api: desk.send, sessions: [\"*\"]}, " + sharedEvery + "]\n"
	const none = "groups:\n  first:\n    logins: [w1@example.com]\n    allow: [{api: desk.send, sessions: [\"*\"]}]\n" + w2
	const both = "groups:\n  first:\n    logins: [w1@example.com]\n    allow: [{api: desk.send, sessions: [\"*\"]}, " + sharedEvery + "]\n" + w2
	const lost = "groups:\n" + w2
	for name, k := range map[string]struct {
		before, after string
		told          bool
	}{
		"both have the right":                         {both, both, true},
		"the writer of the first part has none":       {none, none, false},
		"the writer of the first part lost it since":  {both, none, false},
		"the writer of the first part may do nothing": {both, lost, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, m := withMemory(t)
			c.yaml(k.before + queueProfiles)
			c.desk.mu.Lock()
			c.desk.stuck = true
			c.desk.mu.Unlock()
			rec, one := c.send(writerIP(1), "message-one", "one", true)
			if rec.Code != 200 && rec.Code != 202 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			c.until("it stands", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.Why == fleetapi.WhyStands })
			c.stop()
			c.yaml(k.after + queueProfiles)
			r := &memoryRig{t: t, m: &memberRig{g: c.g}, DeskMemory: m.DeskMemory}
			m.types(r.by("w2@example.com"), "chat-mate", []byte(" and two\r"))
			got := m.hook("chat-mate", desk.Plain("From: w1@example.com\n\none and two"), false)
			if (len(m.asked) > 0) != k.told {
				t.Errorf("asked %+v, told %q", m.asked, got)
			}
		})
	}
}

// A group that may write to the sessions of the host and not read them counts
// as people who write there do by desk.send.
func TestReviewWhoOnlyWritesCounts(t *testing.T) {
	c, m := withMemory(t)
	c.yaml(queueWriters + "  blind:\n    logins: [bob@example.net]\n    access: [chat.send]\n    sessions: all\n    user: bob\n" + queueProfiles)
	c.f.mu.Lock()
	c.f.sessions[4].Groups = append(c.f.sessions[4].Groups, "blind")
	c.f.mu.Unlock()
	r := &memoryRig{t: t, m: &memberRig{g: c.g}, DeskMemory: m.DeskMemory}
	m.writes(r.by("w1@example.com"), "chat-mate", "one")
	m.hook("chat-mate", "one", false)
	if len(m.asked) > 0 {
		t.Errorf("bob can write there and has no right to memory, yet it was asked: %+v", m.asked)
	}
}
