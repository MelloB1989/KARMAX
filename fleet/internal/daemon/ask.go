package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ask is a question an agent is blocked on (fleetctl ask): the answer to it
// goes to ch, not to the agent as a new message.
type ask struct {
	ch   chan string
	done bool // answered: another answer is a follow-up
}

// DefaultAskTimeout is how long an ask waits for its answer when it is not told.
const DefaultAskTimeout = 30 * time.Minute

// AskReply is how an ask ended: with the answer, or when its time ran out.
type AskReply struct {
	Task     string `json:"task"`
	Answer   string `json:"answer,omitempty"`
	TimedOut bool   `json:"timed_out,omitempty"`
}

// Ask files a question from an agent under its task, to whoever assigned the
// task, and blocks until the answer arrives (Answer, Followup) or timeout
// passes (zero: DefaultAskTimeout). The agent goes on in the same turn. The
// question stays on the ledger after a timeout; if nobody answers it, it is
// escalated (escalate).
func (f *Fleet) Ask(ctx context.Context, from, text string, timeout time.Duration, now time.Time) (AskReply, error) {
	if _, ok := f.cfg.Worker(from); !ok {
		return AskReply{}, fmt.Errorf("%w: only an agent asks; %q is not one", ErrBadInput, from)
	}
	if strings.TrimSpace(text) == "" {
		return AskReply{}, fmt.Errorf("%w: ask needs a question", ErrBadInput)
	}
	if timeout <= 0 {
		timeout = DefaultAskTimeout
	}
	task := f.reportTask(from, now)
	if task == "" {
		return AskReply{}, fmt.Errorf("%w: %s has no task to ask about", ErrBadInput, from)
	}
	t, err := f.openTask(task)
	if err != nil {
		return AskReply{}, err
	}
	assigner := firstNonEmpty(t.Assigner, ledger.Operator)
	a := &ask{ch: make(chan string, 1)}
	f.askMu.Lock()
	if _, busy := f.asks[task]; busy {
		f.askMu.Unlock()
		return AskReply{}, fmt.Errorf("%w: %s is already asking a question on task %s", ErrConflict, from, task)
	}
	f.asks[task] = a
	f.askMu.Unlock()
	defer func() {
		f.askMu.Lock()
		delete(f.asks, task)
		f.askMu.Unlock()
	}()

	wire := text
	if !f.inbox(assigner) {
		// A session that is told, not read: it needs to know what to do.
		wire = fmt.Sprintf("Task %s: %s asks a question and is blocked until it is answered.\n\n%s\n\nAnswer with: fleetctl answer %s \"<text>\"", task, from, text, task)
	}
	if err := f.deliverMsg(ctx, from, assigner, wire, task, ledger.KindQuestion, now, true); err != nil {
		var held *Held
		if !errors.As(err, &held) { // held: the question goes out when the assigner is back
			return AskReply{}, err
		}
	}
	f.event(from, "fleet.question", "", map[string]any{"task": task, "to": assigner, "size": len(text)})

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case ans := <-a.ch:
		return AskReply{Task: task, Answer: ans}, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	f.askMu.Lock()
	a.done = true // nothing is blocked now: what comes is a follow-up
	f.askMu.Unlock()
	select {
	case late := <-a.ch: // an answer that came as it ended is still the answer
		return AskReply{Task: task, Answer: late}, nil
	default:
	}
	if err := ctx.Err(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return AskReply{}, err
	}
	return AskReply{Task: task, TimedOut: true}, nil
}

// answerBlocked gives text to the ask blocked on a task, if one is, and files
// it under the task as the answer. It does not go through deliverMsg, so it
// is redacted here.
func (f *Fleet) answerBlocked(ctx context.Context, task, from, agent, text string, now time.Time) bool {
	f.askMu.Lock()
	defer f.askMu.Unlock()
	return f.answerHeld(ctx, task, from, agent, text, now)
}

// answerHeld is answerBlocked for who holds askMu.
func (f *Fleet) answerHeld(ctx context.Context, task, from, agent, text string, now time.Time) bool {
	text = f.redactSecrets(text)
	a := f.asks[task]
	if a == nil || a.done {
		return false
	}
	q, err := f.OpenQuestion(task) // read before the answer is there
	if err != nil {
		f.Log("ledger: the question on %s: %v", task, err)
	}
	f.noteAnswer(q, from, text, now) // projectnotes.go
	if err := f.db.AddRelay(ledger.Relay{From: from, To: agent, Task: task, Text: text, Kind: ledger.KindAnswer, At: now, Delivered: true, Writer: f.Writer(ctx, from, now)}); err != nil {
		f.Log("ledger: answer on %s: %v", task, err)
	}
	a.done = true
	a.ch <- f.Signed(ctx, from, text, now)
	f.event(agent, "fleet.answer", "", map[string]any{"task": task, "by": from, "size": len(text)})
	return true
}

// OpenQuestion is the question a task's agent waits for an answer to, nil for none.
func (f *Fleet) OpenQuestion(task string) (*ledger.Question, error) {
	qs, err := f.db.Unanswered()
	for i := range qs {
		if qs[i].Task == task {
			return &qs[i], err
		}
	}
	return nil, err
}

// AnswerQuestion is Answer to one question by its id: ErrConflict when it is
// answered already, by whoever was first, or was not of this task.
func (f *Fleet) AnswerQuestion(ctx context.Context, task string, question int64, from, text string, now time.Time) error {
	f.answerMu.Lock() // one after the other: the second finds the first's on the ledger
	defer f.answerMu.Unlock()
	t, err := f.openTask(task)
	if err != nil {
		return err
	}
	blocked, err := func() (bool, error) {
		f.askMu.Lock() // the lead's answer goes in under it
		defer f.askMu.Unlock()
		q, err := f.OpenQuestion(task)
		if err != nil {
			return false, err
		}
		if q == nil || q.ID != question {
			return false, fmt.Errorf("%w: the question is already answered", ErrConflict)
		}
		return f.answerHeld(ctx, task, from, t.Agent, text, now), nil
	}()
	if err != nil || blocked {
		return err
	}
	return f.Followup(ctx, task, from, text, now) // its ask ran out of time
}

// Answer answers the question an agent is blocked on under a task: the text
// is the output of its ask, and it goes on in the same turn. With nothing
// blocked it is a follow-up. It reports whether it reached a blocked ask.
func (f *Fleet) Answer(ctx context.Context, task, from, text string, now time.Time) (bool, error) {
	t, err := f.openTask(task)
	if err != nil {
		return false, err
	}
	if f.answerBlocked(ctx, task, from, t.Agent, text, now) {
		return true, nil
	}
	return false, f.Followup(ctx, task, from, text, now)
}

// escalate looks at the questions nobody has answered, and tells sessions of
// them (passOn). With notifications.agent_questions: people it is as it was
// before: one asked of the operator or a session that is not answering goes,
// after thresholds.question_escalate, to the orchestrator as a peer message,
// which may answer it with fleetctl answer; one still unanswered a further
// window later is one phone alert. Both happen once per question.
func (f *Fleet) escalate(ctx context.Context, now time.Time) {
	if f.alone() {
		f.askGivers(ctx, now) // noorch.go
		return
	}
	questions := f.db.ToPassOn
	if f.cfg.Notifications.QuestionsToPeople() {
		questions = f.db.Unanswered
	}
	qs, err := questions()
	if err != nil {
		f.Log("ledger: unanswered questions: %v", err)
		return
	}
	window := f.cfg.Thresholds.QuestionEscalate
	orch := f.cfg.Orchestrator.Name
	if !f.cfg.Notifications.QuestionsToPeople() {
		held, err := f.db.HeldQuestions(orch)
		if err != nil {
			f.Log("ledger: questions held for an agent: %v", err)
		}
		for _, q := range qs {
			f.passOn(ctx, q, window, now)
		}
		for _, q := range held { // whoever was asked is away: nobody has it
			if q.Escalated.IsZero() && now.Sub(q.At) >= window && !f.lent(q) {
				f.toOrchestrator(ctx, q, now)
			}
		}
		return
	}
	for _, q := range qs {
		if f.guest(q.Assigner) {
			if f.cfg.Tasks.CloseAfter() > 0 && !ledger.OwnedBy(q.To, ledger.OwnerOf(q.Assigner)) {
				continue // it asked somebody else, who alone is reminded (standing.go)
			}
			f.retell(ctx, q, window, now)
			continue
		}
		if !f.escalates(q.Assigner) {
			continue
		}
		switch {
		case q.Escalated.IsZero() && now.Sub(q.At) >= window:
			if orch != "" {
				if err := f.deliverMsg(aboutQuestion(ctx, q.ID), q.Agent, orch, f.escalation(q, now), noTask, "", now, true); err != nil {
					var held *Held
					if !errors.As(err, &held) && !lost(err) {
						f.Log("escalate question %d of %s: %v; trying again next tick", q.ID, q.Task, err)
						continue
					}
				}
			}
			if err := f.db.MarkEscalated(q.ID, now); err != nil {
				f.Log("ledger: mark escalated: %v", err)
			}
			f.event(q.Agent, "fleet.escalate", "", map[string]string{"task": q.Task, "to": orch})
		case !q.Escalated.IsZero() && q.Alerted.IsZero() && now.Sub(q.Escalated) >= window:
			text := fmt.Sprintf("%s has waited %s for an answer on task %s (asked of %s): %s", q.Agent, Dur(now.Sub(q.At)), q.Task, q.Assigner, clip(q.Text, 200))
			if f.notify != nil {
				if err := f.notify.Notify(ctx, text); err != nil {
					f.Log("alert: %v", err)
					continue // not marked: tried again next tick
				}
			}
			if err := f.db.MarkAlerted(q.ID, now); err != nil {
				f.Log("ledger: mark alerted: %v", err)
			}
			f.event(q.Agent, "fleet.alert", "", map[string]string{"text": text})
		}
	}
}

// passOn tells sessions of a question nobody has answered, and never a person: whoever gave the task is told once more
// at half the window, and at its end the orchestrator, which decides what is to be done. A person's own task has no
// session behind it, so its questions go to the orchestrator at once. Each happens once per question.
func (f *Fleet) passOn(ctx context.Context, q ledger.Question, window time.Duration, now time.Time) {
	by, age := firstNonEmpty(q.Assigner, ledger.Operator), now.Sub(q.At)
	switch {
	case !q.Escalated.IsZero():
	case f.lent(q):
		if f.cfg.Tasks.CloseAfter() <= 0 || ledger.OwnedBy(q.To, ledger.OwnerOf(q.Assigner)) { // else who was asked is reminded (standing.go)
			f.retell(ctx, q, window, now)
		}
	case by == f.cfg.Orchestrator.Name:
		if age >= window {
			f.toOrchestrator(ctx, q, now)
		}
	case age >= window || ledger.IsPerson(by) && !strings.Contains(by, "/"):
		f.toOrchestrator(ctx, q, now)
	case q.Retold.IsZero() && (age >= window/2 || ledger.IsPerson(q.To) && !strings.EqualFold(q.To, by)):
		f.tellAgain(ctx, q, by, now) // at once when the agent asked a person past its session
	}
}

// lent says a question is of a sandbox agent on a guest's task: the guest is an outsider, so it is theirs alone and
// never reaches the orchestrator.
func (f *Fleet) lent(q ledger.Question) bool { return f.Sandbox(q.Agent) && f.guest(q.Assigner) }

// toOrchestrator gives the orchestrator a question that nobody answered. Where it cannot, the operators see one line
// in the app (QuestionsAdrift).
func (f *Fleet) toOrchestrator(ctx context.Context, q ledger.Question, now time.Time) {
	orch := f.cfg.Orchestrator.Name
	if orch != "" {
		if err := f.deliverMsg(aboutQuestion(ctx, q.ID), q.Agent, orch, f.escalation(q, now), noTask, "", now, true); err != nil {
			var held *Held
			if !errors.As(err, &held) && !lost(err) {
				f.Log("escalate question %d of %s: %v; trying again next tick", q.ID, q.Task, err)
				return
			}
		}
	}
	f.logErr("ledger: mark escalated", f.db.MarkEscalated(q.ID, now))
	f.event(q.Agent, "fleet.escalate", "", map[string]string{"task": q.Task, "to": orch})
}

// tellAgain tells the session that gave a task once more of a question it has not answered. A lead's session is woken
// as for a report; an agent gets a message; any other session finds it in its inbox and in its wait on the task.
func (f *Fleet) tellAgain(ctx context.Context, q ledger.Question, by string, now time.Time) {
	if !f.tellOf(ctx, q, by, stillWaits(q, now), "still waits for your answer: ", now) {
		return
	}
	f.logErr("ledger: mark retold", f.db.MarkRetold(q.ID, now))
	f.event(q.Agent, "fleet.retell", "", map[string]string{"task": q.Task, "to": by})
}

// tellOf tells a session text of a question, a lead that was asked it itself only its first words after line; false when
// it is to be tried again.
func (f *Fleet) tellOf(ctx context.Context, q ledger.Question, by, text, line string, now time.Time) bool {
	project, err := f.leadProject(by)
	if err != nil {
		f.Log("retell question %d of %s: %v; trying again next tick", q.ID, q.Task, err)
		return false
	}
	_, worker := f.cfg.Worker(by)
	from := q.Agent
	if _, ok := f.cfg.Worker(from); !ok && f.alone() {
		from = fleetdAgent // the agent was taken out of the config: it can say nothing itself
	}
	switch p := f.ledProject(project); {
	case project != "" && p != nil:
		if q.To != by { // it asked somebody else: the lead has not read a word of it
			if f.alone() { // what it was not told yet of this question is one word, the latest
				ctx = aboutQuestion(ctx, q.ID)
				f.logErr("ledger: older words of a question", f.db.DropQuestionMail(q.ID, now))
			}
			err = f.deliverMsg(ctx, from, by, text, noTask, ledger.KindQuestion, now, true)
		} else if untold, e := f.db.LeadToldLately(p.ID, q.ID, now); e != nil {
			err = e
		} else if !untold { // else its session is still to be told the first time
			err = f.db.AddLeadMail(ledger.LeadMail{Project: p.ID, Relay: q.ID, Own: true, Task: q.Task, Agent: q.Agent, Kind: ledger.KindQuestion,
				Line: oneLine(firstLine(line+f.redactSecrets(q.Text), leadLineMost)), At: now})
		}
	case worker:
		err = f.deliverMsg(aboutQuestion(ctx, q.ID), from, by, text, noTask, "", now, true)
	default:
		if err = f.deliverMsg(aboutQuestion(ctx, q.ID), from, by, text, q.Task, ledger.KindQuestion, now, true); err == nil {
			f.logErr("ledger: a question told again", f.db.ToldAgain(q, now))
		}
	}
	var held *Held
	if err != nil && !errors.As(err, &held) && !lost(err) {
		f.Log("retell question %d of %s: %v; trying again next tick", q.ID, q.Task, err)
		return false
	}
	return true
}

// AgentQuestionsToPeople is notifications.agent_questions: people.
func (f *Fleet) AgentQuestionsToPeople() bool { return f.cfg.Notifications.QuestionsToPeople() }

// QuestionsAdrift are the questions that wait for an orchestrator that is off: none is named, or it has not taken them
// for thresholds.question_escalate. The oldest comes first.
func (f *Fleet) QuestionsAdrift(now time.Time) ([]ledger.Question, error) {
	if f.alone() {
		return nil, nil // nothing waits for one
	}
	orch, before := f.cfg.Orchestrator.Name, now
	if orch != "" {
		before = now.Add(-f.cfg.Thresholds.QuestionEscalate)
	}
	l, err := f.db.QuestionsAdrift(orch, before)
	return slices.DeleteFunc(l, f.lent), err
}

// stillWaits is a question told again.
func stillWaits(q ledger.Question, now time.Time) string {
	return fmt.Sprintf("Task %s: %s still waits for your answer (asked %s ago): %s\n\nAnswer with: fleetctl answer %s \"<text>\"",
		q.Task, q.Agent, Dur(now.Sub(q.At)), q.Text, q.Task)
}

// escalates reports whether a question asked of this assigner goes up when
// it is not answered: the operator and a session may be gone; an agent or the
// orchestrator is a peer that answers, and a person on the tailnet is not the
// operator's to answer for.
func (f *Fleet) escalates(assigner string) bool {
	if assigner == ledger.Operator {
		return true
	}
	if _, ok := f.cfg.Worker(assigner); ok || assigner == f.cfg.Orchestrator.Name {
		return false
	}
	return !strings.Contains(assigner, "@") || strings.Contains(assigner, "/")
}

// guest reports whether an assigner is a person on the tailnet who is not the
// operator's side (or a session of theirs): a guest, whose questions are
// theirs alone to answer.
func (f *Fleet) guest(assigner string) bool {
	return strings.Contains(assigner, "@") && !f.OperatorAssigner(assigner)
}

// retell tells a guest a question once more when it has waited a window: it
// never goes to the orchestrator or pages the operator, who does not answer
// for a guest. It is filed under the task as the agent's question, so the
// agent is still asking, and marked escalated, so it is told once.
func (f *Fleet) retell(ctx context.Context, q ledger.Question, window time.Duration, now time.Time) {
	if !q.Escalated.IsZero() || now.Sub(q.At) < window {
		return
	}
	text := stillWaits(q, now)
	if err := f.deliverMsg(aboutQuestion(ctx, q.ID), q.Agent, q.Assigner, text, q.Task, ledger.KindQuestion, now, true); err != nil {
		var held *Held
		if !errors.As(err, &held) {
			f.Log("retell question %d of %s: %v; trying again next tick", q.ID, q.Task, err)
			return
		}
	}
	f.logErr("ledger: mark escalated", f.db.MarkEscalated(q.ID, now)) // and with it the re-telling, the task's latest question now
	f.event(q.Agent, "fleet.retell", "", map[string]string{"task": q.Task, "to": q.Assigner})
}

// escalation is the message the orchestrator gets: the task, the question and
// the first lines of the brief, and what to do about it.
func (f *Fleet) escalation(q ledger.Question, now time.Time) string {
	brief := "(no brief on the ledger)"
	if th, err := f.db.TaskThread(q.Task); err == nil {
		for _, m := range th {
			if m.From != q.Agent {
				brief = firstLines(m.Text, 5, 600)
				break
			}
		}
	}
	last := "If you cannot, leave it: you are told nothing further, and the operator gets one alert if it stays unanswered."
	if !f.cfg.Notifications.QuestionsToPeople() {
		last = "If you cannot, you decide what is done: no person is told of it. If one is really needed, ask them yourself, in your own words: " +
			"fleetctl request <role|person> --kind question \"<text>\"."
	}
	return fmt.Sprintf("Task %s: %s asked %s a question %s ago and nobody has answered.\n\nQuestion: %s\n\nThe brief begins:\n%s\n\n"+
		"If you can answer it, run: fleetctl answer %s \"<text>\" — %s is blocked on it and goes on with your answer. "+last,
		q.Task, q.Agent, firstNonEmpty(q.Assigner, ledger.Operator), Dur(now.Sub(q.At)), q.Text, brief, q.Task, q.Agent)
}

// firstLines is the first n lines of s, at most max bytes.
func firstLines(s string, n, max int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return clip(strings.Join(lines, "\n"), max)
}
