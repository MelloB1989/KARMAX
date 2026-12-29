package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	CopyTranscript(ctx context.Context, user, id string, w io.Writer) error
	Resumable(user, id string) (bool, error)
	End(ctx context.Context, name string) error
	Running(ctx context.Context, name string) bool
}

// closeNow closes an active project and finishes the close; the caller holds projLock(p.ID).
func (f *Fleet) closeNow(ctx context.Context, p ledger.Project, now time.Time) error {
	ok, err := f.db.CloseProject(p.ID, now, leadNames(p)...)
	return f.closed(ctx, p, ok, err, now)
}

// closed finishes a close whose state the ledger moved, or not.
func (f *Fleet) closed(ctx context.Context, p ledger.Project, ok bool, err error, now time.Time) error {
	var open ledger.StillOpen
	if errors.As(err, &open) {
		return fmt.Errorf("%w: project %s %v", ErrConflict, p.ID, open)
	}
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
// A pass repeats them safely until the lead is ended and stamped so. A lead whose conversation could not be kept is
// not ended, and one left running is not stamped: the operator is told once, and the next pass tries again.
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
	lc, _ := f.leadDesk().(leadCloser)
	var s *fleetapi.DeskSession
	kind, why := "", "" // what keeps the lead from being ended
	if lc == nil && p.Lead != "" {
		// No desk to look at (yet): nothing says the lead is gone, so the close is not stamped.
		if _, _, err := f.keepLead(ctx, p, a, nil, ""); err != nil {
			f.Log("project %s: keeping its lead: %v", p.ID, err)
		}
		return
	}
	if p.Lead != "" {
		var foreign string
		if s, foreign, err = f.leadSession(ctx, p); err != nil {
			f.Log("project %s: the desk: %v", p.ID, err)
			return
		}
		switch {
		case foreign != "":
			// Never end a session fleetd cannot prove is this lead: the desk also hosts the operator's own.
			kind, why = "foreign", fmt.Sprintf("fleetd left desk session %s running: %s", p.Lead, foreign)
		case s == nil && lc.Running(ctx, p.Lead):
			// The desk lost its record but tmux still runs the session: nothing proves it is this lead.
			kind, why = "orphan", fmt.Sprintf("the desk has no record of %s but tmux still runs it: fleetd did not end it", p.Lead)
		}
	}
	id, lost, err := f.keepLead(ctx, p, a, s, why)
	if err != nil {
		f.Log("project %s: keeping its lead: %v", p.ID, err)
		f.tellClose(ctx, p, "unarchived", fmt.Sprintf("project %s closed, but its lead could not be archived (%v), so fleetd did not end %s; fleetd tries again", p.ID, err, firstNonEmpty(p.Lead, "it")), now)
		return
	}
	if why == "" && lost != nil && s != nil { // with the lead gone the archive says what is missing
		kind, why = "unkept", fmt.Sprintf("its lead's conversation could not be kept (%v), so fleetd did not end %s", lost, p.Lead)
	}
	if why != "" {
		f.tellClose(ctx, p, kind, fmt.Sprintf("project %s closed, but %s; fleetd tries again until that session is ended: end it by hand to finish the close as it is", p.ID, why), now)
		return
	}
	if s != nil {
		if err := lc.End(ctx, p.Lead); err != nil && !errors.Is(err, desk.ErrNoSession) {
			f.Log("project %s: ending %s: %v", p.ID, p.Lead, err)
			return
		}
	}
	if err := f.db.SetLeadArchiveEnded(id, now); err != nil {
		f.Log("ledger: lead archive %s ended: %v", p.ID, err)
	}
}

// tellClose alerts of what keeps a close from its end, once per close and kind.
func (f *Fleet) tellClose(ctx context.Context, p ledger.Project, kind, text string, now time.Time) {
	first, err := f.db.Told(p.ID, fmt.Sprintf("close:%d:%s", p.ClosedAt.Unix(), kind), now)
	if err != nil { // a full disk takes no record either: then not more often than every alert
		f.Log("ledger: project %s: %v", p.ID, err)
		first = f.firstAlert(text, now)
	}
	if first {
		f.alert(ctx, p.Lead, text)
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

// keepLead copies the lead's transcript and last screen into the lead archive and records it, in a's row when an
// earlier pass made one. s is the lead's desk session, nil when it has none; why is what else stops the close. lost says
// why the conversation is not kept, os.ErrNotExist when there is none; without s, what an earlier pass kept is enough.
func (f *Fleet) keepLead(ctx context.Context, p ledger.Project, a *ledger.LeadArchive, s *fleetapi.DeskSession, why string) (id int64, lost, _ error) {
	k := ledger.LeadArchive{Project: p.ID, Lead: p.Lead, User: f.cfg.Leads.User, Dir: filepath.Join(f.cfg.Code, p.Repo),
		Kept: f.leadArchiveDir(p.ID, p.ClosedAt), Closed: p.ClosedAt, Session: p.LeadSession}
	if a != nil {
		k = *a
		k.Session = firstNonEmpty(k.Session, p.LeadSession)
	}
	if err := os.MkdirAll(k.Kept, 0o700); err != nil {
		return 0, nil, err
	}
	var errs []string
	if why != "" {
		errs = append(errs, why)
	}
	d := f.leadDesk()
	lc, ok := d.(leadCloser)
	switch {
	case d == nil:
		errs = append(errs, "this fleetd has no desk")
	case !ok:
		errs = append(errs, "this fleetd's desk cannot keep a conversation")
	case p.Lead == "":
		errs = append(errs, "the project has no lead")
	case s == nil && why == "":
		errs = append(errs, "no desk session "+p.Lead)
	}
	if s != nil {
		k.Session, k.Dir = firstNonEmpty(s.Claude, k.Session), firstNonEmpty(s.Dir, k.Dir)
		if screen, err := lc.Screen(ctx, p.Lead, screenLines); err != nil {
			errs = append(errs, "the screen: "+err.Error())
		} else if err := os.WriteFile(filepath.Join(k.Kept, "screen.txt"), []byte(screen), 0o600); err != nil {
			return 0, nil, err
		}
	}
	file := filepath.Join(k.Kept, "transcript.jsonl")
	fi, err := os.Stat(file)
	switch had := err == nil && fi.Size() > 0; {
	case !ok || s == nil && had:
	case k.Session == "":
		lost = fmt.Errorf("no Claude Code session in %s is known: %w", p.Lead, os.ErrNotExist)
	default:
		lost = copyWhole(file, func(w io.Writer) error { return lc.CopyTranscript(ctx, k.User, k.Session, w) })
		if !errors.Is(lost, os.ErrNotExist) {
			break
		}
		// As after a /clear with nothing said since: the conversation before it is kept, and named.
		before := ""
		if had && a != nil && a.Session != k.Session {
			before = a.Session // by an earlier pass
		} else {
			for _, id := range f.leadBefore(p, k.Session) {
				if copyWhole(file, func(w io.Writer) error { return lc.CopyTranscript(ctx, k.User, id, w) }) == nil {
					before = id
					break
				}
			}
		}
		if before != "" {
			lost = fmt.Errorf("%w; the conversation before it, session %s, is kept instead", lost, before)
			k.Session = before
		}
	}
	if lost != nil {
		errs = append(errs, "the transcript: "+lost.Error())
	}
	f.keepLeadSkillsOf(p, file) // skillsused.go
	screen, _ := os.ReadFile(filepath.Join(k.Kept, "screen.txt"))
	turns, _ := keptTurns(file)
	k.LastLine, k.Error = lastLine(turns, string(screen)), strings.Join(errs, "; ")
	if a == nil {
		id, err := f.db.AddLeadArchive(k)
		return id, lost, err
	}
	if k != *a {
		return a.ID, lost, f.db.KeepLeadArchive(k)
	}
	return a.ID, lost, nil
}

// leadBefore are the Claude Code sessions a project's lead was seen in before session, newest first, a few at most.
func (f *Fleet) leadBefore(p ledger.Project, session string) []string {
	evs, err := f.db.EventsWhere(ledger.EventQuery{Kinds: []string{"fleet.lead_session"}, Limit: 500, Newest: true})
	if err != nil {
		f.Log("ledger: project %s: the lead's sessions: %v", p.ID, err)
	}
	ids := []string{p.LeadSession}
	for _, e := range slices.Backward(evs) {
		var d struct{ Project, Session string }
		if json.Unmarshal([]byte(e.Detail), &d) == nil && d.Project == p.ID {
			ids = append(ids, d.Session)
		}
	}
	var out []string
	for _, id := range ids {
		if id != session && resumeID.MatchString(id) && !slices.Contains(out, id) && len(out) < 5 {
			out = append(out, id)
		}
	}
	return out
}

// copyWhole writes a file through copy, whole or not at all: a copy that fails leaves what was there.
func copyWhole(file string, copy func(io.Writer) error) error {
	out, err := os.OpenFile(file+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(file + ".new") // once renamed there is none
	if err = copy(out); err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// maxKeptRead is how much of a kept transcript's end is read to show it.
const maxKeptRead = 32 << 20

// keptTurns are the last turns of a kept transcript; cut says there are earlier ones.
func keptTurns(file string) (turns []fleetapi.ConversationTurn, cut bool) {
	in, err := os.Open(file)
	if err != nil {
		return nil, false
	}
	defer in.Close()
	if fi, err := in.Stat(); err == nil && fi.Size() > maxKeptRead {
		if _, err := in.Seek(-maxKeptRead, io.SeekEnd); err != nil {
			return nil, false
		}
		cut = true
	}
	b, err := io.ReadAll(io.LimitReader(in, maxKeptRead))
	if err != nil {
		return nil, false
	}
	turns, more := parseTranscript(b, maxTurns) // a first line cut in two is no JSON: it is left out
	return turns, cut || more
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
	c.Turns, c.Truncated = keptTurns(filepath.Join(a.Kept, "transcript.jsonl"))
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
	s, err := f.projectSummary(ctx, id)
	if err == nil && s.State == ledger.ProjectClosed {
		s.Note = f.closeNote(id)
	}
	return s, err
}

// closeNote says what a close could not do for the lead, "" when its conversation is kept and it is ended.
func (f *Fleet) closeNote(id string) string {
	a, err := f.db.LeadArchiveOf(id)
	switch {
	case err != nil || a == nil:
		return "its lead is not ended yet: fleetd tries again"
	case a.Ended.IsZero():
		return "its lead is not ended yet: " + firstNonEmpty(a.Error, "fleetd tries again")
	}
	if fi, err := os.Stat(filepath.Join(a.Kept, "transcript.jsonl")); err != nil || fi.Size() == 0 {
		return "there was no conversation of its lead to keep: " + a.Error
	}
	return ""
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
	case ledger.ProjectDone, ledger.ProjectCancelled: // ended by another tool: only an outcome closes it
		if in.Outcome == "" {
			return fmt.Errorf("%w: project %s is %s: close it with an outcome", ErrConflict, id, p.State)
		}
	default:
		return fmt.Errorf("%w: project %s is %s", ErrConflict, id, p.State)
	}
	if in.Outcome != "" || in.Reason != "" || in.Merged != nil || in.LeadSession != "" {
		return f.closeWithOutcome(ctx, *p, in, now)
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

// maxReason bounds a close's reason.
const maxReason = 500

// closeWithOutcome closes a project the operator says is over, at once: the plan tasks in.Merged are merged and every
// other unfinished one is cancelled. Without a list, shipped takes what is in review as merged, and refuses a plan with
// work that never got there. Open tasks, merges, approvals or jobs refuse it, and so does a lead in a turn, without
// Now. An unanswered question does not: the operator has decided.
func (f *Fleet) closeWithOutcome(ctx context.Context, p ledger.Project, in fleetapi.ProjectClose, now time.Time) error {
	reason := strings.TrimSpace(in.Reason)
	switch {
	case in.Outcome != ledger.OutcomeShipped && in.Outcome != ledger.OutcomeDropped:
		return fmt.Errorf("%w: outcome %q: want %s or %s", ErrBadInput, in.Outcome, ledger.OutcomeShipped, ledger.OutcomeDropped)
	case len(reason) > maxReason:
		return fmt.Errorf("%w: the reason has %d bytes: at most %d are allowed", ErrBadInput, len(reason), maxReason)
	}
	w, err := f.db.ProjectOpenWork(p.ID, leadNames(p))
	if err != nil {
		return err
	}
	w.Questions, w.QuestionAt = 0, time.Time{}
	if !w.None() {
		return fmt.Errorf("%w: project %s still has work: %s", ErrConflict, p.ID, w)
	}
	ts, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return err
	}
	for _, id := range in.Merged {
		if !slices.ContainsFunc(ts, func(t ledger.PlanTask) bool { return t.ID == id }) {
			return fmt.Errorf("%w: no plan task %q in project %s", ErrBadInput, id, p.ID)
		}
	}
	merged := in.Merged
	if in.Outcome == ledger.OutcomeShipped && in.Merged == nil {
		for _, t := range ts {
			switch t.State {
			case ledger.PlanReview:
				merged = append(merged, t.ID)
			case ledger.PlanMerged, ledger.PlanCancelled:
			default:
				return fmt.Errorf("%w: project %s has unfinished work: plan task %s is %s; name the merged ones, and the others are cancelled", ErrConflict, p.ID, t.ID, t.State)
			}
		}
	}
	if f.leadDesk() != nil && !in.Now {
		switch s, _, err := f.leadSession(ctx, p); {
		case err != nil || s != nil && s.Unseen:
			return fmt.Errorf("%w: whether project %s's lead is in a turn is not known now: try again, or close it with --now", ErrConflict, p.ID)
		case s != nil && s.Running && s.Busy:
			return fmt.Errorf("%w: project %s's lead is in a turn: try again when it is idle, or close it with --now", ErrConflict, p.ID)
		}
	}
	if err := f.leadSessionNamed(ctx, p, in.LeadSession); err != nil {
		return err
	}
	ok, err := f.db.CloseProjectAs(p.ID, in.Outcome, reason, in.LeadSession, merged, leadNames(p), now)
	if ok && err == nil {
		f.event(p.Lead, "fleet.project_outcome", "", map[string]string{"project": p.ID, "outcome": in.Outcome, "reason": reason, "merged": strings.Join(merged, ",")})
	}
	return f.closed(ctx, p, ok, err, now)
}

// leadSessionNamed says why session, which a close names as the lead's ("" names none), cannot be taken for it: fleetd
// knows another, or there is no transcript of it to keep.
func (f *Fleet) leadSessionNamed(ctx context.Context, p ledger.Project, session string) error {
	if session == "" {
		return nil
	}
	if !resumeID.MatchString(session) {
		return fmt.Errorf("%w: lead_session %q is no session id", ErrBadInput, session)
	}
	notKnown := fmt.Errorf("%w: whether session %s is of project %s's lead is not known now: try again", ErrConflict, session, p.ID)
	lc, ok := f.leadDesk().(leadCloser)
	if !ok {
		return notKnown
	}
	known := p.LeadSession
	switch s, foreign, err := f.leadSession(ctx, p); {
	case err != nil || s != nil && s.Unseen:
		return notKnown
	case foreign != "":
		return fmt.Errorf("%w: %s", ErrConflict, foreign)
	case s != nil:
		known = firstNonEmpty(s.Claude, known)
		if known == "" {
			return notKnown // it runs, and has not said in which session yet
		}
	}
	if known != "" && known != session {
		return fmt.Errorf("%w: the lead of project %s was last seen in session %s, not %s", ErrConflict, p.ID, known, session)
	}
	ps, err := f.db.Projects(true)
	if err != nil {
		return err
	}
	for _, o := range ps {
		if o.ID != p.ID && o.LeadSession == session {
			return fmt.Errorf("%w: session %s is of project %s's lead, not of %s's", ErrConflict, session, o.ID, p.ID)
		}
	}
	if err := f.conversationFree(ctx, session, p.Lead); errors.Is(err, ErrConflict) {
		return err
	} else if err != nil {
		return notKnown
	}
	switch has, err := lc.Resumable(f.cfg.Leads.User, session); {
	case err != nil:
		return fmt.Errorf("%w: %v", notKnown, err)
	case !has:
		return fmt.Errorf("%w: session %s has no transcript", ErrBadInput, session)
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
// not this project's lead (startLeadWith labels it "lead <id>", and one relabelled still runs the conversation last
// seen in it); fleetd neither reads nor ends such a session.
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
			if strings.TrimSpace(s.Label) != strings.TrimSpace(string(want)) && (p.LeadSession == "" || s.Claude != p.LeadSession) {
				return nil, fmt.Sprintf("desk session %s is labelled %q, not %q: not this project's lead", p.Lead, s.Label, string(want)), nil
			}
			return s, "", nil
		}
	}
	return nil, "", nil
}
