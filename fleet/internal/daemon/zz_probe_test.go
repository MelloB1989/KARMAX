package daemon

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A new assignment supersedes the old task and its session goes on: the next person must not read what the last one's agent opened.
func TestProbeAnotherPersonsSkillsAreNotShown(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	b.transcript["s-agent-03"] = opens("c1", "acme-merger", minute(1))
	ok(t, f.Assign(t.Context(), "agent-03", "T2", "ram@example.com", "", minute(5)))
	ok(t, f.Tell(t.Context(), "agent-03", "ram@example.com", "T2 is done", minute(6)))
	if s := skillsNow(t, f, "T2"); s != nil && strings.Contains(opened(s), "acme-merger") {
		t.Errorf("ram@example.com's T2 shows the operator's T1 skill: %+v", s.Opened)
	}
}

// T1, then T2, then T1 again in one session: T2's skill is not T1's.
func TestProbeATaskGivenAgainDoesNotCountTheOneBetween(t *testing.T) {
	t.Parallel()
	f, _ := skillsTask(t)
	ok(t, f.assign("agent-03", "T2", "operator", minute(5)))
	ok(t, f.assign("agent-03", "T1", "operator", minute(10)))
	ok(t, f.keepSkills(t.Context(), "agent-03", "s-agent-03", "T1", &agent.Transcript{Main: []byte(opens("c1", "worktrunk", minute(1)) + opens("c2", "only-t2", minute(7)))}, time.Time{}, minute(12)))
	if s := skillsNow(t, f, "T1"); strings.Contains(opened(s), "only-t2 1") {
		t.Errorf("T1 counts what T2 opened: %s", opened(s))
	}
}

func TestProbeAnUndatedUse(t *testing.T) {
	t.Parallel()
	f, _ := skillsTask(t)
	ok(t, f.keepSkills(t.Context(), "agent-03", "s-agent-03", "T1", &agent.Transcript{Main: []byte(`{"type":"assistant","timestamp":"broken","message":{"content":[{"type":"tool_use","id":"c1","name":"Skill","input":{"skill":"edit-video"}}]}}` + "\n")}, time.Time{}, minute(3)))
	if s := skillsNow(t, f, "T1"); len(s.Opened) > 0 && s.Opened[0].First.Year() < 2000 {
		t.Errorf("a use with a damaged time: %+v", s.Opened[0])
	}
}

// bigDesk serves one lead transcript: a line longer than leadPieceMax, then a good one.
type bigDesk struct {
	*closeDesk
	mu2  sync.Mutex
	body string
	read int
}

func (d *bigDesk) TranscriptFrom(_ context.Context, _, _ string, from int64, limit int) ([]byte, error) {
	d.mu2.Lock()
	defer d.mu2.Unlock()
	rest := d.body[min(int(from), len(d.body)):]
	b := []byte(rest[:min(limit, len(rest))])
	d.read += len(b)
	return b, nil
}

func TestProbeALeadsHugeLineIsPassed(t *testing.T) {
	f, _, fd, _ := projectFleet(t, shopPlan)
	d := &bigDesk{closeDesk: &closeDesk{fakeDesk: fd, f: f, session: "lead-1"}, body: strings.Repeat("x", leadPieceMax+10) + "\n" + opens("l1", "grilling", minute(1))}
	f.SetLeadDesk(d)
	_, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0)
	ok(t, err)
	f.Settle()
	_, err = f.db.SetLeadSession("shop", "lead-1")
	ok(t, err)
	for range 3 {
		f.keepLeadSkills(t.Context(), "shop", minute(2))
	}
	if us, _, _, err := f.db.SkillUses(ledger.SkillsOfLead, "shop"); err != nil || len(us) != 1 {
		t.Errorf("after 3 looks: %+v %v; %d MiB read, offsets %v", us, err, d.read>>20, f.proj.skillsRead)
	}
}

// slowPull is a container that does not answer until its reader gives up.
type slowPull struct{ Box }

func (slowPull) PullTranscript(ctx context.Context, _ string) (*agent.Transcript, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestProbeAHungContainerHoldsAReport15s(t *testing.T) {
	t.Parallel()
	f, bx := skillsTask(t)
	bx.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1))
	inner := f.box
	f.box = func(n string) Box { return slowPull{inner(n)} }
	at := time.Now()
	ok(t, f.Tell(t.Context(), "agent-03", "operator", "all is done", minute(2)))
	t.Logf("held %v", time.Since(at))
	if d := time.Since(at); d > 17*time.Second {
		t.Errorf("held %v", d)
	}
	if got := lastReport(t, f, "T1"); !strings.Contains(got, "all is done") {
		t.Errorf("lost: %q", got)
	}
}

// The agent's client hangs up while its transcript is read.
func TestProbeAReportWhoseClientHungUp(t *testing.T) {
	t.Parallel()
	f, bx := skillsTask(t)
	bx.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1))
	inner := f.box
	f.box = func(n string) Box { return slowPull{inner(n)} }
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(time.Second, cancel)
	err := f.Tell(ctx, "agent-03", "operator", "all is done", minute(2))
	r, rerr := f.Result("T1")
	ok(t, rerr)
	n := 0
	for _, x := range r.Reports {
		if strings.Contains(x.Text, "all is done") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("filed %d times, Tell says %v", n, err)
	}
}

func TestProbeTwoReportsAtOnce(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	b.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := f.Tell(t.Context(), "agent-03", "operator", fmt.Sprintf("done %d", i), minute(2)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if s := skillsNow(t, f, "T1"); opened(s) != "worktrunk 1" {
		t.Errorf("%+v", s)
	}
}

func TestProbeCostOfABigTranscript(t *testing.T) {
	f, _ := skillsTask(t)
	line := `{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"` + strings.Repeat("lorem ipsum ", 800) + `"}]}}` + "\n"
	tr := &agent.Transcript{Main: []byte(strings.Repeat(line, 200<<20/len(line)))}
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	at := time.Now()
	ok(t, f.keepSkills(t.Context(), "agent-03", "s-agent-03", "T1", tr, time.Time{}, minute(3)))
	runtime.ReadMemStats(&m1)
	t.Logf("%d MiB: %v, %d MiB allocated", len(tr.Main)>>20, time.Since(at), (m1.TotalAlloc-m0.TotalAlloc)>>20)
}

func TestProbeOldLedgerStarts(t *testing.T) {
	t.Parallel()
	f, _ := skillsTask(t)
	raw := rawLedger(t, f)
	for _, q := range []string{"DROP TABLE skill_uses", "DROP TABLE skill_looks"} {
		_, err := raw.Exec(q)
		ok(t, err)
	}
	db, err := ledger.Open(f.cfg.StateDir + "/fleet.db")
	ok(t, err)
	defer db.Close()
	if _, at, _, err := db.SkillUses(ledger.SkillsOfTask, "T1"); err != nil || !at.IsZero() {
		t.Errorf("%v %v", at, err)
	}
}
