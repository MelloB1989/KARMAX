package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// errNotBuilt is a route whose part of fleetd is not there yet: 501.
var errNotBuilt = errors.New("not built yet in this fleetd")

// ProjectOps is projects, plans, links and threads (projects core).
type ProjectOps interface {
	AddProject(ctx context.Context, in fleetapi.ProjectAdd, now time.Time) (*fleetapi.ProjectSummary, error)
	ProjectList(all bool) ([]fleetapi.ProjectSummary, error)
	ProjectDetail(id string) (*fleetapi.ProjectDetail, error)
	ProjectTime(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectTime, error)
	ImportPlan(ctx context.Context, id string, now time.Time) error
	DispatchPlanTask(ctx context.Context, project, id string, now time.Time) (*fleetapi.PlanTask, error)
	Threads(q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error)
	SendThread(ctx context.Context, m fleetapi.ThreadSend, now time.Time) (int64, error)
	Block(ctx context.Context, b fleetapi.BlockRequest, now time.Time) (*fleetapi.TaskLink, error)
	Park(ctx context.Context, p fleetapi.ParkRequest, now time.Time) error
}

// ProjectCloseOps is closing and reopening projects, and their leads' kept conversations (project close).
type PlanTakeOps interface {
	TakePlanTask(ctx context.Context, project, id string, in fleetapi.PlanTaskBy, now time.Time) (*fleetapi.PlanTask, error)
}

var _ PlanTakeOps = (*daemon.Fleet)(nil)

type ProjectCloseOps interface {
	CloseProject(ctx context.Context, id string, in fleetapi.ProjectClose, now time.Time) (*fleetapi.ProjectSummary, error)
	ReopenProject(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error)
	RestartLead(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error)
	LeadConversation(id string) (*fleetapi.LeadConversation, error)
	ProjectWritable(id string) error
}

// JobOps is compute jobs and their artifacts (scheduler wiring).
type JobOps interface {
	JobBoard(q fleetapi.JobQuery) (*fleetapi.JobBoard, error)
	SubmitJob(ctx context.Context, r fleetapi.JobRequest, now time.Time) (*fleetapi.Job, error)
	JobInfo(id string) (*fleetapi.Job, error)
	CancelJob(ctx context.Context, id, by string, now time.Time) error
	ArtifactList(project, task string) ([]fleetapi.Artifact, error)
}

// HostOps is the build hosts, and the temporary ones that come and go.
type HostOps interface {
	BuildHostList(now time.Time) ([]fleetapi.BuildHost, error)
	AddHost(ctx context.Context, r fleetapi.HostRequest, now time.Time) (*fleetapi.BuildHost, error)
	RemoveHost(ctx context.Context, name string, drain time.Duration) error
}

// MergeOps is the merge queue (merge pipeline).
type MergeOps interface {
	MergeList(project string, open bool) ([]fleetapi.Merge, error)
	RequestMerge(ctx context.Context, r fleetapi.MergeRequest, now time.Time) (*fleetapi.Merge, error)
	CancelMerge(ctx context.Context, project, task, by string, now time.Time) (*fleetapi.Merge, error)
}

// WorktreeOps is fleetctl cleanup release: tasks' worktrees fleetd keeps.
type WorktreeOps interface {
	ReleaseWorktrees(ctx context.Context, target string, drop bool, now time.Time) ([]fleetapi.WorktreeRelease, error)
}

// ViewOps is the project view's custom views (views engine): command output only for the full scope.
type ViewOps interface {
	ViewList(project string) ([]fleetapi.ViewSpec, error)
	ViewOutput(ctx context.Context, project, name string, now time.Time) ([]fleetapi.ViewData, error)
}

// innerOps is ops without the wrappers fleetd's main puts around the daemon.
func innerOps(ops Ops) Ops {
	for {
		l, ok := ops.(layered)
		if !ok {
			return ops
		}
		ops = l.under()
	}
}

func opsAs[T any](ops Ops) (T, error) {
	t, ok := innerOps(ops).(T)
	if !ok {
		return t, errNotBuilt
	}
	return t, nil
}

// projectRoutes registers big projects' routes; each answers 501 until its part of fleetd implements its Ops.
func projectRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	readers := []scope{full, console}
	agents := []scope{full, relay}
	q := func(r *http.Request, k string) string { return r.URL.Query().Get(k) }
	num := func(r *http.Request, k string) int64 { n, _ := strconv.ParseInt(q(r, k), 10, 64); return n }

	route("GET "+fleetapi.PathProjects, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		ps, err := p.ProjectList(q(r, "all") == "1")
		seen := newSight(r, ops)
		return keep(seen, ps, func(x fleetapi.ProjectSummary) bool { return seen.see(subject{Project: x.ID}) == nil }), err
	}, readers...)
	route("POST "+fleetapi.PathProjects, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.ProjectAdd
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return p.AddProject(r.Context(), in, time.Now())
	}, fullOnly...)
	route("GET "+fleetapi.PathProject+"{id}/time", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		if err := maySee(r, ops, subject{Project: r.PathValue("id")}); err != nil {
			return nil, err
		}
		return p.ProjectTime(r.Context(), r.PathValue("id"), time.Now())
	}, readers...)
	route("GET "+fleetapi.PathProject+"{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		if err := maySee(r, ops, subject{Project: r.PathValue("id")}); err != nil {
			return nil, err
		}
		return p.ProjectDetail(r.PathValue("id"))
	}, readers...)
	route("POST "+fleetapi.PathProject+"{id}/import", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := leadProject(r, r.PathValue("id")); err != nil {
			return nil, err
		}
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, p.ImportPlan(r.Context(), r.PathValue("id"), time.Now())
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/dispatch", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := leadProject(r, r.PathValue("id")); err != nil {
			return nil, err
		}
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.ProjectDispatch
		if err := body(r, &in); err != nil {
			return nil, err
		}
		pt, err := p.DispatchPlanTask(r.Context(), r.PathValue("id"), in.Task, time.Now())
		return pt, newSight(r, ops).refusal(err)
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/task", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := leadProject(r, r.PathValue("id")); err != nil {
			return nil, err
		}
		var in fleetapi.PlanTaskBy
		if err := body(r, &in); err != nil {
			return nil, err
		}
		asLead(r, &in.From)
		p, err := opsAs[PlanTakeOps](ops)
		if err != nil {
			return nil, err
		}
		pt, err := p.TakePlanTask(r.Context(), r.PathValue("id"), in.Task, in, time.Now())
		return pt, newSight(r, ops).refusal(err)
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/close", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectCloseOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.ProjectClose
		b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
		if err != nil {
			return nil, badRequest{err}
		}
		if len(bytes.TrimSpace(b)) > 0 {
			if err := json.Unmarshal(b, &in); err != nil {
				return nil, badRequest{fmt.Errorf("bad JSON body: %w", err)}
			}
		}
		return p.CloseProject(r.Context(), r.PathValue("id"), in, time.Now())
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/reopen", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectCloseOps](ops)
		if err != nil {
			return nil, err
		}
		return p.ReopenProject(r.Context(), r.PathValue("id"), time.Now())
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/lead", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectCloseOps](ops)
		if err != nil {
			return nil, err
		}
		return p.RestartLead(r.Context(), r.PathValue("id"), time.Now())
	}, fullOnly...)
	route("GET "+fleetapi.PathProject+"{id}/conversation", func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectCloseOps](ops)
		if err != nil {
			return nil, err
		}
		return p.LeadConversation(r.PathValue("id"))
	}, fullOnly...)
	route("GET "+fleetapi.PathThreads, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		tq := fleetapi.ThreadQuery{Project: q(r, "project"), Task: q(r, "task"), Agent: q(r, "agent"),
			Kind: q(r, "kind"), Thread: num(r, "thread"), After: num(r, "after")}
		if lp, ok := leadOf(r); ok { // a lead reads its project's threads, and of a task only its own
			tq.Project = lp
			if tq.Task != "" {
				if err := leadOwns(r, ops, tq.Task); err != nil {
					return nil, err
				}
			}
		}
		if scopeOf(r) == relay {
			// An agent reads only the messages it sent or was sent.
			name, ok := verifiedAgent(r)
			if !ok {
				return nil, forbidden{fmt.Errorf("an agent reads threads with its %s", identity.Header)}
			}
			if tq.Agent != "" && tq.Agent != name {
				return nil, forbidden{fmt.Errorf("%s reads its own threads only", name)}
			}
			tq.Agent = name
		}
		return p.Threads(tq)
	}, everyone...)
	route("POST "+fleetapi.PathThreads, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		var m fleetapi.ThreadSend
		if err := body(r, &m); err != nil {
			return nil, err
		}
		if name, ok := verifiedAgent(r); ok {
			m.From = name // an agent sends as itself, never as a name it gives
		}
		asLead(r, &m.From)
		if lp, ok := leadOf(r); ok {
			switch project, _, named := strings.Cut(m.To, "/"); {
			case ops.IsWorker(m.To):
				if err := mayAct(r, ops, steer, subject{Agent: m.To}); err != nil {
					return nil, err
				}
			case named:
				if err := mayAct(r, ops, steer, subject{Project: project}); err != nil {
					return nil, err
				}
			case m.To != "":
				m.To = lp + "/" + m.To // a plan task of its own project
			}
		}
		if project, _, ok := strings.Cut(m.To, "/"); ok {
			if g, err := opsAs[ProjectCloseOps](ops); err == nil {
				if err := g.ProjectWritable(project); err != nil {
					return nil, err
				}
			}
		}
		id, err := p.SendThread(r.Context(), m, time.Now())
		return map[string]any{"ok": err == nil, "id": id}, err
	}, agents...)
	route("POST "+fleetapi.PathBlock, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		var b fleetapi.BlockRequest
		if err := body(r, &b); err != nil {
			return nil, err
		}
		if name, ok := verifiedAgent(r); ok {
			b.From = name
		}
		asLead(r, &b.From)
		return p.Block(r.Context(), b, time.Now())
	}, agents...)
	route("POST "+fleetapi.PathPark, func(w http.ResponseWriter, r *http.Request) (any, error) {
		p, err := opsAs[ProjectOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.ParkRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if name, ok := verifiedAgent(r); ok {
			in.From = name
		}
		asLead(r, &in.From)
		return map[string]bool{"ok": true}, p.Park(r.Context(), in, time.Now())
	}, agents...)

	hosts := func() (HostOps, error) { return opsAs[HostOps](ops) }
	route("GET "+fleetapi.PathHosts, func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hosts()
		if err != nil {
			return nil, err
		}
		return h.BuildHostList(time.Now())
	}, full)
	route("POST "+fleetapi.PathHosts, func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hosts()
		if err != nil {
			return nil, err
		}
		var in fleetapi.HostRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return h.AddHost(r.Context(), in, time.Now())
	}, full)
	route("DELETE "+fleetapi.PathHosts+"/{name}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hosts()
		if err != nil {
			return nil, err
		}
		drain, err := time.ParseDuration(cmp.Or(q(r, "drain"), "60m"))
		if err != nil {
			return nil, badRequest{fmt.Errorf("drain: want a time like 60m")}
		}
		return map[string]bool{"ok": true}, h.RemoveHost(r.Context(), r.PathValue("name"), drain)
	}, full)
	route("GET "+fleetapi.PathJobs, func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobOps](ops)
		if err != nil {
			return nil, err
		}
		viewer, err := jobViewer(r)
		if err != nil {
			return nil, err
		}
		board, err := j.JobBoard(fleetapi.JobQuery{Project: q(r, "project"), Task: q(r, "task"), State: q(r, "state")})
		if err == nil && viewer == "" {
			seen := newSight(r, ops)
			board.Jobs = keep(seen, board.Jobs, func(x fleetapi.Job) bool { return seen.filed(x.Project, x.Task) })
		}
		if err != nil || viewer == "" {
			return board, err
		}
		// An agent sees its own jobs and, as a lead, its project's: no one else's.
		lo, lerr := opsAs[JobLogOps](ops)
		board.Jobs = slices.DeleteFunc(board.Jobs, func(x fleetapi.Job) bool { return lerr != nil || lo.MayReadJob(x.ID, viewer) != nil })
		return board, nil
	}, append(readers, relay)...)
	route("POST "+fleetapi.PathJobs, func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.JobRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if scopeOf(r) != full { // an agent's job is its verified self's, never the body's
			name, err := jobViewer(r)
			if err != nil {
				return nil, err
			}
			in.From = name
		}
		asLead(r, &in.From)
		return j.SubmitJob(r.Context(), in, time.Now())
	}, agents...)
	route("GET "+fleetapi.PathJob+"{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobOps](ops)
		if err != nil {
			return nil, err
		}
		viewer, err := jobViewer(r)
		if err != nil {
			return nil, err
		}
		if err := leadsJob(r, ops, r.PathValue("id")); err != nil {
			return nil, err
		}
		info, err := j.JobInfo(r.PathValue("id"))
		if errors.Is(err, ledger.ErrNoJob) {
			return nil, noJob(viewer, r.PathValue("id"), err)
		}
		if err != nil || viewer == "" {
			return info, err
		}
		lo, err := opsAs[JobLogOps](ops)
		if err != nil {
			return nil, err
		}
		if err := lo.MayReadJob(info.ID, viewer); err != nil {
			return nil, noJob(viewer, info.ID, err)
		}
		return info, nil
	}, append(readers, relay)...)
	route("POST "+fleetapi.PathJob+"{id}/cancel", func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobOps](ops)
		if err != nil {
			return nil, err
		}
		by, err := jobViewer(r)
		if err != nil {
			return nil, err
		}
		viewer := by
		if by == "" {
			by = "operator"
		}
		asLead(r, &by)
		if err := leadsJob(r, ops, r.PathValue("id")); err != nil {
			return nil, err
		}
		err = j.CancelJob(r.Context(), r.PathValue("id"), by, time.Now())
		if errors.Is(err, ledger.ErrNoJob) || viewer != "" && errors.Is(err, daemon.ErrForbidden) {
			return nil, noJob(viewer, r.PathValue("id"), err)
		}
		return map[string]bool{"ok": true}, err
	}, agents...)
	route("GET "+fleetapi.PathArtifacts, func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobOps](ops)
		if err != nil {
			return nil, err
		}
		as, err := j.ArtifactList(q(r, "project"), q(r, "task"))
		seen := newSight(r, ops)
		return keep(seen, as, func(x fleetapi.Artifact) bool { return seen.filed(x.Project, x.Task) }), err
	}, readers...)

	route("GET "+fleetapi.PathMerges, func(w http.ResponseWriter, r *http.Request) (any, error) {
		m, err := opsAs[MergeOps](ops)
		if err != nil {
			return nil, err
		}
		ms, err := m.MergeList(q(r, "project"), q(r, "open") == "1")
		seen := newSight(r, ops)
		return keep(seen, ms, func(x fleetapi.Merge) bool { return seen.filed(x.Project, x.Task) }), err
	}, readers...)
	route("POST "+fleetapi.PathMerges, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.MergeRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		asLead(r, &in.From)
		if lp, ok := leadOf(r); ok && in.Project == "" {
			in.Project = lp // a lead's merge is in its own project
		}
		if err := leadProject(r, in.Project); err != nil {
			return nil, err
		}
		m, err := opsAs[MergeOps](ops)
		if err != nil {
			return nil, err
		}
		if _, ok := leadOf(r); ok && !in.Queue { // the step's end: the one place each lead passes
			if err := daemon.CheckLearned(in.Learned); err != nil {
				return nil, err
			}
		}
		out, err := m.RequestMerge(r.Context(), in, time.Now())
		return out, newSight(r, ops).refusal(err)
	}, fullOnly...)
	route("POST "+fleetapi.PathMerges+"/cancel", func(w http.ResponseWriter, r *http.Request) (any, error) {
		m, err := opsAs[MergeOps](ops)
		if err != nil {
			return nil, err
		}
		var in fleetapi.MergeRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		by := ledger.Operator
		if c := callerOf(r); c != nil {
			by = c.Login
		}
		return m.CancelMerge(r.Context(), in.Project, in.Task, by, time.Now())
	}, fullOnly...)

	route("GET "+fleetapi.PathViews, func(w http.ResponseWriter, r *http.Request) (any, error) {
		v, err := opsAs[ViewOps](ops)
		if err != nil {
			return nil, err
		}
		return v.ViewList(q(r, "project"))
	}, fullOnly...)
	route("GET "+fleetapi.PathViews+"/{project}/{name}/data", func(w http.ResponseWriter, r *http.Request) (any, error) {
		v, err := opsAs[ViewOps](ops)
		if err != nil {
			return nil, err
		}
		return v.ViewOutput(r.Context(), r.PathValue("project"), r.PathValue("name"), time.Now())
	}, fullOnly...)
}
