package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// What a request task's own delegation leads to when the task has ended, or waits
// for something else, by the time the result comes.
func TestReviewAResultAfterItsTaskEnded(t *testing.T) {
	for _, c := range []struct {
		status string
		during bool // the result comes while the round is still running
	}{{"done", false}, {"working", false}, {"blocked", false}, {"failed", true}} {
		status := c.status
		t.Run(fmt.Sprintf("%s, during the round %v", status, c.during), func(t *testing.T) {
			rt := sessionRuntime(t)
			envs, gate := t.TempDir(), filepath.Join(t.TempDir(), "go")
			script := "#!/bin/bash\ncase \" $* \" in *\" stream-json \"*) ;; *) echo the-figures-are-ready; exit 0;; esac\n" +
				"while IFS= read -r line; do\n" +
				"  /usr/bin/env > " + envs + "/env.part; /usr/bin/mv " + envs + "/env.part " + envs + "/env\n" +
				"  while [ ! -e " + gate + " ]; do /usr/bin/sleep 0.05; done\n" +
				"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"STATUS: " + status + "\\nREPORT: a background job is looking it up\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n"
			if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			var said []string
			rt.taskHooks.send = func(channel, target, text string) error { said = append(said, target+": "+text); return nil }
			b := bus.NewLog(rt.store, "test", zap.NewNop())
			rt.bus, rt.agents, rt.loopDefaultAgent = b, agent.NewRegistry(b, rt.store, zap.NewNop()), "a"
			a, err := rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"}, rt.memory.For("a", ""),
				[]tools.Tool{&builtin.ClaudeCodeTool{Store: rt.store, DataDir: rt.cfg.Karmax.DataDir}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			srv := api.New("127.0.0.1", 0, madeUpFull, madeUpSession, rt.agents, rt.store, nil, rt.memory, rt.cfg, zap.NewNop())
			srv.SetWorkerToken(madeUpWorker)
			srv.SetSessionSource(rt.turnSource, false)
			srv.SetSessionActor(rt.runActor)
			srv.SetSessionTurn(rt.sessionTurn)
			srv.SetSessionShown(rt.sessionShown)
			srv.SetSessionNotes(rt.sessionNotes)
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)
			rt.apiBaseURL = ts.URL
			rt.harness = rt.startHarness()
			t.Cleanup(rt.harness.Shutdown)

			if err := a.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Stop() })

			task, _, err := rt.store.TakeOverRequest(store.Task{RequestID: "req-asha", Title: "figures", Goal: "find the figures for Asha",
				AgentID: "a", ChannelID: "wa-1", Target: "asha"}, "out of time")
			if err != nil {
				t.Fatal(err)
			}
			journalledTurn(t, rt, "req-asha", bus.EventCommsMessage, map[string]any{"karmax_channel_id": "wa-1", "channel_id": "asha", "content": "find the figures"})
			over := make(chan struct{})
			go func() { defer close(over); rt.runTaskRound(t.Context(), task) }()
			waitUntil(t, "the round's session", func() bool { _, err := os.Stat(filepath.Join(envs, "env")); return err == nil })
			var token string
			for _, kv := range readEnv(t, envs) {
				if v, ok := strings.CutPrefix(kv, "KARMAX_API_TOKEN="); ok {
					token = v
				}
			}
			const prompt = "look the figures up"
			req, _ := http.NewRequest("POST", ts.URL+"/api/tools/claude_code.call?agent=a",
				strings.NewReader(`{"prompt":"`+prompt+`","background":true,"ephemeral":true}`))
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if !strings.Contains(string(body), `"ok":true`) {
				t.Fatalf("not started: %s", body)
			}
			endRound := func() {
				t.Helper()
				if err := os.WriteFile(gate, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				select {
				case <-over:
				case <-time.After(30 * time.Second):
					t.Fatal("the round never ended")
				}
			}
			if !c.during {
				endRound()
			}
			var id, origin, st, payload string
			waitUntil(t, "the delegation's end", func() bool {
				_ = rt.store.DB().QueryRow(`SELECT id, request_id, status FROM tasks WHERE goal = ?`, prompt).Scan(&id, &origin, &st)
				return st != "" && st != store.TaskDelegated
			})
			done := builtin.DelegationEventID(strings.TrimPrefix(id, "delegation-"))
			if err := rt.store.DB().QueryRow(`SELECT payload FROM event_log WHERE event_id = ?`, done).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			evt := bus.Event{ID: done, Kind: bus.EventDelegationDone, AgentID: "a"}
			if err := json.Unmarshal([]byte(payload), &evt.Payload); err != nil {
				t.Fatal(err)
			}
			if status == "working" { // the operator calls the work off
				if err := rt.store.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskFailed}); err != nil {
					t.Fatal(err)
				}
			}
			taken := rt.delegationToTask(evt)
			if c.during {
				endRound()
			}
			got, _, _ := rt.store.GetTask(task.ID)
			t.Logf("taken=%v status=%s target=%v where=%v said=%q", taken, got.Status, evt.Payload["origin_target"], evt.Payload["origin_where"], said)
			switch status {
			case "done", "working":
				if where, _ := evt.Payload["origin_where"].(string); !taken && where != "" {
					t.Errorf("the task is over, and a new turn is told that %v waits for this result", evt.Payload["origin_target"])
				}
			case "blocked":
				if due, _ := rt.store.DueTasks(time.Now(), 5); len(due) == 1 {
					rt.runTaskRound(t.Context(), due[0])
				}
				if len(said) != 1 {
					t.Errorf("asked %d times: %q", len(said), said)
				}
			case "failed":
				if len(said) > 0 && strings.Contains(got.Progress, "the-figures-are-ready") {
					t.Errorf("told of a failure with the result unread: %q", said)
				}
			}
		})
	}
}
