package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func opens(id, skill string, at time.Time) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Skill","input":{"skill":%q}}]}}`+"\n",
		at.UTC().Format(time.RFC3339Nano), id, skill)
}

func fails(id string) string {
	return fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":%q,"is_error":true}]}}`+"\n", id)
}

// skillsTask is T1 on agent-03 of the operator's, given edit-video.
func skillsTask(t *testing.T) (*Fleet, *box) {
	t.Helper()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	_, err := f.Run(t.Context(), RunRequest{Brief: "cut the video", Task: "T1", Agent: "agent-03", Skills: []string{"edit-video"}, AdminWork: true}, t0)
	ok(t, err)
	return f, boxes["agent-03"]
}

func skillsNow(t *testing.T, f *Fleet, task string) *fleetapi.TaskSkills {
	t.Helper()
	r, err := f.Result(task)
	ok(t, err)
	return r.Skills
}

func lastReport(t *testing.T, f *Fleet, task string) string {
	t.Helper()
	r, err := f.Result(task)
	ok(t, err)
	if len(r.Reports) == 0 {
		t.Fatal("no reports")
	}
	return r.Reports[len(r.Reports)-1].Text
}

func opened(s *fleetapi.TaskSkills) string {
	var out []string
	for _, u := range s.Opened {
		out = append(out, fmt.Sprintf("%s %d", u.Skill, u.Times))
	}
	return strings.Join(out, ", ")
}

func TestAReportSaysWhichGivenSkillWasNotOpened(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	if s := skillsNow(t, f, "T1"); s == nil || s.ReadAt != nil || !slices.Equal(s.Given, []string{"edit-video"}) || len(s.NotOpened) != 0 {
		t.Fatalf("before its session was read: %+v", s)
	}
	const note = "[fleetd] given but not opened: edit-video"
	tell := func(text, kind string, at time.Time) string {
		t.Helper()
		ok(t, f.TellKind(t.Context(), "agent-03", "operator", text, kind, at))
		return lastReport(t, f, "T1")
	}
	// It opened another, and tried this one in vain.
	b.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1)) + opens("c2", "edit-video", minute(2)) + fails("c2")
	if got := tell("halfway", "progress", minute(3)); strings.Contains(got, "not opened") {
		t.Errorf("a progress note got the line: %q", got)
	}
	if got := tell("cut it. done", "", minute(4)); !strings.Contains(got, note) {
		t.Errorf("the report says %q", got)
	}
	if s := skillsNow(t, f, "T1"); opened(s) != "worktrunk 1" || !slices.Equal(s.NotOpened, []string{"edit-video"}) || s.ReadAt == nil {
		t.Errorf("after the report: %+v", s)
	}
	// Then it did open it, twice; what was read before does not count again.
	b.transcript["s-agent-03"] += opens("c3", "edit-video", minute(5)) + opens("c4", "edit-video", minute(6))
	if got := tell("cut it again. done", "", minute(7)); strings.Contains(got, "not opened") {
		t.Errorf("the second report says %q", got)
	}
	s := skillsNow(t, f, "T1")
	if opened(s) != "worktrunk 1, edit-video 2" || len(s.NotOpened) != 0 || !s.Opened[1].First.Equal(minute(5)) {
		t.Errorf("after the second report: %+v", s)
	}
}

func TestATranscriptThatCannotBeReadSaysNothing(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	b.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1))
	inner := f.box
	f.box = func(name string) Box { return noPull{inner(name)} }
	ok(t, f.Tell(t.Context(), "agent-03", "operator", "all is done", minute(2)))
	if got, s := lastReport(t, f, "T1"), skillsNow(t, f, "T1"); strings.Contains(got, "not opened") || s.ReadAt != nil || len(s.NotOpened) != 0 {
		t.Errorf("report %q, skills %+v", got, s)
	}
}

type noPull struct{ Box }

func (noPull) PullTranscript(context.Context, string) (*agent.Transcript, error) {
	return nil, errors.New("the container is away")
}

func TestSkillsStayWhenTheSessionIsGone(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	b.transcript["s-agent-03"] = opens("c1", "worktrunk", minute(1)) + opens("c2", "worktrunk", minute(9))
	ok(t, f.Done("agent-03", "T1", "done", "", "", minute(5)))
	f.Tick(t.Context(), minute(10))
	f.Settle()
	if !slices.Contains(b.snapshotCalls(), "delete s-agent-03") {
		t.Fatalf("the session was not archived: %q", b.snapshotCalls())
	}
	delete(b.transcript, "s-agent-03")
	// What came after its close is not its.
	s := skillsNow(t, f, "T1")
	if opened(s) != "worktrunk 1" || len(s.NotOpened) != 1 {
		t.Errorf("%+v", s)
	}
}

func TestSubagentsSkillsCount(t *testing.T) {
	t.Parallel()
	f, _ := skillsTask(t)
	ok(t, f.keepSkills(t.Context(), "agent-03", "s-agent-03", "T1", &agent.Transcript{Main: []byte(opens("c1", "worktrunk", minute(1))), Sub: map[string][]byte{
		"subagents/agent-1.jsonl":     []byte(opens("c2", "edit-video", minute(2))),
		"subagents/agent-1.meta.json": []byte("{}"),
	}}, time.Time{}, minute(3)))
	if s := skillsNow(t, f, "T1"); opened(s) != "worktrunk 1, edit-video 1" {
		t.Errorf("%+v", s)
	}
}

// readingDesk is a lead's desk with transcripts to read a part of.
type readingDesk struct {
	*closeDesk
	from []int64
}

func (d *readingDesk) TranscriptFrom(_ context.Context, _, id string, from int64, limit int) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.transcripts[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	d.from = append(d.from, from)
	rest := b[min(int(from), len(b)):]
	return []byte(rest[:min(limit, len(rest))]), nil
}

func TestProjectTimeShowsTheSkillsOfTasksAndLead(t *testing.T) {
	t.Parallel()
	f, boxes, fd, _ := projectFleet(t, shopPlan)
	withSkills(t, f)
	first := opens("l1", "grilling", minute(1))
	d := &readingDesk{closeDesk: &closeDesk{fakeDesk: fd, f: f, session: "lead-1", transcripts: map[string]string{"lead-1": first + `{"type":"assis`}}}
	f.SetLeadDesk(d)
	_, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0)
	ok(t, err)
	f.Settle()
	_, err = f.db.SetLeadSession("shop", "lead-1")
	ok(t, err)
	cart := planTask(t, f, "cart")
	ft, err := f.db.Task(cart.Task)
	ok(t, err)
	boxes[ft.Agent].transcript["s-"+ft.Agent] = opens("c1", "worktrunk", minute(1))
	report := func(at time.Time) {
		t.Helper()
		var held *Held
		if err := f.Tell(t.Context(), ft.Agent, "lead-shop", "the cart is built. done", at); err != nil && !errors.As(err, &held) {
			t.Fatal(err)
		}
		f.Settle()
	}
	report(minute(2))
	if got := lastReport(t, f, cart.Task); !strings.Contains(got, "[fleetd] given but not opened: postgres") {
		t.Errorf("the lead is told %q", got)
	}
	at := func() (*fleetapi.TaskSkills, []fleetapi.SkillUse) {
		t.Helper()
		pt, err := f.ProjectTime(t.Context(), "shop", minute(30))
		ok(t, err)
		for _, k := range pt.Tasks {
			if k.Item == "cart" {
				return k.Skills, pt.LeadSkills
			}
		}
		t.Fatalf("no cart in %+v", pt.Tasks)
		return nil, nil
	}
	s, lead := at()
	if s == nil || opened(s) != "worktrunk 1" || !slices.Equal(s.NotOpened, []string{"postgres"}) || len(lead) != 1 || lead[0].Skill != "grilling" {
		t.Errorf("task %+v, lead %+v", s, lead)
	}
	// The lead's transcript is read on from where the last look ended, its half line whole by now.
	d.mu.Lock()
	d.transcripts["lead-1"] = first + opens("l2", "grilling", minute(3))
	d.from = nil
	d.mu.Unlock()
	report(minute(4))
	if _, lead = at(); len(lead) != 1 || lead[0].Times != 2 || !slices.Equal(d.from, []int64{int64(len(first))}) {
		t.Errorf("lead %+v, read from %v, want %d", lead, d.from, len(first))
	}
}

func TestAClosedProjectKeepsItsLeadsSkills(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.session, d.transcript = "lead-1", opens("l1", "grilling", minute(1))
	p, err := f.db.Project("shop")
	ok(t, err)
	ok(t, f.closeNow(t.Context(), *p, minute(5)))
	pt, err := f.ProjectTime(t.Context(), "shop", minute(6))
	ok(t, err)
	if len(pt.LeadSkills) != 1 || pt.LeadSkills[0].Skill != "grilling" {
		t.Errorf("%+v", pt.LeadSkills)
	}
}

// One conversation goes on through the tasks of several people: nobody reads what another's agent opened.
func TestATaskShowsOnlyWhatWasOpenedForIt(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t) // T1, the operator's
	give := func(task, by string, at int) {
		t.Helper()
		ok(t, f.Assign(t.Context(), "agent-03", task, by, "", minute(at)))
	}
	give("T2", "ram@example.com", 5)
	give("T3", "operator", 10)
	give("T1", "operator", 15) // again
	b.transcript["s-agent-03"] = opens("c0", "none-given", minute(-5)) + opens("c1", "in-t1", minute(1)) + opens("c2", "in-t2", minute(7)) +
		opens("c3", "in-t3", minute(12)) + opens("c4", "in-t1-again", minute(16)) +
		opens("c5", "at-the-change", minute(10))
	for _, c := range []struct{ task, want string }{
		{"T1", "in-t1 1, in-t1-again 1"},
		{"T2", "in-t2 1"},
		{"T3", "in-t3 1"},
	} {
		ok(t, f.keepSkills(t.Context(), "agent-03", "s-agent-03", c.task, &agent.Transcript{Main: []byte(b.transcript["s-agent-03"])}, time.Time{}, minute(20)))
		if s := skillsNow(t, f, c.task); opened(s) != c.want {
			t.Errorf("%s: %s; want %s", c.task, opened(s), c.want)
		}
	}
}

// slowBox answers each question late, or not before its asker gives up.
type slowBox struct {
	Box
	asked *atomic.Int32
}

func (b slowBox) PullTranscript(ctx context.Context, _ string) (*agent.Transcript, error) {
	b.asked.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReportDoesNotWaitForAHugeTranscript(t *testing.T) {
	t.Parallel()
	f, b := skillsTask(t)
	b.transcript["s-agent-03"], b.transcriptSize = opens("c1", "worktrunk", minute(1)), skillsReadMost+1
	inner, asked := f.box, &atomic.Int32{}
	f.box = func(n string) Box { return slowBox{inner(n), asked} }
	ok(t, f.Tell(t.Context(), "agent-03", "operator", "the video is cut", minute(2)))
	if got := lastReport(t, f, "T1"); asked.Load() != 0 || !strings.Contains(got, "the video is cut") || strings.Contains(got, "not opened") {
		t.Errorf("fetched %d times, report %q", asked.Load(), got)
	}
	if s := skillsNow(t, f, "T1"); s == nil || s.ReadAt != nil {
		t.Errorf("%+v", s)
	}
}

func TestReadingATranscriptEndsAtTheDeadline(t *testing.T) {
	t.Parallel()
	f, _ := skillsTask(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tr := &agent.Transcript{Main: []byte(opens("c1", "worktrunk", minute(1)))}
	if err := f.keepSkills(ctx, "agent-03", "s-agent-03", "T1", tr, time.Time{}, minute(2)); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	if s := skillsNow(t, f, "T1"); s == nil || s.ReadAt != nil {
		t.Errorf("half read, and filed: %+v", s)
	}
}

func TestALeadsLineTooLongToReadIsPassedOver(t *testing.T) {
	t.Parallel()
	f, _, fd, _ := projectFleet(t, shopPlan)
	body := strings.Repeat("x", leadPieceMax+10) + "\n" + opens("l1", "grilling", minute(1))
	d := &readingDesk{closeDesk: &closeDesk{fakeDesk: fd, f: f, session: "lead-1", transcripts: map[string]string{"lead-1": body}}}
	f.SetLeadDesk(d)
	_, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0)
	ok(t, err)
	f.Settle()
	_, err = f.db.SetLeadSession("shop", "lead-1")
	ok(t, err)
	f.keepLeadSkills(t.Context(), "shop", minute(2))
	if us, _, _, err := f.db.SkillUses(ledger.SkillsOfLead, "shop"); err != nil || len(us) != 1 || us[0].Skill != "grilling" {
		t.Errorf("%+v, %v", us, err)
	}
}

// T1 is given to agent-05, which had worked for somebody else while T1 was open on agent-03: that is not T1's, and what
// agent-03 opened for it stays.
func TestAMovedTaskDoesNotShowItsNewAgentsOldWork(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	give := func(agent, task, by string, at int) {
		t.Helper()
		ok(t, f.Assign(t.Context(), agent, task, by, "", minute(at)))
	}
	give("agent-03", "T1", "operator", 0)
	give("agent-05", "T2", "ram@example.com", 2)
	boxes["agent-03"].transcript["s-agent-03"] = opens("a1", "worktrunk", minute(1)) + opens("a2", "postgres", minute(12))
	boxes["agent-05"].transcript["s-agent-05"] = opens("c1", "acme-merger", minute(5)) + opens("c2", "edit-video", minute(11))
	give("agent-05", "T1", "operator", 10)
	give("agent-03", "T3", "operator", 11)
	ok(t, f.Tell(t.Context(), "agent-05", "operator", "T1 is done", minute(13)))
	if s := skillsNow(t, f, "T1"); opened(s) != "edit-video 1" {
		t.Errorf("on the new agent: %s", opened(s))
	}
	// agent-03's session is over: T1 was open there too, though it is not its task any more.
	_, err := f.archiveSession(t.Context(), "agent-03", f.box("agent-03"), f.State("agent-03"), "s-agent-03", "T3", "done", minute(20))
	ok(t, err)
	if s := skillsNow(t, f, "T1"); opened(s) != "worktrunk 1, edit-video 1" {
		t.Errorf("with the old agent's: %s", opened(s))
	}
	if s := skillsNow(t, f, "T3"); opened(s) != "postgres 1" {
		t.Errorf("T3: %s", opened(s))
	}
}

// A session parked on agent-03 goes on on agent-05, which had worked for somebody else at the time.
func TestARestoredSessionsPastIsNobodysOnItsNewAgent(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	withSkills(t, f)
	f.Tick(t.Context(), t0)
	ok(t, f.Assign(t.Context(), "agent-03", "shop-1", "lead-shop", "", minute(0)))
	ok(t, f.Assign(t.Context(), "agent-05", "X", "ram@example.com", "", minute(0)))
	boxes["agent-03"].transcript["s-agent-03"] = opens("c1", "acme-merger", minute(5))
	m, err := f.archiveSession(t.Context(), "agent-03", f.box("agent-03"), f.State("agent-03"), "s-agent-03", "shop-1", "parked", minute(8))
	ok(t, err)
	ok(t, f.db.CloseTask("shop-1", minute(8), "parked", "", ""))
	ok(t, f.db.CloseTask("X", minute(9), "done", "", ""))
	ok(t, f.assign("agent-05", "shop-1b", "lead-shop", minute(20)))
	ok(t, f.db.OpenTask("Y", "agent-05", "ram@example.com", minute(1))) // as it stays when somebody restores a session by hand
	ok(t, f.db.SetTaskSkills("shop-1b", []string{"acme-merger", "postgres"}))
	ok(t, f.restore(t.Context(), m.ID, "agent-05", "shop-1b", minute(20)))
	boxes["agent-05"].transcript["s-agent-03"] = opens("c1", "acme-merger", minute(5)) + opens("c2", "worktrunk", minute(21))
	ok(t, f.Tell(t.Context(), "agent-05", "operator", "shop is done", minute(25)))
	if got := lastReport(t, f, "shop-1b"); !strings.Contains(got, "shop is done") || strings.Contains(got, "not opened") {
		t.Errorf("it may have opened them before it was parked: %q", got)
	}
	ok(t, f.db.CloseTask("Y", minute(28), "done", "", ""))
	_, err = f.archiveSession(t.Context(), "agent-05", f.box("agent-05"), f.State("agent-05"), "s-agent-03", "shop-1b", "done", minute(30))
	ok(t, err)
	for task, want := range map[string]string{"X": "", "Y": "worktrunk 1", "shop-1": "acme-merger 1", "shop-1b": "worktrunk 1"} {
		s := skillsNow(t, f, task)
		if s == nil && want == "" {
			continue
		}
		if s == nil || opened(s) != want || len(s.NotOpened) != 0 {
			t.Errorf("%s: %+v; want %q", task, s, want)
		}
	}
}
