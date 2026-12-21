package daemon

import (
	"context"
	"errors"
	"testing"
)

// A project lead's work is never admin work, however it is given: its run, its assignment, or its plan's dispatch
// (the full scope's run for the lead).
func TestALeadsWorkIsNeverAdminWork(t *testing.T) {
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
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	putSecret(t, f, "github", apiKey+"-gh")
	putSecret(t, f, "deploy", apiKey+"-dp")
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
