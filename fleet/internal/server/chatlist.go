package server

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// What a list of chat sessions says of each beyond its record: its kind, its
// last words, and what the caller may do.

const (
	lastBytes   = 256 << 10       // of a transcript's end, where the last words are looked for
	lastFor     = 2 * time.Second // how long last words are not read again, and how long a list waits for them
	lastReaders = 4
)

// chatEnder is a desk that reads the end of a transcript.
type chatEnder interface {
	TranscriptEnd(ctx context.Context, user, id string, limit int) ([]byte, error)
}

// lastSaid are sessions' last words as last read, by Claude Code session.
type lastSaid struct {
	mu sync.Mutex
	m  map[string]lastAt
}

type lastAt struct {
	last *fleetapi.ChatLast
	at   time.Time
}

func (l *lastSaid) get(claude string) (lastAt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	x, ok := l.m[claude]
	return x, ok && time.Since(x.at) < lastFor
}

func (l *lastSaid) put(claude string, last *fleetapi.ChatLast) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil || len(l.m) > 1000 {
		l.m = map[string]lastAt{}
	}
	l.m[claude] = lastAt{last, time.Now()}
}

// read has the last words of ss be known, as far as they can be read in time.
func (l *lastSaid) read(ctx context.Context, d ChatDesk, ss []fleetapi.DeskSession) {
	e, ok := d.(chatEnder)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lastFor)
	defer cancel()
	free := make(chan struct{}, lastReaders)
	var wg sync.WaitGroup
	for _, s := range ss {
		if _, ok := l.get(s.Claude); ok || s.Claude == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = panics.Caught("chat: last words of "+s.Name, chatLog, func() error {
				select {
				case free <- struct{}{}:
				case <-ctx.Done():
					return nil
				}
				defer func() { <-free }()
				b, err := e.TranscriptEnd(ctx, s.User, s.Claude, lastBytes)
				if err != nil {
					return err
				}
				var last *fleetapi.ChatLast
				for len(b) > 0 {
					ms, used := chatMessages(b, 0)
					for _, m := range ms {
						if m.Role != fleetapi.TurnTool {
							last = lastWords(m)
						}
					}
					if used == 0 {
						break
					}
					b = b[used:]
				}
				l.put(s.Claude, last)
				return nil
			})
		}()
	}
	wg.Wait()
}

// sessions are the desk's sessions ss as c sees them.
func (a agentChats) sessions(ctx context.Context, d ChatDesk, c chatRights, ss ...fleetapi.DeskSession) []fleetapi.ChatSession {
	leads := map[string]string{}
	if p, err := opsAs[ProjectOps](a.ops); err == nil {
		list, _ := p.ProjectList(false)
		for _, x := range list {
			if x.Lead != "" {
				leads[x.Lead] = x.ID
			}
		}
	}
	a.last.read(ctx, d, ss)
	out := make([]fleetapi.ChatSession, 0, len(ss))
	for _, s := range ss {
		v := chatView(s)
		switch v.Project = leads[s.Name]; {
		case v.Project != "":
			v.Kind = fleetapi.KindLead
		case s.Owner != "":
			v.Kind = fleetapi.KindChat
		default:
			v.Kind = fleetapi.KindDesk
		}
		x, _ := a.last.get(s.Claude)
		v.Last, v.Question, v.Can = x.last, v.Status == fleetapi.ChatAsking, c.can(s)
		out = append(out, v)
	}
	return out
}

// kind adds to a chat with an agent what the list says of it.
func (a agentChats) kind(m *agentchat.Manager, v fleetapi.ChatSession) fleetapi.ChatSession {
	v.Kind = fleetapi.KindAgent
	if v.Status != fleetapi.ChatEnded {
		v.Can = []string{fleetapi.CanSend, fleetapi.CanEnd}
	}
	if y, err := m.LastMessage(v.ID); err == nil && y.Role != "" {
		v.Last = lastWords(fleetapi.ChatMessage{Role: y.Role, Text: y.Text, Time: y.At})
	}
	return v
}

// chatSeen are the chat sessions of ss that c may see.
func chatSeen(c chatRights, ss []fleetapi.DeskSession) []fleetapi.DeskSession {
	return slices.DeleteFunc(slices.Clone(ss), func(s fleetapi.DeskSession) bool { return !isChat(s) || c.may("chat.view", s) != nil })
}
