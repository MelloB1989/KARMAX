package daemon

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// longestWaits is how many waits a project's time names.
const longestWaits = 5

// turnsDesk is a desk that keeps when its leads' turns began and ended (*desk.Manager).
type turnsDesk interface {
	LeadTurns(name string, from int64) (turns []fleetapi.DeskTurn, next int64, _ error)
}

// SetExtraSpans sets what gives the extensions' times of a project, and the names of those that did not (exthost.Hosts).
func (f *Fleet) SetExtraSpans(get func(ctx context.Context, project string) ([]fleetapi.ExtraSpan, []string)) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	f.proj.extraSpans = get
}

// keepLeadTurns files the turns of a project's lead that its desk noted.
func (f *Fleet) keepLeadTurns(p ledger.Project) {
	d, ok := f.leadDesk().(turnsDesk)
	if !ok || p.Lead == "" {
		return
	}
	f.proj.turnsMu.Lock()
	defer f.proj.turnsMu.Unlock()
	key := p.ID + " " + p.Lead
	noted, next, err := d.LeadTurns(p.Lead, f.proj.turnsRead[key]) // only what is new since the last look
	var ts []ledger.LeadTurn
	for _, t := range noted {
		if !t.At.Before(p.Created.Truncate(time.Second)) { // else an earlier project's of this name
			ts = append(ts, ledger.LeadTurn{At: t.At, Event: t.Event})
		}
	}
	if err == nil && len(ts) > 0 {
		err = f.db.AddLeadTurns(p.ID, ts)
	}
	if err == nil {
		if f.proj.turnsRead == nil {
			f.proj.turnsRead = map[string]int64{}
		}
		f.proj.turnsRead[key] = next
	}
	f.logErr("the turns of lead "+p.Lead, err)
}

// stretch is a span of time with both ends.
type stretch struct{ from, to time.Time }

// joined is stretches cut to within, sorted and with overlaps made one.
func joined(in []stretch, within stretch) []stretch {
	var l []stretch
	for _, s := range in {
		s.from = later(s.from, within.from)
		if s.to.After(within.to) {
			s.to = within.to
		}
		if s.to.After(s.from) {
			l = append(l, s)
		}
	}
	slices.SortFunc(l, func(a, b stretch) int { return a.from.Compare(b.from) })
	var out []stretch
	for _, s := range l {
		if n := len(out); n > 0 && !s.from.After(out[n-1].to) {
			out[n-1].to = later(out[n-1].to, s.to)
			continue
		}
		out = append(out, s)
	}
	return out
}

// without is what of within no stretch of in covers.
func without(in []stretch, within stretch) []stretch {
	var out []stretch
	at := within.from
	for _, s := range joined(in, within) {
		if s.from.After(at) {
			out = append(out, stretch{at, s.from})
		}
		at = s.to
	}
	if within.to.After(at) {
		out = append(out, stretch{at, within.to})
	}
	return out
}

func seconds(l []stretch) (n int64) {
	for _, s := range l {
		n += int64(s.to.Sub(s.from) / time.Second)
	}
	return n
}

// taskWait is a wait of a task's agent: for the project's lead, or for somebody else.
type taskWait struct {
	stretch
	what string
	lead bool
	open bool
}

// taskWaits is when a task's agent waited: from a question, or a report that all is done, until the next message to it or
// of it. reworks counts the messages that sent it back to work after such a report, but not one that came with a new run
// of the task, which is counted as such. A task may have changed its agent: whoever wrote on it as an agent was one.
func (f *Fleet) taskWaits(t ledger.ProjectTask, lead string, runs []stretch) (out []taskWait, reworks int, _ error) {
	ms, err := f.db.TaskThread(t.ID)
	if err != nil || t.Assigner == fleetdAgent { // a review waits for nobody
		return nil, 0, err
	}
	worker := func(name string) bool {
		_, ok := f.cfg.Worker(name)
		return ok && name != t.Assigner
	}
	agents := map[string]bool{t.Agent: true}
	for _, m := range ms {
		if worker(m.From) && !worker(m.To) {
			agents[m.From] = true
		}
	}
	var w *taskWait
	for _, m := range ms {
		mine := agents[m.From]
		if !mine && (!agents[m.To] || m.From == fleetdAgent) {
			continue
		}
		if w != nil {
			w.to, w.open = m.At, false
			sameRun := slices.ContainsFunc(runs, func(r stretch) bool {
				return !w.from.Before(r.from) && w.from.Before(r.to) && !m.At.After(r.to)
			})
			if !mine && w.what == ledger.KindReport && sameRun {
				reworks++
			}
			w = nil
		}
		if !mine {
			continue
		}
		needs, done := false, false
		if m.Kind == ledger.KindReport {
			needs, done = readReport(m.Text)
		}
		if m.Kind == ledger.KindQuestion || needs || done {
			out = append(out, taskWait{stretch: stretch{from: m.At}, what: m.Kind, lead: m.To == lead, open: true})
			w = &out[len(out)-1]
		}
	}
	// A wait is over when the task is; none counts while it was not open.
	kept := out[:0]
	for _, w := range out {
		for _, r := range runs {
			if w.from.Before(r.from) || !w.from.Before(r.to) {
				continue
			}
			if w.open || w.to.After(r.to) {
				w.to = r.to
			}
			kept = append(kept, w)
			break
		}
	}
	return kept, reworks, nil
}

// notGiven is since when a plan task could not be handed out: maxTries of its runs in a row did not get to an agent, or
// ended without a report, and none did better since. Each such time ends as the next run gets through; the last may have a
// zero end. ts is the project's tasks, oldest first.
func notGiven(item string, ts []ledger.ProjectTask) []stretch {
	var out []stretch
	missed, failed := 0, 0
	var from time.Time
	for _, t := range ts {
		if t.Item != item || t.Assigner == fleetdAgent {
			continue
		}
		if t.Outcome != outcomeUndelivered {
			if !from.IsZero() {
				out, from, failed = append(out, stretch{from, t.Assigned}), time.Time{}, 0
			}
			missed = 0
		}
		switch {
		case t.Closed.IsZero() || t.Outcome == "parked":
			continue
		case t.Outcome == outcomeUndelivered:
			missed++
		case t.Outcome == "done":
			failed = 0
		default:
			failed++
		}
		if from.IsZero() && (missed >= maxTries || failed >= maxTries) {
			from = t.Closed
		}
	}
	if !from.IsZero() {
		out = append(out, stretch{from: from})
	}
	return out
}

const outcomeUndelivered = "undelivered"

// ProjectTime is how long a project took and where the time went.
func (f *Fleet) ProjectTime(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectTime, error) {
	p, err := f.db.Project(id)
	if err != nil {
		return nil, notFoundProject(err)
	}
	f.keepLeadTurns(*p)
	since, err := f.db.RecordedSince()
	if err != nil {
		return nil, err
	}
	spans, err := f.db.ProjectSpans(id)
	if err != nil {
		return nil, err
	}
	tasks, err := f.db.ProjectTasks(id)
	if err != nil {
		return nil, err
	}
	planned, err := f.db.PlanTasks(id, "")
	if err != nil {
		return nil, err
	}
	plan := map[string]ledger.PlanTask{}
	for _, t := range planned {
		plan[t.ID] = t
	}
	people, err := f.db.PersonWaits(id, now)
	if err != nil {
		return nil, err
	}
	turns, err := f.db.LeadTurns(id)
	if err != nil {
		return nil, err
	}

	out := &fleetapi.ProjectTime{Project: id, From: p.Created.UTC(), To: now.UTC(), Tasks: []fleetapi.TimeTask{}, Waits: []fleetapi.TimeWait{}}
	if p.State == ledger.ProjectClosed && !p.ClosedAt.IsZero() {
		out.To, out.Closed = p.ClosedAt.UTC(), true
	}
	whole := stretch{out.From, out.To}
	out.Seconds = int64(whole.to.Sub(whole.from) / time.Second)
	end := func(t time.Time) (time.Time, bool) { // of a span, and whether it goes on
		if t.IsZero() || t.After(whole.to) {
			return whole.to, !out.Closed
		}
		return t, false
	}

	parts := map[string][]stretch{}
	wait := func(kind, item, task, what string, s stretch, open bool) {
		if l := joined([]stretch{s}, whole); len(l) == 1 {
			out.Waits = append(out.Waits, fleetapi.TimeWait{Kind: kind, Item: item, Task: task, What: what, From: l[0].from.UTC(), To: l[0].to.UTC(), Seconds: seconds(l), Open: open})
		}
	}
	runs := map[string][]stretch{}  // by task
	ready := map[string][]stretch{} // by plan task
	stillReady, lastReady := map[string]bool{}, map[string]time.Time{}
	for _, s := range spans {
		to, open := end(s.Ended)
		l := stretch{s.Began, to}
		switch s.Kind {
		case ledger.SpanTask:
			runs[s.Ref] = append(runs[s.Ref], l)
		case ledger.SpanReady:
			item := s.Ref[len(id)+1:]
			ready[item] = append(ready[item], l)
			stillReady[item] = open
			lastReady[item] = s.Began
		case ledger.SpanQueued:
			parts[fleetapi.TimeQueued] = append(parts[fleetapi.TimeQueued], l)
			wait(fleetapi.TimeQueued, "", "", "job "+s.Ref, l, open)
		case ledger.SpanClosed:
			parts[fleetapi.TimeClosed] = append(parts[fleetapi.TimeClosed], l)
		case ledger.SpanRunning:
			parts[fleetapi.TimeRunning] = append(parts[fleetapi.TimeRunning], l)
		}
	}

	type row struct {
		fleetapi.TimeTask
		worked, waited []stretch
		runs           int
	}
	rows := map[string]*row{}
	var order []string
	at := func(item, task string) *row {
		key := cmp.Or(item, "\x00"+task)
		if rows[key] == nil {
			rows[key] = &row{TimeTask: fleetapi.TimeTask{Item: item}}
			order = append(order, key)
		}
		return rows[key]
	}
	for _, t := range tasks {
		if len(runs[t.ID]) == 0 {
			continue
		}
		if t.Outcome == outcomeUndelivered && !t.Closed.IsZero() { // nobody worked on it: it went on waiting for an agent
			if t.Item != "" {
				ready[t.Item] = append(ready[t.Item], runs[t.ID]...)
			}
			continue
		}
		ws, again, err := f.taskWaits(t, leadOf(*p), runs[t.ID])
		if err != nil {
			return nil, err
		}
		r := at(t.Item, t.ID)
		var waited []stretch
		for _, w := range ws {
			kind := fleetapi.TimePerson
			if w.lead {
				kind = fleetapi.TimeLeadAnswer
			}
			parts[kind] = append(parts[kind], w.stretch)
			waited = append(waited, w.stretch)
			wait(kind, t.Item, t.ID, w.what, w.stretch, w.open && w.to.Equal(whole.to) && !out.Closed)
		}
		var worked []stretch
		for _, s := range runs[t.ID] {
			worked = append(worked, without(waited, s)...)
		}
		parts[fleetapi.TimeAgents] = append(parts[fleetapi.TimeAgents], worked...)
		r.worked, r.waited = append(r.worked, worked...), append(r.waited, waited...)
		if t.Assigner != fleetdAgent { // a review is no run of the task itself
			r.Task, r.runs, r.Reworks = t.ID, r.runs+len(runs[t.ID]), r.Reworks+again
			s, err := f.skillsOf(t.ID)
			if err != nil {
				return nil, err
			}
			r.Skills = mergedSkills(r.Skills, s)
		}
	}
	for _, item := range slices.Sorted(maps.Keys(ready)) {
		r := at(item, "")
		stuck := notGiven(item, tasks)
		pt, now := plan[item], len(stuck) > 0 && stuck[len(stuck)-1].to.IsZero()
		failed, times := couldNotGive(pt, tasks), max(maxTries, pt.Undelivered, pt.Tries)
		if now {
			last := &stuck[len(stuck)-1]
			last.to = whole.to
			if !failed && pt.Undelivered == 0 && pt.Tries == 0 && lastReady[item].After(last.from) { // it began anew: dispatched by hand, or back in the plan
				last.to, now = lastReady[item], false
			}
		}
		if !now && failed && stillReady[item] { // fewer times than that
			from := lastReady[item]
			if last := lastRun(item, tasks); last != nil && last.Outcome != "done" && !last.Closed.IsZero() {
				from = last.Closed
			}
			stuck, now, times = append(stuck, stretch{from, whole.to}), true, max(1, pt.Undelivered, pt.Tries)
		}
		var waited, not []stretch
		for _, s := range joined(ready[item], whole) {
			waited = append(waited, without(stuck, s)...)
			for _, x := range stuck {
				not = append(not, joined([]stretch{x}, s)...)
			}
		}
		for _, s := range waited {
			wait(fleetapi.TimeReady, item, "", "", s, stillReady[item] && s.to.Equal(whole.to))
		}
		for _, s := range not {
			open := now && stillReady[item] && s.to.Equal(whole.to)
			what := fmt.Sprintf("failed %d times", maxTries)
			if open && times < maxTries {
				what = "failed"
			}
			if now && pt.Note != "" {
				if what != "failed" {
					what = fmt.Sprintf("failed %d times", times)
				}
				what += ": " + clip(oneLine(pt.Note), 300)
			}
			wait(fleetapi.TimeNotGiven, item, "", what, s, open)
		}
		parts[fleetapi.TimeReady] = append(parts[fleetapi.TimeReady], waited...)
		parts[fleetapi.TimeNotGiven] = append(parts[fleetapi.TimeNotGiven], not...)
		r.Queued, r.NotGiven = seconds(waited), seconds(joined(not, whole))
	}
	for _, key := range order {
		r := rows[key]
		r.Worked, r.Waited = seconds(joined(r.worked, whole)), seconds(joined(r.waited, whole))
		r.Reworks += max(0, r.runs-1)
		out.Tasks = append(out.Tasks, r.TimeTask)
	}

	if out.LeadSkills, _, _, err = f.skillsOpened(ledger.SkillsOfLead, id); err != nil {
		return nil, err
	}

	for _, w := range people {
		to, open := end(w.Ended)
		s := stretch{w.Began, to}
		parts[fleetapi.TimePerson] = append(parts[fleetapi.TimePerson], s)
		wait(fleetapi.TimePerson, "", "", fmt.Sprintf("%s %d (%s)", w.Kind, w.ID, w.What), s, open)
	}
	var began time.Time
	for _, t := range turns {
		switch {
		case t.Event == "stop":
			if !began.IsZero() {
				parts[fleetapi.TimeLead] = append(parts[fleetapi.TimeLead], stretch{began, t.At})
			}
			began = time.Time{}
		case began.IsZero():
			began = t.At
		}
	}
	if !began.IsZero() {
		parts[fleetapi.TimeLead] = append(parts[fleetapi.TimeLead], stretch{began, whole.to})
	}

	kinds := []string{fleetapi.TimeAgents, fleetapi.TimeReady, fleetapi.TimeQueued, fleetapi.TimeRunning, fleetapi.TimeLeadAnswer, fleetapi.TimePerson, fleetapi.TimeLead}
	f.proj.mu.Lock()
	extra := f.proj.extraSpans
	f.proj.mu.Unlock()
	if extra != nil {
		var l []fleetapi.ExtraSpan
		l, out.Missing = extra(ctx, id)
		for _, x := range l {
			to, open := end(x.To)
			if !slices.Contains(kinds, x.Kind) {
				kinds = append(kinds, x.Kind)
			}
			parts[x.Kind] = append(parts[x.Kind], stretch{x.From, to})
			if x.Wait {
				wait(x.Kind, "", "", x.Label, stretch{x.From, to}, open)
			}
		}
	}
	if len(parts[fleetapi.TimeNotGiven]) > 0 {
		kinds = slices.Insert(kinds, 2, fleetapi.TimeNotGiven)
	}
	if seconds(joined(parts[fleetapi.TimeClosed], whole)) > 0 {
		kinds = append(kinds, fleetapi.TimeClosed)
	}
	noTurns := len(turns) == 0 // the lead may have worked at any time
	var all []stretch
	for _, k := range kinds {
		if k != fleetapi.TimeReady && k != fleetapi.TimeNotGiven { // a task that waits for an agent is no work
			all = append(all, parts[k]...)
		}
		out.Parts = append(out.Parts, fleetapi.TimePart{Kind: k, Seconds: seconds(joined(parts[k], whole)), Unknown: k == fleetapi.TimeLead && noTurns})
	}
	known := whole
	if since.After(whole.from) {
		at := since.UTC()
		out.RecordedFrom = &at
		known.from = later(whole.from, since)
		if known.from.After(whole.to) {
			known.from = whole.to
		}
		out.Parts = append(out.Parts, fleetapi.TimePart{Kind: fleetapi.TimeNotRecorded, Seconds: seconds(without(all, stretch{whole.from, known.from}))})
	}
	nobody := fleetapi.TimePart{Kind: fleetapi.TimeNobody, Unknown: noTurns}
	if !noTurns {
		nobody.Seconds = seconds(without(all, known))
	}
	out.Parts = append(out.Parts, nobody)
	if kept := now.Add(-f.cfg.Thresholds.RelayText); kept.After(whole.from) {
		if kept.After(whole.to) {
			kept = whole.to
		}
		kept = kept.UTC()
		out.AnswersFrom = &kept
	}

	slices.SortStableFunc(out.Waits, func(a, b fleetapi.TimeWait) int { return cmp.Compare(b.Seconds, a.Seconds) })
	out.Waits = out.Waits[:min(len(out.Waits), longestWaits)]
	return out, nil
}
