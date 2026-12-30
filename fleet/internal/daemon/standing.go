package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// Where an idle agent's open task stands, and what fleetd does about it by
// itself: a task reported done is closed after tasks.close_reported_after, and
// whoever should answer one that asks is reminded.

const (
	// startGrace is how long an agent may be idle after a message, or a note of
	// its own, before it counts as having stopped without a report.
	startGrace = 2 * time.Minute
	// closeRetry is how long after work that did not come back from the agent's
	// host a close is tried again.
	closeRetry = 10 * time.Minute
	// closesPerTick is how many finished tasks one look closes at most.
	closesPerTick = 5
	// saidStanding marks in the ledger that the operators were told once that
	// finished tasks close by themselves.
	saidStanding = "finished tasks close by themselves"
)

// standState is what the looks at the open tasks remember.
type standState struct {
	mu sync.Mutex
	// since is this fleetd's first look: no time counts from before it.
	since time.Time
	// open is why a task reported done was not closed at the last look, and
	// retry when one whose work did not come back is tried again.
	open  map[string]ledger.Kept
	retry map[string]time.Time
	// reopening is the workers whose session is being replaced by the one of a
	// task that is opened again, and turns the follow-ups to a task, in the order
	// they came: the first is on its way (reopen_task.go).
	reopening map[string]string
	turns     map[string][]chan struct{}
	// sender is who sent the follow-up to a task whose turn it is, and toLeads
	// what settleTasks has to say to leads at the first look.
	sender  map[string]string
	toLeads []ledger.Relay

	// following counts the follow-ups on their way to a task: it is not closed
	// under them. closing guards it, and is held over a close; it is taken
	// before an agent's lock, and never with mu.
	closing   sync.Mutex
	following map[string]int
}

// standing is where the open task of an idle agent stands.
type standing struct {
	ledger.Standing
	task *ledger.Task
	why  string // fleetapi.Wait*
	at   time.Time
	// done: the report says all is done and nothing is needed. In doubt it is not.
	done bool
	// quiet is since when nothing has happened on the task.
	quiet time.Time
}

// standingOf reads where worker's open task stands; nil when it has none, or
// was given something so lately that it may be about to begin.
func (f *Fleet) standingOf(worker string, st reconcile.State, now time.Time) *standing {
	if st.Task == "" || st.Done {
		return nil
	}
	t, err := f.db.Task(st.Task)
	if err != nil || !t.Closed.IsZero() || t.Agent != worker {
		return nil
	}
	ls, err := f.db.Standing(t.ID, worker)
	if err != nil {
		f.Log("ledger: standing of %s: %v", t.ID, err)
		return nil
	}
	s := &standing{Standing: ls, task: t}
	silent := func(since time.Time) *standing {
		if since = later(since, st.LastBusy); now.Sub(since) < startGrace {
			return nil
		}
		s.why, s.at, s.quiet = fleetapi.WaitSilent, since, since
		return s
	}
	for _, r := range slices.Backward(ls.After) {
		if !f.instructs(t, r) {
			continue
		}
		if !r.Delivered {
			return nil // it is still on its way
		}
		return silent(relayAt(r))
	}
	if ls.Last == nil {
		return silent(t.Assigned)
	}
	s.at = relayAt(*ls.Last)
	s.quiet = later(later(s.at, st.LastBusy), st.AttachedAt)
	for _, r := range ls.After {
		s.quiet = later(s.quiet, relayAt(r))
	}
	switch ls.Last.Kind {
	case ledger.KindQuestion:
		s.why = fleetapi.WaitAsks
	case ledger.KindReport:
		needs, done := readReport(ls.Last.Text)
		s.why, s.done = fleetapi.WaitReported, done
		if needs {
			s.why = fleetapi.WaitAsks
		}
	default:
		return silent(s.at)
	}
	return s
}

// instructs says a message to a task's agent is one it owes an answer to: on
// the task, or from whoever gave it, the operator or the orchestrator. Another
// agent's is a word between peers.
func (f *Fleet) instructs(t *ledger.Task, r ledger.Relay) bool {
	return r.Task == t.ID || r.From == t.Assigner || r.From == ledger.Operator || r.From == f.cfg.Orchestrator.Name
}

func relayAt(r ledger.Relay) time.Time { return later(r.At, r.DeliveredAt) }

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

var (
	needsLine = regexp.MustCompile(`(?i)^needs\s*:\s*(.*)$`)
	stopWord  = regexp.MustCompile(`(?i)^(too-big|needs-confirm|ambiguous|regressed|blocked)\.`)
)

// readReport is what a report's text says of itself, in the fleet's report
// format: that it needs something, or that all is done and nothing is needed.
// Text that says neither, or both, is not done.
func readReport(text string) (needs, done bool) {
	var none, unsure bool
	first, last := "", ""
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, syncNotePrefix) {
			continue // fleetd's own, under the report
		}
		line = strings.TrimSpace(strings.NewReplacer("*", "", "`", "").Replace(line))
		line = strings.TrimSpace(strings.TrimLeft(line, "->• "))
		if line == "" {
			continue
		}
		first, last = cmp.Or(first, line), line
		m := needsLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch what := strings.ToLower(strings.TrimRight(strings.TrimSpace(m[1]), ".!")); {
		case slices.Contains([]string{"none", "nothing", "no", "n/a", "-", "—"}, what):
			none = true
		case what == "" || strings.HasPrefix(what, "none") || strings.HasPrefix(what, "nothing"):
			unsure = true
		default:
			needs = true
		}
	}
	if needs = needs || stopWord.MatchString(first); needs {
		return true, false
	}
	ends := strings.EqualFold(strings.TrimRight(last, ".!"), "done")
	return false, (none || ends) && !unsure && !strings.HasSuffix(last, "?")
}

// toGiver says a message went to whoever gave the task, or to the person whose
// session did.
func toGiver(t *ledger.Task, m *ledger.Relay) bool {
	return m.To == t.Assigner || ledger.IsPerson(m.To) && ledger.OwnedBy(t.Assigner, ledger.OwnerOf(m.To))
}

// asked is who an agent's last word went to: the one it waits for.
func (s *standing) asked() string {
	if toGiver(s.task, s.Last) {
		return s.task.Assigner
	}
	return s.Last.To
}

// reader is what a name may know of why an agent waits (fleetapi.Waits.For):
// the operator's side everything, a guest what is their own.
func (f *Fleet) reader(name string) fleetapi.WaitsReader {
	return fleetapi.WaitsReader{All: !f.guest(name), Task: true, Own: func(who string) bool { return ledger.OwnedBy(who, ledger.OwnerOf(name)) }}
}

// waits is a standing for people and clients: what the task's giver may know
// of it.
func (f *Fleet) waits(s *standing) *fleetapi.Waits {
	if s == nil {
		return nil
	}
	return f.waitsOf(s).For(f.reader(s.task.Assigner))
}

// waitsOf is all there is to know of a standing. Nobody is given it but as
// fleetapi.Waits.For cuts it.
func (f *Fleet) waitsOf(s *standing) *fleetapi.Waits {
	w := &fleetapi.Waits{Why: s.why, Since: s.at.UTC()}
	switch {
	case s.why == fleetapi.WaitSilent:
		w.Text = "stopped without a report"
	case s.why == fleetapi.WaitAsks:
		w.Of = s.asked()
		w.Text = "asks " + w.Of
		if w.Of == ledger.Operator {
			w.Text = "asks you"
		}
	case !s.done:
		w.Text = "reported, but does not say it is done"
	default:
		w.Text = "done, report not closed yet"
		f.stand.mu.Lock()
		defer f.stand.mu.Unlock()
		open := f.stand.open[s.task.ID]
		if w.Open, w.OpenBare = open.Why, open.Bare; w.Open == "" && f.cfg.Tasks.CloseAfter() > 0 && !f.stand.since.IsZero() {
			w.Closes = later(s.quiet, f.stand.since).Add(f.cfg.Tasks.CloseAfter()).UTC()
		}
	}
	return w
}

// tendStanding looks at the open task of each idle agent: it closes what was
// reported done long enough ago, and reminds of what waits for an answer.
func (f *Fleet) tendStanding(ctx context.Context, now time.Time) {
	after := f.cfg.Tasks.CloseAfter()
	if after <= 0 {
		return
	}
	f.stand.mu.Lock()
	first := f.stand.since.IsZero()
	if first {
		f.stand.since = now
	}
	since, toLeads := f.stand.since, f.stand.toLeads
	f.stand.toLeads = nil
	f.stand.mu.Unlock()
	for _, r := range toLeads {
		f.logErr("telling "+r.To, f.sendReminder(ctx, r.To, r.Text, now))
	}
	if first {
		f.sayTasksClose(ctx, after, now)
	}
	closed := 0
	open := map[string]ledger.Kept{}
	for _, name := range f.cfg.WorkerNames() {
		st := f.State(name)
		if !f.standsStill(st, now) {
			continue
		}
		s := f.standingOf(name, st, now)
		if s == nil || s.task.Assigner == fleetdAgent { // a review's: merges.go closes it
			continue
		}
		due := !now.Before(later(s.quiet, since).Add(after))
		switch {
		case s.why == fleetapi.WaitAsks:
			f.remind(ctx, name, s, later(s.at, since), after, now)
		case s.done:
			why, did := f.closeStanding(ctx, name, s, due && closed < closesPerTick, now)
			if did {
				closed++
			}
			if why.Why != "" {
				open[s.task.ID] = why
			}
		}
	}
	f.stand.mu.Lock()
	f.stand.open = open
	for task := range f.stand.retry {
		if open[task].Why == "" {
			delete(f.stand.retry, task)
		}
	}
	f.stand.mu.Unlock()
}

// standsStill says an agent was seen idle on its task at the last tick, with
// no turn open and nobody at its pane.
func (f *Fleet) standsStill(st reconcile.State, now time.Time) bool {
	return st.Phase == reconcile.Waiting && st.Task != "" && !st.Done && !st.TurnOpen && st.APIError == "" &&
		st.UnreachableSince.IsZero() && now.Sub(st.RecordedAt) <= 3*f.cfg.Thresholds.Tick &&
		st.Taken == "" && st.DraftSince.IsZero() && (st.AttachedAt.IsZero() || st.AttachedAt.Before(st.RecordedAt))
}

// sayTasksClose tells the operators, once in a ledger's life, that finished
// tasks close by themselves, at the first start that finds some: a fleet that
// was just updated can have many old ones.
func (f *Fleet) sayTasksClose(ctx context.Context, after time.Duration, now time.Time) {
	if said, err := f.db.SaidOnce(saidStanding); err != nil || said {
		f.logErr("said once", err)
		return
	}
	n := 0
	for _, name := range f.cfg.WorkerNames() {
		if s := f.standingOf(name, f.State(name), now); s != nil && s.why == fleetapi.WaitReported && s.done && s.task.Assigner != fleetdAgent {
			n++
		}
	}
	if n == 0 {
		return
	}
	what := fmt.Sprintf("%d finished tasks close", n)
	if n == 1 {
		what = "1 finished task closes"
	}
	f.alert(ctx, "", fmt.Sprintf("%s in %s, at most %d at a time, and from now on every task does, %s after its final report. To keep one open, send its agent a follow-up: fleetctl followup <task> \"<text>\", which also opens a closed one again. To switch it off, set tasks: {close_reported_after: 0} in fleet.yaml.",
		what, Dur(after), closesPerTick, Dur(after)))
	f.logErr("said once", f.db.MarkSaid(saidStanding, now))
}

// closeStanding closes a task reported done once it is due, and says whether
// it did. It returns why it stays open, nothing when it is only not due yet.
func (f *Fleet) closeStanding(ctx context.Context, name string, s *standing, due bool, now time.Time) (ledger.Kept, bool) {
	kept := func(why, bare string) (ledger.Kept, bool) { return ledger.Kept{Why: why, Bare: bare}, false }
	unread := func(err error) (ledger.Kept, bool) {
		return kept("the ledger: "+err.Error(), "the fleet's ledger cannot be read now")
	}
	t, last := s.task, s.Last
	switch {
	case !toGiver(t, last):
		return kept("its report went to "+last.To+", not to "+t.Assigner, "its report went to somebody else")
	case !last.Delivered:
		return kept("its report has not reached "+t.Assigner+" yet", "its report is still on its way")
	}
	if why, err := f.db.TaskKeptOpen(t.ID, name); err != nil {
		return unread(err)
	} else if why.Why != "" {
		return why, false
	}
	if pt, err := f.db.PlanTaskOf(t.ID); err != nil {
		return unread(err)
	} else if pt != nil && pt.Task == t.ID && pt.State == ledger.PlanBlocked {
		return kept("its plan task is blocked", "its plan task is blocked")
	}
	f.askMu.Lock()
	_, blocked := f.asks[t.ID]
	f.askMu.Unlock()
	if blocked {
		return kept("it asks something", "it asks something")
	}
	if !due {
		return ledger.Kept{}, false
	}
	if read, err := f.leadHasRead(s); err != nil {
		return kept("its lead cannot be looked at: "+err.Error(), "its lead has not read the report yet")
	} else if !read {
		return kept(t.Assigner+" has neither read the report (fleetctl result "+t.ID+") nor acted on it", "its lead has not read the report yet")
	}
	f.stand.mu.Lock()
	wait, why := f.stand.retry[t.ID], f.stand.open[t.ID]
	f.stand.mu.Unlock()
	if now.Before(wait) {
		return why, false
	}
	if why := f.stillAway(ctx, name, s); why != "" {
		f.stand.mu.Lock()
		if f.stand.retry == nil {
			f.stand.retry = map[string]time.Time{}
		}
		f.stand.retry[t.ID] = now.Add(closeRetry)
		f.stand.mu.Unlock()
		return kept(why, "its work is not all in the fleet's repository yet")
	}
	if f.beforeStandingClose != nil {
		f.beforeStandingClose()
	}
	return ledger.Kept{}, f.closeReported(name, s, now)
}

// resultCursor is the reader under which the ledger keeps what of a task a project's lead has read back (LeadRead).
func resultCursor(project string) string { return "result:" + project }

// LeadRead records that a project's lead read a task back (fleetctl result), with these reports.
func (f *Fleet) LeadRead(project, task string, reports []ledger.Relay) {
	if len(reports) > 0 {
		f.logErr("ledger: what the lead of "+project+" read", f.db.SetCursor(task, resultCursor(project), reports[len(reports)-1].ID))
	}
}

// leadHasRead says that a project's lead who gave the task has dealt with the report: it read the task back since, or
// had its branch merged. That its session was told of the report, or that it wrote something, does not show that. A
// follow-up needs no look here: the report is no longer the last word then. Anybody else's report was theirs once it
// was handed over.
func (f *Fleet) leadHasRead(s *standing) (bool, error) {
	p, err := f.leadProject(s.task.Assigner)
	if err != nil || p == "" {
		return err == nil, err
	}
	if seen, err := f.db.Cursor(s.task.ID, resultCursor(p)); err != nil || seen >= s.Last.ID {
		return err == nil, err
	}
	ms, err := f.db.Merges(p, false)
	return err == nil && mergedSince(ms, s.task.ID, s.Last.At), err
}

func mergedSince(ms []ledger.Merge, task string, at time.Time) bool {
	return slices.ContainsFunc(ms, func(m ledger.Merge) bool {
		return m.Task == task && m.State == ledger.MergeMerged && !m.Merged.Before(at)
	})
}

// stillAway brings what a task's agent left on its host into canonical, as
// done does, and says what of it is not there; "" when all is.
func (f *Fleet) stillAway(ctx context.Context, name string, s *standing) string {
	branches := branchesIn(s.Last.Text, name)
	if s.task.Branch != "" {
		branches = append(branches, s.task.Branch)
	}
	for _, n := range f.syncBack(ctx, name, s.task.ID, branches...) {
		if strings.Contains(n, "not in canonical") || strings.Contains(n, "failed") {
			return oneLine(n)
		}
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	if w := f.links.backs[name+" "+s.task.ID]; w != nil {
		return "its work on " + w.what() + " is not in canonical yet"
	}
	return ""
}

// closeReported closes a task as done does, unless something came in since it
// was looked at. Its giver finds one line in the thread, and is not woken.
func (f *Fleet) closeReported(name string, s *standing, now time.Time) bool {
	t := s.task
	f.stand.closing.Lock()
	defer f.stand.closing.Unlock()
	if f.stand.following[t.ID] > 0 {
		return false
	}
	f.locks[name].Lock()
	defer f.locks[name].Unlock()
	st := f.State(name)
	if st.Task != t.ID || !f.standsStill(st, now) {
		return false
	}
	line := ledger.Relay{From: fleetdAgent, To: t.Assigner, Task: t.ID, Kind: ledger.KindProgress, At: now, Delivered: true,
		Text: fmt.Sprintf("closed by itself: reported done %s ago, and nothing since. fleetctl followup %s \"<text>\" opens it again.", Dur(now.Sub(s.at)), t.ID)}
	// A project's lead reads the threads of its tasks, whoever gave them.
	if project, _ := f.db.TaskProject(t.ID); project == "" && f.namesSecrets(t.Assigner) {
		if names, err := f.db.EndingGrants(t.ID, now); err != nil {
			f.Log("ledger: grants of %s: %v", t.ID, err)
		} else if names != "" {
			line.Text += " Its secret grants ended with it: " + names + "."
		}
	}
	ok, err := f.db.CloseReported(t.ID, name, s.Seen, line, now)
	if err != nil {
		f.Log("ledger: close reported %s: %v", t.ID, err)
	}
	if err != nil || !ok {
		return false
	}
	f.setState(asDone(st, now)) // a stop before it: settleTasks
	f.event(name, "fleet.done", st.SessionID, map[string]string{"task": t.ID, "outcome": "done", "by": fleetdAgent})
	f.planTaskClosed(t.ID, "done", now) // projects.go
	if f.soonEvery > 0 {
		go f.rotateSoon(name)
	}
	return true
}

// remind tells whom a task's agent asked, once, that it waits for an answer,
// and, as long again without one, the orchestrator, once. That is who gave the
// task, unless its last word went to somebody else: then the giver is not told
// of it. A guest's question is theirs alone. What escalate tells of a question
// (ask.go) is not told again.
func (f *Fleet) remind(ctx context.Context, name string, s *standing, asked time.Time, after time.Duration, now time.Time) {
	t, q, orch := s.task, s.Last, f.cfg.Orchestrator.Name
	up := !s.Reminded.IsZero()
	question := q.Kind == ledger.KindQuestion
	whom := s.asked()
	to, skip := whom, question && f.guest(whom)
	if up {
		to, asked = orch, s.Reminded
		skip = orch == "" || orch == whom || f.guest(whom) || f.guest(t.Assigner) || question && (!f.AgentQuestionsToPeople() || f.escalates(t.Assigner))
	}
	w := f.waitsOf(s).For(f.reader(to))
	skip = skip || w.Of == "" // not theirs to know
	if !s.RemindedUp.IsZero() || now.Before(asked.Add(after)) {
		return
	}
	if id, err := f.leadProject(to); err != nil || id != "" && f.cfg.Tasks.RemindsLeads() {
		f.logErr("ledger", err)
		return // a lead is told while it stands idle, with all else that waits for it (leadidle.go)
	}
	if !skip {
		how := fmt.Sprintf("fleetctl followup %s \"<text>\"", t.ID)
		if question {
			how = fmt.Sprintf("fleetctl answer %s \"<text>\"", t.ID)
			ctx = aboutQuestion(ctx, q.ID)
		}
		text := fmt.Sprintf("Task %s: %s has waited %s for an answer from %s. It wrote: %s\n\nAnswer with: %s, or close the task with: fleetctl done --task %s",
			t.ID, name, Dur(now.Sub(s.at)), w.Of, clip(q.Text, 600), how, t.ID)
		if err := f.sendReminder(ctx, to, text, now); err != nil {
			f.Log("remind %s of %s: %v; trying again next tick", to, t.ID, err)
			return
		}
		f.event(name, "fleet.remind", "", map[string]string{"task": t.ID, "to": to})
	}
	if err := f.db.MarkReminded(q.ID, up, now); err != nil {
		f.Log("ledger: mark reminded: %v", err)
	}
}

// sendReminder sends a reminder under no task, so that it is no answer there. A
// lead is told in its session: its inbox alone would not reach it.
func (f *Fleet) sendReminder(ctx context.Context, to, text string, now time.Time) error {
	if id, err := f.leadProject(to); err != nil {
		return err
	} else if id != "" {
		if p, err := f.db.Project(id); err == nil {
			f.tellLead(ctx, *p, text, now)
			return nil
		}
	}
	err := f.deliverMsg(ctx, fleetdAgent, to, text, noTask, ledger.KindProgress, now, true)
	var held *Held
	if errors.As(err, &held) || lost(err) {
		return nil // it goes out later, or may have arrived: never twice
	}
	return err
}

// followStart keeps a task from being closed under a follow-up; call the
// function it returns once the follow-up is on the ledger.
func (f *Fleet) followStart(task string) func() {
	f.stand.closing.Lock()
	defer f.stand.closing.Unlock()
	if f.stand.following == nil {
		f.stand.following = map[string]int{}
	}
	f.stand.following[task]++
	return func() {
		f.stand.closing.Lock()
		defer f.stand.closing.Unlock()
		if f.stand.following[task]--; f.stand.following[task] <= 0 {
			delete(f.stand.following, task)
		}
	}
}
