package daemon

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

func finish(k *karmaxFake) {
	k.do(func() { k.items["w_a"].Status, k.items["w_a"].Outcome = "done", "merged" })
}

// An agent that handed in its result is not woken to be told to stop; it hears of the end with its next instruction.
func TestItemFinishedAfterTheReportWakesNobody(t *testing.T) {
	t.Parallel()
	f, boxes, k := startItem(t)
	b := boxes["agent-03"]
	if err := f.Tell(context.Background(), "agent-03", "operator", "done", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	finish(k)
	pass(f, t0.Add(10*time.Minute))
	pass(f, t0.Add(20*time.Minute))
	if n := workRelays(b); n != 1 {
		t.Fatalf("woken after its report: %q", b.snapshotCalls())
	}
	if err := f.Followup(context.Background(), "T1", "operator", "one more thing", t0.Add(25*time.Minute)); err != nil {
		t.Fatal(err)
	}
	pass(f, t0.Add(30*time.Minute))
	pass(f, t0.Add(40*time.Minute))
	if n := workRelays(b); n != 3 || !strings.Contains(lastRelay(b), "is finished (done)") {
		t.Errorf("at work again, it is told once: %d, %q", n, lastRelay(b))
	}
}

// A word on progress is no result: that agent is still at work, and is told to stop.
func TestItemFinishedAfterAProgressNoteStopsTheAgent(t *testing.T) {
	t.Parallel()
	f, boxes, k := startItem(t)
	if err := f.TellKind(context.Background(), "agent-03", "operator", "halfway", ledger.KindProgress, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	finish(k)
	pass(f, t0.Add(10*time.Minute))
	if b := boxes["agent-03"]; !strings.Contains(lastRelay(b), "Stop work on it") {
		t.Errorf("calls %q", b.snapshotCalls())
	}
}

func TestWorkNoteHasALimit(t *testing.T) {
	t.Parallel()
	f, _, _ := startItem(t)
	if err := f.WorkNote(workCtx, "agent-03", "", "", strings.Repeat("é", maxWorkNote+1), t0); !errors.Is(err, ErrBadInput) {
		t.Errorf("a note too long: %v", err)
	}
	if err := f.WorkNote(workCtx, "agent-03", "", "", strings.Repeat("é", maxWorkNote), t0); err != nil {
		t.Errorf("the longest note there may be: %v", err)
	}
}

func TestWorkNoteOnATaskThatIsNotTheOperatorsIsRefused(t *testing.T) {
	t.Parallel()
	f, _, _ := startItem(t)
	if err := f.db.SetTaskAdminWork("T1", false); err != nil {
		t.Fatal(err)
	}
	if err := f.WorkNote(workCtx, "agent-03", "", "", "x", t0); !errors.Is(err, ErrForbidden) {
		t.Errorf("a note on it: %v", err)
	}
}

// What a task lost it does not give up when it closes, though KARMAX names it the owner again.
func TestWorkClosedTaskLeavesAnItemItLost(t *testing.T) {
	t.Parallel()
	f, _, k := startItem(t)
	if err := errors.Join(f.db.SetTaskOwn("T1", ledger.OwnOther, 1), f.Close("agent-03", "T1", "done", "", "", t0)); err != nil {
		t.Fatal(err)
	}
	pass(f, t0.Add(time.Minute))
	pass(f, t0.Add(time.Hour))
	if !ownedBy(k.items["w_a"].Owner, "T1") {
		t.Error("the item was released")
	}
}

// An item somebody took over stays theirs: neither free again nor lapsed is it claimed back, or its news told.
func TestWorkItemOnceLostIsNotClaimedBack(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(k *karmaxFake){
		"free":   func(k *karmaxFake) { k.items["w_a"].Owner = outbound.WorkOwner{} },
		"lapsed": func(k *karmaxFake) { k.items["w_a"].Epoch--; lapse(k); k.free = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes, k := startItem(t)
			k.do(func() { k.items["w_a"].Owner = outbound.WorkOwner{Kind: "operator"}; k.items["w_a"].Epoch++ })
			pass(f, t0.Add(10*time.Minute))
			b := boxes["agent-03"]
			if workOf(t, f, "T1").Own != ledger.OwnOther {
				t.Fatalf("not lost: %+v", workOf(t, f, "T1"))
			}
			n := workRelays(b)
			k.do(func() { set(k); k.items["w_a"].NextStep = "something new" })
			if w := workOf(t, f, "T1"); name == "lapsed" && k.items["w_a"].Epoch != w.Epoch+1 {
				t.Fatalf("epoch %d, the task's %d: not what a lapse looks like", k.items["w_a"].Epoch, w.Epoch)
			}
			pass(f, t0.Add(time.Hour))
			pass(f, t0.Add(2*time.Hour))
			if ownedBy(k.items["w_a"].Owner, "T1") || workRelays(b) != n {
				t.Errorf("owner %+v, last %q", k.items["w_a"].Owner, lastRelay(b))
			}
		})
	}
}

// With packs off a task leaves nothing in task_work.
func TestPackOffWritesNoRow(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	workRun(t, f, RunRequest{Task: "T1", Repo: "anvil"}, t0)
	task, err := f.db.Task("T1")
	if err != nil {
		t.Fatal(err)
	}
	if task.Work != nil {
		t.Errorf("task_work: %+v", *task.Work)
	}
	raw := rawLedger(t, f)
	var n int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM task_work`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows, %v", n, err)
	}
}

func TestWorkTellHidesASecretAndIsSaidOnce(t *testing.T) {
	t.Parallel()
	f, boxes, _ := startItem(t)
	putSecret(t, f, "db", "password-0123456789")
	task, err := f.db.Task("T1")
	if err != nil {
		t.Fatal(err)
	}
	b := boxes["agent-03"]
	n := workRelays(b)
	for range 2 {
		if !f.tellAgent(context.Background(), *task, "log in with password-0123456789", t0) {
			t.Fatal("not told")
		}
	}
	if s := lastRelay(b); !strings.Contains(s, "[secret:db]") || strings.Contains(s, "0123456789") || workRelays(b) != n+1 {
		t.Errorf("told %d times: %q", workRelays(b)-n, s)
	}
}

func rawLedger(t *testing.T, f *Fleet) *sql.DB {
	t.Helper()
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return raw
}
