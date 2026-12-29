package daemon

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Approvals for people: what waits in words, and a decision by somebody a group of customize.yaml gave it to.

// Decider is who decides. Operator is a caller verified as the operator. Vouched is a member of a group whose
// approvals.decide covers this approval: they count as verified for it, and for nothing else.
type Decider struct {
	Login, Name       string
	Operator, Vouched bool
}

// ApprovalsChanged is closed at the next change of any approval.
func (f *Fleet) ApprovalsChanged() <-chan struct{} { return f.db.ApprovalsChanged() }

// ApprovalsSince is every approval that waits, and each one decided since then, oldest first.
func (f *Fleet) ApprovalsSince(since time.Time) ([]ledger.Approval, error) {
	f.expire(time.Now())
	l, err := f.db.ApprovalsSince(since)
	if err != nil {
		return nil, err
	}
	return append(f.noted(l), f.assist.list(since)...), nil
}

// ApprovalByID is one approval, ErrNoTask when there is none.
func (f *Fleet) ApprovalByID(id int64) (ledger.Approval, error) {
	if ledger.OfAssistant(id) {
		return f.assist.one(id)
	}
	f.expire(time.Now())
	return f.approval(id)
}

// ApprovalProject is the project an approval belongs to: a gate's own, or that of the asker's task.
func (f *Fleet) ApprovalProject(a ledger.Approval) string {
	if a.Project != "" || a.Task == "" {
		return a.Project
	}
	p, _ := f.db.TaskProject(a.Task)
	return p
}

// ApprovalView is an approval as who sees it.
func (f *Fleet) ApprovalView(a ledger.Approval, who Decider) fleetapi.ApprovalItem {
	who = f.decides(who)
	if a.Kind == ledger.ApprovalAssistant {
		return f.assistantView(a, who)
	}
	seen := approvalSeen(a) // of what was asked, not of what is shown
	a.Reason, a.Note = f.Clean(a.Reason), f.Clean(a.Note)
	out := fleetapi.ApprovalItem{ID: a.ID, Source: fleetapi.SourceFleet, Kind: a.Kind, Agent: a.Agent, Task: a.Task, Project: f.ApprovalProject(a), Tool: a.Tool,
		Reason: a.Reason, At: a.At, Expires: a.Expires, State: a.State, Decided: a.Decided, Note: a.Note, Seen: seen}
	out.Args, out.Masked = f.maskArgs(a.Args)
	out.Title, out.Effect = approvalWords(a, out.Args)
	if out.Reason == out.Title {
		out.Reason = ""
	}
	if a.DecidedBy != "" {
		out.DecidedBy = &fleetapi.Person{Login: a.DecidedBy, Name: a.DecidedName}
	}
	if a.State != ledger.Pending {
		return out
	}
	out.NeedsCode = f.cfg.Leads.User == "" && f.notify != nil && codeKinds[a.Kind]
	if err := f.mayDecide(a, who); err != nil {
		out.WhyNot = strings.TrimPrefix(err.Error(), ErrRefused.Error()+": ")
	} else {
		out.MayDecide = true
	}
	return out
}

// approvalWords are what an approval asks and what a yes does. args are already masked.
func approvalWords(a ledger.Approval, args json.RawMessage) (title, effect string) {
	var in struct {
		View, Dir, Head string
		Argv            []string
	}
	_ = json.Unmarshal(args, &in)
	gate := fmt.Sprintf("Opens this gate for commit %s alone. fleetd merges it once the review and the checks have passed too; a newer commit asks again.", shortSHA(a.Head))
	switch a.Kind {
	case ledger.ApprovalKarmax:
		does, _ := Deed(a.Tool, args)
		return a.Agent + " wants to " + does,
			"The call runs once, with exactly these arguments, in the operator's accounts."
	case ledger.ApprovalMerge, ledger.ApprovalPlan, ledger.ApprovalSpec:
		return a.Reason, gate
	case ledger.ApprovalView:
		return fmt.Sprintf("View %s of project %s wants to run a command on fleetd's host: %s", in.View, a.Project, clip(fleetapi.CommandLine(in.Argv), 500)),
			fmt.Sprintf("fleetd runs this command on its own host, as its own user, in %s, each time the view is shown, until the command or one of its files changes.", in.Dir)
	case ledger.ApprovalMemory:
		return a.Agent + " proposes for the memory all share: " + a.Reason,
			"The orchestrator saves it in the shared memory, for everybody who may read that."
	}
	return firstNonEmpty(a.Reason, a.Tool), "The request is approved."
}

// approvalSeen is the version of an approval: all of it that a decision rests on.
func approvalSeen(a ledger.Approval) string {
	b, _ := json.Marshal([]any{a.ID, a.Kind, a.Agent, a.Task, a.Tool, string(a.Args), a.Reason, a.Project, a.Ref, a.Head, a.Expires.Unix()})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

var (
	secretKey = regexp.MustCompile(`(?i)passw(or)?d|passphrase|secret|token|api[_-]?key|(private|access|signing|encryption)[_-]?key|credential|authorization|cookie|\bdsn\b`)
	secretish = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[a-z0-9._~+/=-]{12,}|\b(gh[pousr]_|github_pat_|sk-|xox[abposr]-|AKIA|AIza)[a-z0-9_-]{12,}|-----BEGIN [A-Z ]*PRIVATE KEY-----[^-]*(-----END [A-Z ]*PRIVATE KEY-----)?`)
)

const masked = "[secret]"

// maskArgs is an approval's arguments without the secrets in them, and whether there were any. What does not parse
// is not shown at all.
func (f *Fleet) maskArgs(raw json.RawMessage) (json.RawMessage, bool) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber() // a number is shown as it was sent
	var v any
	if err := dec.Decode(&v); err != nil {
		return json.RawMessage(`{}`), len(raw) > 0
	}
	hid := false
	var clean func(v any, secret bool) any
	clean = func(v any, secret bool) any {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				v[k] = clean(x, secret || secretKey.MatchString(k))
			}
		case []any:
			for i, x := range v {
				v[i] = clean(x, secret)
			}
		case string:
			if secret && v != "" {
				hid = true
				return masked
			}
			s := secretish.ReplaceAllString(f.redactSecrets(v), masked)
			hid = hid || s != v
			return s
		case json.Number:
			if secret {
				hid = true
				return masked
			}
		}
		return v
	}
	b, err := json.Marshal(clean(v, false))
	if err != nil {
		return json.RawMessage(`{}`), true
	}
	return b, hid
}

// mayDecide is why who may not decide on a, nil when they may.
func (f *Fleet) mayDecide(a ledger.Approval, who Decider) error {
	if a.Kind == ledger.ApprovalMemory && !who.Operator {
		return fmt.Errorf("%w: approval %d is a fact for the memory all share: only an operator decides it", ErrRefused, a.ID)
	}
	if who.Vouched && !who.Operator {
		if a.Kind == ledger.ApprovalKarmax && f.known(a.Agent) != nil {
			return fmt.Errorf("%w: approval %d was asked for with the full token: only the operator decides it", ErrRefused, a.ID)
		}
		if why := f.askedBy(a, who.Login); why != "" {
			return fmt.Errorf("%w: %s, somebody else decides", ErrRefused, why)
		}
	}
	return f.refuses(a, who.Login, who.Operator || who.Vouched)
}

// askedBy is why an approval is a person's own, "" when it is not: they asked, or an agent did on a task that they
// gave, or since it was given they wrote to that agent or to the one whose task it is.
func (f *Fleet) askedBy(a ledger.Approval, login string) string {
	if ledger.OwnedBy(a.Agent, login) {
		return "you asked for this yourself"
	}
	if a.Task == "" {
		return ""
	}
	const unread = "fleetd cannot read now who asked for this" // which does not say that it was another
	t, err := f.TaskAgent(a.Task)
	switch {
	case errors.Is(err, ErrNoTask):
		return ""
	case err != nil:
		return unread
	case ledger.OwnedBy(t.Assigner, login):
		return "you gave this agent its task"
	}
	// A merge is asked for in the lead's name, about the task of the agent that wrote what is merged.
	for _, agent := range []string{a.Agent, t.Agent} {
		wrote, err := f.db.WroteTo(agent, a.Task, t.Assigned)
		if err != nil {
			return unread
		}
		if slices.ContainsFunc(wrote, func(r ledger.Relay) bool { return ledger.OwnedBy(r.From, login) || f.wroteLine(r.Writer, login) }) {
			if agent != a.Agent {
				return "you wrote to the agent that did this work"
			}
			return "you wrote to this agent"
		}
	}
	return ""
}

// decides is who with the name of the full token's holder, who gives none: the orchestrator.
func (f *Fleet) decides(who Decider) Decider {
	if who.Login == "" && !who.Operator {
		who.Login = f.cfg.Orchestrator.Name
	}
	return who
}

// noted is l with a word on each call that has begun and of which fleetd has no answer: it runs now, or fleetd ended
// before the answer came.
func (f *Fleet) noted(l []ledger.Approval) []ledger.Approval {
	for i, a := range l {
		if a.State != ledger.Ran || a.Note != "" {
			continue
		}
		l[i].Note = "not known whether it was done: fleetd stopped before the answer came. Look there before it is asked for again"
		if _, runs := f.calls.Load(a.ID); runs {
			l[i].Note = "it runs now"
		}
	}
	return l
}

// DecideSeen decides an approval as who saw it: in.Seen is the version they looked at. The same decision by the same
// person once more changes nothing and is no error; anything else on one already decided is ErrConflict.
func (f *Fleet) DecideSeen(ctx context.Context, id int64, who Decider, in fleetapi.ApprovalDecide, now time.Time) (ledger.Approval, error) {
	if in.CodeOnly {
		return ledger.Approval{}, fmt.Errorf("%w: code_only decides nothing", ErrBadInput)
	}
	if in.Approve == nil {
		return ledger.Approval{}, fmt.Errorf("%w: say approve: true or false", ErrBadInput)
	}
	reason := strings.TrimSpace(in.Reason)
	switch {
	case in.Seen == "":
		return ledger.Approval{}, fmt.Errorf("%w: a decision needs seen, the version it was made on", ErrBadInput)
	case !*in.Approve && reason == "":
		return ledger.Approval{}, fmt.Errorf("%w: a no needs a reason: the agent is told it", ErrBadInput)
	}
	if ledger.OfAssistant(id) {
		return f.decideAssistant(ctx, id, f.decides(who), in)
	}
	f.expire(now)
	a, err := f.approval(id)
	if err != nil {
		return a, err
	}
	who = f.decides(who)
	if err := f.mayDecide(a, who); err != nil {
		return a, err
	}
	if in.Seen != approvalSeen(a) {
		return a, fmt.Errorf("%w: approval %d is not what you were looking at: look again", ErrConflict, id)
	}
	if a.State != ledger.Pending {
		same := a.DecidedBy == who.Login && (*in.Approve && (a.State == ledger.Approved || a.State == ledger.Ran) || !*in.Approve && a.State == ledger.Denied)
		if same {
			return a, nil
		}
		return a, fmt.Errorf("%w: approval %d is %s%s", ErrConflict, id, a.State, byWhom(a))
	}
	if *in.Approve && codeKinds[a.Kind] && f.cfg.Leads.User == "" {
		if err := f.checkCode(a, strings.TrimSpace(in.Code), now); err != nil {
			return a, err
		}
	}
	a, err = f.decide(a, who, *in.Approve, reason, now)
	if err != nil {
		return a, err
	}
	if a.Project != "" && a.Kind != ledger.ApprovalMemory {
		if p, err := f.db.Project(a.Project); err == nil {
			tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			why := ""
			if a.State == ledger.Denied {
				why = ": " + a.Note
			}
			f.tellLead(tctx, *p, fmt.Sprintf("Approval %d (%s) is %s%s%s", a.ID, a.Kind, a.State, byWhom(a), why), now)
		}
	}
	return a, nil
}

// decider is who decided, by name and login.
func decider(a ledger.Approval) string {
	if a.DecidedName != "" && a.DecidedName != a.DecidedBy {
		return fmt.Sprintf("%s (%s)", a.DecidedName, a.DecidedBy)
	}
	return a.DecidedBy
}

func byWhom(a ledger.Approval) string {
	if a.DecidedBy == "" {
		return ""
	}
	return " by " + decider(a)
}

// Unanswered are the questions of agents that wait for an answer.
func (f *Fleet) Unanswered() ([]ledger.Question, error) { return f.db.Unanswered() }

// Question is one an agent asked, answered or not; ErrNoTask when there is none.
func (f *Fleet) Question(id int64) (ledger.Question, error) {
	q, err := f.db.QuestionByID(id)
	if errors.Is(err, sql.ErrNoRows) {
		return q, fmt.Errorf("%w: no question %d", ErrNoTask, id)
	}
	return q, err
}

// Clean is a text without the secrets in it.
func (f *Fleet) Clean(text string) string {
	return secretish.ReplaceAllString(f.redactSecrets(text), masked)
}
