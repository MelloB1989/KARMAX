package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// lastSaid are sessions' last words and settings as last read, by Claude Code session.
type lastSaid struct {
	mu     sync.Mutex
	m      map[string]lastAt
	forgot atomic.Uint64 // times that forget was called: an open stream reads anew then
}

type lastAt struct {
	last     *fleetapi.ChatLast
	settings *fleetapi.ChatSettings
	when     lastWhen
	at       time.Time
}

// lastWhen is what a session was doing as it was read: once that is another, it has said something since.
type lastWhen struct {
	status string
	asked  int64
}

func whenOf(s fleetapi.DeskSession) lastWhen { return lastWhen{chatStatus(s), s.AskedAt.UnixNano()} }

// get is what was last read of s, and whether it still holds.
func (l *lastSaid) get(s fleetapi.DeskSession) (lastAt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	x, ok := l.m[s.Claude]
	return x, ok && x.when == whenOf(s) && time.Since(x.at) < lastFor
}

func (l *lastSaid) put(s fleetapi.DeskSession, last *fleetapi.ChatLast, set *fleetapi.ChatSettings) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m == nil || len(l.m) > 1000 {
		l.m = map[string]lastAt{}
	}
	l.m[s.Claude] = lastAt{last, set, whenOf(s), time.Now()}
}

// forget has a session be read anew at the next list: for whoever just changed something of it.
func (l *lastSaid) forget(claude string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, claude)
	l.forgot.Add(1)
}

// read has the last words of ss be known, and is which of them ask a question, as far as both can be read in time.
func (l *lastSaid) read(ctx context.Context, d ChatDesk, ss []fleetapi.DeskSession) (question []bool) {
	question = make([]bool, len(ss))
	e, ok := d.(chatEnder)
	ctx, cancel := context.WithTimeout(ctx, lastFor)
	defer cancel()
	free := make(chan struct{}, lastReaders)
	var wg sync.WaitGroup
	for i, s := range ss {
		_, known := l.get(s)
		known = known || !ok
		if s.Claude == "" || known && chatStatus(s) != fleetapi.ChatAsking {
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
				q, err := chatQuestion(ctx, d, s)
				question[i] = q != nil
				if err != nil || known {
					return err
				}
				b, err := e.TranscriptEnd(ctx, s.User, s.Claude, lastBytes)
				if err != nil {
					return err
				}
				var last *fleetapi.ChatLast
				for len(b) > 0 {
					ms, used := chatMessagesAs(b, 0, deskSeen(ctx, d, s))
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
				set, err := deskSettings(ctx, d, s)
				l.put(s, last, set)
				return err
			})
		}()
	}
	wg.Wait()
	return question
}

// sessions are the desk's sessions ss as c sees them.
func (a agentChats) sessions(ctx context.Context, d ChatDesk, c chatRights, ss ...fleetapi.DeskSession) []fleetapi.ChatSession {
	question := a.last.read(ctx, d, ss)
	spaces := map[string]*fleetapi.ChatWorkspace{}
	if l, err := d.Changes(ctx, "", 0); err == nil {
		for _, w := range l.Workspaces {
			spaces[w.ID] = &fleetapi.ChatWorkspace{ID: w.ID, Name: w.Name, Order: w.Order}
		}
	}
	out := make([]fleetapi.ChatSession, 0, len(ss))
	for i, s := range ss {
		v := chatView(s)
		switch v.Project = ledProject(s); {
		case v.Project != "":
			v.Kind = fleetapi.KindLead
		case s.Owner != "" && strings.HasPrefix(s.Name, "chat-"): // desk.create gives nobody such a name
			v.Kind = fleetapi.KindChat
		default:
			v.Kind = fleetapi.KindDesk
		}
		if v.Kind != fleetapi.KindChat {
			v.Workspace = spaces[s.Workspace]
		}
		x, _ := a.last.get(s)
		v.Last, v.Question, v.Can = x.last, question[i], c.can(s)
		if x.settings != nil {
			set := *x.settings // the cached one is everybody's
			set.May = c.maySet(d, s)
			v.Settings = &set
		}
		out = append(out, v)
	}
	return out
}

// kind is a chat with an agent as the list has it for c.
func (a agentChats) kind(c *Caller, m *agentchat.Manager, x agentchat.Chat) fleetapi.ChatSession {
	v := a.view(m, x)
	v.Kind, v.Settings = fleetapi.KindAgent, a.settings(c, m, x)
	if a.maySteer(c, m, x) != nil {
		v.Can = slices.DeleteFunc(v.Can, func(can string) bool {
			return can == fleetapi.CanSend || can == fleetapi.CanAnswer || can == fleetapi.CanStop
		})
	}
	if y, err := m.LastMessage(v.ID); err == nil && y.Role != "" {
		v.Last = lastWords(fleetapi.ChatMessage{Role: y.Role, Text: y.Text, Time: y.At})
	}
	return v
}

// unread puts into ss how many answers c has not read, where that is known.
func (a agentChats) unread(c *Caller, m *agentchat.Manager, ss []fleetapi.ChatSession) error {
	n, err := m.DB.ChatUnread(c.Login)
	if err != nil {
		return err
	}
	for i := range ss {
		if u, ok := n[ss[i].ID]; ok {
			ss[i].Unread = &u
		}
	}
	return nil
}

// listOrder sorts a list as ?order= has it: newest has the last spoken in first.
func listOrder(r *http.Request, ss []fleetapi.ChatSession) error {
	switch r.URL.Query().Get("order") {
	case "":
		return nil
	case "newest":
		when := func(s fleetapi.ChatSession) time.Time {
			if s.Last != nil && !s.Last.Time.IsZero() {
				return s.Last.Time
			}
			return s.Created
		}
		slices.SortStableFunc(ss, func(a, b fleetapi.ChatSession) int { return when(b).Compare(when(a)) })
		return nil
	}
	return badRequest{errors.New("order: want newest, or none")}
}

// chatSeen are the chat sessions of ss that c may see.
func chatSeen(c chatRights, ss []fleetapi.DeskSession) []fleetapi.DeskSession {
	return slices.DeleteFunc(slices.Clone(ss), func(s fleetapi.DeskSession) bool { return !isChat(s) || c.may("chat.view", s) != nil })
}
