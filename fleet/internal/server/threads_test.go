package server

import (
	"fmt"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type threadsFake struct {
	*fake
	ProjectOps
}

func (f threadsFake) Threads(q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
	f.calls = append(f.calls, fmt.Sprintf("threads project=%s agent=%s", q.Project, q.Agent))
	return nil, nil
}

// An agent reads the threads it sent or was sent, the operator any.
func TestAnAgentReadsItsOwnThreads(t *testing.T) {
	t.Parallel()
	f, _ := setup(t)
	h := Handler(threadsFake{fake: f}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	for _, c := range []struct {
		path, agent, want string
		code              int
	}{
		{"/v1/threads?project=shop", "agent-03", "threads project=shop agent=agent-03", 200},
		{"/v1/threads?agent=agent-03", "agent-03", "threads project= agent=agent-03", 200},
		{"/v1/threads?agent=agent-05", "agent-03", "", 403},
		{"/v1/threads", "", "", 403},
	} {
		f.calls = nil
		var code int
		if c.agent == "" {
			code = do(t, h, "GET", c.path, "relay", "").Code
		} else {
			code = ado(t, h, "GET", c.path, c.agent, "").StatusCode
		}
		if code != c.code || c.want != "" && (len(f.calls) != 1 || f.calls[0] != c.want) || c.want == "" && len(f.calls) > 0 {
			t.Errorf("%s as %q: %d %v", c.path, c.agent, code, f.calls)
		}
	}
	f.calls = nil
	if rec := do(t, h, "GET", "/v1/threads?agent=agent-05", "full", ""); rec.Code != 200 || len(f.calls) != 1 || f.calls[0] != "threads project= agent=agent-05" {
		t.Errorf("the operator: %d %v", rec.Code, f.calls)
	}
}
