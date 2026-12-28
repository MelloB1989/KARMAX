package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The notes of a project: fleetd files each finished step, decision and answer on its own ledger, and the project's
// lead and agents find them again with fleetctl memory recall (internal/server/leadmemory.go says who may).

// noteMost is how long one note is.
const noteMost = 1200

func (f *Fleet) note(project, kind, ref, by, text string, now time.Time) {
	text = strings.TrimSpace(clipRunes(f.Clean(text), noteMost))
	if project == "" || text == "" {
		return
	}
	if err := f.db.PutProjectNote(ledger.ProjectNote{Project: project, Kind: kind, Ref: ref, By: f.Clean(by), Text: text, At: now}); err != nil {
		f.Log("ledger: a note of project %s (%s %s): %v", project, kind, ref, err)
	}
}

// ProjectNotes are the notes of one project that share at least least words with query.
func (f *Fleet) ProjectNotes(project, query string, least, limit int) ([]ledger.ProjectNote, error) {
	return f.db.SearchProjectNotes(project, query, least, limit)
}

// lastReport is what a task's agent last reported on it, "" for nothing. On a task of the operator's side the agent may
// have had the operator's own memory, so its words are no note that a project's people read.
func (f *Fleet) lastReport(t *ledger.Task) string {
	if t.AdminWork {
		return ""
	}
	rs, err := f.db.TaskThread(t.ID)
	if err != nil {
		f.Log("ledger: the reports of %s: %v", t.ID, err)
		return ""
	}
	for _, r := range slices.Backward(rs) {
		if r.From == t.Agent && ledger.KindOr(r.Kind) == ledger.KindReport {
			return "\n" + r.Text
		}
	}
	return ""
}

// noteDone files a project's task that ended as done. A plan task is a step only once it is merged (noteMerged).
func (f *Fleet) noteDone(task, outcome string, now time.Time) {
	if outcome != "done" {
		return
	}
	project, ok := f.db.TaskProject(task)
	if !ok {
		return
	}
	if pt, err := f.db.PlanTaskOf(task); err != nil || pt != nil {
		return
	}
	t, err := f.db.Task(task)
	if err != nil || t.Assigner == fleetdAgent { // a review of fleetd's
		return
	}
	f.note(project, ledger.NoteStep, task, t.Agent, fmt.Sprintf("Task %s is done.%s", task, f.lastReport(t)), now)
}

// noteMerged files a merged step, in the place of what was filed when its task was done.
func (f *Fleet) noteMerged(p *ledger.Project, m *ledger.Merge, now time.Time) {
	what, by, report := m.Task, m.RequestedBy, ""
	if m.Item != "" {
		what = m.Item
		if pts, err := f.db.PlanTasks(p.ID, ""); err == nil {
			if i := slices.IndexFunc(pts, func(t ledger.PlanTask) bool { return t.ID == m.Item }); i >= 0 {
				what += " (" + pts[i].Title + ")"
			}
		}
	}
	if t, err := f.db.Task(m.Task); err == nil {
		by, report = t.Agent, f.lastReport(t)
	}
	f.note(p.ID, ledger.NoteStep, m.Task, by, fmt.Sprintf("%s is merged into %s at %s.%s", what, m.Base, shortSHA(m.MergeCommit), report), now)
}

// noteDecision files a decided gate of a project.
func (f *Fleet) noteDecision(a ledger.Approval, now time.Time) {
	if a.State != ledger.Approved && a.State != ledger.Denied ||
		!slices.Contains([]string{ledger.ApprovalMerge, ledger.ApprovalPlan, ledger.ApprovalSpec, ledger.ApprovalMilestone}, a.Kind) {
		return
	}
	text := fmt.Sprintf("%s (%s) was %s.", a.Reason, a.Kind, a.State)
	if a.Note != "" {
		text += " " + a.Note
	}
	f.note(a.Project, ledger.NoteDecision, fmt.Sprint(a.ID), decider(a), text, now)
}

// operatorsTask says that a task is of the operator's side, or that it cannot be told.
func (f *Fleet) operatorsTask(id string) bool {
	if id == "" {
		return false
	}
	t, err := f.db.Task(id)
	return err != nil || t.AdminWork
}

// noteAnswer files the answer to q, the question that a task waited with; nil is none.
func (f *Fleet) noteAnswer(q *ledger.Question, from, text string, now time.Time) {
	if q == nil {
		return
	}
	project, ok := f.db.TaskProject(q.Task)
	if !ok || f.operatorsTask(q.Task) {
		return
	}
	asked := q.Text // without the words that Ask puts around it for a session
	if _, after, ok := strings.Cut(asked, " is blocked until it is answered.\n\n"); ok {
		asked = after
		if i := strings.LastIndex(asked, "\n\nAnswer with: fleetctl answer "); i >= 0 {
			asked = asked[:i]
		}
	}
	f.note(project, ledger.NoteAnswer, fmt.Sprint(q.ID), from, fmt.Sprintf("Asked on task %s: %s\nAnswer: %s", q.Task, clipRunes(asked, noteMost/3), text), now)
}

// notePeerAnswer files an agent's answer to another agent of its project.
func (f *Fleet) notePeerAnswer(id int64, r ledger.Relay, now time.Time) {
	if r.Kind != ledger.KindAnswer || r.Project == "" || id == 0 || f.operatorsTask(r.FromTask) || f.operatorsTask(r.ToTask) {
		return
	}
	asked := ""
	if r.Thread != 0 {
		if rs, err := f.db.PeerMessages(ledger.ThreadQuery{Project: r.Project, Thread: r.Thread}); err == nil {
			if i := slices.IndexFunc(rs, func(m ledger.Relay) bool { return m.ID == r.ReplyTo }); i >= 0 {
				asked = clipRunes(threadTag.ReplaceAllString(rs[i].Text, ""), noteMost/3)
			}
		}
	}
	f.note(r.Project, ledger.NoteAnswer, fmt.Sprintf("message %d", id), r.From, fmt.Sprintf("Asked by %s: %s\nAnswer: %s", r.To, asked, r.Text), now)
}

const (
	learnedMost = 3   // facts of one step
	learnedLong = 500 // characters of one
	learnedNone = "none"
)

// CheckLearned is what is wrong with what a lead says it learned from a step: fleetd asks for it with each merge.
func CheckLearned(facts []string) error {
	const how = `say with the merge what is worth keeping of this step, one or two facts the project will need again: ` +
		`--learned "<fact>" (twice for two), or --learned none. What other projects should know goes to fleetctl memory suggest`
	if len(facts) == 0 || len(facts) > learnedMost {
		return fmt.Errorf("%w: %s", ErrBadInput, how)
	}
	for _, s := range facts {
		if strings.TrimSpace(s) == "" || len([]rune(s)) > learnedLong {
			return fmt.Errorf("%w: a fact has 1 to %d characters; %s", ErrBadInput, learnedLong, how)
		}
	}
	return nil
}

// noteLearned files what a lead learned from the step that it merges.
func (f *Fleet) noteLearned(m *ledger.Merge, by string, facts []string, now time.Time) {
	for _, s := range facts {
		if s = strings.TrimSpace(s); strings.EqualFold(s, learnedNone) {
			continue
		}
		sum := sha256.Sum256([]byte(s))
		f.note(m.Project, ledger.NoteFact, fmt.Sprintf("%s %x", firstNonEmpty(m.Item, m.Task), sum[:4]), by, s, now)
	}
}

// memoryAskTTL is how long a proposed fact waits for a yes or no.
const memoryAskTTL = 30 * 24 * time.Hour

// ProposeMemory puts a fact that a project's lead wants all to know into the list of approvals. Nobody is written to:
// an operator says yes or no there, and only a yes goes on, to the orchestrator that alone saves (memoryDecided).
func (f *Fleet) ProposeMemory(_ context.Context, project, text string, now time.Time) (int64, error) {
	text = strings.TrimSpace(f.Clean(text))
	if text == "" || len([]rune(text)) > 2*noteMost {
		return 0, fmt.Errorf("%w: a suggestion has 1 to %d characters", ErrBadInput, 2*noteMost)
	}
	if project == "" {
		return 0, fmt.Errorf("%w: a suggestion needs its project", ErrBadInput)
	}
	args, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256([]byte(text))
	ref := hex.EncodeToString(sum[:8])
	same, err := f.db.ApprovalsFor(ledger.ApprovalMemory, ref)
	if err != nil {
		return 0, err
	}
	for _, a := range same {
		if a.Project == project && a.State != ledger.Expired { // asked already, and perhaps answered
			return a.ID, nil
		}
	}
	a := ledger.Approval{Agent: leadName(project), Tool: "memory.share", Args: args, Reason: text, State: ledger.Pending, At: now, Expires: now.Add(memoryAskTTL),
		Kind: ledger.ApprovalMemory, Project: project, Ref: ref}
	if a.ID, err = f.db.AddApproval(a); err != nil {
		return 0, err
	}
	f.event(a.Agent, "fleet.approval", "", map[string]any{"approval": a.ID, "kind": a.Kind, "project": project})
	return a.ID, nil
}

// memoryDecided hands an approved fact to the orchestrator.
func (f *Fleet) memoryDecided(a ledger.Approval, now time.Time) {
	if a.Kind != ledger.ApprovalMemory || a.State != ledger.Approved {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	msg := fmt.Sprintf("Approval %d: %s said yes to this fact, which %s proposed for the shared memory. Save it there with your memory tools, as said by %s and approved by %s:\n%s",
		a.ID, decider(a), a.Agent, a.Agent, decider(a), a.Reason)
	if err := f.send(ctx, fleetdAgent, f.cfg.Orchestrator.Name, msg, "", now); err != nil {
		f.Log("approval %d: the orchestrator: %v", a.ID, err)
	}
}
