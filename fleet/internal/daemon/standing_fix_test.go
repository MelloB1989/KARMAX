package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// What comes while a session is being brought back reaches that session, in
// order: the follow-ups wait, and a peer's word is held.
func TestWhatComesDuringAReopeningReachesTheOldSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, h := closedAndRotated(t)
	at := t0.Add(3 * time.Hour)
	rest := make(chan error, 2)
	h.onRestart = func() error {
		for i, text := range []string{"SECOND", "THIRD"} {
			go func() { rest <- f.Followup(ctx, "T1", "operator", text, at) }()
			for n := 0; n < i+2; time.Sleep(time.Millisecond) {
				f.stand.mu.Lock()
				n = len(f.stand.turns["T1"])
				f.stand.mu.Unlock()
			}
		}
		var held *Held
		if err := f.Tell(ctx, "agent-05", "agent-03", "PEER", at); !errors.As(err, &held) {
			return fmt.Errorf("a peer's word was not held: %w", err)
		}
		return nil
	}
	if err := f.Followup(ctx, "T1", "operator", "FIRST", at); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-rest; err != nil {
			t.Fatal(err)
		}
	}
	calls := strings.Join(boxes["agent-03"].snapshotCalls(), "\n")
	was := -1
	for _, s := range []string{"restart s-agent-03", "PEER", "FIRST", "SECOND", "THIRD"} {
		i := strings.LastIndex(calls, s)
		if i <= was {
			t.Fatalf("%s is missing or out of order:\n%s", s, calls)
		}
		was = i
	}
	if rs, err := f.db.Reopenings(); err != nil || len(rs) != 0 {
		t.Fatalf("left on the ledger: %+v, %v", rs, err)
	}
}

func TestAFollowupThatCannotWaitSaysItWasNotSent(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	next, err := f.followTurn(context.Background(), "T1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := f.Followup(ctx, "T1", "operator", "LATE", t0.Add(time.Minute)); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "not sent") {
		t.Fatalf("err = %v", err)
	}
	next()
	if err := f.Followup(context.Background(), "T1", "operator", "ON TIME", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c := strings.Join(boxes["agent-03"].snapshotCalls(), "\n"); strings.Contains(c, "LATE") || !strings.Contains(c, "ON TIME") {
		t.Fatalf("calls:\n%s", c)
	}
}

// A session that was sent something a moment ago is not replaced under it.
func TestAReopeningDoesNotReplaceASessionJustWrittenTo(t *testing.T) {
	t.Parallel()
	f, boxes, _ := closedAndRotated(t)
	f.quietWait = 0
	if err := f.Tell(context.Background(), "agent-05", "agent-03", "which port?", t0.Add(179*time.Minute)); err != nil {
		t.Fatal(err)
	}
	err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(3*time.Hour))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "just now") {
		t.Fatalf("err = %v", err)
	}
	if st := f.State("agent-03"); taskOpen(t, f, "T1") || st.Task != "" || st.SessionID != "s-fresh" || f.reopeningOn("agent-03") != "" {
		t.Fatalf("state = %+v", st)
	}
	if c := strings.Join(boxes["agent-03"].snapshotCalls(), "\n"); strings.Contains(c, "restart") {
		t.Fatalf("calls:\n%s", c)
	}
}

// A fleetd that stopped after the session was back, or as it came back, leaves
// a task that goes on.
func TestTheNextFleetdSettlesAReopening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("its session is back", func(t *testing.T) {
		t.Parallel()
		f, boxes, _ := closedAndRotated(t)
		if err := f.Followup(ctx, "T1", "operator", "FIRST", t0.Add(3*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := f.db.BeginReopening(ledger.Reopening{Task: "T1", Worker: "agent-03", Session: "s-agent-03"}, t0.Add(3*time.Hour)); err != nil {
			t.Fatal(err)
		}
		g := again(t, f, boxes)
		if rs, _ := g.db.Reopenings(); len(rs) != 0 || !taskOpen(t, g, "T1") || g.State("agent-03").Task != "T1" {
			t.Fatalf("reopenings %+v, state %+v", rs, g.State("agent-03"))
		}
		th, _ := g.db.TaskThread("T1")
		if last := th[len(th)-1]; !strings.Contains(last.Text, "is open again, and the follow-up did not reach the agent") {
			t.Fatalf("last = %+v", last)
		}
	})
	t.Run("the ledger does not know that it is back", func(t *testing.T) {
		t.Parallel()
		f, boxes, h := closedAndRotated(t)
		var g *Fleet
		h.onRestart = func() error {
			g = again(t, f, boxes)
			return errors.New("fleetd stopped")
		}
		_ = f.Followup(ctx, "T1", "operator", "FIRST", t0.Add(3*time.Hour))
		if st := g.State("agent-03"); taskOpen(t, g, "T1") || st.Task != "" {
			t.Fatalf("not undone: %+v", st)
		}
		th, _ := g.db.TaskThread("T1")
		if last := th[len(th)-1]; last.From != fleetdAgent || !strings.Contains(last.Text, "did not reach the agent") {
			t.Fatalf("last = %+v", last)
		}
		b := boxes["agent-03"]
		b.mu.Lock()
		b.obs.Sessions[0].SessionID = "s-agent-03" // it was running all the same
		b.onStop = func(b *box) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.obs.Sessions[0].SessionID, b.transcript["s-fresh-2"] = "s-fresh-2", "{}\n"
		}
		b.mu.Unlock()
		tick(g, 181*time.Minute) // it is rotated away first
		tick(g, 182*time.Minute)
		if err := g.Followup(ctx, "T1", "operator", "AGAIN", t0.Add(185*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if st := g.State("agent-03"); !taskOpen(t, g, "T1") || st.Task != "T1" || st.SessionID != "s-agent-03" {
			t.Fatalf("state = %+v", st)
		}
	})
}

// A follow-up that was held before the report and arrives after it is owed an
// answer: the report does not speak of it.
func TestAFollowupThatArrivesAfterTheReportIsOwedAnAnswer(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	b := boxes["agent-03"]
	fail := func(err error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.relayErr = err
	}
	fail(agent.ErrUnsent)
	var held *Held
	if err := f.Followup(context.Background(), "T1", "operator", "also mind b.go", t0.Add(30*time.Second)); !errors.As(err, &held) {
		t.Fatalf("err = %v", err)
	}
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 90*time.Minute)
	if w := rowOf(f, "agent-03", tick(f, 91*time.Minute)).Waits; w == nil || !strings.Contains(w.Open, "a message from operator") {
		t.Fatalf("waits = %+v", w)
	}
	fail(nil)
	tick(f, 100*time.Minute)
	now := tick(f, 300*time.Minute)
	if w := rowOf(f, "agent-03", now).Waits; !taskOpen(t, f, "T1") || w == nil || w.Why != fleetapi.WaitSilent {
		t.Fatalf("waits = %+v", w)
	}
}

func TestAnAnswerLetsTheTaskClose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		kind  string
		other bool // it replies to the message before the question
		open  bool
	}{
		"an answer":                       {ledger.KindAnswer, false, false},
		"a word":                          {ledger.KindFYI, false, false},
		"a progress note":                 {ledger.KindProgress, false, true},
		"a question back":                 {ledger.KindQuestion, false, true},
		"an answer to an earlier message": {ledger.KindAnswer, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := given(t, "operator")
			send := func(from, to, kind string, re int64, at time.Duration) int64 {
				id, err := f.SendThread(ctx, fleetapi.ThreadSend{From: from, To: to, Text: "x", Kind: kind, ReplyTo: re}, t0.Add(at))
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			first := send("agent-05", "agent-03", ledger.KindFYI, 0, 10*time.Second)
			q := send("agent-05", "agent-03", ledger.KindQuestion, 0, 20*time.Second)
			if c.other {
				q = first
			}
			send("agent-03", "agent-05", c.kind, q, 30*time.Second)
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			if tick(f, 90*time.Minute); taskOpen(t, f, "T1") != c.open {
				t.Fatalf("open = %v", !c.open)
			}
		})
	}
}

// A question of a task long over does not keep the next one open.
func TestAQuestionOfAnEarlierTaskKeepsNothingOpen(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	if _, err := f.SendThread(context.Background(), fleetapi.ThreadSend{From: "agent-05", To: "agent-03", Text: "which port?", Kind: ledger.KindQuestion}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.Assign(context.Background(), "agent-03", "T2", "operator", "the next", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	says(t, f, "operator", finalReport, "", t0.Add(2*time.Minute))
	if tick(f, 90*time.Minute); taskOpen(t, f, "T2") {
		t.Fatal("kept open by a question of the task before")
	}
}

func TestAQuestionToTheOperatorIsNotToldToTheMember(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com"
	f, _ := given(t, ram)
	says(t, f, "operator", "PRIVATE-TO-OPERATOR?", ledger.KindQuestion, t0.Add(time.Minute))
	var now time.Time
	for m := time.Duration(61); m < 600; m += 60 {
		now = tick(f, m*time.Minute)
	}
	if in, _ := f.InboxOf(ram, 0); len(in) != 0 {
		t.Fatalf("the member was told: %+v", in)
	}
	if in, _ := f.InboxOf("operator", 0); len(in) != 2 || remindersIn([]string{in[1].Text}) != 1 {
		t.Fatalf("the operator was not reminded once: %+v", in)
	}
	if w := rowOf(f, "agent-03", now).Waits; w == nil || w.Of != "" || w.Text != "asks something" {
		t.Fatalf("waits = %+v", w)
	}
}

func TestAFollowupThatOpensATaskNamesItsEndedGrants(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	putSecret(t, f, "deploykey", "made-up-value-123456")
	if err := f.SecretGrant("deploykey", "T1", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	th, _ := f.db.TaskThread("T1")
	if last := th[len(th)-1]; !strings.Contains(last.Text, "secret grants ended with it: deploykey.") {
		t.Fatalf("closing line = %q", last.Text)
	}
	for _, want := range []bool{true, false} { // the second finds it open
		var r FollowReply
		if err := f.Followup(WithFollowReply(context.Background(), &r), "T1", "operator", "deploy it", t0.Add(62*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Warning, "deploykey") != want {
			t.Fatalf("warning = %q", r.Warning)
		}
	}
}

func TestOldFinishedTasksAreAnnouncedOnceAndCloseAFewATick(t *testing.T) {
	t.Parallel()
	yaml, names := strings.TrimSuffix(fleetYAML, "\n"), []string{}
	for i := range 7 {
		names = append(names, fmt.Sprintf("agent-1%d", i))
		yaml += fmt.Sprintf("\n  agent-1%d: {host: kali, token_env: T1%d}", i, i)
	}
	cfg, err := config.Parse([]byte(yaml + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	db := openLedger(t, filepath.Join(cfg.StateDir, "fleet.db"))
	boxes := map[string]*box{}
	for _, n := range append([]string{"agent-03", "agent-05", "karmax"}, names...) {
		boxes[n] = &box{transcript: map[string]string{"s-" + n: "{}\n"}, obs: healthy(n)}
	}
	start := func() (*Fleet, *outbox) {
		out := &outbox{}
		f, err := New(cfg, db, func(n string) Box { return boxes[n] }, out, out)
		if err != nil {
			t.Fatal(err)
		}
		f.relayBackoff, f.soonEvery = nil, 0
		t.Cleanup(f.Shutdown)
		return f, out
	}
	f, _ := start()
	tick(f, 0)
	for _, n := range names {
		if err := f.Assign(context.Background(), n, "T-"+n, "operator", "work", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.Tell(context.Background(), n, "operator", finalReport, t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	said := func(o *outbox) (n int) {
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, a := range o.alerts {
			if strings.HasPrefix(a, "7 finished tasks close in 1h") && strings.Contains(a, "close_reported_after: 0") {
				n++
			}
		}
		return n
	}
	f, out := start()
	tick(f, 6*time.Hour)
	if tick(f, 6*time.Hour+time.Minute); said(out) != 1 {
		t.Fatalf("alerts = %q", out.alerts)
	}
	f, out = start()
	tick(f, 7*time.Hour)
	if said(out) != 0 {
		t.Fatal("announced twice")
	}
	open := func() (n int) {
		for _, a := range names {
			if taskOpen(t, f, "T-"+a) {
				n++
			}
		}
		return n
	}
	for i, want := range []int{2, 0} {
		if tick(f, 8*time.Hour+time.Duration(i)*time.Minute); open() != want {
			t.Fatalf("tick %d: %d open, want %d", i, open(), want)
		}
	}
}
