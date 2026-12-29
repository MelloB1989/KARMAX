package daemon

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	// leadNextAfter is how long a lead is at rest before it is asked for the next step: not between two turns.
	leadNextAfter = time.Minute
	// leadNextAgain is how long after that it is asked once more.
	leadNextAgain = 15 * time.Minute
	// leadNextAnew is how long after the last time the same state of a project is asked about anew.
	leadNextAnew = 12 * time.Hour
	// leadTellsOpen is how long, by the clock of the requests, the lead's oldest request waits before the lead hears once
	// a day what is not answered.
	leadTellsOpen = 4 * time.Hour
	nextNudge     = "next:"
	openNudge     = "requests"
)

// heldPlan is the plan tasks that hang on what a lead asked people, with all that wait for these.
func heldPlan(asks []ledger.LeadAsk, plan []ledger.PlanTask, links []ledger.TaskLink) map[string]bool {
	held := map[string]bool{}
	for _, q := range asks {
		for _, id := range q.Holds {
			held[id] = true
		}
		for _, pt := range plan {
			if q.Task != "" && pt.Task == q.Task {
				held[pt.ID] = true
			}
		}
	}
	for more := true; more; {
		more = false
		for _, l := range links {
			if held[l.Dst] && !held[l.Src] {
				held[l.Src], more = true, true
			}
		}
	}
	return held
}

// openParts is what of a project is open and has neither an agent nor a place in the merge queue, and waits for no person: plan tasks, and
// milestones without an open task. byItself says that something else goes on without the lead.
func (f *Fleet) openParts(p ledger.Project, asks []ledger.LeadAsk) (parts []string, byItself bool, _ error) {
	plan, err := f.db.PlanTasks(p.ID, "")
	if err != nil {
		return nil, false, err
	}
	links, err := f.db.Links(p.ID, true)
	if err != nil {
		return nil, false, err
	}
	ms, err := f.db.Milestones(p.ID)
	if err != nil {
		return nil, false, err
	}
	runs, err := f.db.ProjectTasks(p.ID)
	if err != nil {
		return nil, false, err
	}
	held, open := heldPlan(asks, plan, links), map[string]bool{}
	busy := map[string]bool{} // milestones with an open task
	for _, pt := range plan {
		if pt.State != ledger.PlanMerged && pt.State != ledger.PlanCancelled {
			open[pt.ID], busy[pt.Milestone] = true, true
		}
	}
	for _, pt := range plan {
		switch {
		case !open[pt.ID] || held[pt.ID] || pt.State == ledger.PlanWorking || pt.State == ledger.PlanReview || pt.State == ledger.PlanQueued:
		case slices.ContainsFunc(links, func(l ledger.TaskLink) bool { return l.Src == pt.ID && open[l.Dst] }): // the other one comes first
		case pt.State == ledger.PlanReady && f.cfg.Projects.Dispatch() && pt.Tries < maxTries && !heldBack(pt, runs):
			byItself = true // fleetd gives it
		default:
			parts = append(parts, fmt.Sprintf("plan task %s is %s", pt.ID, pt.State))
		}
	}
	for _, m := range ms {
		if m.State != ledger.MilestoneDone && m.State != ledger.MilestoneCancelled && !busy[m.ID] {
			parts = append(parts, fmt.Sprintf("milestone %s is %s and has no open task", m.ID, m.State))
		}
	}
	if len(ms) == 0 && len(plan) == 0 {
		parts = append(parts, "there is no plan yet")
	}
	return parts, byItself, nil
}

// askNextStep asks a lead at rest what comes next, while its project has open work that nobody and nothing goes on with.
// all is what waits for the lead by itself (waitsForLead): those have rounds of their own.
func (f *Fleet) askNextStep(ctx context.Context, d LeadDesk, p ledger.Project, all []leadItem, told map[string]ledger.LeadNudge, asks []ledger.LeadAsk, hangs func(leadItem) bool, now time.Time) {
	if !p.CloseAt.IsZero() || slices.ContainsFunc(all, func(i leadItem) bool { return !hangs(i) }) {
		return
	}
	since, runs := f.leadIdleSince(ctx, p, now)
	if since.IsZero() || now.Sub(since) < leadNextAfter || runs && now.Sub(since) < leadShellsFor {
		return
	}
	if builds, err := f.db.LeadBuilds(p.ID, leadNames(p)); err != nil || builds {
		f.logErr("ledger: what the lead of "+p.ID+" waits for", err)
		return
	}
	done, _, _ := f.doneWork(p)
	w, err := f.db.ProjectOpenWork(p.ID, leadNames(p))
	if err != nil || done {
		f.logErr("ledger: what is open of "+p.ID, err)
		return
	}
	for _, i := range all { // reported, and it hangs on a person: no agent is at it
		if i.open {
			w.Tasks--
		}
	}
	if w.Tasks > 0 || w.Jobs > 0 {
		return
	}
	parts, byItself, err := f.openParts(p, asks)
	if err != nil || len(parts) == 0 || byItself {
		f.logErr("ledger: what is open of "+p.ID, err)
		return
	}
	waits := len(asks) > 0 || w.Approvals > 0 || w.Merges > 0
	key := fmt.Sprintf("%s%x", nextNudge, sha256.Sum256(fmt.Append(nil, waits, parts)))[:len(nextNudge)+16]
	n := told[key]
	if n.Told > 0 && now.Sub(n.At) >= leadNextAnew {
		n = ledger.LeadNudge{}
	}
	if n.Told >= 2 || n.Told == 1 && now.Sub(n.At) < leadNextAgain {
		return
	}
	if len(parts) > leadIdleMost {
		parts = append(parts[:leadIdleMost:leadIdleMost], fmt.Sprintf("and %d more", len(parts)-leadIdleMost))
	}
	list := "\n- " + strings.Join(parts, "\n- ")
	text := fmt.Sprintf("Project %s: what is the next step? You are at rest, no agent and no job works on it, and it waits for nobody. This is open:%s\nTake the next step now: give a task out, plan one, or ask a person with fleetctl request. If nothing more is to be done, cancel what is left in the plan, and the project can close. Its state: fleetctl project show %s",
		p.ID, list, p.ID)
	if waits {
		text = fmt.Sprintf("Project %s: you wait for a person, and these parts do not, as far as fleetd knows:%s\nGo on with them now. If one of them does hang on an answer, say so: fleetctl request change <id> --holds <plan task>. What you asked: fleetctl request ls. The project's state: fleetctl project show %s",
			p.ID, list, p.ID)
	}
	f.nudgeOnce(ctx, d, p, key, n, text, now)
}

// nudgeOnce tells a lead something under a key: on the ledger first, so that a restart does not tell it twice.
func (f *Fleet) nudgeOnce(ctx context.Context, d LeadDesk, p ledger.Project, key string, was ledger.LeadNudge, text string, now time.Time) {
	if err := f.db.SetLeadNudges(p.ID, map[string]ledger.LeadNudge{key: {Told: was.Told + 1, At: now}}); err != nil {
		f.Log("ledger: what the lead of %s is told: %v", p.ID, err)
		return
	}
	sctx, cancel := context.WithTimeout(ctx, f.holdAfter)
	defer cancel()
	if err := f.leadGets(sctx, d, p, text); err != nil && !errors.Is(err, errMayHave) {
		f.Log("tell lead %s: %v; trying again", p.Lead, err)
		f.logErr("ledger: what the lead of "+p.ID+" was told", f.db.SetLeadNudges(p.ID, map[string]ledger.LeadNudge{key: was}))
	}
}

// tellOpenRequests tells a lead, once a day at most and by day, what people have not answered it yet, and what goes on without them.
func (f *Fleet) tellOpenRequests(ctx context.Context, p ledger.Project, now time.Time) {
	d := f.leadDesk()
	if d == nil || p.Lead == "" || p.State != ledger.ProjectActive || !f.cfg.Tasks.RemindsLeads() || !f.cfg.Requests.Awake(now) {
		return
	}
	l, err := f.db.Requests(ledger.RequestOpen, p.ID, "", 0, 200)
	if err != nil {
		f.logErr("ledger: the requests of "+p.ID, err)
		return
	}
	names := leadNames(p)
	l = slices.DeleteFunc(l, func(r ledger.Request) bool { return !slices.Contains(names, r.Asker) })
	if len(l) == 0 {
		return
	}
	slices.Reverse(l) // the oldest first
	if now.Before(f.cfg.Requests.After(l[0].Created, leadTellsOpen, false)) {
		return
	}
	told, err := f.db.LeadNudges(p.ID)
	if err != nil {
		f.logErr("ledger: what the lead of "+p.ID+" was told", err)
		return
	}
	day := func(t time.Time) string { return f.cfg.Requests.Local(t).Format(time.DateOnly) }
	was := told[openNudge]
	if was.Told > 0 && day(was.At) == day(now) {
		return
	}
	var b strings.Builder
	for n, r := range l {
		if n == leadIdleMost {
			fmt.Fprintf(&b, "\n- and %d more", len(l)-n)
			break
		}
		var who []string
		for _, x := range r.People {
			who = append(who, firstNonEmpty(x.Name, x.Login))
		}
		line := fmt.Sprintf("%d (%s) %q, since %s (%s), asked: %s", r.ID, r.Kind, r.Title, f.cfg.Requests.Local(r.Created).Format("2 Jan 15:04 MST"), Dur(now.Sub(r.Created)), strings.Join(who, ", "))
		if len(r.Holds) > 0 {
			line += "; it holds " + strings.Join(r.Holds, ", ")
		}
		b.WriteString("\n- " + oneLine(line))
	}
	text := fmt.Sprintf("Project %s: people have not answered these requests of yours:%s\nfleetd reminds them: do not write to them yourself. You can end one (fleetctl request withdraw <id>), say it otherwise (fleetctl request change <id> \"<text>\") or ask somebody else (fleetctl request change <id> --to <role|person>).", p.ID, b.String())
	asks, err := f.db.LeadAsks(p.ID, names, []string{ledger.Operator, f.cfg.Orchestrator.Name}, now)
	if err == nil {
		var parts []string
		if parts, _, err = f.openParts(p, asks); err == nil && len(parts) > 0 {
			text += "\nThese parts do not wait for them, as far as fleetd knows: " + strings.Join(parts[:min(len(parts), leadIdleMost)], "; ") + "."
		}
	}
	f.logErr("ledger: what is open of "+p.ID, err)
	f.nudgeOnce(ctx, d, p, openNudge, ledger.LeadNudge{At: was.At, Told: was.Told}, text, now)
}
