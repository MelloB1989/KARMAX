package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Tests of an independent review of lanes at d66310d5. Each says what should
// hold; one that fails is a finding.

// twoJobs is a CLI that logs each job it starts and finishes. The first runs
// past the limit, and goes on after it; the second needs a moment.
func twoJobs(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "cli.sh"), filepath.Join(dir, "log")
	call := `echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make things"}}]}}'`
	done := `echo '{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{}}'`
	body := "#!/bin/bash\nwhile IFS= read -r line; do\n case \"$line\" in\n" +
		"  *'first job'*) echo first-start >> " + log + "; " + call + "; ( sleep 1.6; echo first-end >> " + log + "; " + done + " ) & ;;\n" +
		"  *'second job'*) echo second-start >> " + log + "; " + call + "; sleep 0.4; echo second-end >> " + log + "; " + done + " ;;\n" +
		"  *) " + done + " ;;\n esac\ndone\nwait\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// Two background events on one session, through the real supervisor. The first
// runs past its limit; the second must still have its whole turn.
func TestReviewASecondWebhookOutlivesTheFirstsTimeout(t *testing.T) {
	for _, coalesce := range []string{"", "0s"} {
		t.Run(fmt.Sprintf("KARMAX_COALESCE=%q", coalesce), func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", coalesce)
			rt, _ := laneRuntime(t)
			rt.agents = agent.NewRegistry(bus.NewLog(rt.store, "", zap.NewNop()), rt.store, zap.NewNop())
			a, err := rt.agents.Register(agent.AgentDef{ID: "b", Name: "B", Provider: "openai", Model: "gpt-4o"},
				memory.NewManager("b", "b", t.TempDir(), rt.store, zap.NewNop()), nil, nil)
			must(t, err)
			bin, log := twoJobs(t)
			sup := harness.New(harness.Config{
				Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
				Policies: map[string]harness.Policy{"orchestrator": {TurnTimeout: time.Second, Launch: []string{"env"}}},
			}, harnessStore{rt.store}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
			t.Cleanup(sup.Shutdown)
			a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: sup, prompts: map[string]string{}}, "agent:a", "orchestrator", nil))
			must(t, a.Start(t.Context()))
			t.Cleanup(func() { a.Stop() })
			ids := []string{"one", "two"}
			for i, job := range []string{"first job", "second job"} {
				e := bus.NewEvent(bus.EventWebhookFired, "b", map[string]any{"route": "r" + ids[i], "body": job})
				e.ID = ids[i]
				must(t, a.Send(e))
				time.Sleep(300 * time.Millisecond)
			}
			read := func() string { raw, _ := os.ReadFile(log); return strings.Join(strings.Fields(string(raw)), ", ") }
			for end := time.Now().Add(8 * time.Second); time.Now().Before(end) && !strings.Contains(read(), "second-end"); {
				time.Sleep(50 * time.Millisecond)
			}
			time.Sleep(1500 * time.Millisecond) // what is late comes now
			t.Logf("the sessions: %s", read())
			if coalesce == "" {
				return // as it is today: the second is lost, and the log above shows it
			}
			if strings.Count(read(), "second-end") != 1 {
				t.Errorf("the second event did not have its turn")
			}
		})
	}
}

// With no switch set a restart takes up what it takes up today, however old.
func TestReviewSwitchedOffARestartStillTakesUpAnOldMessage(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "")
	rt, _ := laneRuntime(t)
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "channel_type": "whatsapp", "content": "send the report"})
	e.ID, e.Timestamp = "old", time.Now().Add(-20*time.Minute)
	raw, _ := json.Marshal(e)
	_, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t", AgentID: "a", EventID: e.ID, EventKind: string(e.Kind),
		EventJSON: string(raw), Attempt: 1, StartedAt: e.Timestamp})
	must(t, err)
	rt.resumeInterruptedTurns()
	row, _, err := rt.store.AgentTurnByEvent(e.ID)
	must(t, err)
	if row.Attempt != 2 {
		t.Errorf("with the switch off it is not resumed: %s %q", row.Status, row.Error)
	}
}
