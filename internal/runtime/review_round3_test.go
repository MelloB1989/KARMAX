package runtime

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/webhook"
	"go.uber.org/zap"
)

// hookSender counts the turns that hold each body. The turn a gate is set for
// waits on it, or on being stopped.
type hookSender struct {
	mu    sync.Mutex
	turns []string
	in    chan struct{}
	gate  chan struct{}
}

func (s *hookSender) Send(ctx context.Context, _, _, text string) (agent.HarnessTurn, error) {
	s.mu.Lock()
	s.turns = append(s.turns, text)
	gate := s.gate
	s.mu.Unlock()
	s.in <- struct{}{}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			agent.LateReplyFrom(ctx)(agent.HarnessTurn{Available: true, Text: "Let me look at the", Failed: true})
			return agent.HarnessTurn{}, ctx.Err()
		}
	}
	return agent.HarnessTurn{Available: true, Text: "ok"}, nil
}

func (s *hookSender) with(body string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.turns {
		if strings.Contains(p, body) {
			n++
		}
	}
	return n
}

// A webhook sent again without an id, on a path that opted in, while its turn
// runs, while the agent stops, while it is down and after it is up again: over
// the real webhook server, event log and router it is one event, run once, or
// once more by the next start when the stop cut it. Another body sent in
// between is never lost to it.
func TestReviewRound3AResendMeetsItsLane(t *testing.T) {
	for name, lanes := range map[string]string{"on": "1ns", "off": ""} {
		for _, stopped := range []bool{false, true} {
			t.Run(fmt.Sprintf("lanes %s, stopped %v", name, stopped), func(t *testing.T) {
				t.Setenv("KARMAX_COALESCE", lanes)
				rt := loopRuntime(t)
				rt.bus = bus.NewLog(rt.store, "", zap.NewNop())
				s := &hookSender{in: make(chan struct{}, 50), gate: make(chan struct{})}
				start := func(s *hookSender) *agent.Agent {
					rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
					a, err := rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"}, rt.memory.For("a", ""), nil, nil)
					must(t, err)
					a.SetHarnessBrain(agent.NewHarnessBrain(s, "agent:a", "orchestrator", nil))
					must(t, a.Start(t.Context()))
					return a
				}
				a := start(s)

				l, err := net.Listen("tcp", "127.0.0.1:0")
				must(t, err)
				addr := l.Addr().String()
				l.Close()
				srv := webhook.New(addr, rt.bus, rt.store, zap.NewNop())
				must(t, srv.AddRoute(webhook.WebhookRoute{Path: "/once", AgentID: "a"}))
				srv.SameBodyOnce([]string{"/once"})
				go srv.Start(t.Context())
				post := func(body string) {
					t.Helper()
					for i := 0; ; i++ {
						res, err := http.Post("http://"+addr+"/once", "application/json", strings.NewReader(body))
						if err != nil {
							if i > 500 {
								t.Fatal(err)
							}
							time.Sleep(10 * time.Millisecond)
							continue
						}
						_, _ = io.Copy(io.Discard, res.Body)
						res.Body.Close()
						if res.StatusCode != http.StatusOK {
							t.Fatalf("%s: %d", body, res.StatusCode)
						}
						return
					}
				}
				// The router takes events until the agent goes down, and again after.
				route := func() context.CancelFunc {
					ctx, end := context.WithCancel(t.Context())
					rt.bus.Consume(ctx, bus.SubAgentRouter, []bus.EventKind{bus.EventWebhookFired},
						func(_ context.Context, e bus.Event) error { return rt.routeToAgent(e) })
					return end
				}
				end := route()

				const first, other = `{"n":"first-alpha"}`, `{"n":"other-bravo"}`
				post(first)
				select {
				case <-s.in:
				case <-time.After(20 * time.Second):
					t.Fatal("no turn")
				}
				post(first) // while its turn runs
				post(other)
				time.Sleep(200 * time.Millisecond)

				want := 1
				if stopped {
					want = 2 // the turn that was cut, and the one of the next start
					done := make(chan error, 1)
					go func() { done <- a.Stop() }()
					post(first) // while it stops
					must(t, <-done)
					post(first) // while it is down
					time.Sleep(300 * time.Millisecond)
					end()
					s.mu.Lock()
					s.gate = nil
					s.mu.Unlock()
					a = start(s)
					rt.resumeInterruptedTurns()
					end = route()
				} else {
					close(s.gate)
				}
				post(first) // after
				waitUntil(t, "the other body's turn", func() bool { return s.with("other-bravo") > 0 })
				waitUntil(t, "the turns of the first", func() bool { return s.with("first-alpha") >= want })
				post(first)
				time.Sleep(700 * time.Millisecond)
				end()
				t.Logf("first in %d turns, other in %d", s.with("first-alpha"), s.with("other-bravo"))
				if n := s.with("first-alpha"); n != want {
					t.Errorf("the first body was in %d turns, want %d", n, want)
				}
				if n := s.with("other-bravo"); n != 1 {
					t.Errorf("the other body was in %d turns, want 1", n)
				}
				if evs, err := rt.store.LogEventsAfter("", 0, []string{string(bus.EventWebhookFired)}, 20); err != nil || len(evs) != 2 {
					t.Errorf("%d events in the log, %v, want 2", len(evs), err)
				}
				_ = a.Stop()
				time.Sleep(100 * time.Millisecond)
			})
		}
	}
}
