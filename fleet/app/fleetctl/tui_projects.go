package fleetctl

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The project view's calls (fleetapi.ProjectsClient), over fleetd's routes.

const projectTimeout = 30 * time.Second

func (a *apiClient) Projects(ctx context.Context) ([]fleetapi.ProjectSummary, error) {
	var out []fleetapi.ProjectSummary
	return out, a.do(ctx, "GET", fleetapi.PathProjects, nil, &out, projectTimeout)
}

func (a *apiClient) Project(ctx context.Context, id string) (*fleetapi.ProjectDetail, error) {
	var out fleetapi.ProjectDetail
	if err := a.do(ctx, "GET", fleetapi.PathProject+url.PathEscape(id), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *apiClient) Threads(ctx context.Context, q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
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
	return out, a.do(ctx, "GET", fleetapi.PathThreads+"?"+v.Encode(), nil, &out, projectTimeout)
}

func (a *apiClient) Jobs(ctx context.Context, q fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	v := url.Values{}
	for k, s := range map[string]string{"project": q.Project, "task": q.Task, "state": q.State} {
		if s != "" {
			v.Set(k, s)
		}
	}
	var out fleetapi.JobBoard
	if err := a.do(ctx, "GET", fleetapi.PathJobs+"?"+v.Encode(), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *apiClient) JobLog(ctx context.Context, id string, after int64) (string, int64, error) {
	var out struct {
		Text string `json:"text"`
		Next int64  `json:"next"`
	}
	p := fleetapi.PathJob + url.PathEscape(id) + "/log?after=" + fmt.Sprint(after)
	if err := a.do(ctx, "GET", p, nil, &out, projectTimeout); err != nil {
		return "", after, err
	}
	return out.Text, out.Next, nil
}

func (a *apiClient) Artifacts(ctx context.Context, project, task string) ([]fleetapi.Artifact, error) {
	v := url.Values{"project": {project}, "task": {task}}
	var out []fleetapi.Artifact
	return out, a.do(ctx, "GET", fleetapi.PathArtifacts+"?"+v.Encode(), nil, &out, projectTimeout)
}

func (a *apiClient) ProjectApprovals(ctx context.Context, project string) ([]fleetapi.Approval, error) {
	var all []ledger.Approval
	if err := a.do(ctx, "GET", "/v1/approvals?state="+ledger.Pending, nil, &all, projectTimeout); err != nil {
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

func (a *apiClient) Decide(ctx context.Context, id int64, approve bool, reason string) error {
	verb := "deny"
	if approve {
		verb = "approve"
	}
	cur, gen := a.at()
	c, err := cur.asOperator() // a project gate takes the operator's own token
	if err != nil {
		return err
	}
	op := &apiClient{c: c, from: a.from, gen: gen}
	return op.do(ctx, "POST", fmt.Sprintf("/v1/approvals/%d/%s", id, verb), map[string]string{"reason": reason}, nil, projectTimeout)
}

func (a *apiClient) Merge(ctx context.Context, r fleetapi.MergeRequest) (*fleetapi.Merge, error) {
	var out fleetapi.Merge
	if err := a.do(ctx, "POST", fleetapi.PathMerges, r, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *apiClient) Views(ctx context.Context, project string) ([]fleetapi.ViewSpec, error) {
	var out []fleetapi.ViewSpec
	return out, a.do(ctx, "GET", fleetapi.PathViews+"?project="+url.QueryEscape(project), nil, &out, projectTimeout)
}

func (a *apiClient) ViewData(ctx context.Context, project, name string) ([]fleetapi.ViewData, error) {
	var out []fleetapi.ViewData
	return out, a.do(ctx, "GET", fleetapi.PathViews+"/"+url.PathEscape(project)+"/"+url.PathEscape(name)+"/data", nil, &out, projectTimeout)
}

// ReopenProject and LeadConversation are the Archive tab's (fleetapi.LeadArchiveClient), on the operator's token.
func (a *apiClient) ReopenProject(ctx context.Context, id string) (*fleetapi.ProjectSummary, error) {
	c, err := a.cur().asOperator()
	if err != nil {
		return nil, err
	}
	var out fleetapi.ProjectSummary
	if err := (&apiClient{c: c, from: a.from}).do(ctx, "POST", fleetapi.PathProject+url.PathEscape(id)+"/reopen", nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *apiClient) LeadConversation(ctx context.Context, id string) (*fleetapi.LeadConversation, error) {
	c, err := a.cur().asOperator()
	if err != nil {
		return nil, err
	}
	var out fleetapi.LeadConversation
	if err := (&apiClient{c: c, from: a.from}).do(ctx, "GET", fleetapi.PathProject+url.PathEscape(id)+"/conversation", nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

var _ fleetapi.LeadArchiveClient = (*apiClient)(nil)
