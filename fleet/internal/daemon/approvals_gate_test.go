package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func addApproval(t *testing.T, f *Fleet, a ledger.Approval) int64 {
	t.Helper()
	id, err := f.db.AddApproval(a)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A project's gate is the operator's alone: the full token (the orchestrator, or a lead holding it) and a lead never decide it.
func TestOnlyTheOperatorDecidesAProjectApproval(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	now := time.Now()
	gate := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "1",
		At: now, Expires: now.Add(time.Hour)})
	for _, c := range []struct {
		by       string
		operator bool
	}{{"", false}, {"karmax", false}, {"lead-other", false}, {"operator", false}} {
		if _, err := f.Decide(gate, c.by, c.operator, true, "", now); !errors.Is(err, ErrRefused) {
			t.Fatalf("%q (operator %v) decided a merge gate: %v", c.by, c.operator, err)
		}
	}
	a, err := f.Decide(gate, "operator", true, true, "", now)
	if err != nil || a.State != ledger.Approved || a.DecidedBy != "operator" {
		t.Fatalf("the operator's approval: %+v %v", a, err)
	}

	// A KARMAX write an agent asked for: the full token decides it, recorded as the orchestrator.
	call := addApproval(t, f, ledger.Approval{Agent: "agent-03", Tool: "google.mail.send", At: now, Expires: now.Add(time.Hour)})
	if a, err := f.Decide(call, "", false, true, "", now); err != nil || a.DecidedBy != f.cfg.Orchestrator.Name {
		t.Fatalf("the orchestrator's approval: %+v %v", a, err)
	}
	// One asked for with the full token is not the full token's to approve.
	mine := addApproval(t, f, ledger.Approval{Agent: "operator", Tool: "google.mail.send", At: now, Expires: now.Add(time.Hour)})
	if _, err := f.Decide(mine, "", false, true, "", now); !errors.Is(err, ErrRefused) {
		t.Fatalf("the full token approved a full-token request: %v", err)
	}
}

// A decision past the request's time does not land, even when the expiry has not been swept yet.
func TestAnExpiredApprovalIsNotDecided(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	now := time.Now()
	token := strings.Repeat("ab", 32)
	sum := sha256.Sum256([]byte(token))
	id := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "1",
		At: now.Add(-2 * time.Hour), Expires: now.Add(-time.Hour)})
	if err := f.db.SetApprovalAsk(id, "ask-1", hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	won, err := f.db.DecideApproval(id, ledger.Approved, "operator", "", now)
	if err != nil || won {
		t.Fatalf("an expired request moved: %v %v", won, err)
	}
	err = f.ApprovalCallback(id, token, []byte(`{"id":"ask-1","state":"decided","decision":"approve"}`), now)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("the callback on an expired request: %v", err)
	}
	if a, _ := f.db.GetApproval(id); a.State == ledger.Approved {
		t.Fatalf("approved past its time: %+v", a)
	}
}

// A wrong token is refused the same whether the approval exists or not.
func TestACallbackSaysNothingOfWhichApprovalsExist(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	for _, id := range []int64{1, 9999} {
		if err := f.ApprovalCallback(id, "a-guess", []byte(`{}`), time.Now()); !errors.Is(err, ErrForbidden) {
			t.Fatalf("approval %d with a wrong token: %v", id, err)
		}
	}
}

// A lead's token is a file of its own, 0600, that names its project; nothing else does.
func TestALeadTokenNamesItsProject(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	file, err := f.leadToken("shop")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", fi, err)
	}
	b, _ := os.ReadFile(file)
	if p, ok := f.LeadProject(strings.TrimSpace(string(b))); !ok || p != "shop" {
		t.Fatalf("its token: %q %v", p, ok)
	}
	if again, _ := f.leadToken("shop"); again != file {
		t.Fatalf("a second lead start made another token: %s", again)
	}
	if b2, _ := os.ReadFile(file); string(b2) != string(b) {
		t.Fatal("the token changed on a second start")
	}
	for _, tok := range []string{"", "nope", strings.TrimSpace(string(b)) + "x"} {
		if _, ok := f.LeadProject(tok); ok {
			t.Fatalf("%q passed as a lead's token", tok)
		}
	}
	if _, err := f.leadToken("../etc"); err == nil {
		t.Fatal("a project name that is a path")
	}
}
