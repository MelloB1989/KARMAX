package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Leads.User, f.cfg.Leads.TokenDir = "fleetlead", t.TempDir()
	readable := ""
	f.sudoCheck = func(_ context.Context, user string, argv ...string) (bool, error) {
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

// leads.shared_user accepted hides the warning and logs one line at startup; every gate still takes the chat's code.
func TestAcceptingASharedUserHidesTheWarningNotTheCode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, shared string
		warnings     []string
		log          string
	}{
		{"not accepted", "", []string{LeadUserWarning}, "WARNING: " + LeadUserWarning},
		{"accepted", config.SharedUserAccepted, nil, "leads run as fleetd's user (accepted in fleet.yaml: leads.shared_user)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, _, _, _ := projectFleet(t, shopPlan)
			f.cfg.Leads.SharedUser = c.shared
			if got := f.Warnings(); !slices.Equal(got, c.warnings) {
				t.Fatalf("warnings: %v", got)
			}
			if got := f.Snapshot(time.Now(), true, nil, fleetapi.Me{}).Fleetd.Warnings; !slices.Equal(got, c.warnings) {
				t.Fatalf("snapshot warnings: %v", got)
			}
			var logged []string
			f.Log = func(format string, a ...any) { logged = append(logged, fmt.Sprintf(format, a...)) }
			if err := f.CheckLeadUser(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(logged, []string{c.log}) {
				t.Fatalf("logged: %q", logged)
			}
			logged = nil
			if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.Join(logged, "\n"), LeadUserWarning); got != (c.shared == "") {
				t.Fatalf("a lead's start logged: %q", logged)
			}
			now := time.Now()
			for kind := range codeKinds {
				id := addApproval(t, f, ledger.Approval{Agent: "lead-shop", Tool: kind, Kind: kind, Project: "shop", Ref: kind, At: now, Expires: now.Add(time.Hour)})
				if _, err := f.DecideCode(id, "operator", true, true, "", "", now); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "needs a code") {
					t.Fatalf("%s approved without a code: %v", kind, err)
				}
				if a, err := f.approval(id); err != nil || a.State != ledger.Pending {
					t.Fatalf("%s after a refusal: %+v %v", kind, a, err)
				}
				if err := f.checkCode(ledger.Approval{ID: id, Kind: kind}, lastCode(t, f), now); err != nil {
					t.Fatalf("%s with its code: %v", kind, err)
				}
			}
		})
	}
}

// No group's sessions run as the leads' user, nor as one that reads what fleetd keeps to itself.
func TestAGroupsUserReadsNothingOfFleetds(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Leads.User, f.cfg.Leads.TokenDir, f.cfg.EnvFile = "fleetlead", t.TempDir(), "/srv/fleet/fleet.env"
	token := filepath.Join(f.cfg.Leads.TokenDir, "shop.token")
	if err := os.WriteFile(token, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	readable, sudo := "", true
	f.sudoCheck = func(_ context.Context, user string, argv ...string) (bool, error) {
		if argv[0] == "test" {
			return argv[2] == readable, nil
		}
		return sudo, nil
	}
	check := func(u string) error { return f.CheckGroupUser(context.Background(), u) }
	if err := check("builder"); err != nil {
		t.Fatalf("a user that reads nothing of fleetd's: %v", err)
	}
	if err := check("fleetlead"); err == nil || !strings.Contains(err.Error(), "leads.user") {
		t.Errorf("the leads' user: %v", err)
	}
	home, _ := os.UserHomeDir()
	for _, readable = range []string{f.cfg.StateDir, filepath.Join(f.cfg.StateDir, "fleet.db"), f.cfg.EnvFile, token, f.cfg.Leads.TokenDir, filepath.Join(home, ".karmax", "fleet", "operator.token")} {
		if err := check("builder"); err == nil || !strings.Contains(err.Error(), readable) {
			t.Errorf("a user that reads %s: %v", readable, err)
		}
	}
	readable, sudo = "", false
	if err := check("builder"); err == nil {
		t.Error("a user fleetd cannot run as")
	}
}
