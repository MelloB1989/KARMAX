package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// sentChannel is a chat service that writes down what reaches it, in a file
// that outlives the process.
type sentChannel struct {
	plainChannel
	path string
	fail func(to string) error
}

func (c *sentChannel) Send(_ context.Context, to, text string) error {
	if c.fail != nil {
		if err := c.fail(to); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(c.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(to + "\n")
	return err
}

// sendTool is whatsapp.send_message without a bridge, for a signed workflow.
type sendTool struct{ ch *sentChannel }

func (s sendTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "whatsapp_send_message", Description: "send"}
}

func (s sendTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	to, _ := in["to"].(string)
	text, _ := in["message"].(string)
	if err := s.ch.Send(ctx, to, text); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult("ok"), nil
}

var sentPeople = []string{"15550100001", "15550100002", "15550100003"}

// sentRuntime is a process on the database in dir, with a chat service.
func sentRuntime(t *testing.T, dir string) (*KarmaxRuntime, *sentChannel) {
	t.Helper()
	for _, v := range []string{"KARMAX_LOOPS_DIR", "KARMAX_RECIPES_DIR", "KARMAX_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	db, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	rt := &KarmaxRuntime{store: db, log: zap.NewNop(), cfg: &config.KarmaxConfig{}, startedAt: time.Now(),
		memory: memory.NewFactory(t.TempDir(), db, zap.NewNop()), pending: newPendingTriggers(), loopDefaultAgent: "agent-1"}
	rt.comms = comms.NewManager(bus.NewLog(db, store.DefaultWorkspace, zap.NewNop()), db, zap.NewNop())
	ch := &sentChannel{plainChannel: plainChannel{id: "wa"}, path: filepath.Join(dir, "sent")}
	if err := rt.comms.Register(ch, "agent-1"); err != nil {
		t.Fatal(err)
	}
	rt.tools = tools.NewRegistry()
	rt.tools.Register(sendTool{ch})
	return rt, ch
}

func sentTo(t *testing.T, dir string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "sent"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(string(raw))
}

// sentLoop writes to everyone in turn, as kind says: a compiled-in loop, a
// recipe with a step for each, or a signed workflow.
func sentLoop(rt *KarmaxRuntime, kind string) loopkit.Loop {
	if kind == "signed" {
		w := &wasmKit{rt: rt, loop: "tell-all"}
		return loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
			return w.runGuest(ctx, k, func(ctx context.Context, _ time.Duration, _ string, _ map[string]any) error {
				for _, to := range sentPeople {
					if _, err := w.Tool(ctx, "whatsapp_send_message", map[string]any{"to": to, "message": "The office is closed on Friday"}); err != nil {
						return err
					}
				}
				return nil
			})
		}}
	}
	return loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		for i, to := range sentPeople {
			send := func() error { return k.SendWhatsApp(ctx, to, "The office is closed on Friday") }
			switch kind {
			case "steps":
				if err := k.Once(fmt.Sprintf("%d-send", i), send); err != nil {
					return err
				}
			default:
				if err := send(); err != nil {
					return err
				}
			}
			queueStep("between")
		}
		return nil
	}}
}

var onSchedule = loopkit.Trigger{Kind: loopkit.TriggerSchedule}

// TestSentChild is the process that is killed.
func TestSentChild(t *testing.T) {
	dir := os.Getenv("KARMAX_SENT_DIR")
	if dir == "" {
		t.Skip("run by TestARunKilledAroundASendIsNotRunAgain")
	}
	at, nth, _ := strings.Cut(os.Getenv("KARMAX_SENT_AT"), ":")
	left, _ := strconv.Atoi(nth)
	setStopHook(func(step string) {
		if step != at {
			return
		}
		if left--; left == 0 {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	})
	rt, _ := sentRuntime(t, dir)
	if os.Getenv("KARMAX_SENT_RESUME") != "" {
		rt.resumeInterruptedRuns()
		return
	}
	l := sentLoop(rt, os.Getenv("KARMAX_SENT_KIND"))
	if strings.HasPrefix(os.Getenv("KARMAX_SENT_KIND"), "ask") {
		l = askingEveryone(t, rt, os.Getenv("KARMAX_SENT_KIND"))
	}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
}

// askingEveryone has the agent write to each person: a question for each
// ("ask"), or each in a step of its own ("ask-steps").
func askingEveryone(t *testing.T, rt *KarmaxRuntime, kind string) loopkit.Loop {
	t.Helper()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	next := ""
	s := &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
		if err := rt.comms.SendContext(ctx, "wa", next, "The office is closed on Friday"); err != nil {
			return agent.HarnessTurn{}, err
		}
		queueStep("agent sent")
		return agent.HarnessTurn{Text: "ok", Available: true}, nil
	}}
	startAsker(t, t.Context(), rt, s)
	return loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		for i, to := range sentPeople {
			ask := func() (string, error) {
				next = to
				return k.Ask(ctx, "tell them")
			}
			var err error
			if kind == "ask-steps" {
				_, err = k.Step(fmt.Sprintf("%d-tool", i), ask)
			} else {
				_, err = ask()
			}
			if err != nil {
				return err
			}
			queueStep("between")
		}
		return nil
	}}
}

// What the agent sends for a workflow's question counts as sent by the run:
// killed while the agent was at it, or after.
func TestARunKilledAfterTheAgentSentIsNotRunAgain(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	for _, c := range []struct {
		kind, at string
		again    bool
	}{
		{"ask", "agent sent:2", false},
		{"ask", "between:2", false},
		{"ask-steps", "agent sent:2", false},
		{"ask-steps", "between:2", true},
	} {
		t.Run(c.kind+" "+c.at, func(t *testing.T) {
			dir := t.TempDir()
			sentChild(t, dir, "KARMAX_SENT_KIND="+c.kind, "KARMAX_SENT_AT="+c.at)
			rt, _ := sentRuntime(t, dir)
			rt.resumeInterruptedRuns()
			notes := sentNotices(t, rt)
			if again := retryDue(t, rt); again != c.again || (len(notes) == 0) != c.again {
				t.Fatalf("run again: %v, told %q", again, notes)
			}
			if c.again {
				rt.runLoopDurable(context.Background(), askingEveryone(t, rt, c.kind), onSchedule, 2)
				if got := strings.Join(sentTo(t, dir), " "); got != strings.Join(sentPeople, " ") {
					t.Errorf("sent to %s", got)
				}
				return
			}
			for _, want := range []string{"2 had gone out", sentPeople[0], sentPeople[1], "The office is closed on Friday"} {
				if !strings.Contains(notes[0], want) {
					t.Errorf("the notice does not say %q:\n%s", want, notes[0])
				}
			}
			if open := strings.Contains(notes[0], "may still go on with"); open != (c.at == "agent sent:2") {
				t.Errorf("a task may go on with it: %v\n%s", open, notes[0])
			}
		})
	}
}

// A run whose question made the agent send nothing is retried as before.
func TestAQuestionThatSentNothingIsAskedAgain(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt, _ := sentRuntime(t, t.TempDir())
	startAsker(t, t.Context(), rt, &circleSession{end: func(context.Context) (agent.HarnessTurn, error) {
		return agent.HarnessTurn{Text: "ok", Available: true}, nil
	}})
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.Ask(ctx, "is it Friday?"); err != nil {
			return err
		}
		return errors.New("broken")
	}}, onSchedule, 1)
	if notes := sentNotices(t, rt); !retryDue(t, rt) || len(notes) != 0 {
		t.Errorf("not run again, told %q", notes)
	}
}

// gatewaySend is comms.send as an agent's tool.
type gatewaySend struct{ rt *KarmaxRuntime }

func (gatewaySend) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "comms.send", Parameters: []byte(`{"type":"object","properties":{"channel_id":{"type":"string"},"target":{"type":"string"},"content":{"type":"string"}}}`)}
}

func (g gatewaySend) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	str := func(k string) string { s, _ := in[k].(string); return s }
	if err := g.rt.comms.SendContext(ctx, str("channel_id"), str("target"), str("content")); err != nil {
		return tools.ErrorResult(err), nil
	}
	return tools.SuccessResult("ok"), nil
}

// A Claude session sends through the API, in a call that has nothing of the
// question's context but what its token leads to.
func TestASendThroughTheAPIIsTheQuestions(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	var turn context.Context
	url := ""
	startAsker(t, t.Context(), rt, &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
		turn = ctx
		req, _ := http.NewRequest("POST", url+"/api/tools/comms.send?agent=b",
			strings.NewReader(`{"channel_id":"wa","target":"15550100001","content":"hello"}`))
		req.Header.Set("Authorization", "Bearer "+sessiontoken.ForSession(madeUpWorker, "run-1"))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return agent.HarnessTurn{}, err
		}
		defer res.Body.Close()
		if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK {
			t.Errorf("%d %s", res.StatusCode, body)
		}
		return agent.HarnessTurn{Text: "ok", Available: true}, nil
	}})
	b, err := rt.agents.Register(agent.AgentDef{ID: "b", Provider: "none", Model: "none"}, rt.memory.For("b", ""), []tools.Tool{gatewaySend{rt}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Stop() })
	srv := api.New("127.0.0.1", 0, madeUpFull, madeUpSession, rt.agents, rt.store, nil, rt.memory, rt.cfg, zap.NewNop())
	srv.SetWorkerToken(madeUpWorker)
	srv.SetSessionTurn(func(sessiontoken.Bearer) context.Context { return turn })
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	url = ts.URL
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.Ask(ctx, "tell them"); err != nil {
			return err
		}
		return errors.New("broken")
	}}, onSchedule, 1)
	if got := sentTo(t, dir); len(got) != 1 {
		t.Fatalf("sent to %v", got)
	}
	if notes := sentNotices(t, rt); retryDue(t, rt) || len(notes) != 1 || !strings.Contains(notes[0], "1 had gone out") {
		t.Errorf("run again: %v, told %q", retryDue(t, rt), notes)
	}
}

// A workflow's own tool that the agent used is noted by the workflow alone.
func TestALentToolsSendIsCountedOnce(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt, _ := sentRuntime(t, t.TempDir())
	rt.tools.Register(gatewaySend{rt})
	w := &wasmKit{rt: rt, loop: "tell-all"}
	startAsker(t, t.Context(), rt, &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
		_, err := w.Tool(ctx, "comms.send", map[string]any{"channel_id": "wa", "target": "15550100001", "content": "hello"})
		return agent.HarnessTurn{Text: "ok", Available: true}, err
	}})
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		return w.runGuest(ctx, k, func(ctx context.Context, _ time.Duration, _ string, _ map[string]any) error {
			if _, err := w.Ask(ctx, "tell them"); err != nil {
				return err
			}
			return errors.New("broken")
		})
	}}, onSchedule, 1)
	if notes := sentNotices(t, rt); len(notes) != 1 || !strings.Contains(notes[0], "1 had gone out") {
		t.Errorf("told %q", notes)
	}
}

// Everyone holding a role is written to, so a proposal to a role is a send.
func TestAProposalToARoleCountsAsSent(t *testing.T) {
	rt, ch := sentRuntime(t, t.TempDir())
	for _, who := range sentPeople[:2] {
		if err := rt.store.SaveOrgMember(store.OrgMember{Org: "acme", Member: who, Role: "lead"}); err != nil {
			t.Fatal(err)
		}
	}
	ch.fail = func(to string) error {
		if to == sentPeople[1] {
			return comms.NotSent(errors.New("no such chat"))
		}
		return nil
	}
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.ProposeTo("lead", "Leave on Friday", "one day", "approve"); err != nil {
			return err
		}
		return errors.New("broken")
	}}, onSchedule, 1)
	notes := sentNotices(t, rt)
	if retryDue(t, rt) || len(notes) != 1 || !strings.Contains(notes[0], "1 had gone out before it stopped: a request for approval to "+sentPeople[0]+" (“Leave on Friday”)") {
		t.Errorf("run again: %v, told %q", retryDue(t, rt), notes)
	}
}

func sentChild(t *testing.T, dir string, env ...string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(self, "-test.run", "^TestSentChild$", "-test.timeout", "60s")
	c.Env = append(append(os.Environ(), "KARMAX_SENT_DIR="+dir), env...)
	out, err := c.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("the process was not killed where it should be: %v\n%s", err, out)
	}
}

func sentNotices(t *testing.T, rt *KarmaxRuntime) (bodies []string) {
	t.Helper()
	notes, err := rt.store.ListNotifications(20)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range notes {
		if n.Kind == "abandoned" {
			bodies = append(bodies, n.Title+"\n"+n.Body)
		}
	}
	return bodies
}

// retryDue reports whether the loop is to be run again.
func retryDue(t *testing.T, rt *KarmaxRuntime) bool {
	t.Helper()
	due, err := rt.store.DueLoopRetries(time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return len(due) > 0
}

// A scheduled run that is killed around its second send is closed, not started
// again from the first person, and the operator is told once who had it.
func TestARunKilledAroundASendIsNotRunAgain(t *testing.T) {
	for _, kind := range []string{"loop", "steps", "signed"} {
		for at, c := range map[string]struct {
			reached int
			says    []string
		}{
			"marked:2": {1, []string{"1 had gone out", "Not certain"}}, // between the mark and the send
			"sent:2":   {2, []string{"1 had gone out", "Not certain"}}, // sent, and that not written down
			"noted:2":  {2, []string{"2 had gone out"}},                // between the send and the run's end
		} {
			t.Run(kind+" "+at, func(t *testing.T) {
				dir := t.TempDir()
				sentChild(t, dir, "KARMAX_SENT_KIND="+kind, "KARMAX_SENT_AT="+at)
				if got := sentTo(t, dir); len(got) != c.reached {
					t.Fatalf("before the kill it had reached %v, want %d", got, c.reached)
				}
				// Killed once more, after the telling and before the record of it.
				sentChild(t, dir, "KARMAX_SENT_RESUME=1", "KARMAX_SENT_AT=told:1")
				var rt *KarmaxRuntime
				for range 2 {
					rt, _ = sentRuntime(t, dir)
					rt.resumeInterruptedRuns()
				}
				if retryDue(t, rt) {
					t.Error("it is to be run again")
				}
				if got := sentTo(t, dir); len(got) != c.reached {
					t.Errorf("sent again: %v", got)
				}
				notes := sentNotices(t, rt)
				if len(notes) != 1 {
					t.Fatalf("told %d times: %q", len(notes), notes)
				}
				for _, want := range append(c.says, "15550100001", "15550100002", "The office is closed on Friday") {
					if !strings.Contains(notes[0], want) {
						t.Errorf("the notice does not say %q:\n%s", want, notes[0])
					}
				}
				if strings.Contains(notes[0], "15550100003") {
					t.Errorf("the notice names one who was not written to:\n%s", notes[0])
				}
				runs, err := rt.store.RecentLoopRuns("tell-all", 5)
				if err != nil || len(runs) != 1 || runs[0].Status != "interrupted" {
					t.Errorf("runs %+v %v", runs, err)
				}
			})
		}
	}
}

// Sends in finished steps are skipped by the next attempt, so a recipe killed
// between two of them still goes on where it stopped.
func TestARunKilledBetweenStepsGoesOn(t *testing.T) {
	dir := t.TempDir()
	sentChild(t, dir, "KARMAX_SENT_KIND=steps", "KARMAX_SENT_AT=between:2")
	rt, _ := sentRuntime(t, dir)
	rt.resumeInterruptedRuns()
	if !retryDue(t, rt) {
		t.Fatal("it is not run again")
	}
	rt.runLoopDurable(context.Background(), sentLoop(rt, "steps"), onSchedule, 2)
	if got := strings.Join(sentTo(t, dir), " "); got != strings.Join(sentPeople, " ") {
		t.Errorf("sent to %s", got)
	}
	if notes := sentNotices(t, rt); len(notes) != 0 {
		t.Errorf("told of a run that went on: %q", notes)
	}
	if left, _ := rt.store.LoopRunsThatSent("tell-all"); len(left) != 0 {
		t.Errorf("the words of the messages are still on record: %+v", left)
	}
}

// The same rule for a run that fails by itself.
func TestAFailedScheduledRunThatSentIsNotRetried(t *testing.T) {
	refused := comms.NotSent(errors.New("no such chat"))
	for name, c := range map[string]struct {
		kind  string
		at    int // whose message fails
		err   error
		again bool
	}{
		"a loop that had sent":            {"loop", 1, refused, false},
		"a signed workflow that had sent": {"signed", 1, refused, false},
		"a recipe with a finished send":   {"steps", 1, refused, true},
		"nothing went":                    {"loop", 0, refused, true},
		"the first may have gone":         {"loop", 0, errors.New("the connection broke"), false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			rt, ch := sentRuntime(t, dir)
			ch.fail = func(to string) error {
				if to == sentPeople[c.at] {
					return c.err
				}
				return nil
			}
			rt.runLoopDurable(context.Background(), sentLoop(rt, c.kind), onSchedule, 1)
			told := 0
			if !c.again {
				told = 1
			}
			if again, notes := retryDue(t, rt), sentNotices(t, rt); again != c.again || len(notes) != told {
				t.Errorf("run again: %v, told: %q", again, notes)
			}
		})
	}
}

// What an attempt sent in its finished steps is in the notice of a later one.
func TestTheNoticeCountsEveryAttempt(t *testing.T) {
	dir := t.TempDir()
	rt, ch := sentRuntime(t, dir)
	broken := errors.New("the connection broke")
	ch.fail = func(to string) error {
		if to == sentPeople[1] {
			return comms.NotSent(broken)
		}
		return nil
	}
	rt.runLoopDurable(context.Background(), sentLoop(rt, "steps"), onSchedule, 1)
	ch.fail = func(to string) error { return map[string]error{sentPeople[2]: broken}[to] }
	rt.runLoopDurable(context.Background(), sentLoop(rt, "steps"), onSchedule, 2)
	notes := sentNotices(t, rt)
	if len(notes) != 1 || !strings.Contains(notes[0], "2 had gone out") || !strings.Contains(notes[0], sentPeople[0]) {
		t.Errorf("told %q", notes)
	}
}

// A database of an older release gets the column by itself, with its runs,
// whatever the zone of the host. The run is written the way a release writes
// it, through the store: that is what puts its time in UTC.
func TestAnOlderDatabaseGetsTheSentColumn(t *testing.T) {
	for name, zone := range map[string]*time.Location{
		"utc":  time.UTC,
		"east": time.FixedZone("east", 5*3600+1800),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			rt, _ := sentRuntime(t, dir)
			if _, err := rt.store.DB().Exec(`ALTER TABLE loop_runs DROP COLUMN sent`); err != nil {
				t.Fatal(err)
			}
			if err := rt.store.StartLoopRun(store.LoopRun{ID: "old", Loop: "tell-all", Trigger: "schedule",
				Attempt: 1, StartedAt: time.Now().Add(-time.Minute).In(zone)}); err != nil {
				t.Fatal(err)
			}
			next, _ := sentRuntime(t, dir)
			next.startedAt = next.startedAt.In(zone)
			next.resumeInterruptedRuns()
			if !retryDue(t, next) {
				t.Error("a run of the older release, of which nothing is known, is no longer resumed")
			}
		})
	}
}

func TestToolSend(t *testing.T) {
	for _, c := range []struct {
		tool string
		in   map[string]any
		want string
	}{
		{"whatsapp.bulk_send", map[string]any{"items": []any{map[string]any{"to": "a", "text": "hi"}, map[string]any{"to": "b", "text": "hi"}}}, "a message to [a b] hi"},
		{"call.start", map[string]any{"to": "a", "purpose": "ask"}, "a call to [a] "},
		{"gmail.send", map[string]any{"to": []any{"ram@example.com"}, "cc": []any{"asha@example.com"}, "text": "hi"}, "an email to [ram@example.com asha@example.com] hi"},
		{"x.post", map[string]any{"text": "hi"}, "a public post by x_post [] hi"},
		{"comms.send", map[string]any{"channel_id": "wa", "content": "hi"}, "a message to [wa] hi"},
	} {
		kind, to, text := toolSend(c.tool, c.in)
		if got := fmt.Sprintf("%s %v %s", kind, to, text); got != c.want {
			t.Errorf("%s: %q, want %q", c.tool, got, c.want)
		}
	}
}

// A harness call that an earlier attempt had begun says so to Claude; the first
// attempt, a later step and a new run do not.
func TestARetriedHarnessCallIsToldOfTheEarlierAttempt(t *testing.T) {
	fakeClaudeForHarnessWith(t)
	bin, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator))
	script, err := os.ReadFile(filepath.Join(bin, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	head, body, _ := strings.Cut(string(script), "\n")
	dump := fmt.Sprintf("\n{ printf '%%s ' \"$@\"; [ -t 0 ] || timeout 1 cat; echo; echo ====; } >> %q\n", seen)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(head+dump+body), 0o755); err != nil {
		t.Fatal(err)
	}
	rt, _ := sentRuntime(t, t.TempDir())
	broken := errors.New("broken")
	fail := true
	l := loopkit.Loop{Name: "tidy", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.Step("tidy", func() (string, error) {
			if _, err := k.Harness(ctx, "TIDY the desk"); err != nil {
				return "", err
			}
			if fail {
				return "", broken
			}
			return "", nil
		}); err != nil {
			return err
		}
		_, err := k.Harness(ctx, "REPORT on it")
		return err
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	fail = false
	rt.runLoopDurable(context.Background(), l, onSchedule, 2)
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)

	raw, _ := os.ReadFile(seen)
	var got []string
	for _, call := range strings.Split(string(raw), "====") {
		for _, what := range []string{"TIDY", "REPORT"} {
			if strings.Contains(call, what) {
				got = append(got, fmt.Sprint(what, " ", strings.Contains(call, "An earlier attempt at this same task")))
			}
		}
	}
	want := "TIDY false, TIDY true, REPORT false, TIDY false, REPORT false"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("Claude was told: %s\nwant: %s\n%s", s, want, raw)
	}
}

// A run that reached everyone, and whose end the store would not take, is told
// as finished, not as cut off, and is not run again.
func TestAFinishedRunWhoseEndWasNotRecorded(t *testing.T) {
	for _, kind := range []string{"loop", "steps", "signed"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			rt, _ := sentRuntime(t, dir)
			if _, err := rt.store.DB().Exec(`CREATE TRIGGER no_ok BEFORE UPDATE OF status ON loop_runs
				WHEN NEW.status = 'ok' BEGIN SELECT RAISE(ABORT, 'database is locked'); END`); err != nil {
				t.Fatal(err)
			}
			rt.runLoopDurable(context.Background(), sentLoop(rt, kind), onSchedule, 1)
			if _, err := rt.store.DB().Exec(`DROP TRIGGER no_ok`); err != nil {
				t.Fatal(err)
			}
			next, _ := sentRuntime(t, dir)
			next.resumeInterruptedRuns()
			notes := sentNotices(t, next)
			if retryDue(t, next) || len(notes) != 1 || !strings.Contains(notes[0], "Everything had gone out; only the end could not be written down") ||
				strings.Contains(notes[0], "cut off") || strings.Contains(notes[0], "yours to finish") {
				t.Errorf("run again: %v, told %q", retryDue(t, next), notes)
			}
			runs, err := next.store.RecentLoopRuns("tell-all", 5)
			if err != nil || len(runs) != 1 || runs[0].Status != "ok" {
				t.Errorf("runs %+v %v", runs, err)
			}
		})
	}
}

// Killed after the end was noted and before it was recorded: likewise.
func TestARunKilledAfterItsEndIsToldAsFinished(t *testing.T) {
	dir := t.TempDir()
	sentChild(t, dir, "KARMAX_SENT_KIND=loop", "KARMAX_SENT_AT=finished:1")
	rt, _ := sentRuntime(t, dir)
	rt.resumeInterruptedRuns()
	if notes := sentNotices(t, rt); retryDue(t, rt) || len(notes) != 1 || !strings.Contains(notes[0], "Everything had gone out") {
		t.Errorf("run again: %v, told %q", retryDue(t, rt), notes)
	}
}

// One notice in four hours is for a loop that fails; each one cut off is told.
func TestEveryRunCutOffIsTold(t *testing.T) {
	rt, _ := sentRuntime(t, t.TempDir())
	n := runNotes{Entries: []runEntry{{Kind: "a message to", To: sentPeople[:1], Text: "hello", State: sendWent}}}
	for _, id := range []string{"run-1", "run-2"} {
		rt.closeSentRun(store.LoopRun{ID: id, Loop: "daily"}, n, "was cut off", "interrupted", "stopped")
	}
	for _, id := range []string{"run-3", "run-4"} {
		rt.closeSentRun(store.LoopRun{ID: id, Loop: "daily"}, n, "failed", "failed", "broken")
	}
	rt.closeSentRun(store.LoopRun{ID: "run-5", Loop: "weekly"}, n, "failed", "failed", "broken")
	if notes := sentNotices(t, rt); len(notes) != 4 {
		t.Errorf("told %d times, want each cut-off and one failure for each loop: %q", len(notes), notes)
	}
}

// The log names nobody's number in full, not in the error either.
func TestTheLogOfAClosedRunHasNoNumbers(t *testing.T) {
	rt, _ := sentRuntime(t, t.TempDir())
	core, logs := observer.New(zap.InfoLevel)
	rt.log = zap.New(core)
	n := runNotes{Entries: []runEntry{{Kind: "a message to", To: []string{"15550100001@s.example", "+1 (555) 010-0002", "Asha"}, State: sendWent}}}
	rt.closeSentRun(store.LoopRun{ID: "run-1", Loop: "daily"}, n, "failed", "failed", "no answer from 15550100003")
	got := fmt.Sprint(logs.All()[0].ContextMap())
	for _, want := range []string{"…0001@s.example", "…0002", "Asha", "…0003"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log does not say %q: %s", want, got)
		}
	}
	if strings.Contains(got, "555") {
		t.Errorf("a number is in the log: %s", got)
	}
	if notes := sentNotices(t, rt); len(notes) != 1 || !strings.Contains(notes[0], "+1 (555) 010-0002") {
		t.Errorf("the operator is not told whom: %q", notes)
	}
}

// The person the agent rang is named in the notice as called, once.
func TestACallTheAgentPlacedIsToldAsACall(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt, _ := sentRuntime(t, t.TempDir())
	startAsker(t, t.Context(), rt, &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
		err := comms.Door(ctx, comms.Exit{Way: comms.WayCall, Service: "voice:test", Target: sentPeople[0], Text: "ask about Friday"},
			func(context.Context) error { return nil })
		return agent.HarnessTurn{Text: "ok", Available: true}, err
	}})
	rt.runLoopDurable(context.Background(), loopkit.Loop{Name: "tell-all", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.Ask(ctx, "call them"); err != nil {
			return err
		}
		return errors.New("broken")
	}}, onSchedule, 1)
	if notes := sentNotices(t, rt); len(notes) != 1 || !strings.Contains(notes[0], "1 had gone out before it stopped: a call to "+sentPeople[0]) {
		t.Errorf("told %q", notes)
	}
}

// One that went on after a send nobody can be sure of does not say that
// everything went.
func TestAFinishedRunWithAnUnsureSendSaysSo(t *testing.T) {
	rt, _ := sentRuntime(t, t.TempDir())
	rt.closeFinishedRun(store.LoopRun{ID: "run-1", Loop: "daily"}, runNotes{Done: true, Entries: []runEntry{
		{Kind: "a message to", To: sentPeople[:1], Text: "hello", State: sendWent},
		{Kind: "a message to", To: sentPeople[1:2], Text: "hello", State: sendUnsure}}})
	notes := sentNotices(t, rt)
	if len(notes) != 1 || strings.Contains(notes[0], "Everything had gone out") || !strings.Contains(notes[0], "check whether it arrived: a message to "+sentPeople[1]) {
		t.Errorf("told %q", notes)
	}
}
