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

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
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

// noteDone files a project's task that ended as done; a merge takes the note's place (noteMerged), and stays.
func (f *Fleet) noteDone(task, outcome string, now time.Time) {
	if !StepDone(outcome) {
		return
	}
	project, ok := f.db.TaskProject(task)
	if !ok {
		return
	}
	t, err := f.db.Task(task)
	if err != nil || t.Assigner == fleetdAgent { // a review of fleetd's
		return
	}
	ms, err := f.db.Merges(project, false)
	if err != nil || slices.ContainsFunc(ms, func(m ledger.Merge) bool { return m.Task == task && m.State == ledger.MergeMerged }) {
		return
	}
	what := "Task " + task
	if pt, err := f.db.PlanTaskOf(task); err == nil && pt != nil {
		what = fmt.Sprintf("%s (%s)", pt.ID, pt.Title)
	}
	f.note(project, ledger.NoteStep, task, t.Agent, fmt.Sprintf("%s is done.%s", what, f.lastReport(t)), now)
}

// StepDone says that an outcome is that of finished work: done, or merged outside of fleetd.
func StepDone(outcome string) bool { return outcome == "done" || outcome == "merged" }

// EndsStep says that a task is a run of a plan task: a lead that closes it as finished says what it learned.
func (f *Fleet) EndsStep(task string) (bool, error) {
	pt, err := f.db.PlanTaskOf(task)
	return pt != nil, err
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
	var l learned
	if cur, err := f.db.GetMerge(m.ID); err == nil && json.Unmarshal([]byte(cur.Learned), &l) == nil {
		f.NoteLearned(p.ID, firstNonEmpty(m.Item, m.Task), l.By, l.Facts, now)
	}
	f.note(p.ID, ledger.NoteStep, m.Task, by, fmt.Sprintf("%s is merged into %s at %s.%s", what, m.Base, shortSHA(m.MergeCommit), report), now)
}

// noteDecision files a decided gate of a project: the decision alone, not who took it nor their own words.
func (f *Fleet) noteDecision(a ledger.Approval, now time.Time) {
	if a.State != ledger.Approved && a.State != ledger.Denied ||
		!slices.Contains([]string{ledger.ApprovalMerge, ledger.ApprovalPlan, ledger.ApprovalSpec, ledger.ApprovalMilestone}, a.Kind) {
		return
	}
	text := fmt.Sprintf("%s (%s) was %s.", a.Reason, a.Kind, a.State)
	f.note(a.Project, ledger.NoteDecision, fmt.Sprint(a.ID), "its approver", text, now)
}

// operatorsTask says that a task is of the operator's side, or that it cannot be told.
func (f *Fleet) operatorsTask(id string) bool {
	if id == "" {
		return false
	}
	t, err := f.db.Task(id)
	return err != nil || t.AdminWork
}

// noteAnswer files the answer of a project's lead to q, the question that a task waited with; nil is none. A person's
// own words, and the orchestrator's, are not filed.
func (f *Fleet) noteAnswer(q *ledger.Question, from, text string, now time.Time) {
	if q == nil {
		return
	}
	project, ok := f.db.TaskProject(q.Task)
	if !ok || f.operatorsTask(q.Task) {
		return
	}
	if lead, err := f.leadProject(from); err != nil || lead != project {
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
	if r.Kind != ledger.KindAnswer || r.Project == "" || id == 0 || r.FromTask == "" || f.operatorsTask(r.FromTask) || f.operatorsTask(r.ToTask) {
		return
	}
	asked := ""
	if r.Thread != 0 {
		if rs, err := f.db.PeerMessages(ledger.ThreadQuery{Project: r.Project, Thread: r.Thread}); err == nil {
			if i := slices.IndexFunc(rs, func(m ledger.Relay) bool { return m.ID == r.ReplyTo }); i >= 0 && rs[i].FromTask != "" && !f.operatorsTask(rs[i].FromTask) {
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
	const how = `say with the merge, or the done, what is worth keeping of this step, one or two facts the project will need again: ` +
		`--learned "<fact>" (twice for two), or --learned none. What other projects should know goes to fleetctl memory suggest. ` +
		`If your fleetctl does not know --learned, it is too old: have it updated, or ask an operator to close the task. Do not use another --outcome.`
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

// NoteLearned files what the lead by learned from a step of its project, once the step has ended.
func (f *Fleet) NoteLearned(project, step, by string, facts []string, now time.Time) {
	if lead, err := f.leadProject(by); err != nil || lead == "" || lead != project { // an operator's own words are not filed
		return
	}
	for _, s := range facts {
		if s = strings.TrimSpace(s); strings.EqualFold(s, learnedNone) {
			continue
		}
		sum := sha256.Sum256([]byte(s))
		f.note(project, ledger.NoteFact, fmt.Sprintf("%s %x", step, sum[:4]), by, s, now)
	}
}

// LearnedDone files what a lead learned from a task that it closed as done.
func (f *Fleet) LearnedDone(task, by string, facts []string, now time.Time) {
	project, _ := f.db.TaskProject(task)
	step := task
	if pt, err := f.db.PlanTaskOf(task); err == nil && pt != nil {
		step = pt.ID
	}
	f.NoteLearned(project, step, by, facts, now)
}

// learned is what a lead said with a merge, kept on the merge until it has happened: its checks may run again first.
type learned struct {
	By    string   `json:"by"`
	Facts []string `json:"facts"`
}

func learnedWith(r fleetapi.MergeRequest) string {
	b, err := json.Marshal(learned{By: r.From, Facts: r.Learned})
	if err != nil || len(r.Learned) == 0 {
		return ""
	}
	return string(b)
}

// memoryAskTTL is how long a proposed fact waits for a yes or no.
const memoryAskTTL = 30 * 24 * time.Hour

const (
	proposedMost = 50          // proposals of one project that wait at once
	shareAgain   = time.Minute // between two tries to hand on an approved fact
)

// ProposeMemory puts a fact that a project's lead wants all to know into the list of approvals. Nobody is written to:
// an operator says yes or no there, and only a yes goes on, to the orchestrator that alone saves (shareApproved).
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
	f.proposing.Lock()
	defer f.proposing.Unlock()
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
	open, err := f.db.ApprovalsOf(ledger.ApprovalMemory, ledger.Pending)
	if err != nil {
		return 0, err
	}
	open = slices.DeleteFunc(open, func(a ledger.Approval) bool { return a.Project != project || !a.Expires.After(now) })
	if len(open) >= proposedMost {
		return 0, fmt.Errorf("%w: %d proposals of project %s wait for an operator already, the most there may be", ErrConflict, len(open), project)
	}
	a := ledger.Approval{Agent: leadName(project), Tool: "memory.share", Args: args, Reason: text, State: ledger.Pending, At: now, Expires: now.Add(memoryAskTTL),
		Kind: ledger.ApprovalMemory, Project: project, Ref: ref}
	if a.ID, err = f.db.AddApproval(a); err != nil {
		return 0, err
	}
	f.event(a.Agent, "fleet.approval", "", map[string]any{"approval": a.ID, "kind": a.Kind, "project": project})
	return a.ID, nil
}

// shareApproved hands each approved fact to the orchestrator, and marks it once it was delivered: until then it stays
// approved, and the tick sends again what is not on its way.
func (f *Fleet) shareApproved(ctx context.Context, now time.Time) {
	to := f.cfg.Orchestrator.Name
	if to == "" || !f.sharing.TryLock() {
		return // whoever holds it reads the list until nothing is left, or the next tick does
	}
	defer f.sharing.Unlock()
	as, err := f.db.ApprovalsOf(ledger.ApprovalMemory, ledger.Approved)
	if err != nil {
		f.Log("ledger: approved facts: %v", err)
		return
	}
	for _, a := range as {
		head := fmt.Sprintf("Approval %d: ", a.ID)
		id, delivered, err := f.db.LastRelayOf(fleetdAgent, to, head, a.At)
		if err != nil {
			f.Log("ledger: approval %d: %v", a.ID, err)
			return
		}
		if !delivered && id != 0 {
			if on, err := f.db.StillPending(id); err != nil || on {
				continue // held for the orchestrator: resend delivers it
			}
		}
		if !delivered {
			msg := head + fmt.Sprintf("%s said yes to this fact, which %s proposed for the shared memory. Save it there with your memory tools, as said by %s and approved by %s:\n%s",
				decider(a), a.Agent, a.Agent, decider(a), a.Reason)
			sctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err := f.send(sctx, fleetdAgent, to, msg, "", now)
			cancel()
			if err != nil {
				f.Log("approval %d: the orchestrator is not told yet: %v", a.ID, err)
				continue
			}
		}
		if _, err := f.db.MoveApproval(a.ID, ledger.Approved, ledger.Ran, "", "", now); err != nil {
			f.Log("ledger: approval %d handed on: %v", a.ID, err)
		}
	}
}

// tendShared is shareApproved for the tick, beside it and not at each one.
func (f *Fleet) tendShared(now time.Time) {
	if now.Sub(f.sharedAt) < shareAgain {
		return
	}
	f.sharedAt = now
	go f.shareApproved(f.bgCtx(), now)
}
