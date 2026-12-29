package hosts

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The project view's calls (fleetapi.ProjectsClient), over fleetd's routes.

// The diff view's calls (fleetapi.DiffClient), over fleetd's diff routes.

// The diff view's calls (fleetapi.DiffClient), over fleetd's diff routes.

var _ fleetapi.DiffClient = (*API)(nil)

func (a *API) Diff(ctx context.Context, q fleetapi.DiffQuery) (*fleetapi.Diff, error) {
	var out fleetapi.Diff
	if err := a.Do(ctx, "GET", DiffPath(q), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *API) Timeline(ctx context.Context, task string) (*fleetapi.Timeline, error) {
	var out fleetapi.Timeline
	if err := a.Do(ctx, "GET", fleetapi.PathTimeline+"?task="+url.QueryEscape(task), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// DiffPath is GET /v1/diff with q's parameters.
func DiffPath(q fleetapi.DiffQuery) string {
	v := url.Values{"task": {q.Task}}
	if q.Snapshot != 0 {
		v.Set("snapshot", strconv.Itoa(q.Snapshot))
	}
	if q.Commit != "" {
		v.Set("commit", q.Commit)
	}
	if q.Path != "" {
		v.Set("path", q.Path)
	}
	if q.Stat {
		v.Set("stat", "1")
	}
	return fleetapi.PathDiff + "?" + v.Encode()
}

const projectTimeout = 30 * time.Second

func (a *API) Projects(ctx context.Context) ([]fleetapi.ProjectSummary, error) {
	var out []fleetapi.ProjectSummary
	return out, a.Do(ctx, "GET", fleetapi.PathProjects, nil, &out, projectTimeout)
}

func (a *API) Project(ctx context.Context, id string) (*fleetapi.ProjectDetail, error) {
	var out fleetapi.ProjectDetail
	if err := a.Do(ctx, "GET", fleetapi.PathProject+url.PathEscape(id), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *API) Threads(ctx context.Context, q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
	v := url.Values{}
	for k, s := range map[string]string{"project": q.Project, "task": q.Task, "agent": q.Agent, "kind": q.Kind} {
		if s != "" {
			v.Set(k, s)
		}
	}
	if q.Thread != 0 {
		v.Set("thread", fmt.Sprint(q.Thread))
	}
	if q.After != 0 {
		v.Set("after", fmt.Sprint(q.After))
	}
	var out []fleetapi.ThreadMessage
	return out, a.Do(ctx, "GET", fleetapi.PathThreads+"?"+v.Encode(), nil, &out, projectTimeout)
}

func (a *API) Jobs(ctx context.Context, q fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	v := url.Values{}
	for k, s := range map[string]string{"project": q.Project, "task": q.Task, "state": q.State} {
		if s != "" {
			v.Set(k, s)
		}
	}
	var out fleetapi.JobBoard
	if err := a.Do(ctx, "GET", fleetapi.PathJobs+"?"+v.Encode(), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *API) JobLog(ctx context.Context, id string, after int64) (string, int64, error) {
	var out struct {
		Text string `json:"text"`
		Next int64  `json:"next"`
	}
	p := fleetapi.PathJob + url.PathEscape(id) + "/log?after=" + fmt.Sprint(after)
	if err := a.Do(ctx, "GET", p, nil, &out, projectTimeout); err != nil {
		return "", after, err
	}
	return out.Text, out.Next, nil
}

func (a *API) Artifacts(ctx context.Context, project, task string) ([]fleetapi.Artifact, error) {
	v := url.Values{"project": {project}, "task": {task}}
	var out []fleetapi.Artifact
	return out, a.Do(ctx, "GET", fleetapi.PathArtifacts+"?"+v.Encode(), nil, &out, projectTimeout)
}

func (a *API) ProjectApprovals(ctx context.Context, project string) ([]fleetapi.Approval, error) {
	var all []ledger.Approval
	if err := a.Do(ctx, "GET", "/v1/approvals?state="+ledger.Pending, nil, &all, projectTimeout); err != nil {
		return nil, err
	}
	var out []fleetapi.Approval
	for _, x := range all {
		if project != "" && x.Project != project {
			continue
		}
		out = append(out, fleetapi.Approval{ID: x.ID, Kind: x.Kind, Project: x.Project, Ref: x.Ref, Agent: x.Agent, Task: x.Task,
			Tool: x.Tool, Reason: x.Reason, State: x.State, At: x.At, Expires: x.Expires})
	}
	return out, nil
}

func (a *API) Decide(ctx context.Context, id int64, approve bool, reason string) error {
	verb := "deny"
	if approve {
		verb = "approve"
	}
	cur, gen := a.at()
	c, err := cur.AsOperator() // a project gate takes the operator's own token
	if err != nil {
		return err
	}
	op := &API{C: c, From: a.From, gen: gen}
	return op.Do(ctx, "POST", fmt.Sprintf("/v1/approvals/%d/%s", id, verb), map[string]string{"reason": reason}, nil, projectTimeout)
}

func (a *API) Merge(ctx context.Context, r fleetapi.MergeRequest) (*fleetapi.Merge, error) {
	var out fleetapi.Merge
	if err := a.Do(ctx, "POST", fleetapi.PathMerges, r, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *API) Views(ctx context.Context, project string) ([]fleetapi.ViewSpec, error) {
	var out []fleetapi.ViewSpec
	return out, a.Do(ctx, "GET", fleetapi.PathViews+"?project="+url.QueryEscape(project), nil, &out, projectTimeout)
}

func (a *API) ViewData(ctx context.Context, project, name string) ([]fleetapi.ViewData, error) {
	var out []fleetapi.ViewData
	return out, a.Do(ctx, "GET", fleetapi.PathViews+"/"+url.PathEscape(project)+"/"+url.PathEscape(name)+"/data", nil, &out, projectTimeout)
}

// ReopenProject and LeadConversation are the Archive tab's (fleetapi.LeadArchiveClient), on the operator's token.
func (a *API) ReopenProject(ctx context.Context, id string) (*fleetapi.ProjectSummary, error) {
	c, err := a.Cur().AsOperator()
	if err != nil {
		return nil, err
	}
	var out fleetapi.ProjectSummary
	if err := (&API{C: c, From: a.From}).Do(ctx, "POST", fleetapi.PathProject+url.PathEscape(id)+"/reopen", nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *API) LeadConversation(ctx context.Context, id string) (*fleetapi.LeadConversation, error) {
	c, err := a.Cur().AsOperator()
	if err != nil {
		return nil, err
	}
	var out fleetapi.LeadConversation
	if err := (&API{C: c, From: a.From}).Do(ctx, "GET", fleetapi.PathProject+url.PathEscape(id)+"/conversation", nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

var _ fleetapi.LeadArchiveClient = (*API)(nil)

var _ fleetapi.ViewFileClient = (*API)(nil)

// ViewFile reads a view's file: source on fleetd's machine.
func (a *API) ViewFile(ctx context.Context, project, path string) (*fleetapi.ViewFile, error) {
	var out fleetapi.ViewFile
	v := url.Values{"project": {project}, "path": {path}}
	if err := a.Do(ctx, "GET", fleetapi.PathViewFile+"?"+v.Encode(), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

var _ fleetapi.ViewRunClient = (*API)(nil)

// ViewRun runs a view's command through fleetd, which runs it on its
// machine once the operator approved it.
func (a *API) ViewRun(ctx context.Context, r fleetapi.ViewRun) (*fleetapi.ViewRunResult, error) {
	var out fleetapi.ViewRunResult
	if err := a.Do(ctx, "POST", fleetapi.PathViewRun, r, &out, fleetapi.ViewRunMax+projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
