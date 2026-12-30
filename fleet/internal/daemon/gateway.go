package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The KARMAX gateway: agents use the operator's integrations that KARMAX
// holds (mail, calendar, WhatsApp, GitHub, …) without ever holding KARMAX's
// token. A read runs at once; a write is filed as an approval request, the
// orchestrator is told, and it runs only once she approves it; a denied tool
// never runs. Who may use it at all is the API's to decide (server).

// Gateway is KARMAX's tool API as fleetd calls it; outbound.Karmax is the
// real one.
type Gateway interface {
	Tools(ctx context.Context) ([]outbound.KarmaxTool, error)
	Call(ctx context.Context, name string, args map[string]any) (outbound.KarmaxResult, error)
}

// ErrRefused is a call the gateway's policy or its rules refuse.
var ErrRefused = errors.New("refused")

// Requester is who calls the gateway: an agent by its verified name, on its
// current task, or a full-scope caller by the name it gives.
type Requester struct {
	Name, Task string
	// Agent is the worker the request proved it is from, "" for any caller who is no agent: hostKept asks it.
	Agent string
	// Watched says whether somebody who is no operator can watch the task now, so that only what fleet.yaml names is
	// open (watched_tools); nil is nobody. It is asked again after a wait.
	Watched func() (bool, error)
}

// mayCall refuses a watched task every tool that is not named for it.
func (f *Fleet) mayCall(who Requester, tool string) error {
	if who.Watched == nil || f.cfg.Karmax.OnWatched(tool) {
		return nil
	}
	if watched, err := who.Watched(); err != nil {
		return err
	} else if watched {
		return fmt.Errorf("%w: people who are not operators can watch this task; ask the operator's own session for this", ErrRefused)
	}
	return nil
}

// GatewayTool is a KARMAX tool an agent may call, with its class.
type GatewayTool struct {
	outbound.KarmaxTool
	Class string `json:"class"`
}

// CallReply is what a gateway call came to: the tool's result once it ran,
// or the approval request a write is waiting on, or was refused by.
type CallReply struct {
	Tool     string                 `json:"tool"`
	Class    string                 `json:"class"`
	Result   *outbound.KarmaxResult `json:"result,omitempty"`
	Approval *ledger.Approval       `json:"approval,omitempty"`
	// Notice is something the caller should know: the orchestrator could
	// not be told of the request.
	Notice string `json:"notice,omitempty"`
}

// ApprovalTimeout is how long a write waits for a decision unless the caller
// says; MaxApprovalTimeout is the longest it may.
const (
	ApprovalTimeout    = 30 * time.Minute
	MaxApprovalTimeout = 24 * time.Hour
)

// KarmaxOff is why nobody gets KARMAX's tools in this fleet, nil when they are
// open (fleet.yaml's karmax.gateway).
func (f *Fleet) KarmaxOff() error {
	if f.cfg.Karmax.GatewayOn() {
		return nil
	}
	return fmt.Errorf("%w: KARMAX's tools are switched off in this fleet", ErrRefused)
}

// hostKept is why an agent gets neither the operator's memory nor KARMAX's tools, nil when it may: it runs on a host
// whose fleet.yaml says karmax: false, whoever gave its task. "" is a caller who is no agent (the operator, a desk
// session, another device, the orchestrator), which this never refuses.
func (f *Fleet) hostKept(agent string) error {
	if agent == "" {
		return nil
	}
	name, _ := config.SplitWorker(agent) // any slot of it, one fleet.yaml does not list too
	a, ok := f.cfg.Agents[name]
	if !ok || f.cfg.KarmaxOn(a.Host) {
		return nil
	}
	return fmt.Errorf("%w: %s runs on %s, where fleet.yaml's hosts.%s.karmax is false: the operator's memory and KARMAX's tools are not for its agents", ErrRefused, agent, a.Host, a.Host)
}

// HostKept is hostKept for the API: memory's other routes ask it before their own checks.
func (f *Fleet) HostKept(agent string) error { return f.hostKept(agent) }

func (f *Fleet) gateway() (Gateway, error) {
	if err := f.KarmaxOff(); err != nil {
		return nil, err
	}
	if f.Karmax == nil {
		return nil, fmt.Errorf("this fleetd has no KARMAX gateway (KARMAX_API_TOKEN is not set)")
	}
	return f.Karmax, nil
}

// KarmaxTools is every KARMAX tool the gateway lets through to agent ("" for a caller who is no agent), with its
// class; denied tools are left out.
func (f *Fleet) KarmaxTools(ctx context.Context, agent string) ([]GatewayTool, error) {
	if err := f.hostKept(agent); err != nil {
		return nil, err
	}
	g, err := f.gateway()
	if err != nil {
		return nil, err
	}
	tools, err := g.Tools(ctx)
	if err != nil {
		return nil, err
	}
	out := []GatewayTool{}
	for _, t := range tools {
		if c := f.cfg.Karmax.ToolClass(t.Name); c != config.ToolDeny {
			out = append(out, GatewayTool{KarmaxTool: t, Class: c})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// KarmaxCall calls a tool for who. A read runs now. A write is filed as a
// pending request the orchestrator is told of, which waits at most timeout
// for her decision (AwaitApproval). A denied tool is refused, with nothing
// filed.
func (f *Fleet) KarmaxCall(ctx context.Context, who Requester, tool string, args map[string]any, reason string, timeout time.Duration, now time.Time) (CallReply, error) {
	if err := f.hostKept(who.Agent); err != nil {
		return CallReply{}, err
	}
	g, err := f.gateway()
	if err != nil {
		return CallReply{}, err
	}
	if who.Name == "" {
		return CallReply{}, fmt.Errorf("%w: a gateway call needs a caller", ErrBadInput)
	}
	if args == nil {
		args = map[string]any{}
	}
	class := f.cfg.Karmax.ToolClass(tool)
	reply := CallReply{Tool: tool, Class: class}
	audit := func(decision string, more map[string]any) {
		d := map[string]any{"tool": tool, "task": who.Task, "class": class, "decision": decision, "args": argNames(args)}
		for k, v := range more {
			d[k] = v
		}
		f.event(who.Name, "karmax.call", "", d)
	}
	if err := f.mayCall(who, tool); err != nil {
		audit("refused", map[string]any{"watched": true})
		return reply, err
	}
	switch class {
	case config.ToolDeny:
		audit("refused", nil)
		return reply, fmt.Errorf("%w: %s is not open to agents through fleetd", ErrRefused, tool)
	case config.ToolRead:
		res, err := g.Call(ctx, tool, args)
		audit("ran", map[string]any{"ok": err == nil && res.OK})
		if err != nil {
			return reply, err
		}
		reply.Result = &res
		return reply, nil
	}
	if strings.TrimSpace(reason) == "" {
		return reply, fmt.Errorf("%w: a write needs --reason: the orchestrator decides on it", ErrBadInput)
	}
	if timeout <= 0 {
		timeout = ApprovalTimeout
	}
	timeout = min(timeout, MaxApprovalTimeout)
	b, err := json.Marshal(args)
	if err != nil {
		return reply, fmt.Errorf("%w: arguments: %v", ErrBadInput, err)
	}
	a := ledger.Approval{Agent: who.Name, Task: who.Task, Tool: tool, Args: b, Reason: reason, State: ledger.Pending,
		At: now, Expires: now.Add(timeout)}
	if a.ID, err = f.db.AddApproval(a); err != nil {
		return reply, err
	}
	reply.Approval = &a
	audit("requested", map[string]any{"approval": a.ID})
	if f.cfg.Orchestrator.None {
		reply.Notice = "this fleet has no orchestrator: an admin decides on it"
	} else if err := f.askOrchestrator(ctx, a, now); err != nil {
		var held *Held
		if !errors.As(err, &held) {
			f.Log("gateway: approval %d: the orchestrator was not told: %v", a.ID, err)
			reply.Notice = fmt.Sprintf("the orchestrator could not be told (%v); ask her to look at fleetctl approvals", err)
		}
	}
	return reply, nil
}

// askOrchestrator tells the orchestrator of a request: the tool, its
// arguments, the reason, the task's brief, and how to answer.
func (f *Fleet) askOrchestrator(ctx context.Context, a ledger.Approval, now time.Time) error {
	var b strings.Builder
	fmt.Fprintf(&b, "KARMAX gateway: approval request %d — %s asks to call %s.\n", a.ID, a.Agent, a.Tool)
	if a.Task != "" {
		fmt.Fprintf(&b, "Task %s: %s\n", a.Task, f.firstBriefLine(a.Task))
	}
	args := string(a.Args)
	if len(args) > 2000 {
		args = args[:2000] + "…"
	}
	fmt.Fprintf(&b, "Arguments: %s\nReason: %s\n", args, a.Reason)
	fmt.Fprintf(&b, "It waits until %s. Approve: fleetctl approve %d — or deny: fleetctl deny %d --reason \"<why>\".\n",
		a.Expires.UTC().Format("15:04 MST"), a.ID, a.ID)
	b.WriteString("It is yours to decide, by the operator's operating policy, as you would an action of your own: " +
		"approve at once what that policy lets you do yourself, a routine message or reply included, and tell the operator afterwards. " +
		"Ask the operator first only for what the policy keeps for them.")
	// From the agent, so it reads as its request; a caller that is no
	// agent (a full-scope session) is the operator's.
	from := a.Agent
	if f.known(from) != nil {
		from = ledger.Operator
	}
	return f.send(ctx, from, f.cfg.Orchestrator.Name, b.String(), a.Task, now)
}

// firstBriefLine is the first line of the first message the task's agent was
// given: its brief.
func (f *Fleet) firstBriefLine(task string) string {
	t, err := f.db.Task(task)
	if err != nil {
		return "(no such task in the ledger)"
	}
	thread, _ := f.db.TaskThread(task)
	for _, r := range thread {
		if r.From != t.Agent && strings.TrimSpace(r.Text) != "" {
			line, _, _ := strings.Cut(strings.TrimSpace(r.Text), "\n")
			if len(line) > 300 {
				line = line[:300] + "…"
			}
			return fmt.Sprintf("%q (from %s)", line, t.Assigner)
		}
	}
	return fmt.Sprintf("(no brief on the ledger; assigned by %s)", t.Assigner)
}

// AwaitApproval waits for the decision on who's own request, until ctx ends
// or the request expires. An approved request is run, once, and its result
// returned; a denied or expired one comes back as refused. A request still
// pending when ctx ends comes back as it is, for the caller to wait again.
func (f *Fleet) AwaitApproval(ctx context.Context, who Requester, id int64) (CallReply, error) {
	g, err := f.gateway()
	if err != nil {
		return CallReply{}, err
	}
	a, err := f.approval(id)
	if err != nil && !errors.Is(err, ErrNoTask) {
		return CallReply{}, err
	}
	// Only the agent that asked runs it, and only on the task it asked on; any
	// other is refused as one that is not there is.
	if err != nil || a.Kind != ledger.ApprovalKarmax || a.Agent != who.Name || a.Task != who.Task {
		return CallReply{}, fmt.Errorf("%w: approval %d is no KARMAX call of yours on this task", ErrRefused, id)
	}
	if err := f.mayCall(who, a.Tool); err != nil { // asked for before anybody could watch
		return CallReply{}, err
	}
	if err := f.keptApproval(who, a); err != nil { // filed before its host's karmax became false
		return CallReply{}, err
	}
	every := f.waitEvery
	for {
		if a.State == ledger.Pending && !time.Now().Before(a.Expires) {
			f.expire(time.Now())
			if a, err = f.approval(id); err != nil {
				return CallReply{}, err
			}
		}
		reply := CallReply{Tool: a.Tool, Class: config.ToolWrite, Approval: &a}
		switch a.State {
		case ledger.Denied, ledger.Expired, ledger.Ran:
			return reply, refusal(a)
		case ledger.Approved:
			if time.Now().After(a.Expires) { // approved, but nobody came for it in time
				return reply, fmt.Errorf("%w: approval %d was approved after its wait ended; ask again", ErrRefused, id)
			}
			if err := f.mayCall(who, a.Tool); err != nil { // somebody may have begun to watch during the wait
				return CallReply{}, err
			}
			if err := f.keptApproval(who, a); err != nil {
				return CallReply{}, err
			}
			f.calls.Store(id, true) // before the mark, so that nobody finds one without the other
			won, err := f.db.MoveApproval(id, ledger.Approved, ledger.Ran, "", "", time.Now())
			if err != nil {
				return reply, err
			}
			if !won {
				break // another waiter took it, and takes it off; look again
			}
			defer f.calls.Delete(id)
			var args map[string]any
			_ = json.Unmarshal(a.Args, &args)
			// It runs to the end even if the caller stops waiting now: it is
			// marked ran, and runs only once.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Minute)
			res, cerr := g.Call(cctx, a.Tool, args)
			cancel()
			note := "ok"
			switch {
			case cerr != nil:
				note = "failed: " + cerr.Error()
			case !res.OK:
				note = "tool error: " + res.Error
			}
			_, _ = f.db.MoveApproval(id, ledger.Ran, ledger.Ran, "", note, time.Now())
			f.event(a.Agent, "karmax.call", "", map[string]any{"tool": a.Tool, "task": a.Task, "class": config.ToolWrite,
				"decision": "approved", "approval": id, "by": a.DecidedBy, "args": argNames(args), "ok": cerr == nil && res.OK})
			a.State, a.Note = ledger.Ran, note
			if cerr != nil {
				return reply, cerr
			}
			reply.Result = &res
			return reply, nil
		}
		wait := min(every, time.Until(a.Expires))
		select {
		case <-ctx.Done():
			return reply, nil
		case <-time.After(max(wait, time.Millisecond)):
		}
		if a, err = f.approval(id); err != nil {
			return CallReply{}, err
		}
	}
}

// keptApproval refuses a KARMAX approval whose agent's host now keeps KARMAX's tools from it (hostKept), and ends a
// pending or approved one as denied by fleetd with the reason, so that it never runs.
func (f *Fleet) keptApproval(who Requester, a ledger.Approval) error {
	err := f.hostKept(cmp.Or(who.Agent, a.Agent))
	if err == nil {
		return nil
	}
	if a.State == ledger.Pending || a.State == ledger.Approved {
		if _, merr := f.db.MoveApproval(a.ID, a.State, ledger.Denied, fleetdAgent, strings.TrimPrefix(err.Error(), ErrRefused.Error()+": "), time.Now()); merr != nil {
			f.Log("approval %d: %v", a.ID, merr)
		}
	}
	return err
}

func refusal(a ledger.Approval) error {
	switch a.State {
	case ledger.Denied:
		why := ""
		if a.Note != "" {
			why = ": " + who.Quote(a.Note) // the agent reads it as its command's output
		}
		return fmt.Errorf("%w: %s denied approval %d%s", ErrRefused, decider(a), a.ID, why)
	case ledger.Expired:
		return fmt.Errorf("%w: approval %d expired with no decision", ErrRefused, a.ID)
	}
	return fmt.Errorf("%w: approval %d has already run (%s)", ErrRefused, a.ID, a.Note)
}

func (f *Fleet) approval(id int64) (ledger.Approval, error) {
	a, err := f.db.GetApproval(id)
	if errors.Is(err, sql.ErrNoRows) {
		return a, fmt.Errorf("%w: no approval %d", ErrNoTask, id)
	}
	return f.noted([]ledger.Approval{a})[0], err
}

// EndKeptApprovals ends, as denied by fleetd with the reason, every pending KARMAX approval of an agent whose host now
// keeps KARMAX's tools from it (hostKept), so that nobody is asked about one that could never run. fleetd runs it at
// its start, and expire with every listing.
func (f *Fleet) EndKeptApprovals() {
	l, err := f.db.ApprovalsOf(ledger.ApprovalKarmax, ledger.Pending)
	if err != nil {
		f.Log("ledger: approvals of kept hosts: %v", err)
		return
	}
	for _, a := range l {
		if f.keptApproval(Requester{Agent: a.Agent}, a) != nil {
			f.Log("approval %d of %s ended: its host keeps KARMAX's tools from it", a.ID, a.Agent)
		}
	}
}

// expire moves every request past its time to expired, each one an event, and ends those of kept hosts.
func (f *Fleet) expire(now time.Time) {
	f.EndKeptApprovals()
	gone, err := f.db.ExpireApprovals(now)
	if err != nil {
		f.Log("ledger: expire approvals: %v", err)
	}
	for _, a := range gone {
		f.event(a.Agent, "karmax.decision", "", map[string]any{"tool": a.Tool, "task": a.Task, "class": config.ToolWrite,
			"decision": ledger.Expired, "approval": a.ID})
	}
}

// Approvals lists requests in a state ("" for all, newest limit of them).
func (f *Fleet) Approvals(state string, limit int) ([]ledger.Approval, error) {
	f.expire(time.Now())
	l, err := f.db.Approvals(state, limit)
	return f.noted(l), err
}

// Decide approves or denies a pending request. Nobody decides on their own
// request; one that has expired or been decided stays as it is. A project
// approval (merge, plan, spec, milestone), and one asked for with the full
// token, is the operator's alone: operator says the caller was verified as
// the operator. An empty by with the full token is the orchestrator.
func (f *Fleet) Decide(id int64, by string, operator, approve bool, reason string, now time.Time) (ledger.Approval, error) {
	f.expire(now)
	a, err := f.approval(id)
	if err != nil {
		return a, err
	}
	if by == "" && !operator {
		by = f.fullTokenName()
	}
	if by == "" {
		return a, fmt.Errorf("%w: a decision needs who made it", ErrBadInput)
	}
	if err := f.refuses(a, by, operator); err != nil {
		return a, err
	}
	return f.decide(a, Decider{Login: by, Operator: operator}, approve, reason, now)
}

// refuses is why by may not decide on a, nil when they may; operator says they were verified as the operator.
func (f *Fleet) refuses(a ledger.Approval, by string, operator bool) error {
	if !operator && f.known(a.Agent) != nil {
		return fmt.Errorf("%w: approval %d was asked for with the full token: only the operator decides it", ErrRefused, a.ID)
	}
	if by == a.Agent {
		return fmt.Errorf("%w: %s asked for approval %d and cannot decide on it", ErrRefused, by, a.ID)
	}
	if a.Kind == ledger.ApprovalView && (by == f.cfg.Orchestrator.Name || f.known(by) == nil || strings.HasPrefix(by, leadName(""))) {
		return fmt.Errorf("%w: approval %d runs a command on fleetd's host: only the operator decides it", ErrRefused, a.ID)
	}
	if a.Kind != ledger.ApprovalKarmax && !operator {
		return fmt.Errorf("%w: approval %d is a project %s gate: only the operator decides it (an operator token, an admin device, or the chat)", ErrRefused, a.ID, a.Kind)
	}
	return nil
}

// decide moves a pending request as who decided, and acts on it: who may was asked before.
func (f *Fleet) decide(a ledger.Approval, who Decider, approve bool, reason string, now time.Time) (ledger.Approval, error) {
	id, by := a.ID, who.Login
	to := ledger.Denied
	if approve {
		to, reason = ledger.Approved, ""
	}
	won, err := f.db.DecideApprovalAs(id, to, by, who.Name, reason, now)
	if err != nil {
		return a, err
	}
	if !won {
		cur, _ := f.approval(id)
		return cur, fmt.Errorf("%w: approval %d is %s, not pending (or past its time)", ErrConflict, id, cur.State)
	}
	if a.Kind != ledger.ApprovalKarmax {
		cur, err := f.approval(id)
		if err != nil {
			return cur, err
		}
		f.projectDecided(cur, true, now)
		return cur, nil
	}
	f.event(a.Agent, "karmax.decision", "", map[string]any{"tool": a.Tool, "task": a.Task, "class": config.ToolWrite,
		"decision": to, "approval": id, "by": by})
	return f.approval(id)
}

// Asks is KARMAX's asks API: project approvals reach the operator's chats, and the first answer, there or here, wins.
type Asks interface {
	Create(ctx context.Context, a outbound.KarmaxAsk) (outbound.KarmaxAskState, error)
	Decide(ctx context.Context, id, decision, reason string) error
}

// SetAsks carries project approvals to KARMAX's asks; without it they go out through notify.
func (f *Fleet) SetAsks(a Asks) {
	f.merges.mu.Lock()
	defer f.merges.mu.Unlock()
	f.merges.asks = a
}

func (f *Fleet) operatorAsks() Asks {
	f.merges.mu.Lock()
	defer f.merges.mu.Unlock()
	if f.cfg.Karmax.Asks == nil {
		return nil
	}
	return f.merges.asks
}

// askKinds maps an approval's kind to the kind of KARMAX ask that carries it.
var askKinds = map[string]string{ledger.ApprovalMerge: "merge", ledger.ApprovalSpec: "spec", ledger.ApprovalMilestone: "milestone"}

// fileProjectApproval files a project approval (merge, plan, spec) and puts it to the operator: as a KARMAX ask with a
// callback when asks are configured, at once or later (askDue), else through notify. Nobody may decide on it as a.Agent.
func (f *Fleet) fileProjectApproval(ctx context.Context, a ledger.Approval, title, body string, now time.Time) (ledger.Approval, error) {
	a.State, a.At, a.Expires = ledger.Pending, now, now.Add(f.cfg.Merge.ApprovalTTL)
	if len(a.Args) == 0 {
		a.Args = json.RawMessage("{}")
	}
	var err error
	if a.ID, err = f.db.AddApproval(a); err != nil {
		return a, err
	}
	f.event(a.Agent, "fleet.approval", "", map[string]any{"approval": a.ID, "kind": a.Kind, "project": a.Project, "ref": a.Ref})
	asks := f.chatAsks()
	if asks != nil {
		due, ever := f.askDue(now, a.Expires)
		if !ever {
			return a, nil
		}
		if due.After(now) {
			if err := f.db.HoldAsk(ledger.HeldAsk{Approval: a.ID, Title: title, Body: body, Due: due}); err == nil {
				return a, nil // sendHeldAsks
			} else {
				f.Log("approval %d: not held, so it goes out now: %v", a.ID, err)
			}
		}
	}
	if err := f.putOrNotify(ctx, asks, &a, title, body); err != nil {
		f.Log("notify: %v", err)
	}
	return a, nil
}

// putAsk files a KARMAX ask for an approval, its callback checked by a one-time token kept only as a hash.
func (f *Fleet) putAsk(ctx context.Context, asks Asks, a *ledger.Approval, title, body string) error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	in := outbound.KarmaxAsk{Kind: cmp.Or(askKinds[a.Kind], "generic"), Title: title, Body: body, Options: []string{"approve", "deny"},
		From: "fleetd", Ref: fmt.Sprintf("fleet-approval:%d", a.ID), TTLSeconds: int(time.Until(a.Expires).Seconds())}
	if cb := f.cfg.Karmax.Asks.CallbackURL; cb != "" {
		in.CallbackURL, in.CallbackToken = fmt.Sprintf("%s/v1/approvals/%d/callback", strings.TrimRight(cb, "/"), a.ID), token
	}
	actx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	got, err := asks.Create(actx, in)
	if err != nil {
		return err
	}
	hash := ""
	if in.CallbackURL != "" {
		hash = hex.EncodeToString(sum[:])
	}
	a.AskID = got.ID
	return f.db.SetApprovalAsk(a.ID, got.ID, hash)
}

// projectDecided acts on a decided project approval: closes its KARMAX ask when the answer came from here, and sets its gate.
func (f *Fleet) projectDecided(a ledger.Approval, closeAsk bool, now time.Time) {
	f.event(a.Agent, "fleet.approval", "", map[string]any{"approval": a.ID, "kind": a.Kind, "decision": a.State, "by": a.DecidedBy})
	if closeAsk && a.AskID != "" {
		f.closeAsk(a)
	}
	f.noteDecision(a, now) // projectnotes.go
	if a.Kind == ledger.ApprovalMemory && a.State == ledger.Approved {
		f.shareApproved(f.bgCtx(), now) // projectnotes.go
	}
	f.approvalGate(a, now) // merges.go
}

// closeAsk has the chats say how an approval that was not decided there was decided.
func (f *Fleet) closeAsk(a ledger.Approval) {
	asks := f.operatorAsks()
	if asks == nil {
		return
	}
	decision := "deny"
	if a.State == ledger.Approved {
		decision = "approve"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := asks.Decide(ctx, a.AskID, decision, a.Note); err != nil && !errors.Is(err, outbound.ErrAskDecided) {
		f.Log("approval %d: close karmax ask %s: %v", a.ID, a.AskID, err)
	}
}

// ApprovalCallback takes KARMAX's answer to an approval's ask. The bearer must be the approval's own token; only a
// pending approval moves, so a second answer, here or there, is refused.
func (f *Fleet) ApprovalCallback(id int64, bearer string, body []byte, now time.Time) error {
	hash, err := f.db.ApprovalAskToken(id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A missing approval and a wrong token look the same: the caller learns nothing of which ids exist.
	sum := sha256.Sum256([]byte(bearer))
	if hash == "" || bearer == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(hash)) != 1 {
		return fmt.Errorf("%w: not this approval's callback", ErrForbidden)
	}
	var ask outbound.KarmaxAskState
	if err := json.Unmarshal(body, &ask); err != nil {
		return fmt.Errorf("%w: the ask: %v", ErrBadInput, err)
	}
	a, err := f.approval(id)
	if err != nil {
		return err
	}
	if ask.ID != a.AskID {
		return fmt.Errorf("%w: ask %q is not approval %d's", ErrBadInput, ask.ID, id)
	}
	to, note := "", ""
	switch {
	case ask.State == "expired":
		to = ledger.Expired
	case ask.State == "decided" && ask.Decision == "approve":
		to = ledger.Approved
	case ask.State == "decided" && ask.Decision == "deny":
		to, note = ledger.Denied, cmp.Or(strings.TrimSpace(ask.Reason), "denied in chat")
	default:
		return fmt.Errorf("%w: ask %s is %s %s", ErrBadInput, ask.ID, ask.State, ask.Decision)
	}
	by := cmp.Or(ask.DecidedBy, ledger.Operator)
	if ask.DecidedVia != "" {
		by += " via " + ask.DecidedVia
	}
	var won bool
	if to == ledger.Expired {
		won, err = f.db.MoveApproval(id, ledger.Pending, to, by, note, now)
	} else {
		won, err = f.db.DecideApproval(id, to, by, note, now)
	}
	if err != nil {
		return err
	}
	if !won {
		cur, _ := f.approval(id)
		return fmt.Errorf("%w: approval %d is %s, not pending (or past its time)", ErrConflict, id, cur.State)
	}
	if a, err = f.approval(id); err != nil {
		return err
	}
	f.projectDecided(a, false, now)
	return nil
}

// CallbackListen is the listener KARMAX's callback is taken on: api (the loopback listen, the default), relay or tailnet.
func (f *Fleet) CallbackListen() string {
	if a := f.cfg.Karmax.Asks; a != nil && a.CallbackListen != "" {
		return a.CallbackListen
	}
	return "api"
}

// argNames is the names of a call's arguments, never their values: the
// audit trail says what was sent where, not what it said.
func argNames(args map[string]any) []string {
	out := make([]string, 0, len(args))
	for k := range args {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
