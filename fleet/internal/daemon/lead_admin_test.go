package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A project lead's work is never admin work, however it is given: its run, its assignment, or its plan's dispatch
// (the full scope's run for the lead).
func TestALeadsWorkIsNeverAdminWork(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.Tick(context.Background(), t0)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		in   RunRequest
		want bool
	}{
		{"the operator's run", RunRequest{Brief: "x", Agent: "agent-03", Task: "T-op", AdminWork: true}, true},
		{"a lead's run", RunRequest{Brief: "x", Agent: "agent-03", Task: "T-lead", From: "lead-shop"}, false},
		{"a plan's dispatch", RunRequest{Brief: "x", Agent: "agent-03", Task: "T-plan", From: "lead-shop", AdminWork: true}, false},
	} {
		if _, err := f.Run(ctx, c.in, t0); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		tk, err := f.db.Task(c.in.Task)
		if err != nil || tk.AdminWork != c.want {
			t.Errorf("%s: admin work %v, want %v (%v)", c.name, tk.AdminWork, c.want, err)
		}
		_ = f.Close(c.in.Agent, c.in.Task, "done", "", "", t0)
	}
	assignAs(t, f, "agent-03", "T-assign", "lead-shop")
	if tk, _ := f.db.Task("T-assign"); tk.AdminWork {
		t.Error("a lead's assignment is admin work")
	}
}

// A lead's task reads a secret granted to its project or to it, never one granted to its agent for the operator's work.
func TestALeadsTaskReadsOnlyItsProjectsGrants(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	putSecret(t, f, "github", apiKey+"-gh")
	putSecret(t, f, "deploy", apiKey+"-dp")
	putProject(t, f, "shop")
	putProject(t, f, "web")
	if err := f.SecretGrant("openai", "", "agent-03", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.SecretGrantProject("github", "shop", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.SecretGrantProject("deploy", "web", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	assignAs(t, f, "agent-03", "T-lead", "lead-shop")
	for _, c := range []struct {
		secret string
		ok     bool
	}{{"openai", false}, {"github", true}, {"deploy", false}} {
		_, err := f.SecretRead("agent-03", c.secret, t0)
		if c.ok != (err == nil) || err != nil && !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v, want read %v", c.secret, err, c.ok)
		}
	}
	// The operator's own task on the same agent reads the agent's grant.
	if err := f.Done("agent-03", "T-lead", "", "", "", t0); err != nil {
		t.Fatal(err)
	}
	assignAs(t, f, "agent-03", "T-op", "operator")
	if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
		t.Fatalf("the operator's task: %v", err)
	}
}

// A lead's run (never admin work) gives skills from its own project's library only: not another project's, not the
// operator's published ones, and a lead-<name> of no project gives none.
func TestALeadGivesOnlyItsOwnLibrarysSkills(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	withLibs(t, f)
	for _, c := range []struct {
		in   RunRequest
		want error
	}{
		{RunRequest{Task: "L1", From: "lead-shop", Project: "shop", Skills: []string{"postgres"}}, nil},
		{RunRequest{Task: "L2", From: "lead-shop", Project: "web", Skills: []string{"go-service"}}, ErrForbidden},
		{RunRequest{Task: "L3", From: "lead-web", Project: "shop", Skills: []string{"postgres"}}, ErrForbidden},
		{RunRequest{Task: "L4", From: "lead-ghost", Project: "shop", Skills: []string{"postgres"}}, ErrForbidden},
		{RunRequest{Task: "L5", From: "lead-shop", Skills: []string{"edit-video"}}, ErrBadInput},
		{RunRequest{Task: "L6", From: "lead-shop", Project: "shop", Skills: []string{"edit-video"}}, ErrBadInput},
	} {
		c.in.Brief, c.in.Agent = "x", "agent-01"
		_, err := f.Run(context.Background(), c.in, t0)
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.in.Task, err, c.want)
		}
		_ = f.Close(c.in.Agent, c.in.Task, "done", "", "", t0)
	}
}

// Every project gate (merge, plan, spec, milestone, view) needs a verified operator: the full token's decision (by the
// operator's name, operator false), a lead's and an agent's are refused. A KARMAX write is the full token's to decide,
// and is recorded as decided by the operator.
func TestEveryProjectGateNeedsAVerifiedOperator(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	now := time.Now()
	for _, kind := range []string{ledger.ApprovalMerge, ledger.ApprovalPlan, ledger.ApprovalSpec, ledger.ApprovalMilestone, ledger.ApprovalView} {
		id := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: kind, Kind: kind, Project: "shop", Ref: "r-" + kind,
			At: now, Expires: now.Add(time.Hour)})
		for _, c := range []struct {
			by       string
			operator bool
		}{{"operator", false}, {"lead-shop", false}, {"lead-shop", true}, {"agent-03", false}, {"karmax", false}} {
			if _, err := f.Decide(id, c.by, c.operator, true, "", now); !errors.Is(err, ErrRefused) {
				t.Errorf("%s: %q (operator %v) decided it: %v", kind, c.by, c.operator, err)
			}
		}
		if a, err := f.Decide(id, "operator", true, false, "no", now); err != nil || a.DecidedBy != "operator" {
			t.Errorf("%s: the operator's decision: %+v %v", kind, a, err)
		}
	}
	call := addApproval(t, f, ledger.Approval{Agent: "agent-03", Tool: "google.mail.send", At: now, Expires: now.Add(time.Hour)})
	if a, err := f.Decide(call, "operator", false, true, "", now); err != nil || a.DecidedBy != "operator" {
		t.Fatalf("the full token's decision of a KARMAX write: %+v %v", a, err)
	}
}
