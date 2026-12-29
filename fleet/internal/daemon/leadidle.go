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
	// leadShellsFor is how long a lead whose turn is over waits for a command it left running; then it is idle all the same.
	leadShellsFor = 2 * time.Hour
	// leadAskFor is how long, by the clock of the requests (no quiet hours), an unanswered question of the lead to a
	// person keeps it from being told of what waits for the answer.
	leadAskFor = 4 * time.Hour
	// shellsNudge is what the key begins with under which the ledger has that a lead was told its command still runs.
	shellsNudge = "shells:"
	// closeNudge is what the key of a done project that only the operator closes begins with.
	closeNudge = "close:"
	// leadIdleMost is how many things one message names.
	leadIdleMost = 20
	// leadUpAgain is how long after a notice to the operator that did not go out the next try is.
	leadUpAgain = 5 * time.Minute
)

// leadIdlePauses is how long after the last word of a thing the next one comes while nothing is done with it: the lead
// is told, told twice more, and then the operator is, once.
var leadIdlePauses = [...]time.Duration{0, 30 * time.Minute, 2 * time.Hour, 30 * time.Minute}

// leadItem is one thing that waits for a project's lead.
type leadItem struct {
	key   string // the same until somebody does something with it, whatever its agent writes
	task  string // the task it is about, "" for none
	since time.Time
	text  string // fleetd's own words: an agent's could forge a line
	how   string
	plan  string // the plan task it is, or that its task is a run of
	open  bool   // its task is not closed
	quiet bool   // not to be told now: the lead has just been told, or can do nothing about it yet
	up    bool   // the orchestrator was told of it already (ask.go)
}

// nudgeLead tells a project's lead of what waits for it while its session stands idle. Each thing has rounds of its own
// (leadIdlePauses), and only an act on it begins them anew: it closed, followed up, answered, queued or given. That it is
// out of sight for a while does not.
func (f *Fleet) nudgeLead(ctx context.Context, p ledger.Project, now time.Time) {
	d := f.leadDesk()
	if d == nil || p.Lead == "" || p.State != ledger.ProjectActive || !f.cfg.Tasks.RemindsLeads() {
		return
	}
	all, given, err := f.waitsForLead(p, now)
	if err != nil {
		f.Log("project %s: what waits for its lead: %v", p.ID, err)
		return
	}
	told, err := f.db.LeadNudges(p.ID)
	if err != nil {
		f.Log("ledger: project %s: what its idle lead was told: %v", p.ID, err)
		return
	}
	for _, key := range given {
		if _, ok := told[key]; !ok {
			continue
		}
		if err := f.db.SetLeadNudges(p.ID, map[string]ledger.LeadNudge{key: {}}); err != nil {
			f.Log("ledger: project %s: what its idle lead was told: %v", p.ID, err)
			return
		}
	}
	asks, err := f.db.LeadAsks(p.ID, leadNames(p), []string{ledger.Operator, f.cfg.Orchestrator.Name}, now)
	if err != nil {
		f.Log("ledger: what the lead of %s asked: %v", p.ID, err)
		return
	}
	hangs, err := f.hangs(p, asks, now)
	if err != nil {
		f.Log("ledger: what of %s hangs on people: %v", p.ID, err)
		return
	}
	awake := f.cfg.Requests.Awake(now)
	due := slices.DeleteFunc(all, func(i leadItem) bool {
		n := told[i.key]
		if n.Told == len(leadIdlePauses)-1 && !awake {
			return true // a person hears of it in the morning
		}
		if strings.HasPrefix(i.key, closeNudge) && !awake {
			return true // only a person can answer what it is told to ask
		}
		return i.quiet || hangs(i) || n.Told >= len(leadIdlePauses) || n.Told > 0 && now.Sub(n.At) < leadIdlePauses[n.Told]
	})
	if len(due) == 0 {
		f.askNextStep(ctx, d, p, all, told, asks, hangs, now) // leadnext.go
		return
	}
	since, runs := f.leadIdleSince(ctx, p, now)
	if since.IsZero() || now.Sub(since) < leadIdleFor || runs && now.Sub(since) < leadShellsFor {
		return
	}
	if builds, err := f.db.LeadBuilds(p.ID, leadNames(p)); err != nil || builds {
		f.logErr("ledger: what the lead of "+p.ID+" waits for", err)
		return
	}
	var lead, up []leadItem
	was, is := map[string]ledger.LeadNudge{}, map[string]ledger.LeadNudge{}
	for _, i := range due {
		n := told[i.key]
		is[i.key] = ledger.LeadNudge{Told: n.Told + 1, At: now}
		if n.Told < len(leadIdlePauses)-1 {
			lead, was[i.key] = append(lead, i), n
		} else if !i.up { // until the notice is out it is due again
			up = append(up, i)
			is[i.key] = ledger.LeadNudge{Told: n.Told, At: now.Add(leadUpAgain - leadIdlePauses[n.Told])}
		}
	}
	running := ""
	if key := shellsNudge + fmt.Sprint(since.Unix()); runs && len(lead) > 0 && told[key].Told == 0 {
		running = fmt.Sprintf(" Your background command still runs since your turn ended at %s: look whether it hangs.", since.UTC().Format("2 Jan 15:04 UTC"))
		is[key], was[key] = ledger.LeadNudge{Told: 1, At: now}, ledger.LeadNudge{}
		for k := range told { // of an earlier turn
			if strings.HasPrefix(k, shellsNudge) {
				is[k] = ledger.LeadNudge{}
			}
		}
	}
	if err := f.db.SetLeadNudges(p.ID, is); err != nil { // first: a restart must not tell it twice
		f.Log("ledger: what the idle lead of %s is told: %v", p.ID, err)
		return
	}
	if len(up) > 0 && f.alertOut(ctx, p.Lead, "idle:"+p.ID, now, fmt.Sprintf("project %s: its lead was told %d times of these, and nothing was done with them:%s\nWrite to it, or bring it back with: fleetctl project lead %s --restart",
		p.ID, len(leadIdlePauses)-1, itemLines(up, false, now), p.ID)) {
		out := map[string]ledger.LeadNudge{}
		for _, i := range up {
			out[i.key] = ledger.LeadNudge{Told: len(leadIdlePauses), At: now}
		}
		f.logErr("what the operator was told of the lead of "+p.ID, f.db.SetLeadNudges(p.ID, out))
	}
	if len(lead) == 0 {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, f.holdAfter)
	defer cancel()
	err = f.leadGets(sctx, d, p, fmt.Sprintf("Project %s: your session has been idle for %s, and these wait for you, the oldest first:%s\nGo on with them now.%s The project's state: fleetctl project show %s",
		p.ID, Dur(now.Sub(since)), itemLines(lead, true, now), running, p.ID))
	if err != nil && !errors.Is(err, errMayHave) {
		f.Log("tell idle lead %s: %v; trying again", p.Lead, err)
		f.logErr("ledger: what the idle lead of "+p.ID+" was told", f.db.SetLeadNudges(p.ID, was))
		return
	}
	f.event(p.Lead, "fleet.lead_idle", "", map[string]any{"project": p.ID, "waits": len(lead)})
}

// hangs says of a thing that the lead can do nothing about it for now, since it asked a person: about that task, or something
// that the task's plan task waits for. A question that names no task holds up nothing but itself.
func (f *Fleet) hangs(p ledger.Project, asks []ledger.LeadAsk, now time.Time) (func(leadItem) bool, error) {
	asks = slices.DeleteFunc(slices.Clone(asks), func(q ledger.LeadAsk) bool {
		return !now.Before(f.cfg.Requests.After(q.At, leadAskFor, false))
	})
	plan, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return nil, err
	}
	links, err := f.db.Links(p.ID, true)
	if err != nil {
		return nil, err
	}
	held := heldPlan(asks, plan, links)
	return func(i leadItem) bool {
		if i.task != "" && slices.ContainsFunc(asks, func(q ledger.LeadAsk) bool { return q.Task == i.task }) {
			return true
		}
		return held[i.plan] || i.task != "" && slices.ContainsFunc(plan, func(pt ledger.PlanTask) bool { return pt.Task == i.task && held[pt.ID] })
	}, nil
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

// leadIdleSince is since when a project's lead is in no turn and asks nobody anything, zero while it is; runs says
// that a command it started runs on.
func (f *Fleet) leadIdleSince(ctx context.Context, p ledger.Project, now time.Time) (since time.Time, runs bool) {
	s, _, err := f.leadSession(ctx, p)
	f.proj.mu.Lock()
	waking, seen := f.proj.waking[p.ID], f.proj.idleSince[p.ID]
	idle := err == nil && s != nil && s.Running && !s.Unseen && !s.Busy && (s.Status == fleetapi.StatusIdle || s.Status == fleetapi.StatusBackground) && s.AskedAt.IsZero() && !waking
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
		return time.Time{}, false
	}
	runs = s.Shells || s.Status == fleetapi.StatusBackground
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
		return seen, runs
	}
	return ended, runs
}

// waitsForLead is what waits for a project's lead by the ledger, the oldest first; given are the keys of the plan tasks an agent has
// been given meanwhile.
func (f *Fleet) waitsForLead(p ledger.Project, now time.Time) (out []leadItem, given []string, _ error) {
	names := leadNames(p)
	merges, err := f.db.Merges(p.ID, false)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	reported := func(t *ledger.Task) error {
		if seen[t.ID] {
			return nil
		}
		seen[t.ID] = true
		i, err := f.taskForLead(p, t, merges, now)
		if err != nil || i == nil {
			return err
		}
		if !strings.HasPrefix(i.key, "question:") && (mergedSince(merges, t.ID, i.since) || slices.ContainsFunc(merges, func(m ledger.Merge) bool {
			return m.Task == t.ID && slices.Contains([]string{ledger.MergeWaiting, ledger.MergeReady, ledger.MergeRunning}, m.State)
		})) {
			return nil // it queued the branch
		}
		out = append(out, *i)
		return nil
	}
	for _, name := range names {
		ts, err := f.db.TasksBy(true, "", name, 0)
		if err != nil {
			return nil, nil, err
		}
		for i := range ts {
			if ts[i].Assigner != name {
				continue
			}
			if err := reported(&ts[i]); err != nil {
				return nil, nil, err
			}
		}
	}
	plan, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return nil, nil, err
	}
	runs, err := f.db.ProjectTasks(p.ID)
	if err != nil {
		return nil, nil, err
	}
	for _, pt := range plan {
		if pt.Task != "" {
			given = append(given, "ready:"+pt.ID)
		}
		switch {
		case pt.State == ledger.PlanReview && pt.Task != "": // its task may have closed by itself: nobody has read the branch for that
			t, err := f.db.Task(pt.Task)
			if err != nil {
				return nil, nil, err
			}
			if !t.Closed.IsZero() && !t.AutoClosed {
				continue // the lead closed it
			}
			if err := reported(t); err != nil {
				return nil, nil, err
			}
		case pt.State == ledger.PlanReady && pt.Task == "" && (!f.cfg.Projects.Dispatch() || pt.Tries >= maxTries || heldBack(pt, runs)): // else fleetd gives it
			text, how := fmt.Sprintf("plan task %s is ready and given to nobody, and an agent is free", pt.ID), fmt.Sprintf("give it: fleetctl project dispatch %s %s", p.ID, pt.ID)
			if couldNotGive(pt, runs) { // the lead may have given the work out by another way
				text = fmt.Sprintf("plan task %s could not be handed out (%s)", pt.ID, clip(oneLine(firstNonEmpty(pt.Note, "no reason noted")), 300))
				how = fmt.Sprintf("Is its work done or running as another task? Then: fleetctl project task %s %s --by <task>. Else: fleetctl project dispatch %s %s", p.ID, pt.ID, p.ID, pt.ID)
			}
			out = append(out, leadItem{key: "ready:" + pt.ID, plan: pt.ID, since: pt.Updated, text: text, how: how,
				quiet: now.Sub(pt.Updated) < leadIdleFor || f.PickFor(firstNonEmpty(pt.Repo, p.Repo), leadOf(p), "", now).Agent == ""})
		}
	}
	if !f.cfg.Projects.AutoCloses() && len(out) == 0 {
		if done, _, _ := f.doneWork(p); done {
			at := p.Created
			for _, pt := range plan {
				at = later(at, pt.Updated)
			}
			out = append(out, leadItem{key: fmt.Sprintf("%s%d", closeNudge, at.Unix()), since: at, text: "everything is done and the project is still open",
				how: fmt.Sprintf("only the operator closes it (fleetctl project close %s --now): ask with fleetctl tell operator \"<text>\" --kind question, or add work", p.ID)})
		}
	}
	slices.SortStableFunc(out, func(a, b leadItem) int { return a.since.Compare(b.since) })
	return out, given, nil
}

// reportNudge is what the key of a task's report begins with.
func reportNudge(task string) string { return "report:" + task + ":" }

// taskForLead is what a task of a lead's waits for it with: its agent's last report, or question to the lead, and nobody
// who gives it work wrote to the agent since. nil when that is not so.
func (f *Fleet) taskForLead(p ledger.Project, t *ledger.Task, merges []ledger.Merge, now time.Time) (*leadItem, error) {
	words, err := f.db.WordsAbout(t.ID, t.Agent)
	if err != nil {
		return nil, err
	}
	var last *ledger.Relay
	var act, merge int64 // the last word to the agent, and the last time its branch was queued: a report after it is another thing
	for i, r := range words {
		_, peer := f.cfg.Worker(r.From)
		switch {
		case r.Task != t.ID && (r.Task != "" || !t.Closed.IsZero() && r.At.After(t.Closed)):
			// about another task: a closed one's agent works on
		case r.To == t.Agent && r.From != fleetdAgent && f.instructs(t, r) && (!peer || r.From == t.Assigner):
			last, act = nil, r.ID
		case r.From == t.Agent && r.Task == t.ID && (r.Kind == ledger.KindReport || r.Kind == ledger.KindQuestion && slices.Contains(leadNames(p), r.To)):
			last = &words[i]
		}
	}
	if last == nil || last.Kind == ledger.KindQuestion && !t.Closed.IsZero() {
		return nil, nil
	}
	for _, m := range merges {
		if m.Task == t.ID {
			merge = max(merge, m.ID)
		}
	}
	i := &leadItem{task: t.ID, open: t.Closed.IsZero(), since: last.At}
	if last.Kind == ledger.KindQuestion {
		i.key, i.text = fmt.Sprintf("question:%s:%d", t.ID, act), fmt.Sprintf("a question of %s on task %s is not answered", t.Agent, t.ID)
		i.how = fmt.Sprintf("read it: fleetctl threads --task %s, and answer: fleetctl answer %s \"<text>\"", t.ID, t.ID)
	} else {
		if pt, err := f.db.PlanTaskOf(t.ID); err != nil {
			return nil, err
		} else if pt == nil || pt.Task != t.ID { // outside the plan nothing more need follow from it: read is dealt with, and it closes by itself
			if seen, err := f.db.Cursor(t.ID, resultCursor(p.ID)); err != nil || seen >= last.ID {
				return nil, err
			}
		}
		i.key, i.text = fmt.Sprintf("%s%d:%d", reportNudge(t.ID), act, merge), fmt.Sprintf("task %s is reported by %s, and neither closed, followed up nor queued to merge", t.ID, t.Agent)
		i.how = fmt.Sprintf("read it: fleetctl result %s, and its branch: fleetctl diff %s, then fleetctl merge %s --project %s --queue, or fleetctl followup %s \"<text>\", or fleetctl done --task %s", t.ID, t.ID, t.ID, p.ID, t.ID, t.ID)
		if st := f.State(t.Agent); st.Task == t.ID && !f.idle(t.Agent) {
			i.quiet = true // it is still at it
		}
	}
	at, err := f.db.EscalatedAt(last.ID)
	if err != nil {
		return nil, err
	}
	i.up = !at.IsZero() || last.Kind == ledger.KindQuestion && f.alone() // no person is told of a question
	lately, err := f.db.LeadToldLately(p.ID, last.ID, now.Add(-leadIdleFor))
	i.quiet = i.quiet || lately
	return i, err
}
