package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// subject is what a caller asks to see: a task, a worker (its screen, its
// files, what it does now) or a project. One field is set.
type subject struct{ Task, Agent, Project string }

// maySee is the one decision on who sees what; nil is yes. The operator's
// side (the full token, an admin device, the console) sees everything. A
// project's lead sees its project, the tasks filed under it (finished ones
// too) and the workers at work on one now. A guest sees its own tasks and its
// lent agents, unless one is at work for somebody else. An agent sees itself
// and its own tasks, a sandbox the task it holds.
//
// Reaching a task (follow-ups, cancel, its conversation) is stricter: own.
func maySee(r *http.Request, ops Ops, x subject) error { return newSight(r, ops).see(x) }

// sight is maySee for one request, which asks the ledger once for each task.
// It is not kept longer: what a caller may see changes with the tasks.
type sight struct {
	r     *http.Request
	ops   Ops
	rows  []daemon.Row
	read  bool // rows were read
	tasks map[string]error
	held  map[string][]ledger.Task
}

func newSight(r *http.Request, ops Ops) *sight {
	return &sight{r: r, ops: ops, tasks: map[string]error{}, held: map[string][]ledger.Task{}}
}

// all says the caller sees everything, so nothing needs to be looked up.
func (s *sight) all() bool {
	_, lead := leadOf(s.r)
	return !lead && (scopeOf(s.r) == full || scopeOf(s.r) == console)
}

func (s *sight) see(x subject) error {
	switch {
	case s.all():
		return nil
	case x.Project != "":
		return s.project(x.Project)
	case x.Task != "":
		err, ok := s.tasks[x.Task]
		if !ok {
			err = s.task(x.Task)
			s.tasks[x.Task] = err
		}
		return err
	case x.Agent != "":
		return s.agent(x.Agent)
	}
	return forbidden{errors.New("name a task, an agent or a project of yours")}
}

func (s *sight) seesTask(id string) bool { return s.see(subject{Task: id}) == nil }

func (s *sight) project(id string) error {
	if p, ok := leadOf(s.r); ok && id == p {
		return nil
	}
	return forbidden{fmt.Errorf("project %s is not yours to see", id)}
}

func (s *sight) task(id string) error {
	if p, ok := leadOf(s.r); ok {
		t, err := s.ops.TaskAgent(id)
		if err != nil {
			return err
		}
		in := ""
		if tp, err := opsAs[taskProjects](s.ops); err == nil {
			in, _ = tp.TaskProject(id)
		}
		if in == p || in == "" && t.Assigner == "lead-"+p {
			return nil
		}
		return forbidden{fmt.Errorf("task %s is not project %s's: a lead sees its own project's only", id, p)}
	}
	switch scopeOf(s.r) {
	case guest:
		return own(s.r, s.ops, id)
	case sandbox:
		return sandboxOwns(s.r, s.ops, id)
	case relay:
		name, ok := verifiedAgent(s.r)
		if t, err := s.ops.TaskAgent(id); ok && err == nil && t.Agent == name {
			return nil
		}
	}
	return forbidden{fmt.Errorf("task %s is not yours", id)}
}

func (s *sight) agent(worker string) error {
	if p, ok := leadOf(s.r); ok {
		no := forbidden{fmt.Errorf("%s is not at work on project %s: a lead sees its own project's agents only", worker, p)}
		for _, row := range s.status() {
			if row.Agent != worker || row.Task == "" {
				continue
			}
			if t, err := s.ops.TaskAgent(row.Task); err != nil || !t.Closed.IsZero() || !s.seesTask(row.Task) {
				return no
			}
			return nil
		}
		return no
	}
	if scopeOf(s.r) != guest {
		if name, ok := verifiedAgent(s.r); ok && name == worker {
			return nil
		}
		return forbidden{fmt.Errorf("%s is not you", worker)}
	}
	if !mayUseAgent(s.r, worker) {
		return forbidden{fmt.Errorf("%s is not lent to this device", worker)}
	}
	// Its slots share one container: none may be at work for somebody else.
	for _, row := range s.status() {
		if identity.Base(row.Agent) != identity.Base(worker) {
			continue
		}
		task := row.Task
		if task == "" && row.Rotating { // done, but its session is still on the screen
			task = s.latest(row.Agent)
		}
		if task != "" && !s.seesTask(task) {
			return forbidden{fmt.Errorf("%s is working on a task that is not yours", worker)}
		}
	}
	return nil
}

func (s *sight) status() []daemon.Row {
	if !s.read {
		s.rows, s.read = s.ops.Status(time.Now()), true
	}
	return s.rows
}

// tasksOf is a worker's tasks, newest first.
func (s *sight) tasksOf(worker string) []ledger.Task {
	ts, ok := s.held[worker]
	if !ok {
		all, _ := s.ops.Tasks(false, worker, "", maxPage)
		for _, t := range all {
			if t.Agent == worker {
				ts = append(ts, t)
			}
		}
		s.held[worker] = ts
	}
	return ts
}

// latest is the last task a worker was given, "" for none.
func (s *sight) latest(worker string) string {
	if ts := s.tasksOf(worker); len(ts) > 0 {
		return ts[0].ID
	}
	return ""
}

// seesEvent says the caller may see an event: by the task or project its
// detail names, else by the task its worker was on at the time.
func (s *sight) seesEvent(e ledger.Event) bool {
	if s.all() {
		return true
	}
	p, lead := leadOf(s.r)
	if !lead && (e.Agent == "" || !mayUseAgent(s.r, e.Agent)) {
		return false
	}
	var d struct{ Task, Project, By string }
	_ = json.Unmarshal([]byte(e.Detail), &d)
	switch {
	case d.Task != "":
		// fleet.superseded names the task that came next too.
		return s.seesTask(d.Task) && (e.Kind != "fleet.superseded" || d.By == "" || s.seesTask(d.By))
	case d.Project != "":
		return s.see(subject{Project: d.Project}) == nil
	case lead && e.Agent == "lead-"+p:
		return true
	case e.Agent == "":
		return false
	}
	// A task's session goes on for a moment after it closes, so an event is
	// the last task's that began before it; in a second when one task closed
	// and the next began it is both's.
	ts, known := s.tasksOf(e.Agent), false
	for _, t := range ts {
		if t.Assigned.After(e.At) || known && !t.Closed.IsZero() && t.Closed.Before(e.At) {
			continue
		}
		known = true
		if !s.seesTask(t.ID) {
			return false
		}
	}
	return known || !lead && len(ts) < maxPage // before its first task a lent agent has only its own events
}

// Pages of the ledger as the daemon serves them (daemon.EventsQuery.Limit).
const (
	maxPage     = 1000
	defaultPage = 200
)

// events is ops.Events cut to what the caller sees. It reads on past the
// events it leaves out, so a cursor (after) does not stop at a page of them.
func (s *sight) events(q daemon.EventsQuery) ([]ledger.Event, error) {
	if s.all() {
		return s.ops.Events(q)
	}
	want := q.Limit
	if want <= 0 {
		want = maxPage
		if q.After > 0 || q.Newest {
			want = defaultPage
		}
	}
	want = min(want, maxPage)
	out := []ledger.Event{}
	page := func() (int, error) {
		q.Limit = maxPage
		evs, err := s.ops.Events(q)
		for _, e := range evs {
			if s.seesEvent(e) {
				out = append(out, e)
			}
			q.After = max(q.After, e.ID)
		}
		return len(evs), err
	}
	if q.Newest {
		after := q.After
		n, err := page()
		if err != nil || n < maxPage || len(out) >= want {
			return out[max(0, len(out)-want):], err
		}
		q.After, q.Newest, out = after, false, out[:0] // more than a page back: walk the window, keep its end
		for {
			n, err := page()
			out = slices.Delete(out, 0, max(0, len(out)-want))
			if err != nil || n < maxPage {
				return out, err
			}
			if err := s.r.Context().Err(); err != nil {
				return nil, err
			}
		}
	}
	for {
		n, err := page()
		if err != nil || n < maxPage || len(out) >= want {
			return out[:min(len(out), want)], err
		}
		if err := s.r.Context().Err(); err != nil {
			return nil, err
		}
	}
}

// history is an agent's past sessions, those on tasks the caller sees.
func (s *sight) history(agent string, n int) ([]ledger.Session, error) {
	if s.all() {
		return s.ops.History(agent, n)
	}
	if n <= 0 {
		n = 20
	}
	for ask := max(n, maxPage); ; ask *= 4 {
		all, err := s.ops.History(agent, ask)
		if err != nil {
			return nil, err
		}
		out := []ledger.Session{}
		for _, x := range all {
			if x.Task != "" && s.seesTask(x.Task) {
				out = append(out, x)
			}
		}
		if len(out) >= n || len(all) < ask {
			return out[:min(len(out), n)], nil
		}
	}
}

// blank is the workers' rows with nothing of a task the caller may not see:
// that a worker is busy shows (whom to pick), what it does there does not.
func (s *sight) blank(rows []daemon.Row) []daemon.Row {
	if s.all() {
		return rows
	}
	out := slices.Clone(rows)
	for i := range out {
		t := out[i].Task
		if t == "" && out[i].Rotating {
			t = s.latest(out[i].Agent)
		}
		if t != "" && !s.seesTask(t) {
			out[i].Task, out[i].Session, out[i].Alerts = "", "", []string{}
		}
	}
	return out
}

// tasksSeen and archives drop the tasks, and the sessions of tasks, the caller may not see.
func (s *sight) tasksSeen(ts []ledger.Task) []ledger.Task {
	return keep(s, ts, func(t ledger.Task) bool { return s.seesTask(t.ID) })
}

func (s *sight) archives(ms []*archive.Manifest) []*archive.Manifest {
	return keep(s, ms, func(m *archive.Manifest) bool { return m.Task != "" && s.seesTask(m.Task) })
}

// filed says the caller sees a thing filed under a project, or, filed under
// none, under a task: a job, an artifact.
func (s *sight) filed(project, task string) bool {
	return s.see(subject{Project: project, Task: task}) == nil
}

func keep[T any](s *sight, xs []T, ok func(T) bool) []T {
	if s.all() {
		return xs
	}
	out := []T{}
	for _, x := range xs {
		if ok(x) {
			out = append(out, x)
		}
	}
	return out
}

// snapshot cuts one the fleet made. A guest's is cut to its agents and tasks
// already (daemon.scopeSnapshot), all but the events that name no task. s
// shares its lists with every other caller's: they are replaced, not changed.
func (s *sight) snapshot(in *fleetapi.Snapshot) *fleetapi.Snapshot {
	if s.all() {
		return in
	}
	out := *in
	out.Fleetd.TickErrors, out.Fleetd.Warnings = nil, nil // they name anyone's agents
	out.Events = keep(s, in.Events, func(e fleetapi.Event) bool {
		return s.seesEvent(ledger.Event{ID: e.ID, Agent: e.Agent, At: e.At, Kind: e.Kind, Detail: string(e.Detail)})
	})
	if _, lead := leadOf(s.r); !lead {
		return &out
	}
	agents, accounts := map[string]bool{}, map[string]bool{}
	out.Workers = keep(s, in.Workers, func(w fleetapi.Worker) bool {
		ok := w.Task != "" && s.seesTask(w.Task)
		if ok {
			agents[identity.Base(w.Agent)], accounts[w.Account] = true, true
		}
		return ok
	})
	out.Tasks = keep(s, in.Tasks, func(t fleetapi.Task) bool { return s.seesTask(t.ID) })
	out.Quota = []fleetapi.Account{}
	for _, a := range in.Quota {
		if accounts[a.Name] {
			a.Agents = keep(s, a.Agents, func(n string) bool { return agents[identity.Base(n)] })
			out.Quota = append(out.Quota, a)
		}
	}
	out.Hosts = []fleetapi.Host{}
	for _, h := range in.Hosts {
		h.Containers = keep(s, h.Containers, func(c fleetapi.Container) bool { return agents[identity.Base(c.Agent)] })
		if len(h.Containers) > 0 {
			out.Hosts = append(out.Hosts, h)
		}
	}
	return &out
}

// whyTask is where a pick's reason names the task a worker holds (daemon's ineligible, siblingSkills).
var whyTask = regexp.MustCompile(`(working on|open task) ([^\s;)]+)`)

// why is a pick's reason without the ids of tasks the caller may not see.
func (s *sight) why(text string) string {
	if s.all() {
		return text
	}
	return whyTask.ReplaceAllStringFunc(text, func(m string) string {
		if x := whyTask.FindStringSubmatch(m); !s.seesTask(x[2]) {
			return x[1] + " (not yours)"
		}
		return m
	})
}

func (s *sight) pick(p daemon.PickReply) daemon.PickReply {
	p.Candidates = slices.Clone(p.Candidates)
	for i := range p.Candidates {
		p.Candidates[i].Why = s.why(p.Candidates[i].Why)
	}
	return p
}

// retold is an error in other words, still the same error to errors.As.
type retold struct {
	error
	text string
}

func (e retold) Error() string { return e.text }
func (e retold) Unwrap() error { return e.error }

// refusal is a run's error with the same ids left out.
func (s *sight) refusal(err error) error {
	if err == nil {
		return nil
	}
	var busy *daemon.NoFreeAgent
	if errors.As(err, &busy) && !s.all() { // it is answered with every candidate's reason
		return &daemon.NoFreeAgent{Candidates: s.pick(daemon.PickReply{Candidates: busy.Candidates}).Candidates}
	}
	if text := s.why(err.Error()); text != err.Error() {
		return retold{err, text}
	}
	return err
}

// errMovedOn ends an open stream of an agent that went on to work the caller may not see.
var errMovedOn = errors.New("the agent went on to a task that is not yours")

// sightEvery is how often an open stream's right to show its agent is checked.
const sightEvery = 250 * time.Millisecond

// whileSeen is ctx for a stream of an agent's screen or files: it ends, with
// errMovedOn, once the caller may no longer see the agent.
func whileSeen(ctx context.Context, r *http.Request, ops Ops, agent string) (context.Context, context.CancelFunc) {
	if newSight(r, ops).all() {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		t := time.NewTicker(sightEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if maySee(r, ops, subject{Agent: agent}) != nil {
					cancel(errMovedOn)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}
