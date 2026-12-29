package agentchat

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

// A chat of a profile that Keeps belongs to no agent: each answer comes from
// whichever has room, and Claude Code's session goes with it (sessions.go).

// agents are those a profile runs on, the one with the most room first when ranked.
func (m *Manager) agents(p custom.Profile, ranked bool) []string {
	if p.Devpod {
		return nil // podFor
	}
	if !p.Keeps() || m.Pool == nil {
		return p.Agents
	}
	return m.Pool(p, ranked)
}

// Sleeps says a chat has nothing on any agent and waits for a word of the person's: it is not open.
func (c Chat) Sleeps() bool {
	return c.Ended.IsZero() && !c.Asleep.IsZero() && c.Turn == nil && !c.waits()
}

// begun says a first try at the waiting messages was made.
func (c Chat) begun() bool { return c.Tries+c.Moves > 0 }

// astray says a kept chat's last try failed for another reason than busy
// servers: its agent may be what is wrong, so the next try is on another if there is one.
func (c Chat) astray(p custom.Profile) bool { return p.Keeps() && c.Tries > 0 && c.After.IsZero() }

// keeps is how long a chat is kept after its last word, 0 for one that ends
// when it is idle. A profile that is gone, as when the file is broken for a
// while, does not make a kept chat one of the others.
func (c Chat) keeps(p custom.Profile, there bool) time.Duration {
	switch {
	case !there:
		return c.Keep
	case p.Keeps():
		return p.KeepOf()
	}
	return 0
}

// prev is the session that a turn on an agent goes on from, "" to go on from
// what was said, and whether that agent must be given it first.
func (m *Manager) prev(c Chat, agent string) (session string, bring bool) {
	switch {
	case c.Keep == 0:
		if agent == c.Agent && c.Tries == 1 {
			return c.Session, false
		}
	case c.Session != "" && !c.Fresh && (agent == c.On || m.stored(c.ID, c.Session)):
		return c.Session, agent != c.On
	}
	return "", false
}

// rest is what a kept chat without a turn is due: sleep after idle, with its
// files taken from the agents, and its end after keep. m.mu is held.
func (m *Manager) rest(ctx context.Context, c Chat, idle, keep time.Duration, now time.Time, do func(string, func())) {
	if c.waits() { // nobody could answer it for a day, or its owner lost the right
		idle = max(idle, 24*time.Hour)
	}
	quiet := c.quiet(now)
	switch {
	case quiet >= keep:
		m.save(over(c, now))
	case quiet < idle || m.podQuiet(c, now) < idle:
	case c.Asleep.IsZero():
		c.Asleep = now.UTC()
		m.save(c)
		m.wake() // its files go at the next look, which is now
	case len(c.Used) > 0 && !now.Before(m.cleanAt[c.ID]):
		m.cleanAt[c.ID] = now.Add(cleanEvery)
		do(c.ID, func() {
			if c.On != "" && c.Session != "" && !m.stored(c.ID, c.Session) { // the last chance
				m.keepSession(ctx, c, c.On, c.Session)
			}
			m.clean(ctx, c)
		})
	}
}

func has(c custom.Config, profile string) bool { _, ok := c.Profiles[profile]; return ok }

// dropOld removes the sessions that a chat has gone on from.
func (m *Manager) dropOld(chat string) {
	if c, ok := m.Get(chat); ok {
		m.dropSessions(chat, c.Session)
	}
}

// On are the owners of the chats with a turn on an agent now.
func (m *Manager) On(agent string) (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.chats {
		if c.Turn != nil && c.Turn.Agent == agent {
			out = append(out, c.Owner)
		}
	}
	return out
}
