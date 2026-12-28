package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// errOvertaken is a lead's or a guest's brief whose agent was given other work before or while it was sent.
var errOvertaken = fmt.Errorf("%w: superseded", ErrConflict)

type (
	giverKey  struct{}
	noticeKey struct{}
	landedKey struct{}
)

// asNotice is ctx for sending a task's cancel notice: it may go out after the task was closed as cancelled.
func asNotice(ctx context.Context) context.Context { return context.WithValue(ctx, noticeKey{}, true) }

// asLanded is ctx for a message that is with the agent already.
func asLanded(ctx context.Context) context.Context { return context.WithValue(ctx, landedKey{}, true) }

const cancelledBy = "Task %s was cancelled by "

// asBrief is ctx for sending a task's brief: giver is who the task is from,
// and somebody else's by the time it goes out means it was overtaken.
func asBrief(ctx context.Context, giver string) context.Context {
	return context.WithValue(ctx, giverKey{}, giver)
}

// overtaken is why a message of a task may no longer go to its worker: its
// sender is a project's lead or a person, and the worker was given other work
// since; or, for a brief (asBrief), the task was given by somebody else. A
// person's word goes only while its task is open and that worker's (gone). What
// the operator, a session or the orchestrator sends is never held back.
func (f *Fleet) overtaken(ctx context.Context, from, to, task string) error {
	if _, ok := f.cfg.Worker(to); !ok || task == "" {
		return nil
	}
	if !strings.Contains(from, "@") {
		if p, err := f.leadProject(from); err == nil && p == "" {
			return nil
		}
	}
	t, err := f.db.Task(task)
	if err != nil {
		return nil
	}
	if strings.Contains(from, "@") && f.gone(ctx, t, to) {
		return fmt.Errorf("%w: task %s is closed, or not %s's any more: the message was not for what it is at now", errOvertaken, task, to)
	}
	giver, brief := ctx.Value(giverKey{}).(string)
	if t.Outcome != "superseded" && (!brief || t.Agent == to && t.Assigner == giver) {
		return nil
	}
	return fmt.Errorf("%w: %s was given other work before the message for task %s was through. Do not send it again: run the task on another agent", errOvertaken, to, task)
}

// gone says that a task is not to's any more, or closed, so that a person's
// word about it would reach a session that is at something else. A cancel
// notice may follow the close it is about, and a word that has landed may see
// its task closed, both until the agent has another task.
func (f *Fleet) gone(ctx context.Context, t *ledger.Task, to string) bool {
	if t.Agent != to {
		return true
	}
	if t.Closed.IsZero() {
		return false
	}
	notice, _ := ctx.Value(noticeKey{}).(bool)
	landed, _ := ctx.Value(landedKey{}).(bool)
	cur := f.State(to).Task
	return !(landed || notice && t.Outcome == "cancelled") || cur != "" && cur != t.ID
}

// overtakenHeld is overtaken for a message that was kept for its worker. A
// follow-up is never a brief; the rest is one when it says so (deliver), or
// when a lead sent it before the task was given. A person's brief is their
// own session's too.
func (f *Fleet) overtakenHeld(ctx context.Context, r ledger.Relay, to string) error {
	t, err := f.db.Task(r.Task)
	if err == nil && r.At.Unix() <= t.Assigned.Unix() && !strings.HasPrefix(r.Text, "Task "+r.Task+" follow-up from ") &&
		(!strings.Contains(r.From, "@") || strings.HasPrefix(r.Text, "Task "+r.Task+" from "+r.From+".")) {
		giver := r.From
		if ledger.OwnerOf(t.Assigner) == ledger.OwnerOf(r.From) {
			giver = t.Assigner
		}
		ctx = asBrief(ctx, giver)
	}
	if strings.HasPrefix(r.Text, fmt.Sprintf(cancelledBy, r.Task)+r.From+": ") {
		ctx = asNotice(ctx)
	}
	return f.overtaken(ctx, r.From, to, r.Task)
}

// takeBack tells an agent to leave a message that has just landed, when no
// (overtaken) says it should not have; it returns no. The caller holds the
// agent's send lock, so whatever the new work's giver sends comes after both.
func (f *Fleet) takeBack(ctx context.Context, from, to, task string, no error, now time.Time) error {
	if no == nil {
		return nil
	}
	text := own(fmt.Sprintf("[fleetd] Do not work on the message from %s just above (task %s): it was superseded while it was on its way. ", from, task))
	if cur := f.State(to).Task; cur != "" {
		text += fmt.Sprintf("Your task is %s; its brief is what counts, before or after this.", cur)
	} else {
		text += "Wait for your next brief."
	}
	msg := f.seal(text)
	id, berr := f.db.BeginRelay(ledger.Relay{From: fleetdAgent, To: to, Text: string(msg), At: now})
	f.logErr("tell "+to, berr)
	err := f.relay(ctx, f.box(to), to, fleetdAgent, "", msg, "")
	if berr != nil {
		return errors.Join(no, err)
	}
	if err != nil {
		f.logErr("tell "+to, f.db.HoldRelay(id)) // goes out before the next message to it
	} else {
		f.logErr("tell "+to, f.db.EndRelay(id, nil))
	}
	return no
}

// closeUndelivered closes a task whose brief did not get through, unless
// somebody else has its id, or its agent, by now.
func (f *Fleet) closeUndelivered(agent, task, giver string, now time.Time) {
	f.closeUnbriefed(agent, task, giver, false, now)
}

// passOver frees an agent whose pane was taken before the task's brief went in. The same run goes to the next one, so the
// plan task it is for stays as it is, and so do the task's grants. A run that finds no next one says so with passedOut.
func (f *Fleet) passOver(agent, task, giver string, now time.Time) {
	f.closeUnbriefed(agent, task, giver, true, now)
}

// passedOut ends a task that was passed over by agent and found no other: what passOver left for the next agent goes.
func (f *Fleet) passedOut(agent, task, giver string, now time.Time) {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	t, err := f.db.Task(task)
	if err != nil || t.Assigner != giver || t.Agent != agent || t.Closed.IsZero() {
		return // somebody else has its id by now
	}
	f.event(agent, "fleet.close", "", map[string]string{"task": task, "outcome": "undelivered"})
	if err := f.db.CloseTask(task, now, "undelivered", "", ""); err != nil {
		f.Log("run: close undelivered %s: %v", task, err)
	}
}

func (f *Fleet) closeUnbriefed(agent, task, giver string, goesOn bool, now time.Time) {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	t, err := f.db.Task(task)
	if err == nil && (t.Assigner != giver || t.Agent != agent || !t.Closed.IsZero()) {
		return
	}
	if err := f.closeTask(agent, task, "undelivered", "", "", goesOn, now); err != nil {
		f.Log("run: close undelivered %s: %v", task, err)
	}
}
