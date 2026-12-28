package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ReopenProject brings a closed project back: active again, its lead resumed in its kept conversation when it can be.
func (f *Fleet) ReopenProject(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error) {
	note, err := f.reopenProject(ctx, id, now)
	if err != nil {
		return nil, err
	}
	s, err := f.projectSummary(ctx, id)
	if err != nil {
		return nil, err
	}
	s.Note = note
	return s, nil
}

func (f *Fleet) reopenProject(ctx context.Context, id string, now time.Time) (string, error) {
	mu := f.projLock(id)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(id)
	if err != nil {
		return "", notFoundProject(err)
	}
	if p.State != ledger.ProjectClosed {
		return "", fmt.Errorf("%w: project %s is not closed", ErrConflict, id)
	}
	// A close fleetd stopped in the middle of is finished first: never a new lead beside the old one.
	f.finishCloseLocked(ctx, *p, now)
	if a, err := f.db.LeadArchiveOf(id); err != nil {
		return "", err
	} else if !thisClose(a, *p) || a.Ended.IsZero() {
		why := "its lead has not ended yet"
		if thisClose(a, *p) && a.Error != "" {
			why += " (" + a.Error + ")"
		}
		return "", fmt.Errorf("%w: project %s is still closing: %s; try again shortly", ErrConflict, id, why)
	} else if err := f.conversationFree(ctx, a.Session, a.Lead); err != nil {
		return "", err
	}
	if ok, err := f.db.ReopenProject(id, now); err != nil {
		return "", err
	} else if !ok {
		return "", fmt.Errorf("%w: project %s is not closed", ErrConflict, id)
	}
	a, err := f.db.LeadArchiveOf(id)
	if err != nil {
		return "", err
	}
	if err := f.db.ForgetTold(id, leadTold, nil); err != nil {
		return "", err
	}
	if a != nil && a.Session != "" { // so that a lead that cannot start now is resumed by project lead --restart
		if _, err := f.db.SetLeadSession(id, a.Session); err != nil {
			return "", err
		}
	}
	d := f.leadDesk()
	if d == nil {
		f.event("", "fleet.project_reopen", "", map[string]string{"project": id, "lead": "none"})
		return "no lead: this fleetd has no desk", nil
	}
	how, note := leadStart{}, "fresh lead: the conversation could not be resumed"
	resumable := false
	if lc, ok := d.(leadCloser); ok && a != nil && a.Session != "" && resumeID.MatchString(a.Session) {
		var err error
		if resumable, err = lc.Resumable(f.cfg.Leads.User, a.Session); err != nil {
			return fmt.Sprintf("no lead: whether its conversation can be resumed is not known (%v); fleetctl project lead %s --restart tries again", err, id), nil
		}
	}
	if resumable {
		how.Resume, note = a.Session, "conversation resumed"
		how.Note = fmt.Sprintf("Project %s was reopened at %s: this is your conversation from before it closed, resumed. Your fleetctl token is new. It closes again %s after it is done unless you add work: a milestone in plan.yaml keeps it open.",
			id, closeAt(now), Dur(f.cfg.Projects.CloseGrace))
	} else if a != nil {
		how.Note = fmt.Sprintf("Project %s was reopened at %s. fleetd could not resume your conversation from before it closed (session %s); it is kept on fleetd's machine in %s and the operator can read it on the TUI's Archive tab. Its last line was: %q",
			id, closeAt(now), a.Session, a.Kept, a.LastLine)
	}
	cur, err := f.db.Project(id)
	if err != nil {
		return "", err
	}
	lead, err := f.startLeadWith(ctx, *cur, how)
	if err != nil {
		f.Log("project %s: reopening its lead: %v", id, err)
		return "no lead: " + err.Error(), nil
	}
	was := cur.Lead
	cur.Lead, cur.Updated = lead, now
	if err := f.db.PutProject(*cur); err != nil {
		return "", err
	}
	if err := f.oneLeadName(*cur, was); err != nil {
		f.Log("ledger: the names of %s: %v", lead, err)
	}
	if a != nil {
		if err := f.db.SetLeadArchiveReopened(a.ID, now); err != nil {
			f.Log("ledger: lead archive %s reopened: %v", id, err)
		}
	}
	f.event(lead, "fleet.project_reopen", "", map[string]string{"project": id, "how": note})
	return note, nil
}
