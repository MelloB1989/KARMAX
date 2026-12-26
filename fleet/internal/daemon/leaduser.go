package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// LeadUserWarning is what fleetd says while leads run as its own user.
const LeadUserWarning = "leads run as fleetd's user: a lead can act as the operator, write fleet.db directly and read what fleetd reads; set leads.user"

// leadUserAccepted is what fleetd logs at startup instead, once the operator has accepted it.
const leadUserAccepted = "leads run as fleetd's user (accepted in fleet.yaml: leads.shared_user)"

// Warnings are what the operator should see on every status: a lead that can act as them, unless they accepted it.
func (f *Fleet) Warnings() []string {
	if f.cfg.Projects.On() && f.cfg.Leads.User == "" && f.cfg.Leads.SharedUser != config.SharedUserAccepted {
		return []string{LeadUserWarning}
	}
	return nil
}

// sudoCheck runs argv as user through sudo and says whether it exited 0; a test replaces Fleet.sudoCheck.
var sudoCheck = func(ctx context.Context, user string, argv ...string) (bool, error) {
	err := exec.CommandContext(ctx, "sudo", append([]string{"-n", "-u", user, "--"}, argv...)...).Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit):
		return false, nil
	}
	return false, err
}

// CheckLeadUser checks, at startup, that leads.user can be run as and can read neither fleetd's state dir, its env
// file nor the operator's token; with no leads.user, it warns, or logs that the operator accepted it.
func (f *Fleet) CheckLeadUser(ctx context.Context) error {
	u := f.cfg.Leads.User
	if u == "" {
		switch {
		case !f.cfg.Projects.On():
		case f.cfg.Leads.SharedUser == config.SharedUserAccepted:
			f.Log("%s", leadUserAccepted)
		default:
			f.Log("WARNING: %s", LeadUserWarning)
		}
		return nil
	}
	if err := f.keepsOut(ctx, "leads.user "+u, u, "the lead"); err != nil {
		return err
	}
	if ok, err := f.sudoCheck(ctx, u, "test", "-d", f.cfg.Leads.TokenDir); err != nil || !ok {
		return fmt.Errorf("leads.token_dir %s: not a directory %s reaches", f.cfg.Leads.TokenDir, u)
	}
	return nil
}

// CheckGroupUser is why no chat session of a group may run as u: it is the leads' user, fleetd cannot run
// anything as it, or it can read what fleetd keeps to itself, the leads' tokens too.
func (f *Fleet) CheckGroupUser(ctx context.Context, u string) error {
	if err := GroupUserIsNoLead(f.cfg, u); err != nil {
		return err
	}
	var tokens []string
	if dir := f.cfg.Leads.TokenDir; dir != "" {
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		tokens = append([]string{dir}, files...)
	}
	return f.keepsOut(ctx, "customize.yaml user "+u, u, "whoever chats", tokens...)
}

// GroupUserIsNoLead refuses the leads' user for a group: its sessions could act as every lead.
func GroupUserIsNoLead(cfg *config.Config, u string) error {
	if u != "" && u == cfg.Leads.User {
		return fmt.Errorf("customize.yaml user %s is leads.user: a chat session would hold every lead's token; give the group a user of its own", u)
	}
	return nil
}

// keepsOut checks that u, named what, can be run as and can read none of fleetd's state, env file and operator's token, nor more.
func (f *Fleet) keepsOut(ctx context.Context, what, u, who string, more ...string) error {
	if ok, err := f.sudoCheck(ctx, u, "true"); err != nil || !ok {
		return fmt.Errorf("%s: sudo -n -u %s does not run (a sudoers rule for fleetd's user, NOPASSWD): %v", what, u, err)
	}
	home, _ := os.UserHomeDir()
	secret := []string{f.cfg.StateDir, filepath.Join(f.cfg.StateDir, "fleet.db"), filepath.Join(home, ".karmax", "fleet", "operator.token")}
	if f.cfg.EnvFile != "" {
		secret = append(secret, f.cfg.EnvFile)
	}
	for _, p := range append(secret, more...) {
		if ok, err := f.sudoCheck(ctx, u, "test", "-r", p); err != nil || ok {
			return fmt.Errorf("%s can read %s: make it fleetd's own (chmod go-rwx), or %s acts as the operator (%v)", what, p, who, err)
		}
	}
	return nil
}

// A gate approved from the terminal while leads run as fleetd's user also needs a code fleetd sent to the operator's
// chat, which only fleetd's memory holds: the operator's token, which such a lead can read, is not enough.
const (
	codeTTL   = 10 * time.Minute
	codeFails = 10 // wrong codes for one approval before only the chat decides it
)

type approvalCode struct {
	code  string
	until time.Time
}

// codeKinds are the gates whose approval takes a code.
var codeKinds = map[string]bool{ledger.ApprovalMerge: true, ledger.ApprovalPlan: true, ledger.ApprovalSpec: true, ledger.ApprovalView: true}

// DecideCode is Decide from the API: an operator's approval of a gate also takes code while leads run as fleetd's user,
// accepted (leads.shared_user) or not.
func (f *Fleet) DecideCode(id int64, by string, operator, approve bool, reason, code string, now time.Time) (ledger.Approval, error) {
	if approve && operator && f.cfg.Leads.User == "" {
		a, err := f.approval(id)
		if err != nil {
			return a, err
		}
		if codeKinds[a.Kind] && a.State == ledger.Pending {
			if err := f.checkCode(a, code, now); err != nil {
				return a, err
			}
		}
	}
	return f.Decide(id, by, operator, approve, reason, now)
}

// checkCode takes the approval's code once; without one, or with one past its time, it sends a fresh one to the chat.
func (f *Fleet) checkCode(a ledger.Approval, code string, now time.Time) error {
	if f.notify == nil {
		f.Log("WARNING: approval %d taken without a code: no chat to send one to (karmax notify is off); %s", a.ID, LeadUserWarning)
		return nil
	}
	f.merges.mu.Lock()
	if f.merges.codes == nil {
		f.merges.codes, f.merges.codeFails = map[int64]approvalCode{}, map[int64]int{}
	}
	if f.merges.codeFails[a.ID] >= codeFails {
		f.merges.mu.Unlock()
		return fmt.Errorf("%w: approval %d had %d wrong codes: decide it in the KARMAX chat", ErrRefused, a.ID, codeFails)
	}
	c, ok := f.merges.codes[a.ID]
	live := ok && now.Before(c.until)
	if code != "" && live {
		if subtle.ConstantTimeCompare([]byte(code), []byte(c.code)) == 1 {
			delete(f.merges.codes, a.ID)
			f.merges.mu.Unlock()
			return nil
		}
		f.merges.codeFails[a.ID]++
		f.merges.mu.Unlock()
		return fmt.Errorf("%w: approval %d: that is not the code fleetd sent to the operator's chat", ErrRefused, a.ID)
	}
	if live {
		f.merges.mu.Unlock()
		return fmt.Errorf("%w: approval %d needs the code fleetd sent to the operator's chat: echo <code> | fleetctl approve %d --code -", ErrRefused, a.ID, a.ID)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		f.merges.mu.Unlock()
		return err
	}
	c = approvalCode{code: fmt.Sprintf("%06d", n.Int64()), until: now.Add(codeTTL)}
	f.merges.codes[a.ID] = c
	f.merges.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	text := fmt.Sprintf("Approval %d (%s): %s\nSomeone asked to approve it from the terminal. If that was you: echo %s | fleetctl approve %d --code - (for %s; echo keeps it off ps). "+
		"Never give this code to an agent or a lead.", a.ID, a.Kind, a.Reason, c.code, a.ID, codeTTL)
	if err := f.notify.Notify(ctx, text); err != nil {
		return fmt.Errorf("approval %d: sending its code to the operator's chat: %v", a.ID, err)
	}
	return fmt.Errorf("%w: approval %d needs a code: fleetd just sent one to the operator's chat; echo <code> | fleetctl approve %d --code -", ErrRefused, a.ID, a.ID)
}
