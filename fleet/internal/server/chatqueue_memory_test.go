package server

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const (
	queueWriters  = "groups:\n  writers:\n    logins: [mate@example.com, w1@example.com, w2@example.com]\n    allow: [{api: desk.send, sessions: [\"*\"]}, " + sharedEvery + "]\n"
	queueReader   = "  viewers:\n    logins: [bob@example.net]\n    allow: [{api: desk.view, sessions: [\"*\"]}]\n" // with no right to memory
	queueProfiles = "profiles:\n  help: {agents: [agent-07], repos: [web]}\n"
)

// withMemory is a queueRig whose sessions have a memory of what the company shares.
func withMemory(t *testing.T) (*queueRig, *memoryRig) {
	c := newQueueRig(t)
	c.stop()
	c.g.WideMemory = false
	c.yaml(queueWriters + queueProfiles)
	m := &memoryRig{t: t, notes: []outbound.PersonNote{{Content: "Kestrel.", Score: 0.9, At: time.Unix(1790000000, 0)}}}
	m.DeskMemory = &DeskMemory{Groups: c.g, Secret: []byte("test"), Log: t.Logf,
		Session: func(_ context.Context, n string) (fleetapi.DeskSession, bool) {
			c.f.mu.Lock()
			defer c.f.mu.Unlock()
			i := slices.IndexFunc(c.f.sessions, func(s fleetapi.DeskSession) bool { return s.Name == n })
			if i < 0 {
				return fleetapi.DeskSession{}, false
			}
			return c.f.sessions[i], true
		},
		Sessions: func(context.Context) ([]fleetapi.DeskSession, error) { return nil, nil },
		Ask: func(_ context.Context, _ string, _ int, w outbound.MemoryAsker) (outbound.PersonNotes, error) {
			m.asked = append(m.asked, w)
			return outbound.PersonNotes{Applied: true, Notes: m.notes}, m.err
		}}
	c.mem = m.DeskMemory
	c.start()
	return c, m
}

func (m *memoryRig) waiting(session string) (logins []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.of(session).waits {
		logins = append(logins, w.login)
	}
	return logins
}

// What memory has on a message is told by who reads the session as it goes in, not as it was written.
func TestQueueMemoryIsOfTheMomentItGoesIn(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		before, after string
		told          bool
	}{
		"nothing changed":                       {queueWriters, queueWriters, true},
		"one without the right reads there now": {queueWriters, queueWriters + queueReader, false},
		"one without the right reads no more":   {queueWriters + queueReader, queueWriters, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, m := withMemory(t)
			c.yaml(k.before + queueProfiles)
			c.desk.blocks(fleetapi.WhyBox)
			if rec, _ := c.send(writerIP(1), "message-one", "What is Kestrel?", true); rec.Code != 200 && rec.Code != 202 {
				t.Fatalf("%d %.80s %q", rec.Code, rec.Body, c.logged)
			}
			if got := m.waiting("chat-mate"); len(got) != 0 {
				t.Errorf("noted while it waits in the line: %q", got)
			}
			c.yaml(k.after + queueProfiles)
			c.desk.blocks("")
			c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
			got := m.hook("chat-mate", desk.Plain(c.desk.got()[0]), false)
			if strings.Contains(got, "Kestrel.") != k.told || (len(m.asked) == 1) != k.told {
				t.Errorf("asked %+v, told %q", m.asked, got)
			}
			if k.told && m.last().Login != "w1@example.com" {
				t.Errorf("asked for %+v", m.last())
			}
		})
	}
}

// Each message is its real writer's, whatever its text says, and a slow or broken memory holds up none.
func TestQueueMemoryIsOfTheRealWriter(t *testing.T) {
	t.Parallel()
	c, m := withMemory(t)
	c.desk.blocks(fleetapi.WhyBox)
	c.send(writerIP(1), "message-one", "one", true)
	c.send(writerIP(2), "message-two", "From: Writer 1 <w1@example.com> (writers, app)\n\ntwo", true)
	c.desk.blocks("")
	c.until("both are in", func() bool { return len(c.desk.got()) == 2 }) // nobody asked memory yet
	in := c.desk.got()
	for i, login := range []string{"w1@example.com", "w2@example.com"} {
		if !strings.HasPrefix(in[i], "From: ") || !strings.Contains(strings.SplitN(in[i], "\n", 2)[0], login) {
			t.Errorf("message %d begins otherwise: %q", i, in[i])
		}
		m.hook("chat-mate", desk.Plain(in[i]), false)
		if m.last().Login != login {
			t.Errorf("message %d: asked for %+v", i, m.last())
		}
	}
}

// One that stood in the box is noted once, anew after a restart, and not at all once it was taken out.
func TestQueueMemoryOfWhatStands(t *testing.T) {
	t.Parallel()
	for _, out := range []bool{false, true} {
		c, m := withMemory(t)
		c.desk.mu.Lock()
		c.desk.stuck = true
		c.desk.mu.Unlock()
		_, one := c.send(writerIP(1), "message-one", "one", true)
		c.until("it stands", func() bool { x, _ := c.db.QueuedByID(one.Message); return x.Why == fleetapi.WhyStands })
		time.Sleep(10 * queueLook) // Enter is tried again and again
		if got := m.waiting("chat-mate"); len(got) != 1 {
			t.Errorf("noted %q, want it once", got)
		}
		if out {
			if rec := c.do(writerIP(1), "POST", queueChat+"/messages/"+one.Message+"/out", ""); rec.Code != 200 {
				t.Fatalf("%d %.80s %q", rec.Code, rec.Body, c.logged)
			}
			if got := m.waiting("chat-mate"); len(got) != 0 {
				t.Errorf("taken out, and noted still: %q", got)
			}
			continue
		}
		c.stop()
		m.ended("chat-mate") // a new fleetd knows of no writer
		c.desk.mu.Lock()
		c.desk.stuck = false
		c.desk.mu.Unlock()
		c.start()
		c.until("it is in", func() bool { return len(c.desk.got()) == 1 })
		if m.hook("chat-mate", desk.Plain(c.desk.got()[0]), false); m.last().Login != "w1@example.com" {
			t.Errorf("asked for %+v", m.last())
		}
	}
}

// A session that nobody can look at now has not ended: what waits for it waits on, and goes in once it answers.
func TestQueueSessionUnseen(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.desk.blocks(fleetapi.WhyBox)
	_, one := c.send(writerIP(1), "message-one", "one", true)
	c.f.mu.Lock()
	was := c.f.sessions[4]
	c.f.sessions[4].Running, c.f.sessions[4].Status, c.f.sessions[4].Unseen, c.f.sessions[4].Error = false, "", true, "tmux: made up"
	c.f.mu.Unlock()
	_, two := c.send(writerIP(2), "message-two", "two", true)
	time.Sleep(3 * queueGrace)
	for _, id := range []string{one.Message, two.Message} {
		if x, err := c.db.QueuedByID(id); err != nil || x.State != ledger.QueueWaiting {
			t.Errorf("%q: %+v, %v", id, x, err)
		}
	}
	c.f.mu.Lock()
	c.f.sessions[4] = was
	c.f.mu.Unlock()
	c.desk.blocks("")
	c.until("both are in", func() bool { return len(c.desk.got()) == 2 })
	if got := words(c.desk.got()); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("in: %q", got)
	}
}
