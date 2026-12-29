package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// DefaultOrchestratorAskTimeout is how long a question to the orchestrator
// waits for its answer when it is not told.
const DefaultOrchestratorAskTimeout = 10 * time.Minute

// orchestratorAskPoll is how often a waiting question looks for its answer.
var orchestratorAskPoll = 500 * time.Millisecond

// OrchestratorAnswer is what a question to the orchestrator came to.
type OrchestratorAnswer struct {
	// Answered is false when the wait ended first; Note then says where the
	// answer will be.
	Answered bool      `json:"answered"`
	From     string    `json:"from,omitempty"`
	Text     string    `json:"text,omitempty"`
	At       time.Time `json:"at,omitzero"`
	Note     string    `json:"note,omitempty"`
}

// AskOfFleet brings the orchestrator what somebody, mostly a project's lead, needs of the fleet itself, and says its
// name. The answer comes as a message (fleetctl tell). While the orchestrator is away fleetd keeps it.
func (f *Fleet) AskOfFleet(ctx context.Context, from, project, text string, now time.Time) (string, error) {
	if f.cfg.Orchestrator.None {
		return "", errNoOrchestrator
	}
	o := f.cfg.Orchestrator.Name
	if o == "" {
		return "", fmt.Errorf("%w: this fleet has no orchestrator: ask with fleetctl request operator --kind blocked", ErrBadInput)
	}
	if from == o {
		return "", fmt.Errorf("%w: %s does not ask itself", ErrBadInput, o)
	}
	if err := asks(from); err != nil {
		return "", err
	}
	if project != "" {
		if _, err := f.db.Project(project); err != nil {
			return "", notFoundProject(err)
		}
	}
	if _, worker := f.cfg.Worker(from); !worker && !ledger.IsPerson(from) {
		if err := f.db.AddAsker(from, now); err != nil { // the answer needs an inbox
			return "", err
		}
	}
	of := ""
	if project != "" {
		of = " of project " + project
	}
	var held *Held
	err := f.TellKind(ctx, from, o, fmt.Sprintf("%s%s needs something of the fleet itself:\n\n%s\n\n"+
		"Answer with: fleetctl tell %s \"<text>\". No person was told: if one is really needed, ask them yourself with fleetctl request.", from, of, text, from), ledger.KindQuestion, now)
	if errors.As(err, &held) {
		err = nil
	}
	return o, err
}

// AskOrchestrator puts a question from one of the operator's own sessions (or
// from the operator) to the orchestrator and waits for its answer.
//
// The question goes the way any word to the orchestrator does, headed with
// who asked and how to answer them; the orchestrator answers with
// `fleetctl tell <from>`, which is filed in the asker's inbox, and the first
// thing it files there after the question is the answer. A session that has
// never run a task has no inbox, so asking gives it one. An answer that comes
// after the wait ended is still in that inbox (`fleetctl inbox --as <from>`).
func (f *Fleet) AskOrchestrator(ctx context.Context, from, text string, timeout time.Duration, now time.Time) (OrchestratorAnswer, error) {
	if f.cfg.Orchestrator.None {
		return OrchestratorAnswer{}, errNoOrchestrator
	}
	o := f.cfg.Orchestrator.Name
	from, text = strings.TrimSpace(from), strings.TrimSpace(text)
	switch {
	case from == "" || text == "":
		return OrchestratorAnswer{}, fmt.Errorf("%w: a question needs who asks and what", ErrBadInput)
	case from == o:
		return OrchestratorAnswer{}, fmt.Errorf("%w: %s does not ask itself", ErrBadInput, o)
	}
	if err := asks(from); err != nil {
		return OrchestratorAnswer{}, err
	}
	if _, agent := f.cfg.Worker(from); agent {
		return OrchestratorAnswer{}, fmt.Errorf("%w: an agent asks whoever gave it its task (fleetctl ask)", ErrBadInput)
	}
	if !ledger.IsPerson(from) {
		if err := f.db.AddAsker(from, now); err != nil {
			return OrchestratorAnswer{}, err
		}
	}
	after := int64(0)
	if had, err := f.db.InboxOf(from, 0); err != nil {
		return OrchestratorAnswer{}, err
	} else if n := len(had); n > 0 {
		after = had[n-1].ID
	}
	if timeout <= 0 {
		timeout = DefaultOrchestratorAskTimeout
	}
	// Held is not a failure: the orchestrator is in a turn or away, fleetd
	// keeps the question and delivers it when it can.
	var held *Held
	if err := f.TellKind(ctx, from, o, text, ledger.KindQuestion, now); err != nil && !errors.As(err, &held) {
		return OrchestratorAnswer{}, err
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(f.orchestratorAskPoll)
	defer tick.Stop()
	for {
		msgs, err := f.db.InboxOf(from, after)
		if err != nil {
			return OrchestratorAnswer{}, err
		}
		for _, m := range msgs {
			if m.From == o {
				return OrchestratorAnswer{Answered: true, From: o, Text: m.Text, At: m.At}, nil
			}
		}
		select {
		case <-wctx.Done():
			if ctx.Err() != nil {
				return OrchestratorAnswer{}, ctx.Err()
			}
			return OrchestratorAnswer{From: o, Note: fmt.Sprintf("%s has not answered in %s; the answer will be in `fleetctl inbox --as %s`", o, timeout, from)}, nil
		case <-tick.C:
		}
	}
}
