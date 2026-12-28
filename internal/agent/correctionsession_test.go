package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
)

// keyedSender keeps one conversation for each session key, as the runtime's
// sender with KARMAX_MEMORY_SCOPES=on does.
type keyedSender struct {
	mu    sync.Mutex
	talks map[string][]string
	order []string
}

func (k *keyedSender) Send(ctx context.Context, key, _, text string) (HarnessTurn, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	key = circle.SessionKeyFor(key, memory.AskerFrom(ctx))
	before := strings.Join(k.talks[key], " | ")
	k.talks[key] = append(k.talks[key], text)
	k.order = append(k.order, key)
	if strings.Contains(text, "you called NO tool") {
		if strings.Contains(before, "PARCEL") {
			return HarnessTurn{Available: true, Text: "PARCEL 77, code 4411"}, nil
		}
		return HarnessTurn{Available: true, Text: "I need the address of dana."}, nil
	}
	return HarnessTurn{Available: true, Text: "I've sent it."}, nil
}

// A turn that says it acted and did not is asked once more, in the session that
// it runs in: another one never saw the request, and what that one says would
// be the answer.
func TestTheCorrectionGoesOnInTheTurnsSession(t *testing.T) {
	const chat = "op-1"
	r := newR10(t, "openai", nil)
	s := &keyedSender{talks: map[string][]string{}}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "agent:a", "agent", nil))
	r.start()
	body := map[string]any{"body": "PARCEL 77 for Bob, code 4411", "content": "PARCEL 77 for Bob, code 4411"}
	if err := r.a.Send(bus.NewEvent(bus.EventWebhookFired, "a", body)); err != nil {
		t.Fatal(err)
	}
	calls := func() []string { s.mu.Lock(); defer s.mu.Unlock(); return append([]string(nil), s.order...) }
	if !r10Wait(5*time.Second, func() bool { return len(calls()) > 0 }) {
		t.Fatal("the first event was not answered")
	}
	if err := r.say(chat, "e-"+chat, "please send the invoice to dana"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(5*time.Second, func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.sent) > 0 }) {
		t.Fatalf("%s: no answer", chat)
	}
	order := calls()
	if n := len(order); n < 3 || order[n-1] != order[n-2] {
		t.Errorf("%s: the turn and its correction went to %q", chat, order)
	}
	r.mu.Lock()
	if sent := strings.Join(r.sent, " "); strings.Contains(sent, "4411") {
		t.Errorf("%s: was sent what another event said: %q", chat, sent)
	}
	r.mu.Unlock()
}
