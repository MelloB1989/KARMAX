package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestReviewWhatAPeerWaitsForKeepsTheTaskOpen(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		kind string
		at   time.Duration
	}{
		"a blocker after the report":   {ledger.KindBlocker, 2 * time.Minute},
		"a question before the report": {ledger.KindQuestion, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := given(t, "operator")
			ask := func() {
				if _, err := f.SendThread(context.Background(), fleetapi.ThreadSend{From: "agent-05", To: "agent-03", Text: "I need the cart API", Kind: c.kind}, t0.Add(c.at)); err != nil {
					t.Fatal(err)
				}
			}
			if c.at < time.Minute {
				ask()
			}
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			if c.at > time.Minute {
				ask()
			}
			if tick(f, 90*time.Minute); !taskOpen(t, f, "T1") {
				t.Fatal("closed though a peer still waits for a word from it")
			}
		})
	}
}

// A message that is held for the agent is not lost to the close.
func TestReviewAHeldMessageKeepsTheTaskOpen(t *testing.T) {
	t.Parallel()
	for name, send := range map[string]func(f *Fleet) (before bool, err error){
		"a follow-up held before the report": func(f *Fleet) (bool, error) {
			return true, f.Followup(context.Background(), "T1", "operator", "also mind b.go", t0.Add(30*time.Second))
		},
		"a peer's word held after the report": func(f *Fleet) (bool, error) {
			return false, f.Tell(context.Background(), "agent-05", "agent-03", "the port is 8080", t0.Add(2*time.Minute))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := given(t, "operator")
			b := boxes["agent-03"]
			hold := func() (before bool) {
				b.mu.Lock()
				b.relayErr = agent.ErrUnsent
				b.mu.Unlock()
				before, err := send(f)
				var held *Held
				if !errors.As(err, &held) {
					t.Fatalf("not held: %v", err)
				}
				return before
			}
			if strings.Contains(name, "before") {
				hold()
			}
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			if strings.Contains(name, "after") {
				hold()
			}
			tick(f, 90*time.Minute)
			open := taskOpen(t, f, "T1")
			b.mu.Lock()
			b.relayErr = nil
			b.calls = nil
			b.mu.Unlock()
			tick(f, 5*time.Hour)
			if !open {
				t.Fatalf("closed with a message still queued for the agent; sent once it could be: %q", b.snapshotCalls())
			}
		})
	}
}

// hookBox is a box that runs onRestart as a session is resumed in it.
type hookBox struct {
	*box
	onRestart func() error
}

func (b *hookBox) Restart(ctx context.Context, sid string) error {
	if b.onRestart != nil {
		if err := b.onRestart(); err != nil {
			return err
		}
	}
	return b.box.Restart(ctx, sid)
}

// closedAndRotated is a fleet whose T1 closed by itself and whose agent has a
// fresh session, with a hook in the resume of the old one.
func closedAndRotated(t *testing.T) (*Fleet, map[string]*box, *hookBox) {
	t.Helper()
	f, boxes := given(t, "operator")
	b := boxes["agent-03"]
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	tick(f, 62*time.Minute)
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-fresh"
	b.mu.Unlock()
	b.transcript["s-fresh"] = "{}\n"
	tick(f, 63*time.Minute)
	h := &hookBox{box: b}
	g, err := New(f.cfg, f.db, func(n string) Box {
		if n == "agent-03" {
			return h
		}
		return boxes[n]
	}, &outbox{}, &outbox{})
	if err != nil {
		t.Fatal(err)
	}
	g.relayBackoff, g.soonEvery = f.relayBackoff, 0
	t.Cleanup(g.Shutdown)
	if st := g.State("agent-03"); st.SessionID != "s-fresh" || st.Task != "" || taskOpen(t, g, "T1") {
		t.Fatalf("setup: %+v", st)
	}
	return g, boxes, h
}

// A second follow-up while the first still brings the session back (its skills
// are installed, its host's code is brought up to date) waits for it, or is
// refused: it must not go to the session that is about to be replaced.
func TestReviewASecondFollowupDuringAReopenIsNotLost(t *testing.T) {
	t.Parallel()
	f, boxes, _ := closedAndRotated(t)
	mu, _ := skillLocks.LoadOrStore(skillKey{f, "agent-03"}, &sync.Mutex{})
	mu.(*sync.Mutex).Lock() // the reopening is at its skills
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- f.Followup(context.Background(), "T1", "operator", "FIRST", t0.Add(3*time.Hour)) }()
	for i := 0; !taskOpen(t, f, "T1"); i++ {
		if i > 500 {
			t.Fatal("not reserved")
		}
		time.Sleep(10 * time.Millisecond)
	}
	go func() { second <- f.Followup(context.Background(), "T1", "operator", "SECOND", t0.Add(3*time.Hour)) }()
	time.Sleep(time.Second)
	mu.(*sync.Mutex).Unlock()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		return // said, not lost
	}
	calls := strings.Join(boxes["agent-03"].snapshotCalls(), "\n")
	if i, j := strings.Index(calls, "SECOND"), strings.Index(calls, "restart s-agent-03"); i < j {
		t.Fatalf("the second follow-up was reported delivered, to the session that was then replaced:\n%s", calls)
	}
}

// fleetd stops while a follow-up brings a session back: the next one must not
// take the task for open in the empty session that was there.
func TestReviewARestartDuringAReopenLeavesNoTaskInAStrangeSession(t *testing.T) {
	t.Parallel()
	f, boxes, h := closedAndRotated(t)
	h.onRestart = func() error {
		g := again(t, f, boxes) // what the next fleetd finds
		tick(g, 181*time.Minute)
		st := g.State("agent-03")
		err := g.Followup(context.Background(), "T1", "operator", "AGAIN", t0.Add(182*time.Minute))
		if st.Task == "T1" && st.SessionID == "s-fresh" && err == nil {
			t.Errorf("the follow-up went, without a word, to session %s, which knows nothing of T1", st.SessionID)
		}
		return errors.New("fleetd stopped")
	}
	_ = f.Followup(context.Background(), "T1", "operator", "FIRST", t0.Add(3*time.Hour))
}

func TestReviewTheEndOfASecretGrantIsSaid(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	putSecret(t, f, "deploykey", "made-up-value-123456")
	if err := f.SecretGrant("deploykey", "T1", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	if err := f.Followup(context.Background(), "T1", "operator", "deploy it", t0.Add(61*time.Minute)); err != nil {
		if strings.Contains(err.Error(), "deploykey") {
			return
		}
		t.Fatal(err)
	}
	said := strings.Join(boxes["agent-03"].snapshotCalls(), "\n")
	th, _ := f.db.TaskThread("T1")
	for _, m := range th {
		said += "\n" + m.Text
	}
	granted, err := f.db.Granted("deploykey", "agent-03", "T1", "", t0.Add(62*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !granted && !strings.Contains(said, "deploykey") {
		t.Fatal("the task is open again without its secret, and neither its giver nor its agent was told")
	}
}

// Old reported tasks at the first start after the update.
func TestReviewOldTasksDoNotAllCloseInOneTickUnannounced(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	boxes["agent-05"].transcript["s-agent-05"] = `{"type":"user"}` + "\n"
	if err := f.Assign(context.Background(), "agent-05", "T2", "operator", "the other", t0); err != nil {
		t.Fatal(err)
	}
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	if err := f.Tell(context.Background(), "agent-05", "operator", strings.ReplaceAll(finalReport, "agent-03", "agent-05"), t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	out := &outbox{}
	g, err := New(f.cfg, f.db, func(n string) Box { return boxes[n] }, out, out)
	if err != nil {
		t.Fatal(err)
	}
	g.relayBackoff, g.soonEvery = f.relayBackoff, 0
	t.Cleanup(g.Shutdown)
	const later = 6 * time.Hour
	tick(g, later)
	tick(g, later+59*time.Minute)
	if !taskOpen(t, g, "T1") || !taskOpen(t, g, "T2") {
		t.Fatal("closed early")
	}
	in, _ := g.InboxOf("operator", 0)
	tick(g, later+60*time.Minute)
	out.mu.Lock()
	defer out.mu.Unlock()
	if !taskOpen(t, g, "T1") && !taskOpen(t, g, "T2") && len(in) == 2 && len(out.alerts) == 0 {
		t.Fatal("every old task closed in one tick, with nothing said before")
	}
}

// What an agent wrote to the operator is not told to the member whose task it is on.
func TestReviewAReminderTellsAMemberNothingOfWhomItAsks(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com"
	f, _ := given(t, ram)
	says(t, f, "operator", "needs: PRIVATE-TO-OPERATOR\ndone", "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	tick(f, 62*time.Minute)
	in, err := f.InboxOf(ram, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range in {
		if strings.Contains(m.Text, "PRIVATE-TO-OPERATOR") {
			t.Fatalf("the member was told: %s", m.Text)
		}
	}
}

// A guest sees the whole of its own task's waits (server/sight.go blank).
func TestReviewAMembersRowNamesNobodyElse(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com"
	f, _ := given(t, ram)
	says(t, f, ram, finalReport, "", t0.Add(time.Minute))
	if _, err := f.SendThread(context.Background(), fleetapi.ThreadSend{From: "agent-05", To: "agent-03", Text: "which port?", Kind: ledger.KindQuestion}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	tick(f, 90*time.Minute)
	now := tick(f, 91*time.Minute)
	if w := rowOf(f, "agent-03", now).Waits; w != nil && strings.Contains(w.Open, "agent-05") {
		t.Fatalf("a member's row names whom its agent talks with: %+v", w)
	}
}

// A lent agent at work for another guest shows no task, and not whom it asks.
func TestReviewAGuestsSnapshotDoesNotSayWhomAnotherGuestsAgentAsks(t *testing.T) {
	t.Parallel()
	full := &fullSnapshot{s: &fleetapi.Snapshot{
		Tasks: []fleetapi.Task{{ID: "T-pal", Agent: "agent-03", Assigner: "pal@example.com"}},
		Workers: []fleetapi.Worker{{Agent: "agent-03", State: "waiting", Task: "T-pal",
			Waits: &fleetapi.Waits{Why: fleetapi.WaitAsks, Text: "asks pal@example.com", Of: "pal@example.com"}}},
	}}
	s := scopeSnapshot(full, []string{"agent-03"}, fleetapi.Me{Name: "ram@example.com"})
	if len(s.Workers) != 1 || s.Workers[0].Task != "" {
		t.Fatalf("workers = %+v", s.Workers)
	}
	if w := s.Workers[0].Waits; w != nil && (w.Of != "" || strings.Contains(w.Text, "pal@")) {
		t.Fatalf("another guest's name in the snapshot: %+v", w)
	}
}
