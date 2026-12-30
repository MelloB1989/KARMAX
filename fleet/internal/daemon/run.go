package daemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// ErrBadInput is a run the caller got wrong: no brief, a bad repo, an unknown
// agent. The server answers 400.
var ErrBadInput = errors.New("bad input")

// Candidate is one agent as Pick weighed it.
type Candidate struct {
	Agent       string    `json:"agent"`
	Eligible    bool      `json:"eligible"`
	Why         string    `json:"why"`
	FiveHour    float64   `json:"five_hour_pct"`
	SevenDay    float64   `json:"seven_day_pct"`
	SevenResets time.Time `json:"seven_day_resets,omitzero"`
	// WeekRoom is its account's weekly room, in points a day (WeekRoom).
	WeekRoom float64 `json:"week_room_per_day"`
	IdleS    int64   `json:"idle_s"`
	taken    bool    // passed over only for who is at its pane
}

// PickReply is Pick's answer: the chosen agent ("" when none is eligible)
// and every agent with the reason it was or was not chosen, chosen first.
type PickReply struct {
	Agent      string      `json:"agent"`
	Why        string      `json:"why"`
	Candidates []Candidate `json:"candidates"`
}

// NoFreeAgent is a pick that found nobody. It carries what Pick saw.
type NoFreeAgent struct{ Candidates []Candidate }

func (e *NoFreeAgent) Error() string {
	var why []string
	for _, c := range e.Candidates {
		why = append(why, c.Agent+": "+c.Why)
	}
	return "no free agent (" + strings.Join(why, "; ") + ")"
}

func (e *NoFreeAgent) Unwrap() error { return ErrConflict }

// Pick chooses the worker a new task should go to, with no regard to who
// gives it or the model it wants (PickFor).
func (f *Fleet) Pick(repo string, now time.Time) PickReply { return f.PickFor(repo, "", "", now) }

// PickModel is Pick for a task that wants a model: only workers whose
// agent's models: list allows it are eligible.
func (f *Fleet) PickModel(repo, model string, now time.Time) PickReply {
	return f.PickFor(repo, "", model, now)
}

// PickFor chooses the worker a task from `from` that wants `model` should go
// to. Eligible: not disabled, down, cooling, working, holding an open task,
// low or reserved; its agent's models: list allows the model; its pane is not
// taken when it needs another model first (needsSwitch); and, for a task with
// a known side, no sibling slot holds a task from the other side
// (OperatorAssigner). Best first: a worker on an agent with no busy slot (tasks
// spread over containers before they share one), then the most weekly room
// (WeekRoom, coarsely: a week spent early stops an agent for days), then the
// agent whose last task was in the same repo, the lowest 5 h quota use, the
// lowest 7 d, the longest idle.
func (f *Fleet) PickFor(repo, from, model string, now time.Time) PickReply {
	return f.pickAmong(repo, from, model, nil, now)
}

// notLent is why a pick passes over a sandbox: it is lent to guests, and
// takes another's task only when it is named.
const notLent = "a sandbox, lent to guests: name it with --agent to give it a task"

// pickAmong is PickFor for a run that may go only to the agents among (a
// guest's lent ones): a sandbox is eligible only when it is among them.
func (f *Fleet) pickAmong(repo, from, model string, among []string, now time.Time) PickReply {
	return f.pickWith(repo, from, model, among, nil, now)
}

// pickWith is pickAmong for a task given skills: a worker whose sibling slot
// holds another skill of one of their names is not eligible.
func (f *Fleet) pickWith(repo, from, model string, among []string, want []taskSkill, now time.Time) PickReply {
	rows := f.Status(now)
	type scored struct {
		c        Candidate
		busy     int // the agent's other slots that hold a task or work
		affinity bool
	}
	held := map[string][]string{} // agent → the assigners of its slots' open tasks
	busy := map[string]int{}
	for _, r := range rows {
		if as := f.openAssigners(r); len(as) > 0 {
			held[r.SlotOf] = append(held[r.SlotOf], as...)
			busy[r.SlotOf]++
		} else if r.State == string(reconcile.Working) {
			busy[r.SlotOf]++
		}
	}
	var all []scored
	for _, r := range rows {
		c := Candidate{Agent: r.Agent, FiveHour: r.FiveHour, SevenDay: r.SevenDay, SevenResets: r.SevenResets,
			WeekRoom: r.WeekRoom, IdleS: r.IdleS}
		c.Why = f.ineligible(r)
		if c.Why == "" && f.worker(r.Agent).Sandbox && !slices.Contains(among, r.SlotOf) {
			c.Why = notLent
		}
		if models := f.worker(r.Agent).Models; c.Why == "" && model != "" && !ModelAllowed(models, model) {
			c.Why = fmt.Sprintf("does not list %s (models: %s)", model, strings.Join(models, ", "))
		}
		if c.Why == "" && from != "" {
			c.Why = f.otherSide(from, held[r.SlotOf])
		}
		if err := f.hostRefuses(r.Agent, repo); c.Why == "" && err != nil {
			c.Why = strings.TrimPrefix(err.Error(), ErrBadInput.Error()+": ")
		}
		if c.Why == "" && len(want) > 0 {
			if _, clash, err := f.siblingSkills(r.Agent, "", want); err != nil {
				c.Why = "ledger: " + err.Error()
			} else {
				c.Why = clash
			}
		}
		if st := f.State(r.Agent); c.Why == "" && st.Taken != "" && f.needsSwitch(r.Agent, st, model) {
			c.taken = true
			c.Why = fmt.Sprintf("%s, and it needs /model %s first", st.Taken, f.modelFor(r.Agent, model))
		}
		c.Eligible = c.Why == ""
		s := scored{c: c, busy: busy[r.SlotOf]}
		if c.Eligible && repo != "" {
			s.affinity = f.lastRepo(r.SlotOf) == repo
		}
		all = append(all, s)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		switch {
		case a.c.Eligible != b.c.Eligible:
			return a.c.Eligible
		case !a.c.Eligible:
			return a.c.Agent < b.c.Agent
		case (a.busy == 0) != (b.busy == 0):
			return a.busy == 0
		case weekTier(a.c.WeekRoom) != weekTier(b.c.WeekRoom):
			return weekTier(a.c.WeekRoom) > weekTier(b.c.WeekRoom)
		case a.affinity != b.affinity:
			return a.affinity
		case a.c.FiveHour != b.c.FiveHour:
			return a.c.FiveHour < b.c.FiveHour
		case a.c.SevenDay != b.c.SevenDay:
			return a.c.SevenDay < b.c.SevenDay
		case a.c.IdleS != b.c.IdleS:
			return a.c.IdleS > b.c.IdleS
		}
		return a.c.Agent < b.c.Agent
	})
	reply := PickReply{Candidates: make([]Candidate, len(all))}
	for i, s := range all {
		reply.Candidates[i] = s.c
	}
	if len(all) == 0 || !all[0].c.Eligible {
		return reply
	}
	top := all[0]
	reply.Agent = top.c.Agent
	why := fmt.Sprintf("%s, 5h %.0f%%, idle %s", weekWhy(top.c.SevenDay, top.c.WeekRoom, top.c.SevenResets, now),
		top.c.FiveHour, Dur(time.Duration(top.c.IdleS)*time.Second))
	if top.affinity {
		why = "last task was in " + repo + "; " + why
	}
	if top.busy > 0 {
		why = fmt.Sprintf("every free agent has a busy slot; %s", why)
	}
	reply.Why = why
	reply.Candidates[0].Why = why
	for i := 1; i < len(reply.Candidates); i++ {
		if reply.Candidates[i].Eligible {
			reply.Candidates[i].Why = "eligible, ranked below " + top.c.Agent
		}
	}
	return reply
}

// openAssigners is who gave a worker the tasks it holds open: its current
// one and the ledger's.
func (f *Fleet) openAssigners(r Row) []string {
	var out []string
	open, _ := f.db.Tasks(true, r.Agent, 0)
	for _, t := range open {
		out = append(out, t.Assigner)
	}
	if r.Task != "" && len(open) == 0 {
		if t, err := f.db.Task(r.Task); err == nil {
			out = append(out, t.Assigner)
		} else {
			out = append(out, "") // assigned since: its side is unknown, so it is neither
		}
	}
	return out
}

// otherSide is why a task from `from` may not share a container with the
// tasks its slots hold: one container has one key and one /work for all its
// slots, so slots are no boundary between a member's task and the
// operator's. "" when none of them is from the other side.
func (f *Fleet) otherSide(from string, held []string) string {
	mine := f.OperatorAssigner(from)
	for _, a := range held {
		if a == "" || f.OperatorAssigner(a) == mine {
			continue
		}
		if mine {
			return "a sibling slot holds a member's task (" + a + "); slots share a container, so an operator's task waits for another agent"
		}
		return "a sibling slot holds an operator's task; slots share a container, so a member's task waits for another agent"
	}
	return ""
}

// lastRepo is the repo of the agent's last task, in any of its slots: they
// share its container's worktrees.
func (f *Fleet) lastRepo(agent string) string {
	var last string
	var at time.Time
	for _, w := range append([]string{agent}, f.cfg.Siblings(agent)...) {
		ts, err := f.db.Tasks(false, w, 1)
		if err != nil || len(ts) == 0 || ts[0].Repo == "" || !ts[0].Assigned.After(at) {
			continue
		}
		last, at = ts[0].Repo, ts[0].Assigned
	}
	return last
}

// ineligible is why an agent cannot take a task now, "" when it can. The
// phase alone is not trusted: an agent can read standby between tool calls
// of a task it still holds, so an open task — in its state or in the ledger —
// excludes it too.
func (f *Fleet) ineligible(r Row) string {
	if !r.SignedOut.IsZero() {
		return fleetapi.SignedOutNote(r.SignedOut)
	}
	if !r.SetAside.IsZero() {
		return fleetapi.SetAsideNote(r.SetAside)
	}
	switch reconcile.Phase(r.State) {
	case reconcile.Disabled:
		return "disabled (" + r.Reason + ")"
	case reconcile.Down:
		return "down"
	case reconcile.CodeMissing:
		return "code directory missing"
	case reconcile.Cooling:
		return "cooling"
	case reconcile.Unreachable:
		return "its host is out of reach"
	case reconcile.Working:
		if r.Task != "" {
			return "working on " + r.Task
		}
		return "working"
	}
	if r.Unreachable {
		return "its host is not answering"
	}
	if r.Rotating {
		return "rotating to a fresh session" // a task now would run in the last one's, with its context
	}
	if r.Session == "" && !r.RecordedAt.IsZero() {
		return "starting a session" // rotated: a brief now would find no one to take it
	}
	if r.Task != "" {
		return "holds open task " + r.Task
	}
	if open, err := f.db.Tasks(true, r.Agent, 1); err != nil {
		return "ledger: " + err.Error()
	} else if len(open) > 0 {
		return "holds open task " + open[0].ID
	}
	if r.Low {
		return "low on quota"
	}
	if r.Reserved {
		return "quota reserved"
	}
	return ""
}

// RunRequest is a task to hand to the fleet. JSON: brief, repo, agent, from,
// task, queue ("30m"), model.
type RunRequest struct {
	Brief, Repo, Agent, From, Task string
	// Model is the model the task's session runs; empty: the agent's own.
	// When the task closes and the session rotates, the agent goes back.
	Model string
	Queue time.Duration
	// Limit is how many open tasks From may hold at once, this one
	// included; 0 is no limit. The server sets it for a tailnet guest.
	Limit int
	// AdminWork is a run with the full scope (the full token or an admin
	// device): its task may use the operator's data, unless its agent is a
	// sandbox or it is run for a login (ledger.Task.AdminWork, adminWork).
	AdminWork bool `json:"-"`
	// Given is the device of the group's member who runs it (ledger.Task.Given).
	Given string `json:"-"`
	// Attach says files are about to be copied into the task's inbox: the
	// task is placed, but its brief waits for Brief.
	Attach bool
	// Among, when set, is the only agents the run may go to: a guest's lent
	// ones. The server sets it for a guest.
	Among []string
	// Still, when set, is asked as the run is placed, which a queued one may be
	// long after it was asked for: an error refuses it (ErrConflict: it waits
	// on), and agents given replace Among.
	Still func() (among []string, err error) `json:"-"`
	// Skills are installed in the agent before the brief, from Project's
	// library first, then the operator's published skills; the previous
	// task's are cleared.
	Skills  []string
	Project string
	// Kind is what the fleet's rules know the work as (rules.go).
	Kind string
	// Branch is an existing branch of Repo the work goes on with, fetched as the base is (fresh.go).
	Branch string
	// resumed is work that was begun before: it goes out from the base when Branch is gone.
	resumed bool
	// Milestone and Item are the plan task a dispatch runs, filed with Project in place.
	Milestone, Item string

	// next: a pane taken before the brief sends the run to the next agent;
	// otherwise it waits for the pane.
	next bool
	// ruled: the fleet's rules apply to it (rules.go).
	ruled bool
	// passed are the agents the run could not start on.
	passed []passedOn
	// waiting is where Cancel finds the run while it has no task on the ledger (fresh.go).
	waiting *waitingRun
}

// passedOn is an agent a run could not start on, and why.
type passedOn struct {
	agent string
	err   error
}

// maxPassed is how many agents a run may fail to start on and still go to another one.
const maxPassed = 2

// cannotStart says err is the agent's trouble, not the run's: its session could
// not be put on the run's model, or its login is dead. Another agent may do.
func cannotStart(err error) bool {
	return errors.As(err, new(*notSwitched)) || errors.Is(err, agent.ErrSignedOut)
}

// goesOn says a run whose brief did not go in for err goes to another agent.
func (in RunRequest) goesOn(err error) bool {
	return in.next && errors.As(err, new(*paneTaken)) || in.Agent == "" && len(in.passed) < maxPassed && cannotStart(err)
}

// passedNote tells the giver where the run could not start, and why; "" when nowhere.
func (in RunRequest) passedNote() string {
	var b strings.Builder
	for _, p := range in.passed {
		fmt.Fprintf(&b, "; %s was passed over: %v", p.agent, p.err)
	}
	return b.String()
}

// notStarted is a run's error with the agents passed over before it.
func (in RunRequest) notStarted(err error) error {
	if note := in.passedNote(); err != nil && note != "" {
		return fmt.Errorf("%w%s", err, note)
	}
	return err
}

// RunReply is where a run went.
type RunReply struct {
	Task  string `json:"task"`
	Agent string `json:"agent"`
	Why   string `json:"why"`
	// placed: the task was already open on Agent — this run is a retry of
	// one whose answer was lost — and nothing was assigned or sent.
	placed bool
	held   *Held  // the brief waits for its named agent's login
	token  uint64 // this run's entry in starting
}

// checkTaskID is what is wrong with a task's id. assign asks it, which every way to give a task goes through.
func checkTaskID(id string) error {
	if !inboxName.MatchString(id) {
		return fmt.Errorf("%w: task id %q: want letters, digits, '.', '_' and '-' (it names refs and directories)", ErrBadInput, id)
	}
	return nil
}

// Run hands a brief to a free agent: pick (or check the named agent), make
// the task id, record the task, deliver the brief. Pick and assign are one
// critical section, so two runs never get the same agent.
func (f *Fleet) Run(ctx context.Context, in RunRequest, now time.Time) (RunReply, error) {
	if strings.TrimSpace(in.Brief) == "" {
		return RunReply{}, fmt.Errorf("%w: run needs a brief", ErrBadInput)
	}
	if in.Attach && !inboxName.MatchString(in.Task) {
		return RunReply{}, fmt.Errorf("%w: --attach needs a task id of letters, digits, '.', '_' and '-' (it names the inbox directory)", ErrBadInput)
	}
	if in.Task != "" {
		if err := checkTaskID(in.Task); err != nil { // assign asks it too: this is before anything is placed
			return RunReply{}, err
		}
	}
	if in.Branch != "" && (in.Repo == "" || safegit.CheckBranch(in.Branch) != nil) {
		return RunReply{}, fmt.Errorf("%w: branch %q: want a branch's name, and the repo it is in", ErrBadInput, in.Branch)
	}
	if strings.Contains(in.Repo, "..") || strings.HasPrefix(in.Repo, "/") {
		return RunReply{}, fmt.Errorf("%w: repo %q: want a name relative to the code directory", ErrBadInput, in.Repo)
	}
	if in.Agent != "" {
		if err := f.known(in.Agent); err != nil {
			return RunReply{}, fmt.Errorf("%w: %v", ErrBadInput, err)
		}
		if err := f.hostRefuses(in.Agent, in.Repo); err != nil { // links.go
			return RunReply{}, err
		}
	}
	if in.Model != "" {
		var err error
		if in.Model, err = NormalizeModel(in.Model); err != nil {
			return RunReply{}, err
		}
	}
	if in.From == "" {
		in.From = "operator"
	}
	// Checked before anything is placed; again once the agent is known, as
	// the operator's published skills never go to a sandbox.
	admin := in.AdminWork && f.OperatorAssigner(in.From)
	names, err := f.ruledSkills(&in, f.givesSkills(in, admin), in.Agent != "" && f.Sandbox(in.Agent)) // rules.go
	if err != nil {
		return RunReply{}, err
	}
	want, err := f.taskSkills(in.Project, in.From, names, f.givesSkills(in, admin), admin && (in.Agent == "" || !f.Sandbox(in.Agent)))
	if err != nil {
		return RunReply{}, err
	}
	ctx, w, done := f.runWaits(ctx, in.Task) // fresh.go
	defer done()
	in.waiting = w
	if in.From != fleetdAgent && (in.Agent == "" || !f.Sandbox(in.Agent)) { // fresh.go: no agent is held while a source does not answer
		if _, _, err := f.freshStart(ctx, in.Repo, in.Project, in.Branch); err != nil && !(in.resumed && errors.Is(err, errNoBranch)) {
			if f.isCancelled(w) {
				err = errCancelled
			}
			return RunReply{}, err
		}
		if err := ctx.Err(); err != nil && !f.isCancelled(w) { // whoever asked is gone
			return RunReply{}, err
		}
	}
	start := time.Now()
	deadline := start.Add(in.Queue)
	passed, passedBy := 0, "" // the agent the task was last passed over by, while it has no other
	defer func() {
		if passedBy != "" {
			f.passedOut(passedBy, in.Task, in.From, now)
		}
	}()
	for {
		// The count is for panes taken and left again and again.
		in.next = in.Agent == "" && passed < len(f.cfg.Workers())
		if in.Project != "" { // a project may close while the run waits
			if err := f.ProjectWritable(in.Project); err != nil {
				return RunReply{}, in.notStarted(err)
			}
		}
		rep, err := f.place(in, want, now.Add(time.Since(start)))
		name := rep.Agent
		if err == nil {
			passedBy = ""
		}
		rep.Why += in.passedNote()
		if err == nil && rep.placed {
			if rep, err = f.retried(ctx, in, rep, admin, now); err == nil {
				return rep, nil
			}
			if !errors.As(err, new(*paneTaken)) && !in.goesOn(err) {
				return RunReply{}, in.notStarted(err)
			}
		} else if err == nil {
			task := rep.Task
			if rep, err = f.start(ctx, in, rep, admin, now); err == nil {
				if why := f.noRule(in.Repo, in.Kind); why != "" && in.ruled {
					rep.Why += "; " + why + ": what no rule covers is not checked by rule"
				}
				return rep, nil
			}
			in.Task = task // waited for, it is the same run
		}
		if in.goesOn(err) {
			passed++
			passedBy = name
			if cannotStart(err) {
				in.passed = append(slices.Clone(in.passed), passedOn{name, err})
			}
			continue // place passes over it now
		}
		if !errors.Is(err, ErrConflict) || errors.Is(err, errOvertaken) || errors.Is(err, errCancelled) || !time.Now().Add(f.waitEvery).Before(deadline) {
			return RunReply{}, in.notStarted(err)
		}
		select {
		case <-ctx.Done():
			if f.isCancelled(w) {
				return RunReply{}, errCancelled
			}
			return RunReply{}, ctx.Err()
		case <-time.After(f.waitEvery):
		}
	}
}

// givesSkills says a run may give skills: the operator's side's, or a project
// lead's, from its own project's library only (mayUseLibrary).
func (f *Fleet) givesSkills(in RunRequest, admin bool) bool {
	if admin {
		return true
	}
	p, err := f.leadProject(in.From)
	return err == nil && p != ""
}

// starting is the tasks a Run of this fleetd is giving their skills and
// brief, from place on: a retry of one meanwhile is not sent it twice.
var (
	starting sync.Map // skillKey{f, task} → the token of the run that holds it
	startSeq atomic.Uint64
)

// start gives a placed task its skills, then its brief (unless files come
// first). A task its skills cannot be given is closed undelivered.
func (f *Fleet) start(ctx context.Context, in RunRequest, rep RunReply, admin bool, now time.Time) (RunReply, error) {
	defer starting.CompareAndDelete(skillKey{f, rep.Task}, rep.token)
	// The brief never goes in on another model. Before the skills and the files: until then another agent can take it.
	if err := f.briefModel(ctx, rep.Agent, in.Model, !in.next); err != nil {
		if in.goesOn(err) {
			f.passOver(rep.Agent, rep.Task, in.From, now)
		} else {
			f.closeUndelivered(rep.Agent, rep.Task, in.From, now)
		}
		return rep, err
	}
	names, err := f.ruledSkills(&in, f.givesSkills(in, admin), f.Sandbox(rep.Agent))
	var want []taskSkill
	if err == nil {
		want, err = f.taskSkills(in.Project, in.From, names, f.givesSkills(in, admin), admin && !f.Sandbox(rep.Agent))
	}
	if err == nil {
		err = f.giveSkills(ctx, rep.Agent, rep.Task, want)
	}
	if err != nil {
		f.closeUndelivered(rep.Agent, rep.Task, in.From, now)
		return rep, err
	}
	if in.Attach {
		f.attached.Store(rep.Task, in)
		return rep, nil
	}
	return f.deliver(ctx, in, rep, in.From, now)
}

// retried answers a retry of a run whose task is open already. One a fleetd
// stopped before its brief was begun is given its skills and brief now; a
// brief begun is the agent's already, or resend's.
func (f *Fleet) retried(ctx context.Context, in RunRequest, rep RunReply, admin bool, now time.Time) (RunReply, error) {
	rep.token = startSeq.Add(1)
	if _, busy := starting.LoadOrStore(skillKey{f, rep.Task}, rep.token); busy {
		return rep, nil
	}
	if id, err := f.db.LastInstruction(rep.Task); err != nil || id > 0 {
		starting.CompareAndDelete(skillKey{f, rep.Task}, rep.token)
		return rep, err
	}
	got, err := f.start(ctx, in, rep, admin, now)
	if err != nil {
		return RunReply{}, err
	}
	got.placed = false
	return got, nil
}

// place picks and assigns under runMu, passing over a worker want's skills
// clash on.
func (f *Fleet) place(in RunRequest, want []taskSkill, now time.Time) (RunReply, error) {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if in.waiting != nil && in.waiting.cancelled {
		return RunReply{}, errCancelled
	}
	if in.Still != nil {
		among, err := in.Still()
		if err != nil {
			return RunReply{}, err
		}
		if len(among) > 0 {
			in.Among = among
		}
	}
	if in.Task != "" {
		// The same id again is the same run, retried: never a second agent.
		// A brief cut short on its way is sent again by the tick (resend).
		// Only from whoever ran it, with its scope: another's id is not theirs.
		t, err := f.db.Task(in.Task)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return RunReply{}, err
		}
		if err == nil {
			switch {
			case t.Assigner != in.From || t.AdminWork != (in.AdminWork && f.adminWork(t.Agent, in.From)) ||
				len(in.Among) > 0 && !slices.Contains(in.Among, identity.Base(t.Agent)):
				return RunReply{}, fmt.Errorf("%w: task id %s is taken: run with another", ErrForbidden, in.Task)
			case t.Closed.IsZero():
				return RunReply{Task: t.ID, Agent: t.Agent, Why: "already assigned to " + t.Agent, placed: true}, nil
			case t.Outcome != "undelivered": // its brief never got there: run it again
				return RunReply{}, fmt.Errorf("%w: task %s is closed (%s)", ErrConflict, t.ID, t.Outcome)
			}
		}
	}
	if in.Limit > 0 {
		open, err := f.db.TasksBy(true, "", ledger.OwnerOf(in.From), 0) // all their sessions' count
		if err != nil {
			return RunReply{}, err
		}
		if len(open) >= in.Limit {
			ids := make([]string, len(open))
			for i, t := range open {
				ids[i] = t.ID
			}
			return RunReply{}, fmt.Errorf("%w: %s holds %d open tasks, the most one person may (%s): close one with fleetctl done --task <id>, or cancel it",
				ErrConflict, in.From, len(open), strings.Join(ids, ", "))
		}
	}
	p := f.pickWith(in.Repo, in.From, in.Model, in.Among, want, now)
	if len(in.Among) > 0 {
		if in.Agent != "" && !slices.Contains(in.Among, identity.Base(in.Agent)) {
			return RunReply{}, fmt.Errorf("%w: %s is not one of your agents", ErrForbidden, in.Agent)
		}
		p = among1(p, in.Among)
	}
	if len(in.passed) > 0 {
		p.Agent, p.Why = "", ""
		for i, c := range p.Candidates { // in the order they were ranked
			if slices.ContainsFunc(in.passed, func(p passedOn) bool { return p.agent == c.Agent }) {
				p.Candidates[i].Eligible, p.Candidates[i].Why = false, "this run could not start there"
			} else if c.Eligible && p.Agent == "" {
				p.Agent, p.Why = c.Agent, "next in line"
			}
		}
	}
	rep := RunReply{Agent: p.Agent, Why: p.Why}
	if in.Agent != "" {
		rep = RunReply{Agent: in.Agent, Why: "named"}
		for _, c := range p.Candidates {
			if c.Agent == in.Agent && !c.Eligible && !c.taken && c.Why != notLent { // named: lent or not, and its pane is waited for
				return RunReply{}, fmt.Errorf("%w: %s is not free: %s", ErrConflict, c.Agent, c.Why)
			}
		}
	} else if p.Agent == "" {
		return RunReply{}, &NoFreeAgent{Candidates: p.Candidates}
	}
	rep.Task = in.Task
	if rep.Task == "" {
		rep.Task = TaskID(in.Brief, now)
	}
	if err := f.assign(rep.Agent, rep.Task, in.From, now); err != nil {
		return RunReply{}, err
	}
	if err := f.db.SetTaskAdminWork(rep.Task, in.AdminWork && f.adminWork(rep.Agent, in.From)); err != nil {
		return RunReply{}, err
	}
	if err := f.db.SetTaskGiven(rep.Task, in.Given); err != nil {
		return RunReply{}, err
	}
	if err := f.db.SetTaskRepo(rep.Task, in.Repo); err != nil {
		return RunReply{}, err
	}
	if err := f.db.SetTaskStart(rep.Task, in.Branch); err != nil {
		return RunReply{}, err
	}
	if err := f.db.SetTaskModel(rep.Task, in.Model); err != nil {
		return RunReply{}, err
	}
	if in.ruled && !f.Sandbox(rep.Agent) {
		if err := f.db.SetTaskKind(rep.Task, in.Kind); err != nil {
			return RunReply{}, err
		}
	} else if err := f.db.ClearTaskKind(rep.Task); err != nil { // of the agent it was passed on from
		return RunReply{}, err
	}
	// Filed before the brief, so the task's first secret exec sees its project.
	if in.Project != "" {
		if err := f.db.SetTaskPlan(rep.Task, in.Project, in.Milestone, in.Item); err != nil {
			return RunReply{}, err
		}
	}
	// Claimed under runMu, so a run to a sibling slot meanwhile sees them in pickWith; giveSkills records them again.
	if len(want) > 0 {
		entries := make([]string, len(want))
		for i, s := range want {
			entries[i] = s.entry()
		}
		if err := f.db.SetTaskSkills(rep.Task, entries); err != nil {
			return RunReply{}, err
		}
	}
	rep.token = startSeq.Add(1)
	starting.Store(skillKey{f, rep.Task}, rep.token) // Run's until start is done with it
	return rep, nil
}

// deliver sends a placed task its brief; giver is who the task is from.
func (f *Fleet) deliver(ctx context.Context, in RunRequest, rep RunReply, giver string, now time.Time) (RunReply, error) {
	text := "Task " + rep.Task + " from " + in.From + "."
	if in.Repo != "" {
		text += " Repo: " + in.Repo + "."
	}
	if in.Attach {
		text += " Files sent with it are in " + Inbox(rep.Task) + "."
	}
	text = own(oneLine(text)+" ") + in.Brief
	note, err := f.handout(ctx, rep.Agent, in.Repo, in.Project, rep.Task, in.From, !in.resumed, now) // fresh.go: the repo and the host's mirror are current before the brief
	if t, e := f.db.Task(rep.Task); e == nil && t.Outcome == "cancelled" {                           // meanwhile
		return RunReply{}, errCancelled
	}
	if err == nil && note != "" {
		text += own("\n\n[fleetd] " + note)
	}
	if err == nil {
		var rules string
		if rules, err = f.rulesBrief(rep.Task); rules != "" {
			text += own("\n\n" + rules)
		}
	}
	if err == nil {
		if n := f.briefNotes(ctx, rep.Task, in.Brief); n != "" {
			text += "\n\n" + n // memory's words, not fleetd's: quoted like the brief
		}
		err = f.tell(asBrief(ctx, giver), in.From, rep.Agent, text, rep.Task, now)
	}
	if errors.Is(err, agent.ErrSignedOut) {
		f.setAside(ctx, rep.Agent, now) // signedout.go
	}
	if in.goesOn(err) {
		f.passOver(rep.Agent, rep.Task, giver, now)
		return RunReply{}, err
	}
	if err != nil && in.Agent != "" && errors.Is(err, agent.ErrSignedOut) {
		// Meant for this agent: it stays its task, and the brief waits for the login.
		held := (*Held)(nil)
		if err = f.send(asBrief(ctx, giver), in.From, rep.Agent, text, rep.Task, now); errors.As(err, &held) {
			rep.Why, rep.held, err = strings.TrimPrefix(rep.Why+"; ", "; ")+held.Error(), held, nil
		}
	}
	if err != nil {
		f.closeUndelivered(rep.Agent, rep.Task, giver, now)
		return RunReply{}, err
	}
	return rep, nil
}

// TaskID is YYYYMMDD-<slug>-<4 hex>: the slug is the brief's first four
// words, lowercased to [a-z0-9] and joined by "-", at most 32 characters.
// fleetctl makes one itself, so that a run it has to send again is the same
// run.
func TaskID(brief string, now time.Time) string {
	var words []string
	for _, w := range strings.Fields(brief) {
		if len(words) == 4 {
			break
		}
		w = strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
				return r
			case r >= 'A' && r <= 'Z':
				return r + 'a' - 'A'
			}
			return -1
		}, w)
		if w != "" {
			words = append(words, w)
		}
	}
	slug := strings.Join(words, "-")
	if len(slug) > 32 {
		slug = strings.TrimRight(slug[:32], "-")
	}
	if slug == "" {
		slug = "task"
	}
	var b [2]byte
	_, _ = rand.Read(b[:])
	return now.Format("20060102") + "-" + slug + "-" + hex.EncodeToString(b[:])
}
