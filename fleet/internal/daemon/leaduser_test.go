package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

var sentCode = regexp.MustCompile(`echo (\d{6}) \| fleetctl approve \d+ --code -`)

func lastCode(t *testing.T, f *Fleet) string {
	t.Helper()
	o := f.notify.(*outbox)
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := len(o.alerts) - 1; i >= 0; i-- {
		if m := sentCode.FindStringSubmatch(o.alerts[i]); m != nil {
			return m[1]
		}
	}
	t.Fatalf("no code sent: %v", o.alerts)
	return ""
}

// While leads run as fleetd's user, the operator's token alone approves no gate: it takes the code fleetd sent to the
// operator's chat, once, and too many wrong ones leave it to the chat. A deny and a KARMAX write take none.
func TestAGateApprovedFromTheTerminalTakesTheChatsCode(t *testing.T) {
	f, _, _ := newFleet(t)
	now := time.Now()
	add := func(kind string) int64 {
		return addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: kind, Kind: kind, Project: "shop", Ref: "r", At: now, Expires: now.Add(time.Hour)})
	}
	id := add(ledger.ApprovalMerge)
	if _, err := f.DecideCode(id, "operator", true, true, "", "", now); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "code") {
		t.Fatalf("approved with the operator's token alone: %v", err)
	}
	code := lastCode(t, f)
	if _, err := f.DecideCode(id, "operator", true, true, "", "000000x", now); !errors.Is(err, ErrRefused) {
		t.Fatalf("a wrong code: %v", err)
	}
	if a, err := f.DecideCode(id, "operator", true, true, "", code, now); err != nil || a.State != ledger.Approved {
		t.Fatalf("the right code: %+v %v", a, err)
	}

	id = add(ledger.ApprovalView)
	_, _ = f.DecideCode(id, "operator", true, true, "", "", now)
	code = lastCode(t, f)
	if _, err := f.DecideCode(id, "operator", true, true, "", code, now.Add(codeTTL+time.Second)); !errors.Is(err, ErrRefused) {
		t.Fatalf("a code past its time: %v", err)
	}
	for range codeFails {
		_, _ = f.DecideCode(id, "operator", true, true, "", "999999x", now)
	}
	if _, err := f.DecideCode(id, "operator", true, true, "", lastCode(t, f), now); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "chat") {
		t.Fatalf("guessed on: %v", err)
	}

	if a, err := f.DecideCode(add(ledger.ApprovalSpec), "operator", true, false, "no", "", now); err != nil || a.State != ledger.Denied {
		t.Fatalf("a deny: %+v %v", a, err)
	}
	write := addApproval(t, f, ledger.Approval{Agent: "agent-03", Tool: "google.mail.send", At: now, Expires: now.Add(time.Hour)})
	if _, err := f.DecideCode(write, "operator", false, true, "", "", now); err != nil {
		t.Fatalf("a KARMAX write: %v", err)
	}

	f.notify = nil // no chat to send a code to: taken, with a warning
	if _, err := f.DecideCode(add(ledger.ApprovalPlan), "operator", true, true, "", "", now); err != nil {
		t.Fatalf("no chat: %v", err)
	}
}

// With leads.user set, a lead runs as that user, its token in token_dir, and the operator's token approves alone.
func TestALeadRunsAsLeadsUser(t *testing.T) {
	f, _, d, _ := projectFleet(t, shopPlan)
	if !slices.Contains(f.Warnings(), LeadUserWarning) {
		t.Fatalf("warnings: %v", f.Warnings())
	}
	f.cfg.Leads.User, f.cfg.Leads.TokenDir = "fleetlead", t.TempDir()
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	c := d.created[len(d.created)-1]
	if c.User != "fleetlead" || !slices.Contains(c.Env, "FLEET_TOKEN_FILE="+filepath.Join(f.cfg.Leads.TokenDir, "shop.token")) {
		t.Fatalf("lead: %+v", c)
	}
	if len(f.Warnings()) != 0 {
		t.Fatalf("warnings: %v", f.Warnings())
	}
	now := time.Now()
	id := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: "merge", Kind: ledger.ApprovalMerge, Project: "shop", Ref: "r", At: now, Expires: now.Add(time.Hour)})
	if a, err := f.DecideCode(id, "operator", true, true, "", "", now); err != nil || a.State != ledger.Approved {
		t.Fatalf("approve: %+v %v", a, err)
	}
}

// fleetd refuses to start with a leads.user that can read its state, its env file or the operator's token.
func TestALeadUserThatReadsFleetdsStateIsRefused(t *testing.T) {
	f, _, _ := newFleet(t)
	f.cfg.Leads.User, f.cfg.Leads.TokenDir = "fleetlead", t.TempDir()
	readable, orig := "", sudoCheck
	t.Cleanup(func() { sudoCheck = orig })
	sudoCheck = func(_ context.Context, user string, argv ...string) (bool, error) {
		if argv[0] == "test" && argv[1] == "-r" {
			return argv[2] == readable, nil
		}
		return true, nil
	}
	if err := f.CheckLeadUser(context.Background()); err != nil {
		t.Fatalf("a user that reads nothing of fleetd's: %v", err)
	}
	readable = filepath.Join(f.cfg.StateDir, "fleet.db")
	if err := f.CheckLeadUser(context.Background()); err == nil || !strings.Contains(err.Error(), "fleet.db") {
		t.Fatalf("a user that reads the ledger: %v", err)
	}
}
