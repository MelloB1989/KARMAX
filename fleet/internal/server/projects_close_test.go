package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// projCloseFake is the daemon's close side: closed lists the projects ProjectWritable refuses.
type projCloseFake struct {
	*fake
	ProjectOps
	closed map[string]bool
}

var errReceiptsClosed = fmt.Errorf("%w: receipts", daemon.ErrProjectClosed)

func (f projCloseFake) CloseProject(_ context.Context, id string, in fleetapi.ProjectClose, _ time.Time) (*fleetapi.ProjectSummary, error) {
	f.calls = append(f.calls, fmt.Sprintf("close %s now=%v", id, in.Now))
	return &fleetapi.ProjectSummary{ID: id}, nil
}

func (f projCloseFake) RestartLead(_ context.Context, id string, _ time.Time) (*fleetapi.ProjectSummary, error) {
	f.calls = append(f.calls, "lead "+id)
	return &fleetapi.ProjectSummary{ID: id}, nil
}

func (f projCloseFake) ReopenProject(_ context.Context, id string, _ time.Time) (*fleetapi.ProjectSummary, error) {
	f.calls = append(f.calls, "reopen "+id)
	return &fleetapi.ProjectSummary{ID: id}, nil
}

func (f projCloseFake) LeadConversation(id string) (*fleetapi.LeadConversation, error) {
	f.calls = append(f.calls, "conversation "+id)
	return &fleetapi.LeadConversation{Project: id}, nil
}

func (f projCloseFake) ProjectWritable(id string) error {
	if f.closed[id] {
		return fmt.Errorf("%w: %s", daemon.ErrProjectClosed, id)
	}
	return nil
}

func (f projCloseFake) SendThread(_ context.Context, m fleetapi.ThreadSend, _ time.Time) (int64, error) {
	f.calls = append(f.calls, "thread "+m.To)
	return 1, nil
}

func (f projCloseFake) ImportPlan(context.Context, string, time.Time) error { return errReceiptsClosed }
func (f projCloseFake) DispatchPlanTask(context.Context, string, string, time.Time) (*fleetapi.PlanTask, error) {
	return nil, errReceiptsClosed
}
func (f projCloseFake) Block(context.Context, fleetapi.BlockRequest, time.Time) (*fleetapi.TaskLink, error) {
	return nil, errReceiptsClosed
}
func (f projCloseFake) Park(context.Context, fleetapi.ParkRequest, time.Time) error {
	return errReceiptsClosed
}
func (f projCloseFake) MergeList(string, bool) ([]fleetapi.Merge, error) { return nil, nil }
func (f projCloseFake) RequestMerge(context.Context, fleetapi.MergeRequest, time.Time) (*fleetapi.Merge, error) {
	return nil, errReceiptsClosed
}
func (f projCloseFake) CancelMerge(context.Context, string, string, string, time.Time) (*fleetapi.Merge, error) {
	return nil, errReceiptsClosed
}

// The daemon is what the routes reach: without this, a drifted signature is a silent 501.
var _ ProjectCloseOps = (*daemon.Fleet)(nil)

func TestTheCloseRoutesAreTheOperatorsOnly(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	h := Handler(projCloseFake{fake: f}, tok, nil)
	for _, c := range []struct {
		method, path, body, token string
		want                      int
		call                      string
	}{
		{"POST", "/v1/projects/shop/close", `{"now":true}`, "full", 200, "close shop now=true"},
		{"POST", "/v1/projects/shop/close", `{}`, "full", 200, "close shop now=false"},
		{"POST", "/v1/projects/shop/close", ``, "full", 200, "close shop now=false"},
		{"POST", "/v1/projects/shop/reopen", ``, "full", 200, "reopen shop"},
		{"POST", "/v1/projects/shop/lead", ``, "full", 200, "lead shop"},
		{"GET", "/v1/projects/shop/conversation", ``, "full", 200, "conversation shop"},
		{"POST", "/v1/projects/shop/close", `{"outcome":"shipped"}`, "lead-token", 403, ""},
		{"POST", "/v1/projects/shop/lead", ``, "lead-token", 403, ""},
		{"POST", "/v1/projects/shop/lead", ``, "relay", 403, ""},
		{"POST", "/v1/projects/shop/close", `{"now":true}`, "lead-token", 403, ""},
		{"POST", "/v1/projects/shop/reopen", ``, "lead-token", 403, ""},
		{"GET", "/v1/projects/shop/conversation", ``, "lead-token", 403, ""},
	} {
		f.calls = nil
		rec := do(t, h, c.method, c.path, c.token, c.body)
		if rec.Code != c.want || (c.call == "") != (len(f.calls) == 0) || c.call != "" && f.calls[0] != c.call {
			t.Errorf("%s %s as %s: %d %v %s", c.method, c.path, c.token, rec.Code, f.calls, rec.Body)
		}
	}
}

// Each write route in the plan's route table answers 409 "project closed" for a closed project.
func TestAWriteToAClosedProjectIs409(t *testing.T) {
	t.Parallel()
	f, _ := setup(t)
	h := Handler(projCloseFake{fake: f, closed: map[string]bool{"receipts": true}}, Tokens{Full: "full", Relay: "relay"}, nil)
	for _, c := range []struct{ name, path, body string }{
		{"import", "/v1/projects/receipts/import", ``},
		{"dispatch", "/v1/projects/receipts/dispatch", `{"task":"api"}`},
		{"block", "/v1/block", `{"from":"agent-03","on":"api","reason":"v2 table"}`},
		{"park", "/v1/park", `{"from":"agent-03","handoff":"half done"}`},
		{"merge", "/v1/merges", `{"project":"receipts","task":"T9","queue":true}`},
		{"merge cancel", "/v1/merges/cancel", `{"project":"receipts","task":"T9"}`},
	} {
		if rec := do(t, h, "POST", c.path, "full", c.body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "project closed") {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	resp := ado(t, h, "POST", "/v1/threads", "agent-03", `{"to":"receipts/api","kind":"fyi","text":"v2 table"}`)
	if resp.StatusCode != 409 || slices.Contains(f.calls, "thread receipts/api") {
		t.Fatalf("thread to a closed project: %d %v", resp.StatusCode, f.calls)
	}
	if resp := ado(t, h, "POST", "/v1/threads", "agent-03", `{"to":"shop/api","kind":"fyi","text":"v2 table"}`); resp.StatusCode != 200 {
		t.Fatalf("thread to an open project: %d", resp.StatusCode)
	}
}

// An operator's task filed under a closed project is refused; under an open one it runs.
func TestARunUnderAClosedProjectIs409(t *testing.T) {
	t.Parallel()
	f, _ := setup(t)
	h := Handler(projCloseFake{fake: f, closed: map[string]bool{"receipts": true}}, Tokens{Full: "full", Relay: "relay"}, nil)
	rec := do(t, h, "POST", "/v1/run", "full", `{"brief":"x","project":"receipts"}`)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "project closed") || slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "run ") }) {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, f.calls)
	}
	if rec := do(t, h, "POST", "/v1/run", "full", `{"brief":"x","project":"shop"}`); rec.Code != 200 {
		t.Fatalf("a run under an open project: %d %s", rec.Code, rec.Body)
	}
}
