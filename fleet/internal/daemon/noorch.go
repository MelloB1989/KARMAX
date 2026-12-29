package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A fleet without an orchestrator (orchestrator.none): what an agent asks stays with whoever gave the work. When that is
// gone the project's lead has it, and without one it is a request to the operators, which the server makes
// (QuestionsForPeople).

const (
	// pressEvery is how often whoever is to decide a question is told again after the first time, pressMost how often.
	pressEvery = time.Hour
	pressMost  = 6
	// seenEvery is how often a wait that goes on is recorded as a sign of its session.
	seenEvery = time.Minute

	nobodyElse = "nobody else will answer this: decide it, or ask a person by a request"
)

// errNoOrchestrator is what is refused as only an orchestrator could do it.
var errNoOrchestrator = fmt.Errorf("%w: this fleet has no orchestrator (orchestrator.none): write to whoever gave you the work (fleetctl ask)", ErrBadInput)

// alone says that the questions of agents have no orchestrator to go to, nor people (notifications.agent_questions).
func (f *Fleet) alone() bool { return f.cfg.Orchestrator.None && !f.AgentQuestionsToPeople() }

// toNobody says that a message is for an orchestrator that this fleet does not have: by its default name too, which
// older briefs give and which may have an inbox that nobody reads. What an agent writes to it on a task of its is kept
// under the task.
func (f *Fleet) toNobody(from, to string, now time.Time) bool {
	if !f.cfg.Orchestrator.None || to != "" && to != config.DefaultOrchestrator {
		return false
	}
	if _, ok := f.cfg.Worker(from); ok && to != "" {
		if t, err := f.db.Task(f.reportTask(from, now)); err == nil && t != nil && t.Assigner == to {
			return false
		}
	}
	return true
}

// HandedToLead says that a project's lead was told of an open question on a task that somebody else gave, who is gone:
// it may answer it.
func (f *Fleet) HandedToLead(project, task string) bool {
	if p, ok := f.db.TaskProject(task); !ok || p != project || !f.alone() {
		return false
	}
	qs, err := f.db.LoneQuestions()
	f.logErr("unanswered questions", err)
	return slices.ContainsFunc(qs, func(q ledger.LoneQuestion) bool { return q.Task == task && !q.Handed.IsZero() })
}

// fullTokenName is who acts with the full token and gives no name: the orchestrator, where there is one.
func (f *Fleet) fullTokenName() string {
	if f.cfg.Orchestrator.None {
		return "full token"
	}
	return f.cfg.Orchestrator.Name
}

// deskSessions looks at the desk once, when it is first asked, for one pass over the questions.
type deskSessions func() []fleetapi.DeskSession

func (f *Fleet) lookAtDesk(ctx context.Context) deskSessions {
	var l []fleetapi.DeskSession
	looked := false
	return func() []fleetapi.DeskSession {
		if d := f.leadDesk(); !looked && d != nil {
			lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			got, err := d.List(lctx, 0)
			f.logErr("the desk's sessions", err)
			l = got.Sessions
		}
		looked = true
		return l
	}
}

// giver says of whoever gave a question's task whether they can be told of it, and whether they are gone, so that
// somebody else has to be. A session that is away can be told all the same: its inbox keeps it.
func (f *Fleet) giver(q ledger.LoneQuestion, desk deskSessions, now time.Time) (told, gone bool, err error) {
	by, window := firstNonEmpty(q.Assigner, ledger.Operator), f.cfg.Thresholds.QuestionEscalate
	if by == fleetdAgent || by == config.DefaultOrchestrator || ledger.IsPerson(by) && !strings.Contains(by, "/") {
		return false, true, nil // no session is behind it
	}
	if project, err := f.leadProject(by); err != nil {
		return false, false, err
	} else if project != "" {
		there := f.ledProject(project) != nil
		return there, !there, nil
	}
	if _, worker := f.cfg.Worker(by); worker {
		t, err := f.db.Task(q.Task)
		if err != nil {
			return false, false, err
		}
		ended, err := f.db.SessionEndedSince(by, t.Assigned)
		if err != nil {
			return false, false, err
		}
		gone := ended || f.unable(by) != nil && now.Sub(q.At) >= window
		return !gone, gone, nil
	}
	for _, s := range desk() {
		if s.Name == by || s.Claude != "" && "cc-"+shortSession(s.Claude) == by {
			return true, !s.Running && !s.Unseen, nil
		}
	}
	seen, err := f.db.SessionSeen(by, q.ID)
	if err != nil {
		return false, false, err
	}
	if seen.Before(q.At) {
		seen = q.At
	}
	return true, now.Sub(seen) >= window, nil
}

// shortSession is a Claude Code session's id as fleetctl names the session (sessionName there).
func shortSession(id string) string {
	id = strings.ReplaceAll(strings.ToLower(id), "-", "")
	return id[:min(len(id), 8)]
}

// leadFor is the lead that has a question in the place of whoever gave its task, "" for none.
func (f *Fleet) leadFor(task string) string {
	id, ok := f.db.TaskProject(task)
	if !ok || id == "" {
		return ""
	}
	if p := f.ledProject(id); p != nil {
		return leadOf(*p)
	}
	return ""
}

// leadMailOf is leadMail, but for a question told again to whoever gave a task: that is no news for the project's lead,
// which is told itself when they are gone.
func (f *Fleet) leadMailOf(ctx context.Context, from, to, task, kind, text string, now time.Time) *ledger.LeadMail {
	m := f.leadMail(from, to, task, kind, text, now)
	if m != nil && !m.Own && aboutOf(ctx) != 0 && f.alone() {
		return nil
	}
	return m
}

// leads says that a name is the lead of a project now: it can be told of a question before it has given any task.
func (f *Fleet) leads(name string) bool {
	project, err := f.leadProject(name)
	return err == nil && project != "" && f.ledProject(project) != nil
}

// askGivers is escalate for a fleet without an orchestrator.
func (f *Fleet) askGivers(ctx context.Context, now time.Time) {
	qs, err := f.db.LoneQuestions()
	if err != nil {
		f.Log("ledger: unanswered questions: %v", err)
		return
	}
	desk := f.lookAtDesk(ctx)
	for _, q := range qs {
		if ctx.Err() != nil {
			return
		}
		if f.lent(q.Question) {
			if !q.Held && !q.Old && (f.cfg.Tasks.CloseAfter() <= 0 || ledger.OwnedBy(q.To, ledger.OwnerOf(q.Assigner))) {
				f.retell(ctx, q.Question, f.cfg.Thresholds.QuestionEscalate, now)
			}
			continue
		}
		f.askGiver(ctx, q, desk, now)
	}
}

// pressDue says that whoever is to decide a question is to be told now that nobody else will: at the end of the window
// and each pressEvery after it. What fell due while fleetd was away is told once.
func pressDue(q ledger.LoneQuestion, window time.Duration, now time.Time) bool {
	over := now.Sub(q.At) - window
	if over < 0 {
		return false
	}
	n := min(over/pressEvery, pressMost)
	return q.Pressed.Before(q.At.Add(window + n*pressEvery))
}

func (f *Fleet) askGiver(ctx context.Context, q ledger.LoneQuestion, desk deskSessions, now time.Time) {
	window, age := f.cfg.Thresholds.QuestionEscalate, now.Sub(q.At)
	by := firstNonEmpty(q.Assigner, ledger.Operator)
	if age >= window && q.Carried.IsZero() && q.Escalated.IsZero() && !q.Old {
		f.carryOn(ctx, q.Question, now)
	}
	told, gone, err := f.giver(q, desk, now)
	if err != nil {
		f.Log("question %d of %s: who gave the task: %v; trying again next tick", q.ID, q.Task, err)
		return
	}
	lead := ""
	if gone {
		lead = f.leadFor(q.Task)
	}
	press := pressDue(q, window, now)
	last := func() (text, line string) {
		return "Task " + q.Task + ": " + nobodyElse + ".\n\n" + stillWaits(q.Question, now), nobodyElse + ": "
	}
	if lead != "" && (press || q.Handed.IsZero()) {
		text, line := stillWaits(q.Question, now), "still waits for an answer: "
		if age >= window {
			text, line = last()
		}
		text += fmt.Sprintf("\n\nYou have it as the project's lead: %s, who gave the task, is not there.", by)
		if !f.tellOf(ctx, q.Question, lead, text, line, now) {
			return
		}
		f.logErr("ledger: mark handed", f.db.MarkHanded(q.ID, now))
	}
	switch {
	case press:
		if told {
			text, line := last()
			if gone { // somebody else has it too
				text, line = stillWaits(q.Question, now), "still waits for your answer: "
			}
			if !f.tellOf(ctx, q.Question, by, text, line, now) {
				return
			}
		}
		if told || lead != "" {
			f.logErr("ledger: mark pressed", f.db.MarkPressed(q.ID, now))
		}
	case told && age < window && !q.Held && q.Retold.IsZero() && (age >= window/2 || ledger.IsPerson(q.To) && !strings.EqualFold(q.To, by)):
		f.tellAgain(ctx, q.Question, by, now)
	}
}

// carryOn tells an agent that nobody has answered its question in time: as the end of its ask when it is blocked on it,
// else as a message. The question stays open.
func (f *Fleet) carryOn(ctx context.Context, q ledger.Question, now time.Time) {
	if _, ok := f.cfg.Worker(q.Agent); ok && f.State(q.Agent).Task == q.Task { // else there is nobody to tell
		text := fmt.Sprintf("[fleetd] Nobody has answered your question on task %s yet (asked %s ago). Do not wait for it: go on by your own best judgement, and say in your report what you assumed. An answer that comes later reaches you as a message.",
			q.Task, Dur(now.Sub(q.At)))
		if !f.endAsk(q, text) {
			var held *Held
			if err := f.send(ctx, fleetdAgent, q.Agent, own(text), noTask, now); err != nil && !errors.As(err, &held) && !lost(err) {
				f.Log("tell %s to go on without an answer: %v; trying again next tick", q.Agent, err)
				return
			}
		}
		f.event(q.Agent, "fleet.carry_on", "", map[string]string{"task": q.Task})
	}
	f.logErr("ledger: mark carried", f.db.MarkCarried(q.ID, now))
}

// endAsk ends the ask that is blocked on this question, with text for its output; false when none is.
func (f *Fleet) endAsk(q ledger.Question, text string) bool {
	f.askMu.Lock()
	defer f.askMu.Unlock()
	a := f.asks[q.Task]
	if a == nil || a.done {
		return false
	}
	qs, err := f.db.LoneQuestions() // not OpenQuestion: that finds the copy that whoever gave the task was told again with
	if err != nil || slices.ContainsFunc(qs, func(o ledger.LoneQuestion) bool { return o.Task == q.Task && o.ID > q.ID }) {
		return false // it is blocked on a later one
	}
	a.done = true
	a.ch <- text
	return true
}

// NoOrchestrator is orchestrator.none.
func (f *Fleet) NoOrchestrator() bool { return f.cfg.Orchestrator.None }

// QuestionsForPeople are the questions that no session is left for: whoever gave the task is gone, and no project's lead
// has it. open has the ids of all that are not answered.
func (f *Fleet) QuestionsForPeople(ctx context.Context, now time.Time) (ask []ledger.Question, open map[int64]bool, err error) {
	open = map[int64]bool{}
	if !f.alone() {
		return nil, open, nil
	}
	qs, err := f.db.LoneQuestions()
	if err != nil {
		return nil, nil, err
	}
	desk := f.lookAtDesk(ctx)
	for _, q := range qs {
		open[q.ID] = true
		if q.Old || f.lent(q.Question) || now.Sub(q.At) < f.cfg.Thresholds.QuestionEscalate || f.leadFor(q.Task) != "" {
			continue
		}
		if _, gone, err := f.giver(q, desk, now); err != nil {
			return nil, nil, err
		} else if gone {
			ask = append(ask, q.Question)
		}
	}
	return ask, open, nil
}

// AnswerFor brings an agent what a person answered to the request about its question, unless somebody was faster.
func (f *Fleet) AnswerFor(ctx context.Context, question int64, by, text string, now time.Time) error {
	qs, err := f.db.LoneQuestions()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(qs, func(q ledger.LoneQuestion) bool { return q.ID == question })
	if i < 0 {
		return nil
	}
	var held *Held
	if _, err = f.Answer(ctx, qs[i].Task, by, text, now); errors.As(err, &held) {
		return nil
	}
	return err
}

// sees records a sign of a session, for a fleet that has to know whether whoever gave a task is there.
func (f *Fleet) sees(name string) {
	if name != "" && f.cfg.Orchestrator.None {
		f.logErr("ledger: a sign of "+name, f.db.SawSession(name, time.Now()))
	}
}

// waiter is whose sign a wait on a task is: its reader's, else that of whoever gave the task.
func (f *Fleet) waiter(task, reader string) string {
	if reader != "" || task == "" {
		return reader
	}
	t, err := f.db.Task(task)
	if err != nil || t == nil {
		return ""
	}
	return t.Assigner
}
