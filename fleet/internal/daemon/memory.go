package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
)

// Recaller searches the operator's long-term memory (*memory.Client).
type Recaller interface {
	Recall(ctx context.Context, query string, limit int) (*memory.Result, error)
}

// ErrMemoryOff is a memory call on a fleet whose fleet.yaml has no memory
// section (or no key for it).
var ErrMemoryOff = errors.New("memory is off: fleet.yaml has no memory section, or its key is not in the env file")

// Recall searches the operator's memory for agent ("" for a caller who is no agent). Who may is the API's to decide,
// but an agent on a host that keeps the operator's data from it is refused here.
func (f *Fleet) Recall(ctx context.Context, agent, query string, limit int) (*memory.Result, error) {
	if err := f.hostKept(agent); err != nil {
		return nil, err
	}
	if f.Memory == nil {
		return nil, ErrMemoryOff
	}
	if strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("%w: recall needs a query", ErrBadInput)
	}
	return f.Memory.Recall(ctx, query, limit)
}

// Suggest sends a fact worth keeping to the orchestrator, which alone saves
// to the memory, with its own tools, if it agrees. It returns who it went
// to. An agent's suggestion is filed under its task, like its reports. agent is the worker the request proved it is
// from, "" for a caller who is no agent.
func (f *Fleet) Suggest(ctx context.Context, agent, from, text, why string, now time.Time) (string, error) {
	if err := f.hostKept(agent); err != nil {
		return "", err
	}
	if f.Memory == nil {
		return "", ErrMemoryOff
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%w: a suggestion needs text", ErrBadInput)
	}
	if err := asks(from); err != nil {
		return "", err
	}
	head := "Memory suggestion from " + from
	if _, ok := f.cfg.Worker(from); ok {
		if task := f.reportTask(from, now); task != "" {
			head += " (task " + task + ")"
		}
	}
	msg := head + ":\n" + strings.TrimSpace(text)
	if why = strings.TrimSpace(why); why != "" {
		msg += "\nWhy: " + why
	}
	msg += "\nSave it with your memory tools if it should be kept, or let it go. fleetd does not write memory."
	to := f.cfg.Orchestrator.Name
	return to, f.send(ctx, from, to, msg, "", now)
}

// SuggestShared hands the orchestrator what a person proposes for the memory
// that all share. fleetd shares nothing itself, and needs no memory for this.
func (f *Fleet) SuggestShared(ctx context.Context, from, text, _ string, now time.Time) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("%w: a suggestion needs text", ErrBadInput)
	}
	if err := asks(from); err != nil {
		return "", err
	}
	msg := "Suggestion for the shared memory from " + from + ":\n" + strings.TrimSpace(text) +
		"\nIt is a proposal, not an order. Nothing is shared before the operator says yes: ask them, or let it go."
	to := f.cfg.Orchestrator.Name
	return to, f.send(ctx, from, to, msg, "", now)
}

// LeadWork is the project of a task its project's lead gave, "" for any other task.
func (f *Fleet) LeadWork(t ledger.Task) string { return f.leadWork(&t) }

// briefNotes are what memory has beside a task's brief, "" for none.
func (f *Fleet) briefNotes(ctx context.Context, task, brief string) string {
	if f.BriefNotes == nil {
		return ""
	}
	t, err := f.db.Task(task)
	if err != nil || f.hostKept(t.Agent) != nil {
		return ""
	}
	return f.BriefNotes(ctx, *t, brief)
}

// OperatorAssigner reports whether a task's assigner is the operator's side
// for placing work: the operator, one of their sessions or the orchestrator
// (a name without an @, which only the full scope can set). A guest's task
// is never: their runs carry their login. Whether a task may use the
// operator's data is its own AdminWork, not this.
func (f *Fleet) OperatorAssigner(assigner string) bool {
	return assigner != "" && !strings.Contains(assigner, "@")
}
