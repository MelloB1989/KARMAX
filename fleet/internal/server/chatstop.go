package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// POST …/stop ends the answer that is being written, in both kinds of chat.

// chatStopper is a desk that can stop a session's turn (desk.Manager.Stop).
type chatStopper interface {
	Stop(ctx context.Context, name string, may func() (undo func(), err error)) (bool, error)
}

func chatStopRoute(handle func(string, func(http.ResponseWriter, *http.Request, chatRights) (any, error)), d ChatDesk, writes *held, queue *ChatQueue) {
	handle("POST "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatStop, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatSend)
		if err != nil {
			return nil, err
		}
		leave, err := writes.enter(c.login, "writes")
		if err != nil {
			return nil, err
		}
		defer leave()
		stop, ok := d.(chatStopper)
		if !ok {
			return nil, conflict{errors.New("this session cannot be stopped from here")}
		}
		did, err := stop.Stop(r.Context(), s.Name, func() (func(), error) {
			c, err := chatNow(r)
			if err == nil {
				err = c.may(custom.ChatSend, s)
			}
			if err != nil {
				return nil, err
			}
			return queue.stops(s, c.who), nil
		})
		if err != nil {
			return nil, err
		}
		if did {
			chatLog("chat: %q stopped the answer of session %s", c.login, s.Name)
		}
		return fleetapi.ChatStop{OK: true, Stopped: did}, nil
	})
}

// stops notes that by is about to stop s: the transcript says that it was stopped, and not by whom.
func (q *ChatQueue) stops(s fleetapi.DeskSession, by who.Person) (undo func()) {
	if q == nil {
		return func() {}
	}
	back, err := q.DB.Stopped(s.Name, deskAt(s).Of, by, time.Now())
	if err != nil {
		q.logf("who stopped %s: %v", s.Name, err)
		return func() {}
	}
	return func() {
		if err := back(); err != nil {
			q.logf("who stopped %s: %v", s.Name, err)
		}
	}
}

// stopper is who stopped s when its transcript says that it was, nil when nobody did over this API.
func (q *ChatQueue) stopper(s fleetapi.DeskSession, at time.Time) *fleetapi.ChatStopped {
	p, err := q.DB.StoppedBy(s.Name, deskAt(s).Of, at)
	if err != nil {
		q.logf("who stopped %s: %v", s.Name, err)
	}
	if p == nil {
		return nil
	}
	return &fleetapi.ChatStopped{By: chatBy(p), At: at}
}

// stop is POST …/stop of a chat with an agent.
func (a agentChats) stop(r *http.Request, m *agentchat.Manager) (any, error) {
	leave, err := agentWrites.enter(callerOf(r).Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	c, x, err := a.find(r, m)
	if err != nil {
		return nil, err
	}
	did, err := m.Stop(r.Context(), x.ID, c.Person, time.Now())
	if err != nil {
		return nil, err
	}
	if did {
		chatLog("chat: %q stopped the answer of %s", c.Login, x.ID)
	}
	return fleetapi.ChatStop{OK: true, Stopped: did}, nil
}

func stoppedOf(s *ledger.ChatStopped) *fleetapi.ChatStopped {
	if s == nil {
		return nil
	}
	return &fleetapi.ChatStopped{By: chatBy(&s.By), At: s.At}
}
