package devpods

import "sync"

// Event is one for the streams of a chat's owner.
type Event struct {
	Name string
	Data any
}

// hub hands the broker's events to the open streams of a chat.
type hub struct {
	mu   sync.Mutex
	subs map[string]map[*Sub]bool
}

// Sub is one stream's events. More has a value when Take has some.
type Sub struct {
	More chan struct{}
	mu   sync.Mutex
	has  []Event
}

func (s *Sub) Take() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.has
	s.has = nil
	return out
}

func (s *Sub) add(e Event) {
	s.mu.Lock()
	s.has = append(s.has, e)
	s.mu.Unlock()
	select {
	case s.More <- struct{}{}:
	default:
	}
}

// Watch gives the events of a chat until stop is called.
func (m *Manager) Watch(chat string) (s *Sub, stop func()) {
	s = &Sub{More: make(chan struct{}, 1)}
	h := &m.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[string]map[*Sub]bool{}
	}
	if h.subs[chat] == nil {
		h.subs[chat] = map[*Sub]bool{}
	}
	h.subs[chat][s] = true
	return s, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if delete(h.subs[chat], s); len(h.subs[chat]) == 0 {
			delete(h.subs, chat)
		}
	}
}

// Notify is the broker's.
func (m *Manager) Notify(chat, event string, data any) {
	m.hub.mu.Lock()
	defer m.hub.mu.Unlock()
	for s := range m.hub.subs[chat] {
		s.add(Event{event, data})
	}
}
