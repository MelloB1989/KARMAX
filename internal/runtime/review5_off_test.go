package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/webhook"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// The same inputs with KARMAX_PEOPLE off, on this commit and on the merge base
// (29ad42cb): testdata/review5_off_base.txt is what this file wrote there
// (REVIEW5_WRITE=1). It lists every cell that is not empty of every table, what
// a loop reads of its trigger, which waits a webhook ends, and the tools.
func TestReview5SwitchOffIsAsTheBase(t *testing.T) {
	const golden = "testdata/review5_off_base.txt"
	got := review5Dump(t)
	if os.Getenv("REVIEW5_WRITE") != "" {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	base := string(raw)
	for _, c := range review5Meant {
		if n := strings.Count(base, c.was); n != 1 {
			t.Fatalf("the base has %q %d times, want once", c.was, n)
		}
		base = strings.Replace(base, c.was, c.is, 1)
	}
	was, now := strings.Split(base, "\n"), strings.Split(got, "\n")
	left := map[string]int{}
	for _, l := range was {
		left[l]++
	}
	for _, l := range now {
		if left[l] > 0 {
			left[l]--
		} else {
			t.Errorf("new:    %s", l)
		}
	}
	for l, n := range left {
		if n > 0 {
			t.Errorf("before: %s", l)
		}
	}
}

// review5Meant are the changes since that base that were meant, word for word.
var review5Meant = []struct{ was, is string }{
	// scheduler.add: a single run has its own field, and a cron on one date
	// says that it is yearly.
	{`Use this OR cron, not both."},"cron":`,
		`Use this OR cron, not both."},"at":{"type":"string","description":"Run once at this time, RFC3339 with the offset, e.g. '2027-03-03T09:00:00+05:30'. Use this for a reminder on a date. Use this OR delay_minutes OR cron."},"cron":`},
	{`Use this OR delay_minutes, not both."},"payload":`,
		`Use this OR delay_minutes, not both. A cron that names one day of one month comes back every year: for a single run use at."},"yearly":{"type":"boolean","description":"Required with a cron that names one day of one month: true says that it is meant to come back every year (a birthday, a renewal)."},"payload":`},
	// A task keeps where its words are from (memory.Told), as a job does.
	{`title=mine | goal=mine | status=open | session_key=task:~ | attempts=0 | created_at=~ | updated_at=~`,
		`title=mine | goal=mine | status=open | session_key=task:~ | attempts=0 | created_at=~ | updated_at=~ | source=e3b0c44298fc1c14 [{"channel":"app","operator":true,"audience":"operator"}]`},
	{`title=theirs | goal=theirs | status=open | session_key=task:~ | attempts=0 | created_at=~ | updated_at=~`,
		`title=theirs | goal=theirs | status=open | session_key=task:~ | attempts=0 | created_at=~ | updated_at=~ | source=e3b0c44298fc1c14 [{"channel":"slack","account":"T1","conversation":"conv:slack:t1/D1","chat":"D1","person":"U1","audience":"conv:slack:t1/D1","message_id":"m1","at":"~"}]`},
}

func review5Dump(t *testing.T) string {
	rt, _ := criticalRuntime(t, policy.Default())
	rt.clock = clock.New(rt.store, rt.bus, "", zap.NewNop())
	rt.scheduler = scheduler.New(rt.store, rt.bus, zap.NewNop())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	rt.startWaiters(ctx)
	var out strings.Builder
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// A form's webhook, with and without a field that is called "posted".
	_, err := rt.store.SaveWebhookEndpoint(store.WebhookEndpoint{Name: "Form", Slug: "form", EventKind: "form.sent", AgentID: "nexus", Enabled: true})
	must(err)
	must(rt.store.ArmWaiter(store.Waiter{ID: "w1", ExecutionID: "x1", Loop: "gone", Step: "s", EventKind: "form.sent", MatchJSON: `{"order":"7"}`}))
	mux := http.NewServeMux()
	webhook.NewCustomDispatcher(rt.store, rt.bus, zap.NewNop()).Mount(func(p string, h http.HandlerFunc) { mux.HandleFunc(p, h) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, body := range []string{`{"name":"ana"}`, `{"name":"ana","posted":{"order":"7","name":"ben"}}`} {
		resp, err := http.Post(srv.URL+webhook.CustomPrefix+"form", "application/json", strings.NewReader(body))
		must(err)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("the webhook answers %s", resp.Status)
		}
		var payload map[string]any
		must(json.Unmarshal([]byte(body), &payload))
		k := &loopKit{rt: rt, loopName: "l", trigger: loopkit.Trigger{Kind: loopkit.TriggerWebhook, Payload: payload}}
		raw, _ := json.Marshal(k.Trigger().Payload)
		fmt.Fprintf(&out, "a loop reads %s as %s\n", body, raw)
	}

	// A reminder, a repeating job and a task, by their tools and by hand.
	mine := memory.WithSource(t.Context(), memory.Internal("app"))
	theirs := memory.WithSource(t.Context(), memory.ChatSource("slack", "T1", "D1", "U1", "m1", time.Unix(1, 0)))
	for name, c := range map[string]context.Context{"mine": mine, "theirs": theirs} {
		call := func(tool tools.Tool, in map[string]any) {
			res, err := tool.Execute(c, in)
			must(err)
			if res.IsError {
				t.Fatalf("%s: %+v", tool.Manifest().Name, res)
			}
		}
		call(&builtin.SelfRemindTool{Clock: rt.clock, AgentID: "nexus"}, map[string]any{"prompt": name, "in": "2h"})
		call(&taskCreateTool{ref: &harnessRef{rt}, agentID: "nexus"}, map[string]any{"goal": name})
	}
	must(rt.store.SetTimer(store.Timer{ID: "due", Kind: string(bus.EventTimerFired), AgentID: "nexus", FireAt: time.Now().Add(-time.Minute), Payload: map[string]any{"prompt": "call the bank"}}))
	must(rt.scheduler.AddJob(scheduler.ScheduledJob{ID: "0f6f3f8e-6f3c-4c55-9a53-1f1d9f3b7a10", Name: "digest", Cron: "0 9 1 1 *", AgentID: "nexus", Enabled: true, Payload: map[string]any{"prompt": "x"}}))
	must(rt.scheduler.RunJobNow("0f6f3f8e-6f3c-4c55-9a53-1f1d9f3b7a10"))
	rt.clock.Start(ctx)

	for _, tool := range []tools.Tool{&builtin.SelfRemindTool{}, &builtin.NotifyTool{}, &builtin.CommsSendTool{}, &taskCreateTool{}, &builtin.SchedulerTool{}} {
		raw, _ := json.Marshal(tool.Manifest())
		fmt.Fprintf(&out, "tool %s\n", strings.Join(strings.Fields(string(raw)), " "))
	}
	time.Sleep(3 * time.Second)
	stop()
	out.WriteString(review5Rows(t, rt.store))
	return out.String()
}

var review5Changing = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\d[T ][0-9:.]+(?:Z| ?[+-]\d\d:?\d\d)?(?: [A-Z0-9+]+)?(?: m=[+-][0-9.]+)?|\b\d{10,19}\b|127\.0\.0\.1:\d+`)

func review5Rows(t *testing.T, s *store.Store) string {
	names, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE '%migration%' AND sql NOT LIKE '%VIRTUAL%'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables, lines []string
	for names.Next() {
		var n string
		_ = names.Scan(&n)
		tables = append(tables, n)
	}
	names.Close()
	for _, table := range tables {
		rows, err := s.DB().Query(`SELECT * FROM ` + table)
		if err != nil {
			continue // a shadow table
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals, into := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				into[i] = &vals[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			line := table
			for i, v := range vals {
				if b, is := v.([]byte); is {
					v = string(b)
				}
				if v == nil || v == "" || cols[i] == "seq" || cols[i] == "duration_ms" {
					continue
				}
				line += fmt.Sprintf(" | %s=%v", cols[i], v)
			}
			lines = append(lines, strings.ReplaceAll(review5Changing.ReplaceAllString(line, "~"), "\n", " "))
		}
		rows.Close()
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

// With the switch on: a reminder that the operator's turn about their own mail
// set before the switch is theirs, or parked and listed. It may not run as a
// group's that nobody reads.
func TestReview5AnOldReminderFromTheOperatorsMailIsTheirs(t *testing.T) {
	gateOn(t)
	for _, channel := range []string{"gmail", "gcal", "github"} {
		mail := memory.WithSource(t.Context(), memory.ChatSource(channel, "me@example.com", "thread-1", "ana@example.com", "m1", time.Now()))
		old := store.Timer{ID: "t", Kind: string(bus.EventTimerFired), AgentID: "nexus", FireAt: time.Now(),
			Payload: memory.CarrySource(mail, map[string]any{"prompt": "answer ana"})}
		k := &loopKit{rt: rt5(), loopName: "l", trigger: loopkit.Trigger{Kind: loopkit.TriggerTimer, Payload: old.Payload}}
		if c := k.circle(); !timerParked(old) && !c.Own() {
			t.Errorf("%s: neither parked nor the operator's: it runs for %s %q", channel, c.Kind, c.Conversation)
		}
	}
}

func rt5() *KarmaxRuntime { return &KarmaxRuntime{log: zap.NewNop()} }
