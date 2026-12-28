package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// What a session answers with (fleetapi.ChatSettings), as the list and the
// stream give it. Switching is not here.

// chatSetter is a desk that knows what a session's Claude Code runs with; May is not its to say.
type chatSetter interface {
	Settings(ctx context.Context, user, claude string) (fleetapi.ChatSettings, error)
}

// agentSetter is agentchat's Manager, once it knows a chat's settings.
type agentSetter interface {
	Settings(chat string) (now fleetapi.ChatSettings, ok bool)
}

// maySet is what c may switch a chat with an agent to, nil for nothing.
func (a agentChats) maySet(c *Caller, m *agentchat.Manager, x agentchat.Chat) *fleetapi.ChatMay {
	if m.MaySet == nil || !strings.EqualFold(x.Owner, c.Login) {
		return nil
	}
	return m.MaySet(x, m.Known(x)) // as each turn asks: what is offered is what runs
}

// settings is what a chat with an agent answers with, as c may see it.
func (a agentChats) settings(c *Caller, m *agentchat.Manager, x agentchat.Chat) *fleetapi.ChatSettings {
	from, ok := any(m).(agentSetter)
	if !ok {
		return nil
	}
	now, ok := from.Settings(x.ID)
	if !ok {
		return nil
	}
	now.May = a.maySet(c, m, x)
	return &now
}

// deskSettings is what a session of the desk's runs with, nil when that is not known.
func deskSettings(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) (*fleetapi.ChatSettings, error) {
	from, ok := deskAs[chatSetter](d)
	if !ok || s.Claude == "" {
		return nil, nil
	}
	now, err := from.Settings(ctx, s.User, s.Claude)
	if err != nil {
		return nil, err
	}
	now.May = nil
	return &now, nil
}

// settingsEvery is how often an open stream reads a desk session's settings when nothing else says that they changed.
const settingsEvery = 5 * time.Second

// streamSettings is what a session answers with, as one stream tells it.
type streamSettings struct {
	now  *fleetapi.ChatSettings // as last read, without May
	told string                 // the event last sent
	next time.Time
	read chan settingsRead
	bad  bool // the last read failed, and the log says so
}

type settingsRead struct {
	now *fleetapi.ChatSettings
	err error
}

// look has the settings be read anew when it is time, or at once with soon. It never waits: the read may be a sudo.
func (t *streamSettings) look(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, soon bool) {
	if soon {
		t.next = time.Time{}
	}
	select {
	case got := <-t.read:
		t.read = nil
		if got.err == nil {
			t.now = got.now
		} else if !t.bad {
			chatLog("chat: stream of %s: its settings: %v", s.Name, got.err)
		}
		t.bad = got.err != nil
	default:
	}
	if _, ok := deskAs[chatSetter](d); !ok || t.read != nil || time.Now().Before(t.next) {
		return
	}
	t.next, t.read = time.Now().Add(settingsEvery), make(chan settingsRead, 1)
	go func(to chan<- settingsRead) {
		var now *fleetapi.ChatSettings
		err := panics.Caught("chat: settings of "+s.Name, chatLog, func() (err error) {
			now, err = deskSettings(ctx, d, s)
			return err
		})
		to <- settingsRead{now, err}
	}(t.read)
}

// tellAll sends them when they changed, to whoever may switch nothing too.
func (t *streamSettings) tellAll(e *events) error {
	if t.now == nil {
		return nil
	}
	b, err := json.Marshal(t.now)
	if err != nil || string(b) == t.told {
		return err
	}
	t.told = string(b)
	return e.send(fleetapi.EventSettings, "", t.now)
}

// tell sends them when they, or what the caller may switch, changed; nothing to one who may not switch.
func (t *streamSettings) tell(e *events, may *fleetapi.ChatMay) error {
	if t.now == nil || may == nil {
		t.told = ""
		return nil
	}
	v := *t.now
	v.May = may
	b, err := json.Marshal(v)
	if err != nil || string(b) == t.told {
		return err
	}
	t.told = string(b)
	return e.send(fleetapi.EventSettings, "", v)
}
