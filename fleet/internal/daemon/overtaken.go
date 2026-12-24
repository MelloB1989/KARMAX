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

type giverKey struct{}

// asBrief is ctx for sending a task's brief: giver is who the task is from,
// and somebody else's by the time it goes out means it was overtaken.
func asBrief(ctx context.Context, giver string) context.Context {
	return context.WithValue(ctx, giverKey{}, giver)
}

// overtaken is why a message of a task may no longer go to its worker: its
// sender is a project's lead or a person, and the worker was given other work
// since; or, for a brief (asBrief), the task was given by somebody else. What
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
	giver, brief := ctx.Value(giverKey{}).(string)
	if t.Outcome != "superseded" && (!brief || t.Agent == to && t.Assigner == giver) {
		return nil
	}
	return fmt.Errorf("%w: %s was given other work before the message for task %s was through. Do not send it again: run the task on another agent", errOvertaken, to, task)
}

// overtakenHeld is overtaken for a message that was kept for its worker. It
// is a brief when it says so (deliver), or when a lead sent it before the task was given.
func (f *Fleet) overtakenHeld(ctx context.Context, r ledger.Relay, to string) error {
	t, err := f.db.Task(r.Task)
	if err == nil && r.At.Unix() <= t.Assigned.Unix() && (!strings.Contains(r.From, "@") || strings.HasPrefix(r.Text, "Task "+r.Task+" from "+r.From+".")) {
		ctx = asBrief(ctx, r.From)
	}
	return f.overtaken(ctx, r.From, to, r.Task)
}

// overtakenNow is overtaken for a message that has just landed: its agent is
// told to leave it. The caller holds the agent's send lock, so whatever the
// new work's giver sends comes after both.
func (f *Fleet) overtakenNow(ctx context.Context, from, to, task string, now time.Time) error {
	no := f.overtaken(ctx, from, to, task)
	if no == nil {
		return nil
	}
	text := fmt.Sprintf("[fleetd] Do not work on the message from %s just above (task %s): it was superseded while it was on its way. ", from, task)
	if cur := f.State(to).Task; cur != "" {
		text += fmt.Sprintf("Your task is %s; its brief is what counts, before or after this.", cur)
	} else {
		text += "Wait for your next brief."
	}
	id, berr := f.db.BeginRelay(ledger.Relay{From: fleetdAgent, To: to, Text: text, At: now})
	f.logErr("tell "+to, berr)
	err := f.relay(ctx, f.box(to), to, fleetdAgent, text, "")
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
	f.runMu.Lock()
	defer f.runMu.Unlock()
	t, err := f.db.Task(task)
	if err == nil && (t.Assigner != giver || t.Agent != agent || !t.Closed.IsZero()) {
		return
	}
	if err := f.Close(agent, task, "undelivered", "", "", now); err != nil {
		f.Log("run: close undelivered %s: %v", task, err)
	}
}
