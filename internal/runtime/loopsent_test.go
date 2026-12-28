package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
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
	rt.runLoopDurable(context.Background(), sentLoop(rt, os.Getenv("KARMAX_SENT_KIND")), onSchedule, 1)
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

// A database of an older release gets the column by itself, with its runs.
func TestAnOlderDatabaseGetsTheSentColumn(t *testing.T) {
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	if _, err := rt.store.DB().Exec(`ALTER TABLE loop_runs DROP COLUMN sent`); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.store.DB().Exec(`INSERT INTO loop_runs (id, loop, trigger_kind, status, attempt, started_at)
		VALUES ('old', 'tell-all', 'schedule', 'running', 1, ?)`, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	next, _ := sentRuntime(t, dir)
	next.resumeInterruptedRuns()
	if !retryDue(t, next) {
		t.Error("a run of the older release, of which nothing is known, is no longer resumed")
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
