package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ErrConflict is an operation the fleet's state refuses: no free agent, an
// agent busy, a task already closed. The server answers 409.
// (Track B declares this in run.go too; the lead keeps one.)
var ErrConflict = errors.New("conflict")

// openTask reads a task that must exist and still be open.
func (f *Fleet) openTask(id string) (*ledger.Task, error) {
	t, err := f.db.Task(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w %s", ErrNoTask, id)
	}
	if err != nil {
		return nil, err
	}
	if !t.Closed.IsZero() {
		return nil, fmt.Errorf("%w: task %s is closed", ErrConflict, id)
	}
	return t, nil
}

// Followup relays more instructions to the agent working a task. The task
// must be open, or one fleetd closed by itself, which opens again. When the
// agent is blocked on a question (fleetctl ask) the text is its answer
// instead: the output of its ask, not a new message. Follow-ups to one task go
// one after another, in the order they came (followTurn).
func (f *Fleet) Followup(ctx context.Context, task, from, text string, now time.Time) error {
	if f.cfg.Tasks.CloseAfter() <= 0 { // nothing closes by itself, and nothing opens again
		return f.followup(ctx, task, from, text, "", now)
	}
	defer f.followStart(task)() // standing.go: it is not closed meanwhile
	next, err := f.followTurn(ctx, task)
	if err != nil {
		return err
	}
	defer next()
	f.sentBy(task, from)
	defer f.sentBy(task, "")
	note, err := f.reopenReported(ctx, task, from, now) // reopen_task.go
	if err != nil {
		return err
	}
	// From here the follow-up is on the ledger, or its sender gets an error.
	defer func() { f.logErr("reopening of "+task, f.db.EndReopening(task, false)) }()
	return f.followup(ctx, task, from, text, note, now)
}

// followup is Followup to a task that is open; note is what fleetd adds under it.
func (f *Fleet) followup(ctx context.Context, task, from, text, note string, now time.Time) error {
	t, err := f.openTask(task)
	if err != nil {
		return err
	}
	if f.answerBlocked(ctx, task, from, t.Agent, text, now) {
		return nil
	}
	f.modelWhenIdle(ctx, t.Agent)
	q, qerr := f.OpenQuestion(task) // read before this answers it
	if qerr != nil {
		f.Log("ledger: the question on %s: %v", task, qerr)
	}
	msg := own(fmt.Sprintf("Task %s follow-up from %s. ", task, from)) + text
	if note != "" {
		msg += own(syncNoteMark + note)
	}
	err = f.send(ctx, from, t.Agent, msg, task, now)
	if held := (*Held)(nil); err == nil || errors.As(err, &held) {
		f.noteAnswer(q, from, text, now) // projectnotes.go
		f.planTaskReopened(task, now)    // one taken while reported (plantake.go) is at work again
	}
	return err
}

// Cancel stops an agent's work on a task: it presses Escape in the agent's
// session, tells it the task is cancelled, and closes the task as
// "cancelled". The session is kept. A failed interrupt or notice is returned,
// but the task is closed regardless: the caller no longer wants it.
func (f *Fleet) Cancel(ctx context.Context, task, from, reason string, now time.Time) error {
	t, err := f.openTask(task)
	if errors.Is(err, ErrNoTask) {
		if f.cancelWaiting(task) { // fresh.go: a run that waits is on no ledger yet
			f.event("", "fleet.cancel", "", map[string]string{"task": task, "by": from})
			return nil
		}
		t, err = f.openTask(task) // or it was placed just now
	}
	if err != nil {
		return err
	}
	notice := fmt.Sprintf(cancelledBy+"%s: stop work on it now, leave the branch as it is, and report nothing further.", task, from)
	if reason = strings.TrimSpace(reason); reason != "" {
		notice = own(notice+" ") + reason
	}
	var errs []error
	// An agent that cannot be reached is not pressed: its notice is held,
	// and it stops when the notice reaches it.
	if f.unable(t.Agent) == nil {
		ictx, cancel := context.WithTimeout(ctx, f.holdAfter)
		if err := f.box(t.Agent).Interrupt(ictx); err != nil {
			errs = append(errs, fmt.Errorf("interrupt %s: %w", t.Agent, err))
		}
		cancel()
	}
	var held *Held
	if err := f.send(asNotice(ctx), from, t.Agent, notice, task, now); errors.As(err, &held) {
		held.Cause = errors.Join(append(errs, held.Cause)...)
		errs = nil
	} else if err != nil {
		errs = append(errs, fmt.Errorf("notify %s: %w", t.Agent, err))
	}
	if err := f.Close(t.Agent, task, "cancelled", "", "", now); err != nil {
		errs = append(errs, err)
	}
	f.event(t.Agent, "fleet.cancel", "", map[string]string{"task": task, "by": from})
	if held != nil && len(errs) == 0 {
		return held // closed; the notice goes out when the agent is back
	}
	return errors.Join(errs...)
}

// taskOwner is the agent a task was given to, for done/close by task alone.
func (f *Fleet) taskOwner(task string) (string, error) {
	if task == "" {
		return "", fmt.Errorf("name an agent or a --task")
	}
	t, err := f.db.Task(task)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w %s", ErrNoTask, task)
	}
	if err != nil {
		return "", err
	}
	return t.Agent, nil
}
