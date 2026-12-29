package runtime

import (
	"encoding/json"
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
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// A delegation the app's chat starts while the agent is on another request is
// the chat's own, and one the agent's session starts then is that request's. So
// it is with where a task reports: a private result never goes to the chat of
// another person whose request the agent happens to be on.
func TestWhatTheAppsChatStartsIsItsOwnRequests(t *testing.T) {
	rt := sessionRuntime(t)
	envs, gate := t.TempDir(), filepath.Join(t.TempDir(), "go")
	script := "#!/bin/bash\ncase \" $* \" in *\" stream-json \"*) ;; *) echo answered; exit 0;; esac\n" +
		"while IFS= read -r line; do\n" +
		"  d=" + envs + "/${KARMAX_WORK_ACTOR//[^a-z0-9]/_}; /usr/bin/mkdir -p $d; /usr/bin/env > $d/env.part; /usr/bin/mv $d/env.part $d/env\n" +
		"  while [ ! -e " + gate + " ]; do /usr/bin/sleep 0.05; done\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\ndone\n"
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	b := bus.NewLog(rt.store, "test", zap.NewNop())
	rt.bus, rt.agents, rt.loopDefaultAgent = b, agent.NewRegistry(b, rt.store, zap.NewNop()), "a"
	a, err := rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"}, rt.memory.For("a", ""),
		[]tools.Tool{&builtin.ClaudeCodeTool{Store: rt.store, DataDir: rt.cfg.Karmax.DataDir},
			&taskCreateTool{ref: &harnessRef{rt: rt}, agentID: "a"}}, nil)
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
	a.SetTaskOwner(&noOwner{})
	a.SetHarnessBrain(agent.NewHarnessBrain(harnessSenderFor{sup: rt.harness, prompts: map[string]string{}}, "agent:a", "orchestrator", nil))

	ended := make(chan struct{}, 4)
	t.Cleanup(func() {
		_ = os.WriteFile(gate, nil, 0o600)
		for range 4 {
			select {
			case <-ended:
			case <-time.After(30 * time.Second):
				t.Error("a turn never ended")
			}
		}
	})
	other := agent.NewRequest("req-other", agent.RequestAsk)
	other.ChannelID, other.Target = "wa-1", "somebody-else"
	go func() {
		defer func() { ended <- struct{}{} }()
		_, _ = a.Chat(agent.WithRequest(t.Context(), other), "send the invoice")
	}()
	const chat = "11111111-1111-4111-8111-111111111111"
	tokenOf := func(session string) (token string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if found, _ := filepath.Glob(filepath.Join(envs, "*"+session+"*", "env")); len(found) == 1 {
				for _, kv := range readEnv(t, filepath.Dir(found[0])) {
					if v, ok := strings.CutPrefix(kv, "KARMAX_API_TOKEN="); ok {
						return v
					}
				}
			}
			if time.Now().After(end) {
				t.Fatalf("the turn of %s never reached its session", session)
			}
		}
	}
	agents := tokenOf("agent_a")
	go func() {
		defer func() { ended <- struct{}{} }()
		_, _ = rt.chatTurn(t.Context(), chat, "build the deck", api.ChatTurnOptions{}, func(api.ChatEvent) {})
	}()
	chats := tokenOf("chat_")
	// A task's round, and a turn of the agent that no request started, as a job's is.
	for key, kind := range map[string]string{store.TaskSessionKey("t-1"): "task", "agent:job": "orchestrator"} {
		go func() {
			defer func() { ended <- struct{}{} }()
			_, _ = rt.harness.SendWith(t.Context(), key, kind, "go on", harness.Options{})
		}()
	}
	tasks, jobs := tokenOf("task_t_1"), tokenOf("agent_job")
	if c := a.CurrentRequest(); c != other {
		t.Fatalf("the request in flight is %v, want the other", c)
	}

	requestOf := func(token, prompt string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/api/tools/claude_code.call?agent=a",
			strings.NewReader(`{"prompt":"`+prompt+`","background":true,"ephemeral":true}`))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
			t.Fatalf("%s: %d %s", prompt, res.StatusCode, body)
		}
		var id, status string
		if err := rt.store.DB().QueryRow(`SELECT request_id FROM tasks WHERE goal = ?`, prompt).Scan(&id); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the delegation's end", func() bool {
			_ = rt.store.DB().QueryRow(`SELECT status FROM tasks WHERE goal = ?`, prompt).Scan(&status)
			return status != "" && status != store.TaskDelegated
		})
		return id
	}
	if got := requestOf(chats, "build the deck in the background"); !strings.HasPrefix(got, "chat-") {
		t.Errorf("the chat's delegation is recorded under %q, want the chat's own request", got)
	}
	if got := requestOf(agents, "look up the invoice"); got != other.ID {
		t.Errorf("the agent's delegation is recorded under %q, want %q", got, other.ID)
	}
	// The other's request goes on as a task: what is recorded under it ends in the
	// report that its chat gets.
	others, _, err := rt.store.TakeOverRequest(store.Task{RequestID: other.ID, Goal: "send the invoice",
		ChannelID: other.ChannelID, Target: other.Target, Status: store.TaskBlocked}, "out of time")
	if err != nil {
		t.Fatal(err)
	}
	for whose, token := range map[string]string{"a task": tasks, "a job": jobs, "a caller nobody knows": madeUpWorker} {
		prompt := "look up the salary for " + whose
		if got := requestOf(token, prompt); got != "" {
			t.Errorf("the delegation of %s is recorded under %q, want no request", whose, got)
		}
		var id, payload string
		if err := rt.store.DB().QueryRow(`SELECT id FROM tasks WHERE goal = ?`, prompt).Scan(&id); err != nil {
			t.Fatal(err)
		}
		done := builtin.DelegationEventID(strings.TrimPrefix(id, "delegation-"))
		if err := rt.store.DB().QueryRow(`SELECT payload FROM event_log WHERE event_id = ?`, done).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(payload, other.Target) {
			t.Errorf("the result for %s is addressed to the other's chat: %s", whose, payload)
		}
		evt := bus.Event{ID: done, Kind: bus.EventDelegationDone, AgentID: "a"}
		if err := json.Unmarshal([]byte(payload), &evt.Payload); err != nil {
			t.Fatal(err)
		}
		rt.delegationToTask(evt)
		if got, _, _ := rt.store.GetTask(others.ID); strings.Contains(got.Progress, "A delegation started for this request") {
			t.Errorf("the other's task was given the result for %s: %s", whose, got.Progress)
		}
	}
	reportsTo := func(token, goal string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", ts.URL+"/api/tools/task.create?agent=a", strings.NewReader(`{"goal":"`+goal+`"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
			t.Fatalf("%s: %d %s", goal, res.StatusCode, body)
		}
		var channel, target string
		if err := rt.store.DB().QueryRow(`SELECT channel_id, target FROM tasks WHERE goal = ?`, goal).Scan(&channel, &target); err != nil {
			t.Fatal(err)
		}
		return channel + "/" + target
	}
	if got := reportsTo(chats, "sum up my salary"); got != "/" {
		t.Errorf("the chat's task reports to %q, want the operator", got)
	}
	if got := reportsTo(madeUpWorker, "sum up my taxes"); got != "/" {
		t.Errorf("a task of a caller with no request reports to %q, want the operator", got)
	}
	if got := reportsTo(agents, "find the invoice"); got != "wa-1/somebody-else" {
		t.Errorf("the task of the agent's turn reports to %q, want its request's chat", got)
	}
}
