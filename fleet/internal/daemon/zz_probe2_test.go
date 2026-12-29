package daemon

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
)

// T1 is open on agent-03 while agent-05 works on T2; then T1 is given to agent-05, whose conversation goes on.
func movedTask(t *testing.T, by string) *Fleet {
	t.Helper()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	_, err := f.Run(t.Context(), RunRequest{Brief: "cut the video", Task: "T1", Agent: "agent-03", Skills: []string{"edit-video"}, AdminWork: true}, t0)
	ok(t, err)
	ok(t, f.Assign(t.Context(), "agent-05", "T2", by, "", minute(2)))
	boxes["agent-05"].transcript["s-agent-05"] = opens("c1", "acme-merger", minute(5)) + opens("c2", "edit-video", minute(6))
	ok(t, f.Assign(t.Context(), "agent-05", "T1", "operator", "", minute(10)))
	return f
}

// What agent-05 did for T2 while T1 was open on agent-03 is not T1's own.
func TestProbe2AMovedTaskDoesNotCountItsNewAgentsOldWork(t *testing.T) {
	t.Parallel()
	f := movedTask(t, "operator")
	ok(t, f.Tell(t.Context(), "agent-05", "operator", "T1 is done", minute(12)))
	if s := skillsNow(t, f, "T1"); opened(s) != "acme-merger 0, edit-video 0" {
		t.Errorf("T1 counts what agent-05 opened for T2: %s", opened(s))
	}
}

// The same, T2 another person's, who then gives it to another agent.
func TestProbe2AMovedTaskShowsNoOtherPersonsSkill(t *testing.T) {
	t.Parallel()
	f := movedTask(t, "ram@example.com")
	ok(t, f.Assign(t.Context(), "agent-03", "T2", "ram@example.com", "", minute(11)))
	ok(t, f.Tell(t.Context(), "agent-05", "operator", "T1 is done", minute(12)))
	if s := skillsNow(t, f, "T1"); s != nil && len(s.Opened) > 0 {
		t.Errorf("the operator's T1 shows what ram@example.com's T2 opened: %s", opened(s))
	}
}

// 60 MiB of short lines, each a failed call: under skillsReadMost, so a report reads it.
func TestProbe2AReportIsNotHeldByItsLedgerWrites(t *testing.T) {
	f, b := skillsTask(t)
	var s strings.Builder
	for i := 0; s.Len() < 60<<20; i++ {
		s.WriteString(fails(fmt.Sprintf("c%d", i)))
	}
	b.transcript["s-agent-03"] = s.String()
	other := make(chan time.Duration, 1)
	go func() { // another caller of the ledger, all the while
		var worst time.Duration
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			at := time.Now()
			_, _ = f.db.Task("T1")
			worst = max(worst, time.Since(at))
		}
		other <- worst
	}()
	at := time.Now()
	ok(t, f.Tell(t.Context(), "agent-03", "operator", "the video is cut", minute(2)))
	d := time.Since(at)
	t.Logf("the report was held %v; another read of the ledger waited up to %v", d, <-other)
	if d > 17*time.Second {
		t.Errorf("held %v", d)
	}
}

func TestProbe2ThirtyReportsAtOnce(t *testing.T) {
	f, _ := skillsTask(t)
	line := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"` + strings.Repeat("lorem ipsum ", 800) + `"}]}}` + "\n"
	tr := &agent.Transcript{Main: []byte(strings.Repeat(line, 60<<20/len(line)))}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	at := time.Now()
	var wg sync.WaitGroup
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.keepSkills(t.Context(), "agent-03", "s-agent-03", "T1", tr, time.Time{}, minute(3)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	runtime.ReadMemStats(&m1)
	t.Logf("30 of 60 MiB: %v, %d MiB allocated", time.Since(at), (m1.TotalAlloc-m0.TotalAlloc)>>20)
}

// A member's task shows them what the operator's agent opened.
func TestProbe2AMembersMovedTaskShowsNoOperatorsSkill(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-03", "R1", "ram@example.com", "", minute(0)))
	ok(t, f.Assign(t.Context(), "agent-05", "O1", "operator", "", minute(2)))
	boxes["agent-05"].transcript["s-agent-05"] = opens("c1", "acme-merger", minute(5))
	ok(t, f.Assign(t.Context(), "agent-05", "R1", "ram@example.com", "", minute(10)))
	ok(t, f.Assign(t.Context(), "agent-03", "O1", "operator", "", minute(11)))
	ok(t, f.Tell(t.Context(), "agent-05", "ram@example.com", "R1 is done", minute(12)))
	if s := skillsNow(t, f, "R1"); s != nil && len(s.Opened) > 0 {
		t.Errorf("ram@example.com's R1 shows what the operator's O1 opened: %s", opened(s))
	}
}

// A session parked on agent-03 is restored on agent-05 (resumeSession) under a new task: its transcript has the old times,
// when agent-05 had ram@example.com's X.
func restoredSession(t *testing.T) *Fleet {
	t.Helper()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-03", "shop-1", "lead-shop", "", minute(0)))
	ok(t, f.Assign(t.Context(), "agent-05", "X", "ram@example.com", "", minute(0)))
	ok(t, f.db.CloseTask("shop-1", minute(8), "parked", "", ""))
	ok(t, f.db.CloseTask("X", minute(9), "done", "", ""))
	ok(t, f.assign("agent-05", "shop-1b", "lead-shop", minute(20)))
	ok(t, f.db.SetTaskSkills("shop-1b", []string{"acme-merger"}))
	boxes["agent-05"].transcript["s-agent-05"] = opens("c1", "acme-merger", minute(5)) + opens("c2", "worktrunk", minute(21))
	return f
}

func TestProbe2ARestoredSessionsSkillsAreNotAnothersTasks(t *testing.T) {
	t.Parallel()
	f := restoredSession(t)
	_, err := f.archiveSession(t.Context(), "agent-05", f.box("agent-05"), f.State("agent-05"), "s-agent-05", "shop-1b", "done", minute(30))
	ok(t, err)
	if s := skillsNow(t, f, "X"); s != nil && len(s.Opened) > 0 {
		t.Errorf("ram@example.com's X shows what lead-shop's session opened on agent-03: %s", opened(s))
	}
}

func TestProbe2ARestoredSessionOpenedItsSkill(t *testing.T) {
	t.Parallel()
	f := restoredSession(t)
	ok(t, f.Tell(t.Context(), "agent-05", "operator", "shop is done", minute(25)))
	if got := lastReport(t, f, "shop-1b"); strings.Contains(got, "not opened") {
		t.Errorf("the conversation opened it before it was parked: %q", got)
	}
}
