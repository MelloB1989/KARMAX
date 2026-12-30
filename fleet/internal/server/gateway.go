package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// gateway is who may use the KARMAX gateway: the operator's side (full) and
// agents on the operator's work (relay, checked by operatorWork). Members and
// the console may not, not even to read.
var gateway = []scope{full, relay}

// karmaxOff is why nobody gets KARMAX's tools here, nil when they are open.
func karmaxOff(ops Ops) error {
	if o, err := opsAs[interface{ KarmaxOff() error }](ops); err == nil {
		return o.KarmaxOff()
	}
	return nil
}

// gatewayRoutes are the KARMAX gateway's: the tools an agent may call, a
// call, the wait on a write's approval, and the orchestrator's decisions.
func gatewayRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	route("GET /v1/karmax/tools", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := karmaxOff(ops); err != nil {
			return nil, err
		}
		if err := hostKept(r, ops); err != nil {
			return nil, err
		}
		if err := operatorWork(r, ops); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		return ops.KarmaxTools(ctx, callerAgent(r))
	}, gateway...)
	route("POST /v1/karmax/call", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := karmaxOff(ops); err != nil {
			return nil, err
		}
		var in struct {
			Tool, Reason, Timeout, From string
			Args                        map[string]any
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Tool == "" {
			return nil, badRequest{fmt.Errorf("a call needs tool")}
		}
		var timeout time.Duration
		if in.Timeout != "" {
			var err error
			if timeout, err = time.ParseDuration(in.Timeout); err != nil || timeout <= 0 {
				return nil, badRequest{fmt.Errorf("timeout %q: want a duration like 30m", in.Timeout)}
			}
		}
		if err := hostKept(r, ops); err != nil {
			return nil, err
		}
		who, err := requester(r, ops, in.From)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), 13*time.Minute)
		defer cancel()
		return ops.KarmaxCall(ctx, who, in.Tool, in.Args, in.Reason, timeout, time.Now())
	}, gateway...)
	route("GET /v1/approvals/{id}", long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, badRequest{fmt.Errorf("approval %q: want its number", r.PathValue("id"))}
		}
		wait := 5 * time.Minute
		if s := r.URL.Query().Get("wait"); s != "" {
			if wait, err = time.ParseDuration(s); err != nil || wait < 0 {
				return nil, badRequest{fmt.Errorf("wait %q: want e.g. 5m", s)}
			}
		}
		who, err := requester(r, ops, r.URL.Query().Get("from"))
		if err != nil {
			return nil, err
		}
		// The wait. An approved tool that starts runs to its end (AwaitApproval).
		ctx, cancel := context.WithTimeout(r.Context(), min(wait, 30*time.Minute))
		defer cancel()
		return ops.AwaitApproval(ctx, who, id)
	})), gateway...)
	route("GET /v1/approvals", func(w http.ResponseWriter, r *http.Request) (any, error) {
		n, err := intParam(r, "n")
		if err != nil {
			return nil, err
		}
		state := r.URL.Query().Get("state")
		if state == "all" {
			state = ""
		}
		return ops.Approvals(state, int(n))
	}, fullOnly...)
	decide := func(approve bool) func(w http.ResponseWriter, r *http.Request) (any, error) {
		return func(w http.ResponseWriter, r *http.Request) (any, error) {
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				return nil, badRequest{fmt.Errorf("approval %q: want its number", r.PathValue("id"))}
			}
			var in struct{ Reason, Code string } // a by in the body is ignored: who decides is who the request proves
			if err := body(r, &in); err != nil {
				return nil, err
			}
			if !approve && strings.TrimSpace(in.Reason) == "" {
				return nil, badRequest{fmt.Errorf("a deny needs --reason: the agent is told it")}
			}
			// Who decides is who the request proved: a tailnet login, the operator by their token, or by the full
			// token the orchestrator. Only a verified operator (operator=true) decides a project gate.
			by := "" // the full token: the orchestrator
			if isOperator(r) {
				by = ledger.Operator
			}
			if c := callerOf(r); c != nil {
				by = c.Login // on the tailnet, who Tailscale says
			}
			return ops.DecideCode(id, by, isOperator(r), approve, in.Reason, strings.TrimSpace(in.Code), time.Now())
		}
	}
	route("POST /v1/approvals/{id}/approve", decide(true), fullOnly...)
	route("POST /v1/approvals/{id}/deny", decide(false), fullOnly...)
	route("POST /v1/approvals/{id}/callback", approvalCallback(ops, newCallbackLimit()), callback)
}

// callerAgent is the agent an agent's request (scope relay or sandbox) proved it is from; "" for every other caller,
// whatever name it gives: the operator, a desk session, another device or the orchestrator.
func callerAgent(r *http.Request) string {
	if s := scopeOf(r); s != relay && s != sandbox {
		return ""
	}
	name, _ := verifiedAgent(r)
	return name
}

// hostKept refuses an agent on a host that keeps the operator's memory and KARMAX's tools from its agents
// (daemon.HostKept), before any other check, so that no route of memory serves it.
func hostKept(r *http.Request, ops Ops) error {
	if a := callerAgent(r); a != "" {
		return ops.HostKept(a)
	}
	return nil
}

// requester is who calls the gateway, after operatorWork lets them: an agent
// by its verified name, on its current task by the ledger — never a name or
// task from the request — or a full-scope caller by the name it gives.
func requester(r *http.Request, ops Ops, from string) (daemon.Requester, error) {
	if err := operatorWork(r, ops); err != nil {
		return daemon.Requester{}, err
	}
	if scopeOf(r) == relay {
		name, _ := verifiedAgent(r)
		return daemon.Requester{Name: name, Agent: name, Task: agentTask(ops, name), Watched: func() (bool, error) {
			t, err := watchedTask(r, ops) // leadmemory.go
			return t != nil, err
		}}, nil
	}
	if c := callerOf(r); c != nil {
		from = c.Login
	}
	if from == "" {
		from = ledger.Operator
	}
	return daemon.Requester{Name: from}, nil
}

// agentTask is the open task of a worker, from fleetd's roster: each slot
// of an agent (agent-03:2) is a row with a task of its own.
func agentTask(ops Ops, name string) string {
	for _, row := range ops.Status(time.Now()) {
		if row.Agent == name {
			return row.Task
		}
	}
	return ""
}

// ApprovalCallbacks takes KARMAX's answer to an approval's ask; the approval's own token authenticates it.
// CallbackListen is the one listener that takes it.
type ApprovalCallbacks interface {
	ApprovalCallback(id int64, bearer string, body []byte, now time.Time) error
	CallbackListen() string
}

type listenerKey struct{}

// OnListener marks a listener's requests with its name (api, relay, tailnet): KARMAX's callback is taken on one only.
func OnListener(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, listenerKey{}, name)
}

func listenerOf(r *http.Request) string {
	s, _ := r.Context().Value(listenerKey{}).(string)
	return s
}

// approvalCallback is POST /v1/approvals/{id}/callback: KARMAX's callback, outside the fleet's tokens, on its listener
// only, and rate-limited per approval and address. A missing header is 401; a wrong token, or an approval that is not there, 403.
// Nothing of the token is logged or echoed.
func approvalCallback(ops Ops, limit *callbackLimit) func(http.ResponseWriter, *http.Request) (any, error) {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		cb, err := opsAs[ApprovalCallbacks](ops)
		if err != nil {
			return nil, err
		}
		if l := listenerOf(r); l == "" || l != cb.CallbackListen() {
			return nil, notFound{errors.New("no approval callback on this listener")}
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return nil, badRequest{fmt.Errorf("approval %q: want its number", r.PathValue("id"))}
		}
		if !limit.allow(id, clientIP(r), time.Now()) {
			return nil, tooMany{fmt.Errorf("too many callbacks for approval %d; try again in a minute", id)}
		}
		auth := r.Header.Get("Authorization")
		if auth == "" {
			return nil, unauthorized{errors.New("the approval's callback token is required")}
		}
		bearer, _ := strings.CutPrefix(auth, "Bearer ")
		b, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if err != nil {
			return nil, badRequest{err}
		}
		err = cb.ApprovalCallback(id, bearer, b, time.Now())
		if errors.Is(err, daemon.ErrNoTask) {
			err = forbidden{err} // never say which ids exist
		}
		return map[string]bool{"ok": err == nil}, err
	}
}

// clientIP is the address a request came from, without its port.
func clientIP(r *http.Request) string {
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// callbackLimit keys the callback's limit by the approval a token is presented for, so one KARMAX address answers
// many approvals: 10 tries a minute at one approval from an address, and 120 a minute from an address in all.
type callbackLimit struct{ approval, addr *rateLimit }

func newCallbackLimit() *callbackLimit {
	return &callbackLimit{approval: newRateLimit(10, time.Minute), addr: newRateLimit(120, time.Minute)}
}

func (l *callbackLimit) allow(id int64, addr string, now time.Time) bool {
	return l.addr.allow(addr, now) && l.approval.allow(fmt.Sprintf("%d@%s", id, addr), now)
}

// rateLimit lets each key (an address) n requests in every window.
type rateLimit struct {
	mu     sync.Mutex
	n      int
	window time.Duration
	seen   map[string][]time.Time
}

func newRateLimit(n int, window time.Duration) *rateLimit {
	return &rateLimit{n: n, window: window, seen: map[string][]time.Time{}}
}

func (l *rateLimit) allow(addr string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.seen) > 4096 { // forget the quiet ones
		for a, ts := range l.seen {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
				delete(l.seen, a)
			}
		}
	}
	ts := l.seen[addr]
	for len(ts) > 0 && now.Sub(ts[0]) >= l.window {
		ts = ts[1:]
	}
	if len(ts) >= l.n {
		l.seen[addr] = ts
		return false
	}
	l.seen[addr] = append(ts, now)
	return true
}
