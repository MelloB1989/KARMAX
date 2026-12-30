package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// What a group of customize.yaml may do beyond the chat with this host. The
// routes of internal/allow's table have a handler of their own here for a
// group's member: it builds the answer from what the caller's entries give,
// where the operator's handler would leave things out of a whole one. The
// operator's handlers never run for a member.

// ruled is one entry of a caller's, with its group.
type ruled struct {
	Group string
	allow.Rule
}

// rules are the caller's entries for an API. A guest device keeps what its
// tag gives beside them: its own tasks and its lent agents.
func (c *Caller) rules(api string) (out []ruled) {
	if c == nil || c.Own {
		return nil
	}
	for _, g := range c.Groups {
		for _, r := range g.Allow {
			if r.API == api {
				out = append(out, ruled{g.Name, r})
			}
		}
	}
	return out
}

// given says an entry of the caller's opens a route's pattern.
func (c *Caller) given(pattern string) bool {
	return allow.Opens(pattern, func(api string) bool { return len(c.rules(api)) > 0 })
}

// refuses is the answer to a caller without an API, or beyond its limits.
func (c *Caller) refuses(api, why string) error {
	if why == "" {
		why = "no group of theirs has it (customize.yaml on fleetd's host)"
	}
	return forbidden{fmt.Errorf("%s may not use %s: %s", c.Login, api, why)}
}

type memberHandler func(w http.ResponseWriter, r *http.Request, c *Caller) (any, error)

// memberRoutes are the handlers for members, by pattern.
func memberRoutes(ops Ops) map[string]memberHandler {
	m := members{ops: ops, approvals: &approvals{ops: ops}, plans: &boardPlans{ops: ops}, waits: &held{}, runs: &held{}}
	out := map[string]memberHandler{
		"GET /v1/status":                                 m.roster,
		"GET /v1/quota":                                  m.quota,
		"GET /v1/tasks":                                  m.tasks,
		"GET /v1/tasks/{id}":                             m.task,
		"GET /v1/wait":                                   m.wait,
		"POST /v1/run":                                   m.run,
		"GET /v1/memory/recall":                          m.recall,
		"POST /v1/memory/suggest":                        m.suggest,
		"POST /v1/tasks/{id}/followup":                   m.followup,
		"POST /v1/tasks/{id}/answer":                     m.answer,
		"POST /v1/tasks/{id}/cancel":                     m.cancel,
		"GET /v1/projects":                               m.projects,
		"GET /v1/projects/{id}":                          m.project,
		"GET /v1/projects/{id}/time":                     m.projectTime,
		"GET " + fleetapi.PathBoard:                      m.board,
		"GET " + fleetapi.PathPeopleSetup:                m.peopleSetup,
		"GET " + fleetapi.PathSetupCard:                  m.setupCards,
		"POST " + fleetapi.PathNotifySend:                notifierOf(ops).message,
		"GET " + fleetapi.PathApprovalBoard:              m.approvals.board,
		"GET " + fleetapi.PathApprovals + "{id}/detail":  m.approvals.detail,
		"POST " + fleetapi.PathApprovals + "{id}/decide": m.approvals.decide,
	}
	extensionMembers(ops, out)
	return out
}

type members struct {
	ops         Ops
	plans       *boardPlans
	approvals   *approvals
	waits, runs *held // by login: each one open costs fleetd a look every moment
}

// memberWait is the longest a member's wait or queued run is held.
const memberWait = time.Hour

// memberNow is the caller with the rights they have at this moment, for
// something about to be done with them.
func memberNow(r *http.Request, api string) (*Caller, error) {
	switch err := standingOf(r).now(); {
	case isUnreadable(err):
		return nil, conflict{errors.New("fleetd cannot read its access list now: try again")}
	case err != nil:
		return nil, forbidden{err}
	}
	c := callerOf(r)
	if api != "" && len(c.rules(api)) == 0 {
		return nil, c.refuses(api, "")
	}
	return c, nil
}

func (m members) sandbox(agent string) bool {
	s, err := opsAs[interface{ Sandbox(worker string) bool }](m.ops)
	return err == nil && s.Sandbox(agent)
}

// roster is GET /v1/status for a member: who is free and who is at work, and
// nothing of on what, for whom, on which account or where.
func (m members) roster(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	rows := []any{}
	all := m.ops.Status(time.Now())
	for _, row := range all {
		base := identity.Base(row.Agent)
		if c.scope() == guest && slices.Contains(c.Lent, base) {
			rows = append(rows, newSight(r, m.ops).blank([]daemon.Row{row})[0])
			continue
		}
		if !slices.ContainsFunc(c.rules(allow.AgentsView), func(r ruled) bool { return allow.Has(r.Agents, base) }) {
			continue
		}
		rows = append(rows, fleetapi.RosterRow{Agent: row.Agent, SlotOf: row.SlotOf, Slot: row.Slot, State: row.State,
			Busy: row.Task != "", Models: row.Models, Unreachable: row.Unreachable, Rotating: row.Rotating, Waits: row.Waits.Bare()})
	}
	return map[string]any{"agents": rows}, nil
}

func (m members) quota(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	qs, err := m.ops.Quota()
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	for _, row := range m.ops.Status(time.Now()) {
		base := identity.Base(row.Agent)
		if c.scope() == guest && slices.Contains(c.Lent, base) ||
			slices.ContainsFunc(c.rules(allow.QuotaView), func(r ruled) bool { return allow.Has(r.Agents, base) }) {
			mine[row.Account] = true
		}
	}
	for k := range qs {
		if !mine[k] {
			delete(qs, k)
		}
	}
	return qs, nil
}

// seesTask says an entry of the caller's shows a task, and whether it is
// their own, whose texts they may read.
func (c *Caller) seesTask(t ledger.Task) (sees, own bool) {
	own = ledger.OwnedBy(t.Assigner, c.Login)
	if own && c.scope() == guest {
		return true, true
	}
	return slices.ContainsFunc(c.rules(allow.TasksView), func(r ruled) bool {
		return (own || r.All()) && allow.Has(r.Repos, t.Repo)
	}), own
}

func (m members) tasks(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	q := r.URL.Query()
	n, err := intParam(r, "n")
	if err != nil {
		return nil, err
	}
	by := c.Login
	if slices.ContainsFunc(c.rules(allow.TasksView), func(r ruled) bool { return r.All() }) {
		by = ""
	}
	ts, err := m.ops.Tasks(q.Get("open") == "1" || q.Get("open") == "true", q.Get("agent"), by, int(n))
	out := []ledger.Task{}
	for _, t := range ts {
		switch sees, own := c.seesTask(t); {
		case own && sees:
			out = append(out, t)
		case sees:
			out = append(out, othersTask(t))
		}
	}
	return out, err
}

// othersTask is what a caller sees of a task that is not theirs: that an agent
// works or worked in a repo, and since when. Its id has words of its brief.
func othersTask(t ledger.Task) ledger.Task {
	sum := sha256.Sum256([]byte(t.ID))
	return ledger.Task{ID: "other-" + hex.EncodeToString(sum[:5]), Agent: identity.Base(t.Agent), Repo: t.Repo, Assigned: t.Assigned, Closed: t.Closed}
}

// find is a task the caller sees; one they do not see is not there.
func (m members) find(c *Caller, id string) (t *ledger.Task, own bool, err error) {
	t, err = m.ops.TaskAgent(id)
	if err != nil {
		return nil, false, hidden(err, "task", id)
	}
	sees, own := c.seesTask(*t)
	if !sees {
		return nil, false, notYours("task", id)
	}
	return t, own, nil
}

func (m members) task(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	id := r.PathValue("id")
	if _, own, err := m.find(c, id); err != nil {
		return nil, err
	} else if !own { // the list says all there is of others'
		return nil, notYours("task", id)
	}
	return m.ops.Result(id)
}

func (m members) wait(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	q := r.URL.Query()
	after, err := intParam(r, "after")
	if err != nil {
		return nil, err
	}
	timeout := 30 * time.Minute
	if s := q.Get("timeout"); s != "" {
		if timeout, err = time.ParseDuration(s); err != nil || timeout <= 0 {
			return nil, badRequest{fmt.Errorf("timeout %q: want e.g. 30m", s)}
		}
	}
	id := q.Get("task")
	if id == "" {
		return nil, badRequest{fmt.Errorf("name the task (--task)")}
	}
	if _, own, err := m.find(c, id); err != nil {
		return nil, err
	} else if !own {
		return nil, notYours("task", id)
	}
	leave, err := m.waits.enter(c.Login, "waits")
	if err != nil {
		return nil, err
	}
	defer leave()
	ctx, cancel := context.WithTimeout(r.Context(), min(timeout, memberWait))
	defer cancel()
	var res daemon.WaitResult
	if reader := q.Get("new"); reader != "" {
		res, err = m.ops.WaitNew(ctx, "", id, memberFrom(c, reader))
	} else {
		res, err = m.ops.Wait(ctx, "", id, after)
	}
	if err != nil {
		return nil, err
	}
	if c, err = memberNow(r, ""); err != nil { // it may have waited for long
		return nil, err
	}
	if _, own, err := m.find(c, id); err != nil || !own {
		return nil, notYours("task", id)
	}
	return res, nil
}

// runAsk is what a member asks of POST /v1/run.
type runAsk struct{ Agent, Repo, Model, Task string }

// fits is the agents an ask may go to by the caller's entries now. Each entry
// is asked on its own: its agents count only where its repos, its models and
// its counts allow the ask too.
func (m members) fits(c *Caller, ask runAsk, now time.Time) ([]string, error) {
	rules := c.rules(allow.TasksRun)
	if len(rules) == 0 {
		return nil, c.refuses(allow.TasksRun, "")
	}
	open, err := m.ops.Tasks(true, "", c.Login, 0)
	if err != nil {
		return nil, err
	}
	// A page is enough: no day: is let past it (dayPage).
	recent, err := m.ops.Tasks(false, "", c.Login, dayPage)
	if err != nil {
		return nil, err
	}
	itself := func(t ledger.Task) bool { return t.ID == ask.Task } // sent again under its id, it is the same run
	open, recent = slices.DeleteFunc(open, itself), slices.DeleteFunc(recent, itself)
	var names, among []string
	for _, row := range m.ops.Status(now) {
		if a := identity.Base(row.Agent); !slices.Contains(names, a) {
			names = append(names, a)
		}
	}
	var why error
	for _, r := range rules {
		covers := func(a string) bool { return allow.Has(r.Agents, a) && (r.Trusted || m.sandbox(a)) }
		held, today := 0, 0
		for _, t := range open {
			if covers(identity.Base(t.Agent)) {
				held++
			}
		}
		for _, t := range recent {
			if now.Sub(t.Assigned) < 24*time.Hour && covers(identity.Base(t.Agent)) {
				today++
			}
		}
		switch {
		case ask.Agent != "" && !covers(identity.Base(ask.Agent)):
			why = cmpErr(why, c.refuses(allow.TasksRun, fmt.Sprintf("%s is not one of their agents", ask.Agent)))
		case ask.Repo == "" && !slices.Contains(r.Repos, "*"):
			why = cmpErr(why, badRequest{fmt.Errorf("name a repo: yours are %s", strings.Join(r.Repos, ", "))})
		case ask.Repo != "" && !allow.Has(r.Repos, ask.Repo):
			why = cmpErr(why, c.refuses(allow.TasksRun, fmt.Sprintf("repo %q is not one of theirs", ask.Repo)))
		case r.Models != nil && ask.Model == "":
			why = cmpErr(why, badRequest{fmt.Errorf("name a model: yours are %s", strings.Join(r.Models, ", "))})
		case !allow.Has(r.Models, ask.Model) && ask.Model != "":
			why = cmpErr(why, c.refuses(allow.TasksRun, fmt.Sprintf("model %q is not one of theirs", ask.Model)))
		case held >= r.MaxOpen():
			why = told{fmt.Errorf("%w: %s has %d open tasks there, the most there may be", daemon.ErrConflict, c.Login, held)}
		case today >= min(r.MaxDay(), dayPage):
			why = tooMany{fmt.Errorf("%s gave %d tasks there in the last 24 hours, the most there may be", c.Login, today)}
		default:
			for _, a := range names {
				if covers(a) && !slices.Contains(among, a) {
					among = append(among, a)
				}
			}
		}
	}
	if len(among) > 0 {
		return among, nil
	}
	if why == nil {
		why = c.refuses(allow.TasksRun, "none of their agents is in this fleet")
	}
	return nil, why
}

const dayPage = 1000

// cmpErr keeps the first reason, for a later entry's may be about less.
func cmpErr(was, is error) error {
	if was != nil {
		return was
	}
	return is
}

func (m members) run(w http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	var in struct {
		Brief, Repo, Agent, From, Task, Queue, Model, Project, Kind, Branch string
		Attach                                                              bool
		Skills                                                              []string
	}
	if err := body(r, &in); err != nil {
		return nil, err
	}
	switch {
	case strings.TrimSpace(in.Brief) == "":
		return nil, badRequest{fmt.Errorf("run needs a brief")}
	case in.Repo != "" && !repoPath.MatchString(in.Repo):
		return nil, badRequest{fmt.Errorf("repo %q: want a relative path of plain names under the code directory", in.Repo)}
	case in.Project != "" || in.Kind != "" || in.Branch != "" || len(in.Skills) > 0:
		return nil, forbidden{fmt.Errorf("a task's branch, skills and a project's library are the operator's side's to give")}
	case in.Attach:
		return nil, forbidden{fmt.Errorf("a group's member cannot attach files to a task")}
	}
	var queue time.Duration
	if in.Queue != "" {
		var err error
		if queue, err = time.ParseDuration(in.Queue); err != nil || queue < 0 {
			return nil, badRequest{fmt.Errorf("queue %q: want a duration like 30m", in.Queue)}
		}
	}
	if in.Task != "" {
		t, err := m.ops.TaskAgent(in.Task)
		if err != nil && !errors.Is(err, daemon.ErrNoTask) {
			return nil, err
		}
		if err == nil && !ledger.OwnedBy(t.Assigner, c.Login) {
			return nil, forbidden{fmt.Errorf("task id %s is taken: use another", in.Task)}
		}
	}
	ask := runAsk{Agent: in.Agent, Repo: in.Repo, Model: in.Model, Task: in.Task}
	leave, err := m.runs.enter(c.Login, "runs")
	if err != nil {
		return nil, err
	}
	defer leave()
	queue = min(queue, memberWait)
	among, err := m.fits(c, ask, time.Now())
	if err != nil && !(queue > 0 && errors.Is(err, daemon.ErrConflict)) {
		return nil, err
	}
	// Asked again as the run is placed, one at a time across the fleet, so two
	// runs at once are counted right.
	still := func() ([]string, error) {
		c, err := memberNow(r, allow.TasksRun)
		if err != nil {
			if no := (conflict{}); errors.As(err, &no) {
				return nil, told{fmt.Errorf("%w: %v", daemon.ErrConflict, err)}
			}
			return nil, err
		}
		return m.fits(c, ask, time.Now())
	}
	ctx, cancel := context.WithTimeout(r.Context(), queue+daemon.FreshHold+3*time.Minute)
	defer cancel()
	rep, err := m.ops.Run(ctx, daemon.RunRequest{Brief: in.Brief, Repo: in.Repo, Agent: in.Agent, From: memberFrom(c, in.From),
		Task: in.Task, Model: in.Model, Queue: queue, Among: among, Still: still, Given: givenBy(r, c)}, time.Now())
	if nf := (*daemon.NoFreeAgent)(nil); errors.As(err, &nf) { // why each is taken names others' work
		return nil, conflict{errors.New("none of your agents is free now: try again, or give queue a time to wait")}
	}
	return rep, err
}

// steers is a task the caller may write to: their own, open, on an agent an
// entry of theirs still runs tasks on.
func (m members) steers(r *http.Request, api, id string) (*Caller, error) {
	c, err := memberNow(r, api)
	if err != nil {
		return nil, err
	}
	t, err := m.ops.TaskAgent(id)
	if err != nil {
		return nil, hidden(err, "task", id)
	}
	if !ledger.OwnedBy(t.Assigner, c.Login) {
		return nil, notYours("task", id)
	}
	a := identity.Base(t.Agent)
	if !slices.ContainsFunc(c.rules(allow.TasksRun), func(r ruled) bool {
		return allow.Has(r.Agents, a) && (r.Trusted || m.sandbox(a)) &&
			(allow.Has(r.Repos, t.Repo) || t.Repo == "" && slices.Contains(r.Repos, "*")) && (t.Model == "" || allow.Has(r.Models, t.Model))
	}) {
		return nil, c.refuses(api, "it is no task they could give now, by its agent, repo and model")
	}
	return c, nil
}

func (m members) said(r *http.Request) (c *Caller, from, text string, err error) {
	if _, err := m.steers(r, allow.TasksFollow, r.PathValue("id")); err != nil {
		return nil, "", "", err
	}
	var in struct{ From, Text string }
	if err := body(r, &in); err != nil {
		return nil, "", "", err
	}
	if strings.TrimSpace(in.Text) == "" {
		return nil, "", "", badRequest{fmt.Errorf("text is required")}
	}
	c, err = m.steers(r, allow.TasksFollow, r.PathValue("id")) // the body may have taken long
	if err != nil {
		return nil, "", "", err
	}
	return c, memberFrom(c, in.From), in.Text, nil
}

func (m members) followup(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
	_, from, text, err := m.said(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), daemon.FreshHold+3*time.Minute)
	defer cancel()
	return followup(ctx, m.ops, r.PathValue("id"), from, text)
}

// followup sends one, and answers with what its sender is told besides.
func followup(ctx context.Context, ops Ops, task, from, text string) (any, error) {
	var rep daemon.FollowReply
	err := ops.Followup(daemon.WithFollowReply(ctx, &rep), task, from, text, time.Now())
	out := map[string]any{"ok": true}
	if rep.Warning != "" {
		out["warning"] = rep.Warning
		if h := (*daemon.Held)(nil); errors.As(err, &h) {
			h.Note = rep.Warning
		}
	}
	return out, err
}

func (m members) answer(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
	_, from, text, err := m.said(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	blocked, err := m.ops.Answer(ctx, r.PathValue("id"), from, text, time.Now())
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "answered": blocked}, nil
}

func (m members) cancel(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	var in struct{ From, Reason string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	c, err := memberNow(r, allow.TasksCancel)
	if err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	t, err := m.ops.TaskAgent(id)
	if err != nil {
		return nil, hidden(err, "task", id)
	}
	if !ledger.OwnedBy(t.Assigner, c.Login) {
		return nil, notYours("task", id)
	}
	if _, err := m.steers(r, allow.TasksCancel, id); err != nil {
		in.Reason = "" // the agent reads it: words are for one they may still write to
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	return map[string]bool{"ok": true}, m.ops.Cancel(ctx, id, memberFrom(c, in.From), in.Reason, time.Now())
}

func (c *Caller) seesProject(id string) bool {
	return slices.ContainsFunc(c.rules(allow.Projects), func(r ruled) bool { return allow.Has(r.Projects, id) })
}

// shown is a project's summary without its lead's words and session.
func shown(p fleetapi.ProjectSummary) fleetapi.ProjectSummary {
	p.Lead, p.LeadState, p.LastLine, p.Note, p.LeadSession = "", "", "", "", ""
	p.Source, p.Fetched = "", time.Time{}
	return p
}

func (m members) projects(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	p, err := opsAs[ProjectOps](m.ops)
	if err != nil {
		return nil, err
	}
	ps, err := p.ProjectList(r.URL.Query().Get("all") == "1")
	out := []fleetapi.ProjectSummary{}
	for _, x := range ps {
		if c.seesProject(x.ID) {
			out = append(out, shown(x))
		}
	}
	return out, err
}

func (m members) projectTime(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	id := r.PathValue("id")
	if !c.seesProject(id) {
		return nil, notYours("project", id)
	}
	p, err := opsAs[ProjectOps](m.ops)
	if err != nil {
		return nil, err
	}
	t, err := p.ProjectTime(r.Context(), id, time.Now())
	if err != nil {
		return nil, hidden(err, "project", id)
	}
	// A task's id is made of its brief's words, which members do not see.
	for i := range t.Tasks {
		t.Tasks[i].Task = ""
	}
	for i := range t.Waits {
		t.Waits[i].Task = ""
		if k := t.Waits[i].Kind; k == fleetapi.TimeQueued || k == fleetapi.TimeNotGiven { // nor a job's, nor what fleetd noted
			t.Waits[i].What = ""
		}
	}
	return t, nil
}

func (m members) project(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	id := r.PathValue("id")
	if !c.seesProject(id) {
		return nil, notYours("project", id)
	}
	p, err := opsAs[ProjectOps](m.ops)
	if err != nil {
		return nil, err
	}
	d, err := p.ProjectDetail(id)
	if err != nil {
		return nil, hidden(err, "project", id)
	}
	// The plan and how far it is: no briefs, no contracts, no messages.
	out := fleetapi.ProjectDetail{Summary: shown(d.Summary), Milestones: []fleetapi.Milestone{}, Tasks: []fleetapi.PlanTask{},
		Links: []fleetapi.TaskLink{}, Merges: []fleetapi.Merge{}}
	for _, x := range d.Milestones {
		out.Milestones = append(out.Milestones, fleetapi.Milestone{ID: x.ID, Ord: x.Ord, Title: x.Title, State: x.State})
	}
	for _, x := range d.Tasks {
		out.Tasks = append(out.Tasks, fleetapi.PlanTask{ID: x.ID, Milestone: x.Milestone, Title: x.Title, State: x.State, Repo: x.Repo, Branch: x.Branch, WaitsOn: x.WaitsOn})
	}
	return out, nil
}

// asMember runs a member's handler; a guest whose entries refuse it falls back
// on what its tag gives (own), with the same body.
func asMember(h memberHandler, own func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error) {
	member := h
	h = func(w http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
		v, err := member(w, r, c)
		return v, memberErr(r, err)
	}
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		c := callerOf(r)
		if own == nil {
			return h(w, r, c)
		}
		b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
		if err != nil {
			return nil, badRequest{fmt.Errorf("bad body: %w", err)}
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		v, err := h(w, r, c)
		if no, not := (forbidden{}), (notFound{}); errors.As(err, &no) || errors.As(err, &not) {
			r.Body = io.NopCloser(bytes.NewReader(b))
			return own(w, r)
		}
		return v, err
	}
}

// told is an error whose words are for the member.
type told struct{ error }

func (t told) Unwrap() error { return t.error }

// memberErr is err in words that are for a member: the daemon's own can name
// others' tasks, hosts and paths, which only its log gets.
func memberErr(r *http.Request, err error) error {
	switch err.(type) {
	case nil, badRequest, forbidden, notFound, conflict, tooMany, tooLarge, told, lostRights, unavailable:
		return err
	}
	if h := (*daemon.Held)(nil); errors.As(err, &h) { // it is delivered when the agent is back; why it is away is the log's
		chatLog("groups: %s %q: %v", r.Method, r.URL.Path, err)
		return &daemon.Held{To: h.To, Cause: errors.New("it does not answer"), Note: h.Note}
	}
	if errors.Is(err, errDraining) || r.Context().Err() != nil {
		return err
	}
	chatLog("groups: %s %q: %v", r.Method, r.URL.Path, err)
	switch {
	case errors.Is(err, daemon.ErrConflict):
		return conflict{errors.New("it cannot be done now: the agent is busy, or the task is closed")}
	case errors.Is(err, daemon.ErrForbidden):
		return forbidden{errors.New("fleetd refuses this")}
	case errors.Is(err, daemon.ErrBadInput):
		return badRequest{errors.New("fleetd does not take this as it is asked")}
	}
	return errChatFailed
}

// Use is one request made with a group's rights, for the access log.
type Use = fleetapi.AccessUse

// uses notes requests for the log and holds each login to its rate.
type uses struct {
	record func(Use)

	mu     sync.Mutex
	noted  map[Use]time.Time
	tokens map[string]*bucket
}

type bucket struct {
	left float64
	at   time.Time
}

// usesEvery is how often the same read of the same caller is noted again: a
// client that polls would fill the ledger.
const usesEvery = time.Minute

// take is a request of a login's, at most perMinute a minute, at once or spread.
func (u *uses) take(login string, perMinute int, now time.Time) bool {
	login = strings.ToLower(login)
	burst := max(float64(perMinute), 1)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.tokens == nil {
		u.tokens = map[string]*bucket{}
	}
	if len(u.tokens) > 10000 {
		clear(u.tokens)
	}
	b := u.tokens[login]
	if b == nil {
		b = &bucket{left: burst, at: now}
		u.tokens[login] = b
	}
	b.left = min(burst, b.left+now.Sub(b.at).Minutes()*float64(perMinute))
	b.at = now
	if b.left < 1 {
		return false
	}
	b.left--
	return true
}

func (u *uses) note(x Use, now time.Time) {
	if u.record == nil {
		return
	}
	key := x
	key.Path = "" // the caller makes it: each new one would be a row
	if x.Code == http.StatusTooManyRequests {
		key = Use{Login: strings.ToLower(x.Login), Code: x.Code}
	}
	if x.Code >= 400 || !strings.HasPrefix(x.Route, "POST ") && !strings.HasPrefix(x.Route, "DELETE ") {
		u.mu.Lock()
		if u.noted == nil {
			u.noted = map[Use]time.Time{}
		}
		for k, at := range u.noted {
			if now.Sub(at) >= usesEvery {
				delete(u.noted, k)
			}
		}
		_, had := u.noted[key]
		if !had && len(u.noted) < 10000 {
			u.noted[key] = now
		}
		u.mu.Unlock()
		if had {
			return
		}
	}
	x.At = now.UTC()
	u.record(x)
}

// coded remembers the status an answer was given.
type coded struct {
	http.ResponseWriter
	code int
}

func (c *coded) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *coded) WriteHeader(code int) {
	if c.code == 0 && code >= 200 {
		c.code = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *coded) Write(b []byte) (int, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	return c.ResponseWriter.Write(b)
}

func (c *coded) ReadFrom(r io.Reader) (int64, error) {
	if c.code == 0 {
		c.code = http.StatusOK
	}
	return io.Copy(c.ResponseWriter, r)
}

// used is the API a request turned out to be, where its route is several's.
type usedKey struct{}

func usedAPI(r *http.Request, api string) {
	if p, ok := r.Context().Value(usedKey{}).(*string); ok {
		*p = api
	}
}

// detail is the caller's own rights for GET /v1/whoami?detail=1.
func (c *Caller) detail() []fleetapi.AccessRight {
	out := []fleetapi.AccessRight{}
	for _, g := range c.Groups {
		out = append(out, rightsOf(g)...)
	}
	return out
}

// rightsOf is a group's rights in words.
func rightsOf(g Grant) (out []fleetapi.AccessRight) {
	for _, a := range g.Access {
		var lim []string
		if len(g.Dirs) > 0 {
			lim = append(lim, "dirs: "+strings.Join(g.Dirs, ", "))
		}
		s := g.Sessions
		if s == "" {
			s = "own"
		}
		api, _ := allow.Find(string(a))
		out = append(out, fleetapi.AccessRight{Group: g.Name, Line: g.Line, API: string(a), About: api.About, Limits: strings.Join(append(lim, "sessions: "+s), "; ")})
	}
	for _, r := range g.Allow {
		api, _ := allow.Find(r.API)
		out = append(out, fleetapi.AccessRight{Group: g.Name, Line: r.Line, API: r.API, About: api.About, Limits: r.Limited()})
	}
	return out
}
