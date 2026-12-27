package daemon

import (
	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
)

// AgentWatch has the readers of the agents' sessions, for who watches them.
func (f *Fleet) AgentWatch() *agentwatch.Manager {
	f.watchOnce.Do(func() {
		f.watching = &agentwatch.Manager{Log: f.Log, Source: f.watchSource, Mask: func() (func(string) string, error) {
			r, err := f.secretRedactor()
			if err != nil { // with one unread, it could be shown
				return nil, err
			}
			return r.Redact, nil
		}}
	})
	return f.watching
}

func (f *Fleet) watchSource(slot string) (agentwatch.Source, string) {
	w, ok := f.cfg.Worker(slot)
	if !ok {
		return nil, ""
	}
	s, _ := f.box(slot).(agentwatch.Source)
	if s == nil {
		return nil, ""
	}
	return s, w.Host
}

// ChatsOn are the logins whose chat's turn runs in an agent's container now.
func (f *Fleet) ChatsOn(agent string) []string {
	if f.chats == nil {
		return nil
	}
	return f.chats.On(agent)
}
