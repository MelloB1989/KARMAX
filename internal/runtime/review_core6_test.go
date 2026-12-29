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

// A request task's own round starts a delegation and ends. The result must wake
// the task, for its request's chat is waiting.
func TestReviewARequestTasksOwnDelegationComesBackToIt(t *testing.T) {
	for _, c := range []struct {
		status string
		during bool // the result comes while the round is still running
	}{{"working", false}, {"blocked", false}, {"working", true}, {"blocked", true}} {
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
			taken := rt.delegationToTask(evt)
			if c.during {
				endRound()
			}
			got, _, _ := rt.store.GetTask(task.ID)
			t.Logf("origin=%q taken=%v status=%s next=%v said=%q", origin, taken, got.Status, got.NextActionAt, said)
			if !taken || !strings.Contains(got.Progress, "the-figures-are-ready") {
				t.Errorf("the result did not come back to the task Asha waits for")
			}
			if due, err := rt.store.DueTasks(time.Now(), 5); err != nil || len(due) != 1 || due[0].ID != task.ID {
				t.Errorf("due now: %+v (%v), want Asha's task", due, err)
			}
			if c.during && status == "blocked" && len(said) > 0 {
				t.Errorf("Asha was asked for something before the task read the result: %q", said)
			}
		})
	}
}
