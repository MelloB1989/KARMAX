package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// threadMeta files a message between two agents with its project, both tasks and its thread; peer says it is one.
func (f *Fleet) threadMeta(r ledger.Relay, now time.Time) (_ ledger.Relay, peer bool) {
	_, fromAgent := f.cfg.Worker(r.From)
	_, toAgent := f.cfg.Worker(r.To)
	if !fromAgent || !toAgent {
		r.ReplyTo = 0
		return r, false
	}
	r.FromTask = f.reportTask(r.From, now)
	if r.ToTask == "" {
		r.ToTask = f.State(r.To).Task
	}
	if r.ReplyTo != 0 {
		if th, project, err := f.db.ThreadOf(r.ReplyTo); err == nil && th != 0 {
			r.Thread, r.Project = th, project
		} else {
			r.ReplyTo = 0
		}
	}
	for _, t := range []string{r.FromTask, r.ToTask} {
		if r.Project != "" || t == "" {
			continue
		}
		if pt, err := f.db.PlanTaskOf(t); err == nil && pt != nil {
			r.Project = pt.Project
		}
	}
	if r.Kind == "" && r.Task == "" {
		r.Kind = ledger.KindFYI // a word to a peer, not a report on a task
	}
	return r, true
}

// threadTag heads a peer message so its receiver can reply into its thread.
var threadTag = regexp.MustCompile(`^\[[a-z]+ #\d+(, re #\d+)?: reply with --reply-to \d+\] `)

// threadStarted makes a new peer message its thread's root and tags its text with its id; it returns the text to send.
func (f *Fleet) threadStarted(id int64, r ledger.Relay, peer bool) string {
	if !peer {
		return r.Text
	}
	if r.Thread == 0 {
		if err := f.db.StartThread(id); err != nil {
			f.Log("ledger: start thread %d: %v", id, err)
		}
	}
	// Only a project's messages, replies and the kinds only threads carry are tagged; a plain word between agents reads as it was written.
	switch r.Kind {
	case ledger.KindAnswer, ledger.KindBlocker, ledger.KindHandoff:
	default:
		if r.Project == "" && r.ReplyTo == 0 {
			return r.Text
		}
	}
	tag := fmt.Sprintf("[%s #%d", ledger.KindOr(r.Kind), id)
	if r.ReplyTo != 0 {
		tag += fmt.Sprintf(", re #%d", r.ReplyTo)
	}
	text := tag + fmt.Sprintf(": reply with --reply-to %d] ", id) + r.Text
	if err := f.db.SetRelayText(id, text); err != nil {
		f.Log("ledger: tag relay %d: %v", id, err)
		return r.Text
	}
	return text
}

// Threads lists messages between agents for the orchestrator and the leads.
func (f *Fleet) Threads(q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
	rs, err := f.db.PeerMessages(ledger.ThreadQuery{Project: q.Project, Task: q.Task, Agent: q.Agent, Kind: q.Kind, Thread: q.Thread, After: q.After})
	if err != nil {
		return nil, err
	}
	out := make([]fleetapi.ThreadMessage, 0, len(rs))
	for _, r := range rs {
		m := fleetapi.ThreadMessage{ID: r.ID, Project: r.Project, From: r.From, To: r.To, FromTask: r.FromTask, ToTask: r.ToTask,
			Kind: r.Kind, Text: threadTag.ReplaceAllString(r.Text, ""), ReplyTo: r.ReplyTo, Thread: r.Thread, Sent: r.At,
			Read: r.ReadAt, Held: r.Held}
		if r.Delivered {
			m.Delivered = r.At
			if !r.DeliveredAt.IsZero() {
				m.Delivered = r.DeliveredAt
			}
		} else if !r.Held && r.Error != ledger.Sending {
			m.Error = r.Error
		}
		if strings.HasPrefix(r.To, "plan:") {
			m.To = strings.TrimPrefix(r.To, "plan:"+r.Project+"/")
		}
		out = append(out, m)
	}
	return out, nil
}

// SendThread sends a message from one agent to another, or to whoever is on a plan task of the sender's project.
func (f *Fleet) SendThread(ctx context.Context, m fleetapi.ThreadSend, now time.Time) (int64, error) {
	if !ledger.ValidPeerKind(m.Kind) {
		return 0, fmt.Errorf("%w: kind %q: want question, answer, blocker, handoff, fyi or progress", ErrBadInput, m.Kind)
	}
	if strings.TrimSpace(m.Text) == "" || m.To == "" {
		return 0, fmt.Errorf("%w: a thread message needs to and text", ErrBadInput)
	}
	if err := f.known(m.From); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	m.Text = who.Quote(m.Text)
	kind := m.Kind
	if kind == "" {
		kind = ledger.KindFYI
	}
	to := m.To
	if _, ok := f.cfg.Worker(to); !ok {
		project, pt, err := f.planTaskFor(m.From, to, now)
		if err != nil {
			return 0, err
		}
		agent := f.agentOn(pt)
		if agent == "" {
			return f.holdForTask(m.From, project, pt.ID, kind, m.Text, f.Writer(ctx, m.From, now), m.ReplyTo, now)
		}
		to = agent
	}
	id, err := f.deliverRelay(ctx, m.From, to, m.Text, noTask, kind, m.ReplyTo, now, true)
	var held *Held
	if errors.As(err, &held) {
		return id, nil // kept; it goes out when the receiver is back
	}
	return id, err
}

// planTaskFor resolves a plan task id ("id", or "project/id") as the sender sees it: in its own project unless it names one.
func (f *Fleet) planTaskFor(from, ref string, now time.Time) (string, *ledger.PlanTask, error) {
	project, id, named := strings.Cut(ref, "/")
	if !named {
		id, project = ref, ""
		if t := f.reportTask(from, now); t != "" {
			if pt, err := f.db.PlanTaskOf(t); err == nil && pt != nil {
				project = pt.Project
			}
		}
		if project == "" {
			// A fleet task id names its plan task in any project.
			if pt, err := f.db.PlanTaskOf(ref); err == nil && pt != nil {
				return pt.Project, pt, nil
			}
			return "", nil, fmt.Errorf("%w: %q is no agent, and you are on no project's task to find a plan task by that id", ErrBadInput, ref)
		}
	}
	ts, err := f.db.PlanTasks(project, "")
	if err != nil {
		return "", nil, err
	}
	for i := range ts {
		if ts[i].ID == id || ts[i].Task == id {
			return project, &ts[i], nil
		}
	}
	if pt, err := f.db.PlanTaskOf(ref); err == nil && pt != nil {
		return pt.Project, pt, nil
	}
	return "", nil, fmt.Errorf("%w: no agent or plan task %q in project %s", ErrBadInput, ref, project)
}

// agentOn is the agent working a plan task now, "" if nobody is.
func (f *Fleet) agentOn(pt *ledger.PlanTask) string {
	if pt == nil || pt.Task == "" {
		return ""
	}
	switch pt.State {
	case ledger.PlanWorking, ledger.PlanBlocked, ledger.PlanReview:
	default:
		return ""
	}
	t, err := f.db.Task(pt.Task)
	if err != nil || t == nil || !t.Closed.IsZero() {
		return ""
	}
	if f.State(t.Agent).Task != pt.Task {
		return ""
	}
	return t.Agent
}

// holdForTask keeps a message for whoever takes a plan task next.
func (f *Fleet) holdForTask(from, project, planTask, kind, text, line string, replyTo int64, now time.Time) (int64, error) {
	r, _ := f.threadMeta(ledger.Relay{From: from, To: from, Text: f.redactSecrets(text), Kind: kind, At: now, ReplyTo: replyTo, Writer: line}, now)
	r.To, r.ToTask, r.Error = ledger.PlanTaskAddr(project, planTask), "", ledger.HeldForTask
	if r.Project == "" {
		r.Project = project
	}
	id, err := f.db.BeginRelay(r)
	if err != nil {
		return 0, err
	}
	if err := f.db.HoldForTask(id); err != nil {
		return id, err
	}
	f.threadStarted(id, r, true)
	f.event(from, "fleet.thread_held", "", map[string]any{"project": project, "task": planTask, "id": id})
	return id, nil
}

// handHeld gives an agent that took a plan task what was held for it; the tick sends them.
func (f *Fleet) handHeld(project, planTask, agent, task string) {
	n, err := f.db.AddressHeld(project, planTask, agent, task)
	if err != nil {
		f.Log("ledger: held for %s/%s: %v", project, planTask, err)
	}
	if n > 0 {
		f.event(agent, "fleet.thread_handed", "", map[string]any{"project": project, "task": planTask, "messages": n})
	}
}

// markRead records which peer messages their receivers have read: a turn that began after delivery.
func (f *Fleet) markRead() {
	if _, err := f.db.ReadByTurns(); err != nil {
		f.Log("ledger: read by turns: %v", err)
	}
}
