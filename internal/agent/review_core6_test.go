package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// stallsFirst promises and calls nothing, so the turn asks it again; origins is
// the request that a delegation started in each of the two calls would serve.
type stallsFirst struct {
	mu      sync.Mutex
	a       *Agent
	prompts []string
	origins []string
}

func (s *stallsFirst) Send(ctx context.Context, _, _, p string) (HarnessTurn, error) {
	if p == laneProbePrompt {
		return HarnessTurn{Available: true, Text: "OK"}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, p)
	s.origins = append(s.origins, reviewOrigin(s.a, FromSession(context.Background(), ctx)))
	if len(s.origins) == 1 {
		return HarnessTurn{Available: true, Text: "On it."}, nil
	}
	return HarnessTurn{Available: true, Text: "Started in the background."}, nil
}

// The second call of a turn, which tells the model to delegate now, is still the
// turn of the same request: what it starts must report to the chat that asked.
func TestReviewTheNudgedCallStillServesItsRequest(t *testing.T) {
	r := laneAgent(t, "0s", (&heard{}).listen)
	t.Cleanup(func() { _ = r.a.Stop(); r.a.laneSet().wait(5 * time.Second) })
	r.a.SetTaskOwner(&fakeOwner{})
	s := &stallsFirst{a: r.a}
	r.a.SetHarnessBrain(NewHarnessBrain(s, "k", "agent", nil))
	evt := says(operatorChat, "research the figures for the Northwind deck")
	if err := r.a.Send(evt); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		n := len(s.origins)
		s.mu.Unlock()
		if n >= 2 {
			break
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.origins) < 2 || !strings.Contains(s.prompts[1], "ACTUALLY DO IT") {
		t.Fatalf("the turn was not asked again: %d calls", len(s.origins))
	}
	t.Logf("event %s, origins %q", evt.ID, s.origins)
	if s.origins[0] != evt.ID || s.origins[1] != evt.ID {
		t.Errorf("origins = %q, want %s both times", s.origins, evt.ID)
	}
}
