package agentchat

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// A person ends the answer that is being written. The turn's state says so
// first, so that it holds over a restart of fleetd and no other try begins;
// then its process ends, and what it said until then is filed as its answer.
// The chat, its files and what waits in it stay.

// Stopper is a Host that can end one turn of a chat and nothing else.
type Stopper interface {
	// Stop returns once the turn does not run. One that does not run is no error.
	Stop(ctx context.Context, chat, turn string) error
}

const (
	stopWait  = 15 * time.Second // how long who stops waits to hear that it is done
	stopTries = time.Minute      // how long an agent that does not answer is asked to
)

// Stop ends the answer that a chat's agent is writing; false when there is
// none, or when it was whole by then.
func (m *Manager) Stop(ctx context.Context, id string, by who.Person, now time.Time) (bool, error) {
	m.mu.Lock()
	c := m.chats[id]
	if c == nil {
		m.mu.Unlock()
		return false, ledger.ErrNoChat
	}
	if c.Turn == nil {
		m.mu.Unlock()
		return false, nil
	}
	x, t := *c, *c.Turn
	x.Turn = &t
	if t.Stop == nil {
		t.Stop = &ledger.ChatStopped{By: by, At: now.UTC()}
		if err := m.save(x); err != nil {
			m.mu.Unlock()
			return false, err
		}
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	err := m.halt(ctx, x)
	switch {
	case err != nil:
		m.Log("chat %s: its turn on %s was not stopped, and is asked again: %v", id, t.Agent, err)
	case !t.Live: // nothing was said yet; a start that is on its way sees that it is over
		m.turnNow(x, func(x *Chat) []ledger.ChatMessage { return cut(x, *x.Turn, "", nil, false, now) })
	}
	m.wake()
	for {
		changed := m.Changed()
		if c, _ := m.Get(id); c.Turn == nil || c.Turn.key() != t.key() {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return true, nil // it goes on by itself
		}
	}
	ms, err := m.DB.ChatMessages(id, t.Upto, page)
	if err != nil {
		return false, err
	}
	for _, y := range ms {
		if y.Role == fleetapi.TurnAssistant {
			return y.More.Stopped != nil, nil
		}
	}
	return true, nil
}

// halt ends the process of c's turn.
func (m *Manager) halt(ctx context.Context, c Chat) error {
	h := m.Host(c.Turn.Agent)
	if h == nil {
		return nil
	}
	s, ok := h.(Stopper)
	if !ok {
		return errors.New("its host cannot stop a turn")
	}
	ctx, cancel := context.WithTimeout(ctx, stopWait)
	defer cancel()
	return s.Stop(ctx, c.ID, c.Turn.ID)
}

// stopped files what a turn that is to end said until then.
func (m *Manager) stopped(ctx context.Context, c Chat) {
	text, use := "", false
	var did []fleetapi.ToolCallWhole
	if err := m.halt(ctx, c); err != nil {
		if ctx.Err() != nil || time.Since(c.Turn.Stop.At) < stopTries {
			return // asked again
		}
		m.Log("chat %s: its turn on %s was stopped, and may still run: %v", c.ID, c.Turn.Agent, err)
	} else if text, did, use = m.saidBy(ctx, c); use && c.Keep > 0 {
		use = m.keepSession(ctx, c, c.Turn.Agent, c.Turn.Session)
		defer m.dropOld(c.ID)
	}
	if ctx.Err() != nil {
		return
	}
	m.turnNow(c, func(x *Chat) []ledger.ChatMessage { return cut(x, *x.Turn, text, did, use, time.Now()) })
	m.podBackup(ctx, c)
}

// saidBy is all that a turn which is over said and did, and whether the chat can go on from its session.
func (m *Manager) saidBy(ctx context.Context, c Chat) (text string, did []fleetapi.ToolCallWhole, use bool) {
	r := m.turnRead(ctx, c, 30*time.Second)
	if r == nil {
		return "", nil, false
	}
	if p, ok := m.Host(c.Turn.Agent).(PoolHost); ok { // one that was stopped at once has none, or an empty one
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		b, err := p.Session(sctx, c.ID, c.Turn.Session)
		use = err == nil && bytes.Contains(b, []byte(`"type":"assistant"`))
	}
	return r.said(), r.did(true), use || c.Turn.Agent == PodAgent // whether it has one is seen as the next turn starts
}

// said is all the words of a turn that is over. The end of the last ones goes
// where a key could begin there: the rest of it was never written.
func (r *reader) said() string {
	last := r.text
	if last != "" {
		last = last[:max(0, r.had.safe(r.from+last)-len(r.from))]
		last = last[:keys(r.keys).safe(last)]
	}
	return r.with(last)
}

// whole is all the words of a turn that ended by itself, in order.
func (r *reader) whole() string { return r.with(r.text) }

func (r *reader) with(last string) string {
	all := r.gone
	if strings.TrimSpace(last) != "" {
		all = append(all[:len(all):len(all)], last)
	}
	return strings.TrimSpace(strings.ToValidUTF8(strings.Join(all, "\n\n"), ""))
}

// cut has a chat go on after a turn that was stopped: from its session, else from what was said.
func cut(x *Chat, t running, text string, did []fleetapi.ToolCallWhole, use bool, now time.Time) []ledger.ChatMessage {
	x.Agent, x.Answered, x.Session, x.On = t.Agent, t.Upto, "", ""
	if use {
		x.Session, x.On = t.Session, t.Agent
	}
	x.Turn, x.Tries, x.Moves, x.Fresh, x.Last, x.Since, x.After = nil, 0, 0, false, now.UTC(), now.UTC(), time.Time{}
	return []ledger.ChatMessage{{Role: fleetapi.TurnAssistant, Text: cmp.Or(text, fleetapi.ChatStoppedText), At: now, More: ledger.ChatMore{Stopped: t.Stop, Calls: did}}}
}

// stopScript ends the turn that holds its lock, first in a way that has Claude Code write its session.
const stopScript = `d="$1/$2"; l="$d/turns/$3.lock"
[ -e "$d/turns/$3.started" ] || exit 0
flock -n "$l" true && exit 0
uid=$(stat -c %u "$d/home") || exit 1
[ "$uid" -gt "$4" ] || { echo "the folder is not a chat's" >&2; exit 1; }
pkill -TERM -U "$uid"
flock -w 3 "$l" true && exit 0
pkill -KILL -U "$uid"
flock -w 5 "$l" true || { echo "it does not end" >&2; exit 1; }
`

// Stop is Stopper's.
func (h Container) Stop(ctx context.Context, chat, turn string) error {
	_, err := h.sh(ctx, nil, stopScript, chat, turn, strconv.Itoa(firstUID))
	return err
}
