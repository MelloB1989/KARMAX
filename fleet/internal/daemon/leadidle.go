package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	// leadIdleFor is how long a lead's session has been idle before it is told of what waits for it, and how long what
	// its wake-up told it (leadwake.go) is not told again.
	leadIdleFor = 10 * time.Minute
	// leadIdleMost is how many things one message names.
	leadIdleMost = 20
)

// leadIdlePauses is how long after the last word each next one comes while nothing moves: the lead is told, told twice
// more, and then the operator is, once.
var leadIdlePauses = [...]time.Duration{0, 30 * time.Minute, 2 * time.Hour, 30 * time.Minute}

// leadItem is one thing that waits for a project's lead.
type leadItem struct {
	key   string // the same for as long as nothing happens to it, without blanks
	since time.Time
	text  string // fleetd's own words: an agent's could forge a line
	how   string
	quiet bool // not to be told now: the lead has just been told, or can do nothing about it yet
	up    bool // the orchestrator was told of it already (ask.go)
}

// nudgeLead tells a project's lead of what waits for it while its session stands idle (leadIdlePauses). Something that
// was dealt with begins the rounds anew; something that only came in does not, so that the operator is told in the end.
func (f *Fleet) nudgeLead(ctx context.Context, p ledger.Project, now time.Time) {
	d := f.leadDesk()
	if d == nil || p.Lead == "" || p.State != ledger.ProjectActive || f.cfg.Tasks.CloseAfter() <= 0 {
		return
	}
	all, err := f.waitsForLead(p, now)
	if err != nil {
		f.Log("project %s: what waits for its lead: %v", p.ID, err)
		return
	}
	was, err := f.db.LeadIdle(p.ID)
	if err != nil {
		f.Log("ledger: project %s: what its idle lead was told: %v", p.ID, err)
		return
	}
	waits := func(key string) bool {
		return slices.ContainsFunc(all, func(i leadItem) bool { return i.key == key })
	}
	forget := func() bool {
		was = ledger.LeadIdle{}
		err := f.db.SetLeadIdle(p.ID, was)
		f.logErr("ledger: what the idle lead of "+p.ID+" was told", err)
		return err == nil
	}
	if slices.ContainsFunc(was.Keys, func(k string) bool { return !waits(k) }) && !forget() {
		return
	}
	due := slices.DeleteFunc(slices.Clone(all), func(i leadItem) bool { return i.quiet })
	if was.Rounds >= len(leadIdlePauses) {
		if !slices.ContainsFunc(due, func(i leadItem) bool { return !slices.Contains(was.Keys, i.key) }) || !forget() {
			return
		}
	}
	if len(due) == 0 || was.Rounds > 0 && now.Sub(was.At) < leadIdlePauses[was.Rounds] {
		return
	}
	idle := f.leadIdleSince(ctx, p, now)
	if idle.IsZero() || now.Sub(idle) < leadIdleFor {
		return
	}
	if what, err := f.db.LeadAwaits(p.ID, leadNames(p), []string{ledger.Operator, f.cfg.Orchestrator.Name}, now); err != nil || what != "" {
		f.logErr("ledger: what the lead of "+p.ID+" waits for", err)
		return
	}
	is := ledger.LeadIdle{Keys: was.Keys, Rounds: was.Rounds + 1, At: now}
	if is.Rounds == len(leadIdlePauses) {
		due = slices.DeleteFunc(due, func(i leadItem) bool { return i.up || !slices.Contains(was.Keys, i.key) })
	}
	for _, i := range due {
		if !slices.Contains(is.Keys, i.key) {
			is.Keys = append(slices.Clone(is.Keys), i.key)
		}
	}
	if err := f.db.SetLeadIdle(p.ID, is); err != nil { // first: a restart must not tell it twice
		f.Log("ledger: what the idle lead of %s is told: %v", p.ID, err)
		return
	}
	if is.Rounds == len(leadIdlePauses) {
		if len(due) > 0 {
			f.alert(ctx, p.Lead, fmt.Sprintf("project %s: its lead was told %d times and does not move. These wait for it:%s\nWrite to it, or bring it back with: fleetctl project lead %s --restart",
				p.ID, is.Rounds-1, itemLines(due, false, now), p.ID))
		}
		return
	}
	sctx, cancel := context.WithTimeout(ctx, f.holdAfter)
	defer cancel()
	err = f.leadGets(sctx, d, p, fmt.Sprintf("Project %s: your session has been idle for %s, and these wait for you, the oldest first:%s\nGo on with them now. The project's state: fleetctl project show %s",
		p.ID, Dur(now.Sub(idle)), itemLines(due, true, now), p.ID))
	if err != nil && !errors.Is(err, errMayHave) {
		f.Log("tell idle lead %s: %v; trying again", p.Lead, err)
		f.logErr("ledger: what the idle lead of "+p.ID+" was told", f.db.SetLeadIdle(p.ID, was))
		return
	}
	f.event(p.Lead, "fleet.lead_idle", "", map[string]any{"project": p.ID, "round": is.Rounds, "waits": len(due)})
}

func itemLines(is []leadItem, how bool, now time.Time) string {
	var b strings.Builder
	for n, i := range is {
		if n == leadIdleMost {
			fmt.Fprintf(&b, "\n- and %d more", len(is)-n)
			break
		}
		b.WriteString("\n- " + oneLine(fmt.Sprintf("%s, since %s (%s)", i.text, i.since.UTC().Format("2 Jan 15:04 UTC"), Dur(now.Sub(i.since)))))
		if how {
			b.WriteString("\n  " + oneLine(i.how))
		}
	}
	return b.String()
}

// leadIdleSince is since when a project's lead has nothing running and asks nobody anything, zero while it does.
func (f *Fleet) leadIdleSince(ctx context.Context, p ledger.Project, now time.Time) time.Time {
	s, _, err := f.leadSession(ctx, p)
	f.proj.mu.Lock()
	waking, seen := f.proj.waking[p.ID], f.proj.idleSince[p.ID]
	idle := err == nil && s != nil && s.Running && !s.Unseen && !s.Busy && s.Status == fleetapi.StatusIdle && s.AskedAt.IsZero() && !waking
	if !idle {
		delete(f.proj.idleSince, p.ID)
	} else if seen.IsZero() {
		if f.proj.idleSince == nil {
			f.proj.idleSince = map[string]time.Time{}
		}
		seen = now
		f.proj.idleSince[p.ID] = seen
	}
	f.proj.mu.Unlock()
	if !idle {
		return time.Time{}
	}
	// What is on file outlives a restart of fleetd, and knows of a turn between two looks.
	var ended time.Time
	if s.Note != nil && s.Note.Kind == fleetapi.NoteDone {
		ended = s.Note.At
	}
	if ts, err := f.db.LeadTurns(p.ID); err != nil {
		f.Log("ledger: the turns of lead %s: %v", p.Lead, err)
	} else if len(ts) > 0 {
		ended = later(ended, ts[len(ts)-1].At)
	}
	if ended.IsZero() {
		return seen
	}
	return ended
}

// waitsForLead is what waits for a project's lead by the ledger, the oldest first.
func (f *Fleet) waitsForLead(p ledger.Project, now time.Time) ([]leadItem, error) {
	names := leadNames(p)
	merges, err := f.db.Merges(p.ID, false)
	if err != nil {
		return nil, err
	}
	var out []leadItem
	seen := map[string]bool{}
	reported := func(t *ledger.Task) error {
		if seen[t.ID] {
			return nil
		}
		seen[t.ID] = true
		i, err := f.taskForLead(p, t, now)
		if err != nil || i == nil {
			return err
		}
		if !strings.HasPrefix(i.key, "question:") && slices.ContainsFunc(merges, func(m ledger.Merge) bool {
			return m.Task == t.ID && (m.State == ledger.MergeMerged && !m.Merged.Before(i.since) ||
				slices.Contains([]string{ledger.MergeWaiting, ledger.MergeReady, ledger.MergeRunning}, m.State))
		}) {
			return nil // it queued the branch
		}
		out = append(out, *i)
		return nil
	}
	for _, name := range names {
		ts, err := f.db.TasksBy(true, "", name, 0)
		if err != nil {
			return nil, err
		}
		for i := range ts {
			if ts[i].Assigner != name {
				continue
			}
			if err := reported(&ts[i]); err != nil {
				return nil, err
			}
		}
	}
	plan, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return nil, err
	}
	for _, pt := range plan {
		switch {
		case pt.State == ledger.PlanReview && pt.Task != "": // its task may have closed by itself: nobody has read the branch for that
			t, err := f.db.Task(pt.Task)
			if err != nil {
				return nil, err
			}
			if !t.Closed.IsZero() && !t.AutoClosed {
				continue // the lead closed it
			}
			if err := reported(t); err != nil {
				return nil, err
			}
		case pt.State == ledger.PlanReady && pt.Task == "" && (!f.cfg.Projects.Dispatch() || pt.Tries >= maxTries): // else fleetd gives it
			out = append(out, leadItem{key: "ready:" + pt.ID, since: pt.Updated, text: fmt.Sprintf("plan task %s is ready and given to nobody, and an agent is free", pt.ID),
				how:   fmt.Sprintf("give it: fleetctl project dispatch %s %s", p.ID, pt.ID),
				quiet: now.Sub(pt.Updated) < leadIdleFor || f.PickFor(firstNonEmpty(pt.Repo, p.Repo), leadOf(p), "", now).Agent == ""})
		}
	}
	if !f.cfg.Projects.AutoCloses() && len(out) == 0 {
		if done, _, _ := f.doneWork(p); done {
			at := p.Created
			for _, pt := range plan {
				at = later(at, pt.Updated)
			}
			out = append(out, leadItem{key: "close", since: at, text: "everything is done and the project is still open",
				how: fmt.Sprintf("only the operator closes it (fleetctl project close %s --now): ask with fleetctl tell operator \"<text>\" --kind question, or add work", p.ID)})
		}
	}
	slices.SortStableFunc(out, func(a, b leadItem) int { return a.since.Compare(b.since) })
	return out, nil
}

// taskForLead is what a task of a lead's waits for it with: its agent's last word is a report or a question to the
// lead, and nobody wrote to the agent about it since. nil when that is not so.
func (f *Fleet) taskForLead(p ledger.Project, t *ledger.Task, now time.Time) (*leadItem, error) {
	s, err := f.db.Standing(t.ID, t.Agent)
	if err != nil || s.Last == nil || slices.ContainsFunc(s.After, func(r ledger.Relay) bool { return f.instructs(t, r) }) {
		return nil, err
	}
	i := &leadItem{since: s.Last.At}
	switch s.Last.Kind {
	case ledger.KindQuestion:
		if !t.Closed.IsZero() || !slices.Contains(leadNames(p), s.Last.To) {
			return nil, nil
		}
		i.key, i.text = fmt.Sprintf("question:%d", s.Last.ID), fmt.Sprintf("a question of %s on task %s is not answered", t.Agent, t.ID)
		i.how = fmt.Sprintf("read it: fleetctl threads --task %s, and answer: fleetctl answer %s \"<text>\"", t.ID, t.ID)
	case ledger.KindReport:
		if st := f.State(t.Agent); st.Task == t.ID && !f.idle(t.Agent) {
			return nil, nil // it is still at it
		}
		i.key, i.text = fmt.Sprintf("report:%d", s.Last.ID), fmt.Sprintf("task %s is reported by %s, and neither closed, followed up nor queued to merge", t.ID, t.Agent)
		i.how = fmt.Sprintf("read it: fleetctl diff %s, then fleetctl merge %s --project %s --queue, or fleetctl followup %s \"<text>\", or fleetctl done --task %s", t.ID, t.ID, p.ID, t.ID, t.ID)
	default:
		return nil, nil
	}
	if q, err := f.db.EscalatedAt(s.Last.ID); err != nil {
		return nil, err
	} else if !q.IsZero() {
		i.up = true
	}
	i.quiet, err = f.db.LeadToldLately(p.ID, s.Last.ID, now.Add(-leadIdleFor))
	return i, err
}
