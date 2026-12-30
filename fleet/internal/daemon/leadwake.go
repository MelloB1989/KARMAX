package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A lead's inbox alone wakes nobody: what an agent reports, asks or is blocked on is told to the lead's session too.
const (
	leadBatch    = 20 * time.Second // what comes in this time is one message
	leadAgain    = 30 * time.Second // between tries of a lead that cannot be told
	leadTries    = 3                // of what may have arrived each time: then the operator is told instead
	leadOverdue  = 15 * time.Minute // then the operator is told once that the lead does not have it
	leadLook     = 2 * time.Second
	kindBlocked  = "blocked"
	leadLineMost = 200
	leadMostSaid = 20 // the lines of one message; the rest are counted
)

// leadMaybeAgain are the pauses after a send that ran out of time and may have arrived.
var leadMaybeAgain = [leadTries - 1]time.Duration{2 * time.Minute, 10 * time.Minute}

// errMayHave is a send to a lead that ran out of time after it may have arrived.
var errMayHave = errors.New("it may have arrived")

type leadWaitKey struct{}

// LeadWaits marks a wait as one of a project's lead: what it hands over, the lead's session is not told of again.
func LeadWaits(ctx context.Context, project string) context.Context {
	return context.WithValue(ctx, leadWaitKey{}, project)
}

// LeadWaiting is the project whose lead waits, "" for anyone else's wait.
func LeadWaiting(ctx context.Context) string {
	p, _ := ctx.Value(leadWaitKey{}).(string)
	return p
}

// handLead begins to give a lead's wait a message (ledger.HandLead). The function it returns says how that ended.
func (f *Fleet) handLead(project string, relay int64, task, reader string, met bool) (string, func(written bool), error) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	got, err := f.db.HandLead(project, relay, met, time.Now())
	if err != nil || got != ledger.LeadHanded {
		return got, nil, err
	}
	if f.proj.handing == nil {
		f.proj.handing = map[int64]int{}
	}
	f.proj.handing[relay]++
	return got, func(written bool) {
		f.proj.mu.Lock()
		defer f.proj.mu.Unlock()
		if f.proj.handing[relay]--; f.proj.handing[relay] <= 0 {
			delete(f.proj.handing, relay)
		}
		if written {
			f.logErr("ledger: what the lead of "+project+" was handed", f.db.LeadTook(relay, task, reader, time.Now()))
		} else {
			f.logErr("ledger: what the lead of "+project+" was not handed", f.db.LeadTookNot(relay))
		}
	}, nil
}

// sendingToLead records that a word is on its way to its lead's session; false when a wait has it or is given it.
func (f *Fleet) sendingToLead(m ledger.LeadMail, now time.Time) (bool, error) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	if f.proj.handing[m.Relay] > 0 {
		return false, nil
	}
	return f.db.SendingLeadMail(m.ID, now)
}

// leadMail is what a project's lead is to be told of a message: one to the lead, or one an agent files under a task of
// the project. A lead may know of a task there that others gave, not read it (leadOwns in the server): of that one it
// hears without the words. nil when there is no lead session to tell.
func (f *Fleet) leadMail(from, to, task, kind, text string, now time.Time) *ledger.LeadMail {
	project, err := f.leadProject(to)
	if err != nil {
		f.Log("ledger: whose lead %s is: %v", to, err)
		return nil
	}
	mine := project != ""
	if !mine {
		if _, ok := f.cfg.Worker(from); !ok || task == "" {
			return nil
		}
		if project, _ = f.db.TaskProject(task); project == "" {
			return nil
		}
		if t, err := f.db.Task(task); err != nil || t.Assigner == fleetdAgent { // a review's: the merge tells the lead
			return nil
		}
	}
	p := f.ledProject(project)
	if p == nil || from == leadOf(*p) {
		return nil
	}
	said := oneLine(firstLine(text, leadLineMost))
	if !mine {
		said = "(written to " + to + ")"
	}
	return &ledger.LeadMail{Project: p.ID, Own: mine, Task: task, Agent: from, Kind: kind, Line: said, At: now}
}

// ledProject is a project that is not closed and has a lead session, nil for any other.
func (f *Fleet) ledProject(id string) *ledger.Project {
	p, err := f.db.Project(id)
	if err != nil || p.State == ledger.ProjectClosed || p.Lead == "" || f.leadDesk() == nil {
		return nil
	}
	return p
}

// tellLeadOfBlock has the lead of a blocked plan task's project told of the block.
func (f *Fleet) tellLeadOfBlock(t *ledger.PlanTask, on string, b fleetapi.BlockRequest, now time.Time) {
	p := f.ledProject(t.Project)
	if p == nil {
		return
	}
	f.logErr("ledger: a block for the lead of "+p.ID, f.db.AddLeadMail(ledger.LeadMail{Project: p.ID, Task: t.Task, Agent: b.From, Kind: kindBlocked,
		Line: oneLine(firstLine(fmt.Sprintf("plan task %s waits on %s: %s", t.ID, on, f.redactSecrets(b.Reason)), leadLineMost)), At: now}))
}

// RunLeadWakes tells the leads what came for them until ctx ends.
func (f *Fleet) RunLeadWakes(ctx context.Context) {
	t := time.NewTicker(leadLook)
	defer t.Stop()
	for {
		f.wakeLeads(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// wakeLeads begins to tell each lead for which something is due: leadBatch after the oldest that is no progress note.
// Each project has its own pass, so a lead that cannot be reached holds up no other.
func (f *Fleet) wakeLeads(now time.Time) {
	f.proj.mu.Lock()
	busy := maps.Clone(f.proj.waking) // before the ledger is read: what a pass has on its way is not cut off
	f.proj.mu.Unlock()
	if f.alone() {
		f.logErr("ledger: words of questions that are over", f.db.DropOverMail(now))
	}
	all, err := f.db.UntoldLeads()
	if err != nil {
		f.Log("ledger: what the leads are to be told: %v", err)
		return
	}
	due := map[string][]ledger.LeadMail{}
	for _, m := range all {
		if now.Before(m.Again) { // its pause is its own: what is new does not wait for it
			continue
		}
		due[m.Project] = append(due[m.Project], m)
	}
	for project, ms := range due {
		i := slices.IndexFunc(ms, func(m ledger.LeadMail) bool { return m.Kind != ledger.KindProgress })
		if i < 0 || busy[project] || now.Sub(ms[i].At) < leadBatch {
			continue
		}
		f.proj.mu.Lock()
		wait := now.Before(f.proj.wakeAgain[project])
		if !wait {
			if f.proj.waking == nil {
				f.proj.waking, f.proj.wakeAgain = map[string]bool{}, map[string]time.Time{}
			}
			f.proj.waking[project] = true
		}
		f.proj.mu.Unlock()
		if wait {
			continue
		}
		done := func(again time.Time) {
			f.proj.mu.Lock()
			defer f.proj.mu.Unlock()
			delete(f.proj.waking, project)
			delete(f.proj.wakeAgain, project)
			if !again.IsZero() {
				f.proj.wakeAgain[project] = again
			}
		}
		if !f.goPass(&f.proj.wg, func(ctx context.Context) {
			began := time.Now()
			if pause := f.wakeLead(ctx, project, ms, now); pause == 0 {
				done(time.Time{})
			} else {
				done(now.Add(time.Since(began) + pause))
			}
		}) {
			done(time.Time{})
		}
	}
}

// wakeLead tells one project's lead ms, and returns after how long the project is to be tried again, 0 for not.
func (f *Fleet) wakeLead(ctx context.Context, project string, ms []ledger.LeadMail, now time.Time) time.Duration {
	began := time.Now()
	p, err := f.db.Project(project)
	if err != nil && !errors.Is(err, ledger.ErrNoProject) {
		f.Log("ledger: project %s: %v", project, err)
		return leadAgain
	}
	if err == nil { // those given up of which the operator is still to be told
		var over []ledger.LeadMail
		ms = slices.DeleteFunc(slices.Clone(ms), func(m ledger.LeadMail) bool {
			if m.Maybe >= leadTries {
				over = append(over, m)
			}
			return m.Maybe >= leadTries
		})
		f.giveUp(ctx, *p, over, now)
		if len(ms) == 0 {
			return 0
		}
	}
	if err != nil || p.State == ledger.ProjectClosed { // nobody works on it any more
		f.logErr("ledger: what the lead of "+project+" was to be told", f.db.LeadMailDropped(mailIDs(ms), now))
		return 0
	}
	i := slices.IndexFunc(ms, func(m ledger.LeadMail) bool { return m.Kind != ledger.KindProgress })
	if i < 0 || now.Sub(ms[i].At) < leadBatch {
		return 0
	}
	since := ms[i].At
	// From here on a wait of the lead hands none of them over: they are recorded as on their way first.
	var send []ledger.LeadMail
	for _, m := range ms {
		ok, err := f.sendingToLead(m, now)
		if err != nil {
			f.Log("ledger: what the lead of %s is to be told: %v", project, err)
			f.logErr("ledger", f.db.LeadMailUnsent(mailIDs(send)))
			return leadAgain
		}
		if ok {
			send = append(send, m)
		}
	}
	ids := mailIDs(send)
	if !slices.ContainsFunc(send, func(m ledger.LeadMail) bool { return m.Kind != ledger.KindProgress }) {
		f.logErr("ledger", f.db.LeadMailUnsent(ids)) // a wait took the rest: a progress note alone wakes nobody
		return 0
	}
	if d := f.leadDesk(); d == nil || p.Lead == "" {
		err = errors.New("it has no lead session")
	} else {
		sctx, cancel := context.WithTimeout(ctx, f.holdAfter)
		err = f.leadGets(sctx, d, *p, leadWord(*p, send, true))
		cancel()
		if errors.Is(err, agent.ErrOtherWords) { // one text no relay copies must not keep the others from the lead
			f.Log("tell lead %s: %v; telling it without the agents' words", leadOf(*p), err)
			sctx, cancel := context.WithTimeout(ctx, f.holdAfter)
			err = f.leadGets(sctx, d, *p, leadWord(*p, send, false))
			cancel()
		}
	}
	switch {
	case err == nil:
		f.logErr("ledger: what the lead of "+project+" was told", f.db.LeadHas(ids, now))
		return 0
	case lost(err): // it would go wrong the next time too
		f.Log("tell lead %s: %v; giving up", leadOf(*p), err)
		f.giveUp(ctx, *p, send, now)
		return 0
	case ctx.Err() != nil: // fleetd stops: it may have arrived, and the next one says so
		return leadAgain
	case errors.Is(err, errMayHave):
		f.Log("tell lead %s: %v", leadOf(*p), err)
		f.leadMayHave(ctx, *p, send, now, now.Add(time.Since(began)))
		return 0
	}
	f.Log("tell lead %s: %v; trying again", leadOf(*p), err)
	f.logErr("ledger", f.db.LeadMailUnsent(ids))
	if now.Sub(since) >= leadOverdue && !slices.ContainsFunc(send, func(m ledger.LeadMail) bool { return !m.Alerted.IsZero() }) {
		if f.alertOut(ctx, p.Lead, "overdue:"+p.ID, now, fmt.Sprintf("project %s: its lead has not had word from its agents for %s: %v. %d wait, and fleetd keeps trying. If the lead is gone: fleetctl project lead %s --restart",
			p.ID, Dur(now.Sub(since)), err, len(send), p.ID)) {
			f.logErr("ledger", f.db.LeadMailAlerted(ids, now))
		}
	}
	return leadAgain
}

// leadMayHave is what follows a send of ms that may have arrived, over at ended: each is tried again after a longer
// pause of its own, saying so, and after leadTries of them given up.
func (f *Fleet) leadMayHave(ctx context.Context, p ledger.Project, ms []ledger.LeadMail, now, ended time.Time) {
	var over []ledger.LeadMail
	for _, m := range ms {
		if m.Maybe+1 >= leadTries {
			over = append(over, m)
			continue
		}
		f.logErr("ledger", f.db.LeadMailMaybe(m.ID, m.Maybe+1, ended.Add(leadMaybeAgain[m.Maybe])))
	}
	f.giveUp(ctx, p, over, now)
}

// giveUp ends the tries of ms with a word to the operator. Until that is out they are kept, for another try of it.
func (f *Fleet) giveUp(ctx context.Context, p ledger.Project, ms []ledger.LeadMail, now time.Time) {
	if len(ms) == 0 {
		return
	}
	for _, m := range ms { // a fleetd that stops here tells the operator later
		f.logErr("ledger", f.db.LeadMailMaybe(m.ID, leadTries, now.Add(leadMaybeAgain[0])))
	}
	if f.alertOut(ctx, p.Lead, "unsure:"+p.ID, now, fmt.Sprintf("project %s: it is not known whether its lead was told of these, and fleetd does not try again: %s. They are in its inbox or under their tasks", p.ID, whose(ms))) {
		f.logErr("ledger: what the lead of "+p.ID+" was told", f.db.LeadMailDropped(mailIDs(ms), now))
	}
}

func mailIDs(ms []ledger.LeadMail) []int64 {
	ids := make([]int64, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
	}
	return ids
}

// whose names the agents and tasks of ms.
func whose(ms []ledger.LeadMail) string {
	var l []string
	for _, m := range ms[:min(len(ms), leadMostSaid)] {
		l = append(l, oneLine(fmt.Sprintf("%s of %s on task %s", m.Kind, m.Agent, firstNonEmpty(m.Task, "none"))))
	}
	if n := len(ms) - len(l); n > 0 {
		l = append(l, fmt.Sprintf("%d more", n))
	}
	return strings.Join(l, ", ")
}

// leadWord is what a lead's session is told: one line for each, and how to read them whole. What an agent wrote stands
// in quotes on fleetd's own line, with whatever would end the line or not show written out; without words it is left out.
func leadWord(p ledger.Project, ms []ledger.LeadMail, words bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Word from the agents of project %s:", p.ID)
	if slices.ContainsFunc(ms, func(m ledger.LeadMail) bool { return !m.Sending.IsZero() || m.Maybe > 0 }) {
		b.WriteString(" (you may have it already: fleetd does not know whether it got through before)")
	}
	first := int64(0)
	for i, m := range ms {
		if i < leadMostSaid {
			on := ""
			if m.Task != "" {
				on = " on task " + m.Task
			}
			b.WriteString("\n- " + oneLine(fmt.Sprintf("%s, %s%s, %s", m.Agent, m.Kind, on, m.At.UTC().Format("15:04 UTC"))))
			if words {
				b.WriteString(": " + strconv.Quote(m.Line))
			}
			if m.Own && m.Kind == ledger.KindQuestion && m.Task != "" {
				fmt.Fprintf(&b, "\n  answer: fleetctl answer %s \"<text>\"", m.Task)
			}
		}
		if m.Own && (first == 0 || m.Relay < first) {
			first = m.Relay
		}
	}
	if n := len(ms) - leadMostSaid; n > 0 {
		fmt.Fprintf(&b, "\n- and %d more", n)
	}
	if first != 0 {
		fmt.Fprintf(&b, "\n\nThe whole text: fleetctl inbox --as %s --after %d", leadOf(p), first-1)
	}
	return b.String()
}
