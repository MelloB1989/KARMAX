package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// leadCloser is a lead desk that can keep a lead's conversation and end its session (*desk.Manager).
type leadCloser interface {
	Screen(ctx context.Context, name string, lines int) (string, error)
	Transcript(ctx context.Context, user, id string) ([]byte, error)
	Resumable(user, id string) bool
	End(ctx context.Context, name string) error
	Running(ctx context.Context, name string) bool
}

// closeNow closes an active project and finishes the close; the caller holds projLock(p.ID).
func (f *Fleet) closeNow(ctx context.Context, p ledger.Project, now time.Time) error {
	ok, err := f.db.CloseProject(p.ID, now)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: project %s is not active", ErrConflict, p.ID)
	}
	f.rightsMoved() // its lead's token is no good from here on (LeadProject)
	f.event(p.Lead, "fleet.project_closed", "", map[string]string{"project": p.ID})
	cur, err := f.db.Project(p.ID)
	if err != nil {
		return err
	}
	f.finishCloseLocked(ctx, *cur, now)
	return nil
}

// finishClose is the tick finishing a close that fleetd may have been stopped in the middle of.
func (f *Fleet) finishClose(ctx context.Context, p ledger.Project, now time.Time) {
	if a, err := f.db.LeadArchiveOf(p.ID); err == nil && thisClose(a, p) && !a.Ended.IsZero() {
		return
	}
	mu := f.projLock(p.ID)
	mu.Lock()
	defer mu.Unlock()
	cur, err := f.db.Project(p.ID)
	if err != nil || cur.State != ledger.ProjectClosed {
		return // a reopen came first: never end the lead it started
	}
	f.finishCloseLocked(ctx, *cur, now)
}

// finishCloseLocked runs the steps after the closed state: the token revoked, the conversation kept, lead-<id> ended.
// Each step is skipped once done, so a pass repeats it safely.
func (f *Fleet) finishCloseLocked(ctx context.Context, p ledger.Project, now time.Time) {
	a, err := f.db.LeadArchiveOf(p.ID)
	if err != nil {
		f.Log("ledger: lead archive %s: %v", p.ID, err)
		return
	}
	if !thisClose(a, p) {
		a = nil // the archive of an earlier close
	}
	if a != nil && !a.Ended.IsZero() {
		return
	}
	if err := f.revokeLeadToken(p.ID); err != nil {
		f.Log("project %s: revoking its lead's token: %v", p.ID, err)
		return
	}
	if a == nil {
		k, err := f.keepLead(ctx, p, now)
		if err != nil {
			f.Log("project %s: keeping its lead: %v", p.ID, err)
			return
		}
		a = &k
	}
	if lc, ok := f.leadDesk().(leadCloser); ok && p.Lead != "" {
		s, foreign, err := f.leadSession(ctx, p)
		switch {
		case err != nil:
			f.Log("project %s: the desk: %v", p.ID, err)
			return
		case foreign != "":
			// Never end a session fleetd cannot prove is this lead: the desk also hosts the operator's own.
			if !strings.Contains(a.Error, foreign) {
				if err := f.db.SetLeadArchiveError(a.ID, strings.TrimPrefix(a.Error+"; "+foreign, "; ")); err != nil {
					f.Log("ledger: lead archive %s: %v", p.ID, err)
					return
				}
			}
			f.alert(ctx, p.Lead, fmt.Sprintf("project %s closed, but fleetd left desk session %s running: %s", p.ID, p.Lead, foreign))
		case s != nil:
			if err := lc.End(ctx, p.Lead); err != nil && !errors.Is(err, desk.ErrNoSession) {
				f.Log("project %s: ending %s: %v", p.ID, p.Lead, err)
				return
			}
		case lc.Running(ctx, p.Lead):
			// The desk lost its record but tmux still runs the session: nothing proves it is this lead, so it is not
			// ended, and the close stays unfinished until it is gone.
			why := fmt.Sprintf("the desk has no record of %s but tmux still runs it: fleetd did not end it", p.Lead)
			if !strings.Contains(a.Error, why) {
				if err := f.db.SetLeadArchiveError(a.ID, strings.TrimPrefix(a.Error+"; "+why, "; ")); err != nil {
					f.Log("ledger: lead archive %s: %v", p.ID, err)
				}
			}
			if text := fmt.Sprintf("project %s closed, but %s; end that tmux session by hand and the next pass finishes the close", p.ID, why); f.firstAlert(text, now) {
				f.alert(ctx, p.Lead, text)
			}
			return
		}
	}
	if err := f.db.SetLeadArchiveEnded(a.ID, now); err != nil {
		f.Log("ledger: lead archive %s ended: %v", p.ID, err)
	}
}

// revokeLeadToken removes a project lead's token and brief marker, and forgets the token at once.
func (f *Fleet) revokeLeadToken(project string) error {
	if project == "" || project != filepath.Base(project) || strings.HasPrefix(project, ".") {
		return fmt.Errorf("project %q is no file name", project)
	}
	f.proj.tokens.Lock()
	defer f.proj.tokens.Unlock()
	for _, ext := range []string{".token", ".briefed"} {
		if err := os.Remove(filepath.Join(f.leadsDir(), project+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	f.proj.mu.Lock()
	f.proj.leads = nil
	f.proj.mu.Unlock()
	f.rightsMoved()
	return nil
}

// leadArchiveDir is where a closed project's lead conversation is kept.
func (f *Fleet) leadArchiveDir(project string, closed time.Time) string {
	return filepath.Join(f.cfg.StateDir, "lead-archive", project, strconv.FormatInt(closed.Unix(), 10))
}

// keepLead copies the lead's transcript and last screen into the lead archive and records it; what fails is in Error.
func (f *Fleet) keepLead(ctx context.Context, p ledger.Project, now time.Time) (ledger.LeadArchive, error) {
	a := ledger.LeadArchive{Project: p.ID, Lead: p.Lead, User: f.cfg.Leads.User, Dir: filepath.Join(f.cfg.Code, p.Repo),
		Kept: f.leadArchiveDir(p.ID, p.ClosedAt), Closed: p.ClosedAt}
	if err := os.MkdirAll(a.Kept, 0o700); err != nil {
		return a, err
	}
	var errs []string
	var screen string
	var transcript []byte
	d := f.leadDesk()
	lc, ok := d.(leadCloser)
	switch {
	case d == nil:
		errs = append(errs, "this fleetd has no desk")
	case !ok:
		errs = append(errs, "this fleetd's desk cannot keep a conversation")
	case p.Lead == "":
		errs = append(errs, "the project has no lead")
	default:
		s, foreign, err := f.leadSession(ctx, p)
		switch {
		case err != nil:
			errs = append(errs, "the desk: "+err.Error())
		case foreign != "":
			errs = append(errs, foreign)
		case s == nil:
			errs = append(errs, "no desk session "+p.Lead)
		}
		if s != nil {
			a.Session = s.Claude
			if s.Dir != "" {
				a.Dir = s.Dir
			}
			var err error
			if screen, err = lc.Screen(ctx, p.Lead, screenLines); err != nil {
				errs = append(errs, "the screen: "+err.Error())
			}
			if a.Session == "" {
				errs = append(errs, "no Claude Code session in "+p.Lead)
			} else if transcript, err = lc.Transcript(ctx, a.User, a.Session); err != nil {
				errs = append(errs, "the transcript: "+err.Error())
			}
		}
	}
	if err := os.WriteFile(filepath.Join(a.Kept, "transcript.jsonl"), transcript, 0o600); err != nil {
		return a, err
	}
	if err := os.WriteFile(filepath.Join(a.Kept, "screen.txt"), []byte(screen), 0o600); err != nil {
		return a, err
	}
	turns, _ := parseTranscript(transcript, maxTurns)
	a.LastLine = lastLine(turns, screen)
	a.Error = strings.Join(errs, "; ")
	id, err := f.db.AddLeadArchive(a)
	if err != nil {
		return a, err
	}
	a.ID = id
	return a, nil
}

// LeadConversation is a project's kept lead conversation, from its latest close.
func (f *Fleet) LeadConversation(id string) (*fleetapi.LeadConversation, error) {
	if _, err := f.db.Project(id); err != nil {
		return nil, notFoundProject(err)
	}
	a, err := f.db.LeadArchiveOf(id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, fmt.Errorf("%w: project %s has no kept lead", ErrNoTask, id)
	}
	c := &fleetapi.LeadConversation{Project: a.Project, Lead: a.Lead, Session: a.Session, Kept: a.Kept, Error: a.Error, ClosedAt: a.Closed}
	if b, err := os.ReadFile(filepath.Join(a.Kept, "transcript.jsonl")); err == nil {
		c.Turns, c.Truncated = parseTranscript(b, maxTurns)
	}
	if b, err := os.ReadFile(filepath.Join(a.Kept, "screen.txt")); err == nil {
		if s := strings.TrimSpace(ansi.Strip(string(b))); s != "" {
			c.Turns = append(c.Turns, fleetapi.ConversationTurn{Role: fleetapi.TurnScreen, Text: s, At: a.Closed})
		}
	}
	if c.Turns == nil {
		c.Turns = []fleetapi.ConversationTurn{}
	}
	return c, nil
}

// closeBusyWait is how long past its time a close waits for a busy lead to finish its turn.
const closeBusyWait = 10 * time.Minute

// closeAt is a time in a tell, the same on every host.
func closeAt(at time.Time) string { return at.UTC().Format("15:04 MST") }

// closeCheck arms a done project's close, cancels it when work comes back, and closes it once its time is up.
func (f *Fleet) closeCheck(ctx context.Context, id string, now time.Time) {
	mu := f.projLock(id)
	mu.Lock()
	defer mu.Unlock()
	if !f.cfg.Projects.AutoCloses() {
		return
	}
	p, err := f.db.Project(id)
	if err != nil || p.State != ledger.ProjectActive {
		return
	}
	f.proj.mu.Lock()
	stale := f.proj.importErr[id] != ""
	if f.proj.closeSeen == nil {
		f.proj.closeSeen = map[string]bool{}
	}
	first := !f.proj.closeSeen[id]
	if !stale {
		f.proj.closeSeen[id] = true // a look at a stale plan is no look: the fresh grace waits for a good one
	}
	f.proj.mu.Unlock()
	if stale {
		return // plan.yaml failed to import: the plan in the ledger may be out of date
	}
	f.settleMilestones(id, now)
	done, why, w := f.doneWork(*p)
	grace := f.cfg.Projects.CloseGrace
	switch {
	case !done:
		if w.OnlyQuestions() && now.Sub(w.QuestionAt) >= grace {
			f.questionHoldsOpen(ctx, *p, w, now)
		}
		if p.CloseAt.IsZero() {
			return
		}
		if ok, err := f.db.CancelClose(id); err != nil || !ok {
			return
		}
		f.tellLead(ctx, *p, fmt.Sprintf("project %s has work again (%s): its close at %s is cancelled.", id, why, closeAt(p.CloseAt)), now)
		f.event(p.Lead, "fleet.project_close_cancelled", "", map[string]string{"project": id, "why": why})
	case p.CloseAt.IsZero():
		f.scheduleClose(ctx, *p, now)
	case first && now.Sub(p.CloseAt) > grace:
		// Long past when this fleetd first looks (an outage, a redeploy): a fresh grace, not a close on the spot.
		at := now.Add(grace)
		if ok, err := f.db.RearmClose(id, at); err != nil || !ok {
			return
		}
		f.tellLead(ctx, *p, fmt.Sprintf("project %s is done, and its close was due at %s while fleetd was away: fleetd now closes it at %s (in %s) unless more work is added.",
			id, closeAt(p.CloseAt), closeAt(at), Dur(grace)), now)
		f.event(p.Lead, "fleet.project_close_scheduled", "", map[string]string{"project": id, "at": at.UTC().Format(time.RFC3339), "rearmed": "true"})
	case !now.Before(p.CloseAt):
		if f.leadState(ctx, p.Lead) == "busy" && now.Before(p.CloseAt.Add(closeBusyWait)) {
			return
		}
		if err := f.closeNow(ctx, *p, now); err != nil {
			f.Log("project %s: closing: %v", id, err)
		}
	}
}

// scheduleClose arms a done project's grace and tells its lead when it closes.
func (f *Fleet) scheduleClose(ctx context.Context, p ledger.Project, now time.Time) {
	grace := f.cfg.Projects.CloseGrace
	at := now.Add(grace)
	if ok, err := f.db.ScheduleClose(p.ID, at); err != nil || !ok {
		return
	}
	f.tellLead(ctx, p, fmt.Sprintf("project %s is done: every milestone is done and nothing is open. fleetd closes it at %s (in %s) unless more work is added: a milestone in plan.yaml, a dispatched task or a queued merge keeps it open.",
		p.ID, closeAt(at), Dur(grace)), now)
	f.event(p.Lead, "fleet.project_close_scheduled", "", map[string]string{"project": p.ID, "at": at.UTC().Format(time.RFC3339)})
}

// projectDone says whether a project is done: milestones, all done; plan tasks, all merged or cancelled; nothing open.
func (f *Fleet) projectDone(p ledger.Project, now time.Time) (bool, string) {
	done, why, _ := f.doneWork(p)
	return done, why
}

// doneWork is projectDone with the open work it counted; w is zero when the plan already says not done.
func (f *Fleet) doneWork(p ledger.Project) (bool, string, ledger.OpenWork) {
	ms, err := f.db.Milestones(p.ID)
	if err != nil {
		return false, err.Error(), ledger.OpenWork{}
	}
	if len(ms) == 0 {
		return false, "no milestones yet", ledger.OpenWork{}
	}
	for _, m := range ms {
		if m.State != ledger.MilestoneDone {
			return false, fmt.Sprintf("milestone %s is %s", m.ID, m.State), ledger.OpenWork{}
		}
	}
	ts, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return false, err.Error(), ledger.OpenWork{}
	}
	for _, t := range ts {
		if t.State != ledger.PlanMerged && t.State != ledger.PlanCancelled {
			return false, fmt.Sprintf("plan task %s is %s", t.ID, t.State), ledger.OpenWork{}
		}
	}
	w, err := f.db.ProjectOpenWork(p.ID, leadNames(p))
	if err != nil {
		return false, err.Error(), ledger.OpenWork{}
	}
	if !w.None() {
		return false, w.String(), w
	}
	return true, "", w
}

// questionHoldsOpen tells the operator, once per question, that only the lead's old unanswered question keeps a
// done project open.
func (f *Fleet) questionHoldsOpen(ctx context.Context, p ledger.Project, w ledger.OpenWork, now time.Time) {
	key := p.ID + "@" + w.QuestionAt.UTC().Format(time.RFC3339)
	f.proj.mu.Lock()
	if f.proj.closeAsked == nil {
		f.proj.closeAsked = map[string]bool{}
	}
	told := f.proj.closeAsked[key]
	f.proj.closeAsked[key] = true
	f.proj.mu.Unlock()
	if told {
		return
	}
	f.alert(ctx, p.Lead, fmt.Sprintf("project %s is done except for its lead's unanswered question, asked %s ago: answer it, or fleetctl project close %s --now closes it anyway.",
		p.ID, Dur(now.Sub(w.QuestionAt)), p.ID))
}

// settleMilestones marks done a milestone with a merged task and every task merged or cancelled: one whose last open
// task the plan dropped is never reached by milestoneDone.
func (f *Fleet) settleMilestones(project string, now time.Time) {
	ms, err := f.db.Milestones(project)
	if err != nil {
		return
	}
	for _, m := range ms {
		if m.State == ledger.MilestoneDone {
			continue
		}
		ts, err := f.db.PlanTasks(project, m.ID)
		if err != nil {
			return
		}
		merged, open := false, false
		for _, t := range ts {
			switch t.State {
			case ledger.PlanMerged:
				merged = true
			case ledger.PlanCancelled:
			default:
				open = true
			}
		}
		if merged && !open {
			if err := f.db.SetMilestoneState(project, m.ID, ledger.MilestoneDone, now); err != nil {
				f.Log("ledger: milestone %s/%s: %v", project, m.ID, err)
			}
		}
	}
}

// CloseProject closes a done project by hand: after the grace, or with Now at once.
func (f *Fleet) CloseProject(ctx context.Context, id string, in fleetapi.ProjectClose, now time.Time) (*fleetapi.ProjectSummary, error) {
	if err := f.closeByHand(ctx, id, in, now); err != nil {
		return nil, err
	}
	return f.projectSummary(ctx, id)
}

func (f *Fleet) closeByHand(ctx context.Context, id string, in fleetapi.ProjectClose, now time.Time) error {
	mu := f.projLock(id)
	mu.Lock()
	defer mu.Unlock()
	p, err := f.db.Project(id)
	if err != nil {
		return notFoundProject(err)
	}
	switch p.State {
	case ledger.ProjectClosed:
		return fmt.Errorf("%w: project %s is already closed", ErrConflict, id)
	case ledger.ProjectActive:
	default:
		return fmt.Errorf("%w: project %s is %s", ErrConflict, id, p.State)
	}
	f.settleMilestones(id, now)
	if done, why, w := f.doneWork(*p); !done && !(in.Now && w.OnlyQuestions()) {
		return fmt.Errorf("%w: project %s is not done: %s", ErrConflict, id, why)
	}
	if in.Now {
		return f.closeNow(ctx, *p, now)
	}
	if !f.cfg.Projects.AutoCloses() {
		return fmt.Errorf("%w: projects.auto_close is off, so fleetd closes nothing by itself: fleetctl project close %s --now closes it", ErrConflict, id)
	}
	if p.CloseAt.IsZero() {
		f.scheduleClose(ctx, *p, now)
	}
	return nil
}

// leadNames are the names a project's lead goes by: its desk session's, and leadName, which its token acts as.
func leadNames(p ledger.Project) []string {
	if p.Lead == "" || p.Lead == leadName(p.ID) {
		return []string{leadName(p.ID)}
	}
	return []string{p.Lead, leadName(p.ID)}
}

// thisClose says a lead archive is of the project's current close: its time, and not reopened since.
func thisClose(a *ledger.LeadArchive, p ledger.Project) bool {
	return a != nil && a.Closed.Equal(p.ClosedAt) && a.Reopened.IsZero()
}

// leadSession is the desk session p.Lead names, nil when there is none. foreign says why one by that name is
// not this project's lead (startLeadWith labels it "lead <id>"); fleetd neither reads nor ends such a session.
func (f *Fleet) leadSession(ctx context.Context, p ledger.Project) (_ *fleetapi.DeskSession, foreign string, _ error) {
	l, err := f.leadDesk().List(ctx, 0)
	if err != nil {
		return nil, "", err
	}
	want := []rune("lead " + p.ID)
	if len(want) > 80 {
		want = want[:80]
	}
	for i := range l.Sessions {
		if s := &l.Sessions[i]; s.Name == p.Lead {
			if s.Owner != "" {
				return nil, fmt.Sprintf("desk session %s is %s's: not this project's lead", p.Lead, s.Owner), nil
			}
			if strings.TrimSpace(s.Label) != strings.TrimSpace(string(want)) {
				return nil, fmt.Sprintf("desk session %s is labelled %q, not %q: not this project's lead", p.Lead, s.Label, string(want)), nil
			}
			return s, "", nil
		}
	}
	return nil, "", nil
}
