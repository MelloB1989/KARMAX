package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The told keys of a project's lead: leadResumed once fleetd brought a missing lead back, leadGone once the operator
// was told of one. A restart by the operator forgets both.
const (
	leadTold     = "lead:"
	leadResumed  = leadTold + "resumed"
	leadGone     = leadTold + "gone"
	leadAsked    = leadTold + "asked"     // since when an extension asks people about it
	leadNotAsked = leadTold + "not-asked" // since when it says that it does not
	leadForeign  = leadTold + "foreign"   // the session by its name is not known as the lead
)

// leadAskedFor is how long an extension's word that it asks people about an ended lead keeps fleetd silent.
const leadAskedFor = 6 * time.Hour

// leadAskAgain is how long fleetd waits after an extension's no: its question may take a while to be filed.
const leadAskAgain = 20 * time.Minute

// sawLead records the Claude Code session a project's lead runs, so that its conversation is found once the desk has
// no record of the lead any more.
func (f *Fleet) sawLead(p ledger.Project, session string) {
	if !resumeID.MatchString(session) {
		return
	}
	moved, err := f.db.SetLeadSession(p.ID, session)
	if err != nil {
		f.Log("ledger: project %s: its lead's session: %v", p.ID, err)
		return
	}
	if moved { // the events keep the earlier ones, as after a /clear
		f.event(p.Lead, "fleet.lead_session", "", map[string]string{"project": p.ID, "session": session})
	}
}

// watchLead looks after an active project's lead: it records the conversation of one that is there. One whose session
// ended while the desk ran on was ended by somebody: it stays ended, and the operator is told once, unless an extension
// asks people about it. One the desk could not bring back itself, after a reboot or its tmux server's death, is resumed
// here, once, and told once when that fails. A session by the lead's name that is not known as the lead is told once.
func (f *Fleet) watchLead(ctx context.Context, id string, now time.Time) {
	lc, ok := f.leadDesk().(leadCloser)
	if !ok {
		return
	}
	mu := f.projLock(id)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(id)
	if err != nil || p.State != ledger.ProjectActive {
		return
	}
	named := p.Lead != ""
	p.Lead = firstNonEmpty(p.Lead, leadSession(id))
	s, foreign, err := f.leadSession(ctx, *p)
	if err != nil {
		return // not known to be missing
	}
	if foreign != "" {
		if first, err := f.db.Told(id, leadForeign, now); err != nil {
			f.Log("ledger: project %s: %v", id, err)
		} else if first {
			f.alert(ctx, p.Lead, fmt.Sprintf("project %s has no lead that fleetd knows: %s. If it is the lead, give it the label \"lead %s\"; if not, end it, and fleetctl project lead %s --restart brings the lead back", id, foreign, id, id))
		}
		return
	}
	if s != nil && (s.Running || s.Unseen) {
		if !named { // fleetd stopped between starting it and recording it
			if err := f.db.PutProject(*p); err != nil {
				f.Log("ledger: project %s: %v", id, err)
			}
		}
		f.sawLead(*p, s.Claude)
		if err := f.db.ForgetTold(id, leadTold, []string{leadResumed}); err != nil {
			f.Log("ledger: project %s: %v", id, err)
		}
		return
	}
	if !p.CloseAt.IsZero() {
		return // it is closing: its conversation is kept from the ledger's session
	}
	gone := func(why string) {
		if first, err := f.db.Told(id, leadGone, now); err != nil {
			f.Log("ledger: project %s: %v", id, err)
		} else if first {
			f.alert(ctx, p.Lead, fmt.Sprintf("project %s has no lead: %s. fleetctl project lead %s --restart brings it back", id, why, id))
		}
	}
	if s == nil {
		if lc.Running(ctx, p.Lead) {
			gone(fmt.Sprintf("the desk has no record of %s, but tmux still runs it: end that tmux session by hand first", p.Lead))
		} else if !f.othersAsk(ctx, id, now) {
			gone(fmt.Sprintf("its desk session %s was ended, or never started", p.Lead))
		}
		return
	}
	if s.Error == "" {
		return // the desk is still bringing it back
	}
	resumable, err := false, error(nil)
	if p.LeadSession != "" {
		if resumable, err = lc.Resumable(f.cfg.Leads.User, p.LeadSession); err != nil {
			f.Log("project %s: whether its lead can be resumed: %v", id, err)
		}
	}
	switch {
	case p.LeadSession == "":
		gone("fleetd knows no conversation of it to resume")
		return
	case err != nil:
		return // the next pass looks again
	case !resumable:
		gone(fmt.Sprintf("its conversation %s cannot be resumed", p.LeadSession))
		return
	}
	// Recorded first: a fleetd stopped in the middle does not try again and again.
	if first, err := f.db.Told(id, leadResumed, now); err != nil {
		f.Log("ledger: project %s: %v", id, err)
		return
	} else if !first {
		gone(fmt.Sprintf("its desk session %s is gone again, after fleetd brought it back once", p.Lead))
		return
	}
	if _, err := f.bringLeadBack(ctx, *p, s, now); err != nil && ctx.Err() != nil {
		// fleetd stops, or the pass ran out of time: that was no try.
		if err := f.db.ForgetTold(id, leadResumed, nil); err != nil {
			f.Log("ledger: project %s: %v", id, err)
		}
		return
	} else if err != nil {
		gone("fleetd could not bring it back: " + err.Error())
		return
	}
	f.alert(ctx, p.Lead, fmt.Sprintf("the desk could not bring project %s's lead back: fleetd resumed its conversation in %s. It does so once", id, p.Lead))
}

// othersAsk says that an extension asks people about an ended lead itself, and has not for longer than leadAskedFor,
// or that it said no less than leadAskAgain ago: its question may still be on the way.
func (f *Fleet) othersAsk(ctx context.Context, project string, now time.Time) bool {
	f.proj.mu.Lock()
	ask := f.proj.asksOfLead
	f.proj.mu.Unlock()
	if ask == nil {
		return false
	}
	// within says that key was first told less than d ago, or now.
	within := func(key string, d time.Duration) bool {
		if _, err := f.db.Told(project, key, now); err != nil {
			f.Log("ledger: project %s: %v", project, err)
			return false
		}
		since, err := f.db.ToldAt(project, key)
		if err != nil {
			f.Log("ledger: project %s: %v", project, err)
			return false
		}
		return now.Sub(since) < d
	}
	switch asks, notYet := ask(ctx, project); {
	case asks:
		if err := f.db.ForgetTold(project, leadNotAsked, nil); err != nil {
			f.Log("ledger: project %s: %v", project, err)
		}
		return within(leadAsked, leadAskedFor)
	case notYet:
		return within(leadNotAsked, leadAskAgain)
	}
	return false
}

// RestartLead gives an active project whose lead is gone its lead back, in its conversation when that can be resumed.
func (f *Fleet) RestartLead(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error) {
	note, err := f.restartLead(ctx, id, now)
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

func (f *Fleet) restartLead(ctx context.Context, id string, now time.Time) (string, error) {
	mu := f.projLock(id)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(id)
	if err != nil {
		return "", notFoundProject(err)
	}
	if p.State == ledger.ProjectClosed {
		return "", fmt.Errorf("%w: project %s is closed: fleetctl project reopen %s brings its lead back", ErrConflict, id, id)
	}
	if p.State != ledger.ProjectActive {
		return "", fmt.Errorf("%w: project %s is %s", ErrConflict, id, p.State)
	}
	lc, ok := f.leadDesk().(leadCloser)
	if !ok {
		return "", fmt.Errorf("%w: this fleetd has no desk to run the lead on", ErrConflict)
	}
	p.Lead = firstNonEmpty(p.Lead, leadSession(id))
	s, foreign, err := f.leadSession(ctx, *p)
	switch {
	case err != nil:
		return "", err
	case foreign != "":
		return "", fmt.Errorf("%w: %s", ErrConflict, foreign)
	case s != nil && (s.Running || s.Unseen):
		return "", fmt.Errorf("%w: project %s's lead is running in desk session %s: end that one first", ErrConflict, id, p.Lead)
	case s == nil && lc.Running(ctx, p.Lead):
		return "", fmt.Errorf("%w: the desk has no record of %s, but tmux still runs it: end that tmux session by hand first", ErrConflict, p.Lead)
	}
	note, err := f.bringLeadBack(ctx, *p, s, now)
	if err != nil {
		return "", err
	}
	if err := f.db.ForgetTold(id, leadTold, nil); err != nil {
		f.Log("ledger: project %s: %v", id, err)
	}
	return note, nil
}

// bringLeadBack starts an active project's missing lead again, and says how. s is the record the desk still has of it,
// nil for none. The caller holds the project's lock and has seen that the lead does not run.
func (f *Fleet) bringLeadBack(ctx context.Context, p ledger.Project, s *fleetapi.DeskSession, now time.Time) (string, error) {
	lc, ok := f.leadDesk().(leadCloser)
	if !ok {
		return "", errors.New("this fleetd has no desk to run the lead on")
	}
	if err := f.conversationFree(ctx, p.LeadSession, p.Lead); err != nil {
		return "", err
	}
	resumable := false
	if p.LeadSession != "" {
		var err error
		if resumable, err = lc.Resumable(f.cfg.Leads.User, p.LeadSession); err != nil { // a fresh lead would lose the way to it
			return "", fmt.Errorf("%w: whether conversation %s can be resumed is not known now, try again: %v", ErrConflict, p.LeadSession, err)
		}
	}
	if s != nil { // a record that does not run would keep the name
		if err := lc.End(ctx, p.Lead); err != nil && !errors.Is(err, desk.ErrNoSession) {
			return "", err
		}
	}
	how, note := leadStart{}, "fresh lead: the conversation could not be resumed"
	how.Note = fmt.Sprintf("Your desk session was gone and fleetd could not resume its conversation: you are a fresh lead of project %s, which has been running. Read where it stands before you act: fleetctl project show %s, and fleetctl threads --project %s", p.ID, p.ID, p.ID)
	if resumable {
		how.Resume, note = p.LeadSession, "conversation resumed"
		how.Note = fmt.Sprintf("Your desk session was gone: this is your conversation, resumed at %s. Look at what happened meanwhile: fleetctl project show %s", closeAt(now), p.ID)
	}
	lead, err := f.startLeadWith(ctx, p, how)
	if err != nil {
		return "", err
	}
	cur, err := f.db.Project(p.ID)
	if err != nil {
		return "", err
	}
	was := cur.Lead
	cur.Lead, cur.Updated = lead, now
	if err := f.db.PutProject(*cur); err != nil {
		return "", err
	}
	if err := f.oneLeadName(*cur, was); err != nil {
		f.Log("ledger: the names of %s: %v", lead, err)
	}
	f.event(lead, "fleet.lead_restarted", "", map[string]string{"project": p.ID, "how": note})
	return note, nil
}

// conversationFree refuses a conversation that another desk session than except runs: never two leads on one.
func (f *Fleet) conversationFree(ctx context.Context, session, except string) error {
	d := f.leadDesk()
	if d == nil || session == "" {
		return nil
	}
	l, err := d.List(ctx, 0)
	if err != nil {
		return err
	}
	for _, s := range l.Sessions {
		if s.Name != except && s.Claude == session && (s.Running || s.Unseen) {
			return fmt.Errorf("%w: desk session %s runs this lead's conversation: end that one first", ErrConflict, s.Name)
		}
	}
	return nil
}
