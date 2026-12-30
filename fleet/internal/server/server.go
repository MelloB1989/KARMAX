// Package server is fleetd's HTTP API, which fleetctl talks to.
//
// Three token scopes: Full (you, and the orchestrator) can do everything;
// Relay (every agent container) can read status, tell, ask its assigner a
// question and wait for the answer, report to the operator, and read a
// secret it is granted; Console (fleet-console) reads everything and prompts and rotates
// as the operator. Requests with none are refused, on every listener;
// GET /v1 lists every route and the scopes it allows.
//
// On the tailnet listener (Tailnet) there is no token: the caller is the
// device Tailscale says, tagged admin (Full's scope) or guest, who uses only
// the sandbox agents lent to the device, runs tasks as themselves, and sees
// and closes only their own (allowed.go).
package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/filexfer"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/guide"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// repoPath is a relative path of plain names, none hidden, "..", or one a command takes for a flag.
var repoPath = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*(/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)

// Ops is what the API drives; *daemon.Fleet is the real one.
type Ops interface {
	Status(now time.Time) []daemon.Row
	// IsWorker reports whether a name is a worker of fleet.yaml: an agent,
	// or one of its slots that exists (agent-03:2 with slots: 2).
	IsWorker(name string) bool
	TellKind(ctx context.Context, from, to, text, kind string, now time.Time) error
	Ask(ctx context.Context, from, text string, timeout time.Duration, now time.Time) (daemon.AskReply, error)
	// AskOrchestrator puts one of the operator's sessions' questions to the
	// orchestrator and waits for its answer.
	AskOrchestrator(ctx context.Context, from, text string, timeout time.Duration, now time.Time) (daemon.OrchestratorAnswer, error)
	Answer(ctx context.Context, task, from, text string, now time.Time) (bool, error)
	Assign(ctx context.Context, name, task, from, brief string, now time.Time) error
	// AssignFree is Assign to an agent that is free, by the rule of a run.
	AssignFree(ctx context.Context, name, task, from, brief string, now time.Time) error
	// Holding changes whenever what a worker or a slot beside it works on
	// does; it is read from memory. SessionTasks is what a session was given.
	Holding(worker string) string
	SessionTasks(worker, session string) ([]string, error)
	Followup(ctx context.Context, task, from, text string, now time.Time) error
	Brief(ctx context.Context, task, from, repo, brief string, now time.Time) (daemon.RunReply, error)
	Cancel(ctx context.Context, task, from, reason string, now time.Time) error
	Pick(repo string, now time.Time) daemon.PickReply
	Run(ctx context.Context, in daemon.RunRequest, now time.Time) (daemon.RunReply, error)
	Done(name, task, outcome, branch, pr string, now time.Time) error
	Close(name, task, outcome, branch, pr string, now time.Time) error
	Rotate(name string, dryRun bool, now time.Time) (daemon.RotatePlan, error)
	Enable(name string) error
	Model(name string) (daemon.ModelReply, error)
	SetModel(name, model string, now time.Time) error
	Restore(ctx context.Context, id, onto string, now time.Time) error
	InboxOf(to string, after int64) ([]ledger.Relay, error)
	Wait(ctx context.Context, agent, task string, after int64) (daemon.WaitResult, error)
	WaitNew(ctx context.Context, agent, task, reader string) (daemon.WaitResult, error)
	Result(task string) (daemon.TaskResult, error)

	Events(q daemon.EventsQuery) ([]ledger.Event, error)
	Usage(by string, since time.Time) ([]ledger.UsageRow, error)
	History(agent string, n int) ([]ledger.Session, error)
	Quota() (map[string]ledger.Quota, error)
	// RefreshQuota reads every account's live windows now.
	RefreshQuota(ctx context.Context) error
	Tasks(open bool, agent, assigner string, n int) ([]ledger.Task, error)
	TaskAgent(task string) (*ledger.Task, error)
	Activity(since time.Time, bucket time.Duration, now time.Time) (daemon.ActivityReply, error)
	Today(now time.Time) (daemon.TodayReply, error)
	Peek(ctx context.Context, agent string, n int) (string, error)
	Prompt(ctx context.Context, agent, text string) error
	PutFiles(ctx context.Context, agent, dir string, body io.Reader) (int64, error)
	GetFiles(ctx context.Context, agent, path string, w io.Writer) error
	Rsh(ctx context.Context, agent string, argv []string, stdin io.Reader, stdout io.Writer) (target.Result, error)
	Archives(since time.Time) ([]*archive.Manifest, error)
	Archive(id string) (*daemon.ArchiveDetail, error)
	PruneArchives(before time.Time) (int, error)
	// Cleanup is a cleanup pass now (fleet.yaml cleanup); dry deletes
	// nothing.
	Cleanup(ctx context.Context, dryRun bool, now time.Time) (fleetapi.CleanupReport, error)
	Render() (string, error)

	SecretPut(name string, value []byte, allowShort bool, now time.Time) (warning string, err error)
	SecretWarning(name string) string
	Secrets(now time.Time) ([]ledger.SecretInfo, error)
	SecretGrant(name, task, agent, by string, ttl time.Duration, now time.Time) error
	// SecretGrantLead is SecretGrant for a task known to be a project lead's.
	SecretGrantLead(name, task, agent, by string, ttl time.Duration, now time.Time) error
	SecretGrantProject(name, project, by string, ttl time.Duration, now time.Time) error
	SecretRevoke(name, task, agent string) error
	SecretRevokeProject(name, project string) error
	SecretAudit(name string, since time.Time) ([]ledger.Release, error)
	SecretRemove(name string) error
	SecretRead(agent, name string, now time.Time) ([]byte, error)
	Up(ctx context.Context, hosts []string) (string, error)
	Down(ctx context.Context, hosts []string) (string, error)

	Recall(ctx context.Context, agent, query string, limit int) (*memory.Result, error)
	// HostKept refuses an agent on a host whose fleet.yaml keeps the operator's memory and KARMAX's tools from it.
	HostKept(agent string) error
	Suggest(ctx context.Context, agent, from, text, why string, now time.Time) (string, error)
	KarmaxTools(ctx context.Context, agent string) ([]daemon.GatewayTool, error)
	KarmaxCall(ctx context.Context, who daemon.Requester, tool string, args map[string]any, reason string, timeout time.Duration, now time.Time) (daemon.CallReply, error)
	AwaitApproval(ctx context.Context, who daemon.Requester, id int64) (daemon.CallReply, error)
	Approvals(state string, limit int) ([]ledger.Approval, error)
	// DecideCode decides a request as by; operator says by was verified as the operator, by "" is the full token's. A
	// gate's approval may also need code, sent to the operator's chat.
	DecideCode(id int64, by string, operator, approve bool, reason, code string, now time.Time) (ledger.Approval, error)

	watchOps  // watch.go
	TermOps   // term.go: terminals and screen previews
	AccessOps // access.go
	AWSOps    // aws.go
	RepoOps   // repos.go
}

// Tokens are the bearer tokens, one per scope. Sandboxes are the sandbox
// agents, each with a key of its own that is scope sandbox (sandbox.go).
// OperatorSHA256 is the hex sha256 of the operator's own token: what Full
// may, and the only token that decides a project's approvals; fleetd keeps
// only the hash. Operator is that token in plain, for tests. Leads says
// which project's lead holds a token, if any: scope lead.
type Tokens struct {
	Full, Relay, Console, Operator string
	OperatorSHA256                 string
	Sandboxes                      []string
	Leads                          func(token string) (project string, ok bool)
	// RightsChanged is closed at the next change of a lead's token: an open
	// stream of the lead's then asks Leads again (standing.go).
	RightsChanged func() <-chan struct{}
}

// TokenSHA256 is a token's hex sha256, as OperatorSHA256 holds it.
func TokenSHA256(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// A scope is what a token may do. Each route names the scopes it allows.
type scope string

const (
	none    scope = ""
	full    scope = "full"    // the operator and the orchestrator
	relay   scope = "relay"   // every agent: status, tell, its reports
	console scope = "console" // fleet-console: reads, prompt, rotate, as the operator
	guest   scope = "guest"   // a guest device on the tailnet: its lent agents, its own tasks
	// operator is the operator's own token, and lead a project lead's: each
	// acts as full in the handlers; route() keeps a lead to leadMay.
	operator scope = "operator"
	lead     scope = "lead"
	// callback is a route with no fleet token: the handler checks its own (KARMAX's callback).
	callback scope = "callback"
	// member is a device with no tag whose person is in a group of customize.yaml: whoami and the chat routes.
	member scope = "group"
	// tailscale is a route no token opens: its handler asks who Tailscale says the caller is (chat.go).
	tailscale scope = "tailscale"
)

var (
	everyone = []scope{full, relay, console}
	readers  = []scope{full, console}
	fullOnly = []scope{full}
)

// and is a route's scopes and guest: what a guest device may do too, on its
// lent agents and its own tasks.
func and(s []scope, more scope) []scope { return append(slices.Clone(s), more) }

func (t Tokens) scope(r *http.Request) scope {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	eq := func(want string) bool {
		return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
	}
	switch {
	case eq(t.Full):
		return full
	case eq(t.Relay):
		return relay
	case eq(t.Console):
		return console
	case eq(t.Operator):
		return operator
	case got != "" && t.OperatorSHA256 != "" &&
		subtle.ConstantTimeCompare([]byte(TokenSHA256(got)), []byte(strings.ToLower(t.OperatorSHA256))) == 1:
		return operator
	}
	if t.Leads != nil && got != "" && r.Header.Get("Authorization") != "" {
		if _, ok := t.Leads(got); ok {
			return lead
		}
	}
	if _, ok := t.sandboxOf(got); ok {
		return sandbox
	}
	return none
}

// Version is fleetd's build, set with -ldflags "-X …/server.Version=…".
var Version = "dev"

// Route is one entry of the API's index (GET /v1).
type Route struct {
	Route  string   `json:"route"`
	Scopes []string `json:"scopes"`
}

// Handler is the API. orch, when set, reports the orchestrator's own quota.
func Handler(ops Ops, tok Tokens, orch func() *outbound.Quota) http.Handler {
	h, _ := DrainingHandler(ops, tok, orch)
	return h
}

// errDraining is fleetd shutting down: a long poll it ends is answered 503,
// and fleetctl waits for fleetd to be back and asks again.
var errDraining = errors.New("fleetd is shutting down; try again in a moment")

// DrainingHandler is Handler with a drain: once it is called, every long
// poll in flight (wait, ask, the wait on an approval) ends with a 503 at
// once, and ones that come later get it too. fleetd calls it before it closes
// the ledger, so no poll is answered from a ledger that is gone.
func DrainingHandler(ops Ops, tok Tokens, orch func() *outbound.Quota) (http.Handler, func()) {
	drain := make(chan struct{})
	var once sync.Once
	return handler(ops, tok, orch, drain), func() { once.Do(func() { close(drain) }) }
}

// goneKey holds a *bool, set by the tailnet listener for requests it records (tailnet.go): the API sets it when the
// caller hung up and the handler failed for that reason, so the record says so and not that fleetd failed.
type goneKey struct{}

// clientLeft says that the caller of r closed its request and that err is why the handler failed: r's own context has
// ended and err is a cancellation. A real failure is not one, nor is fleetd draining or shutting down (drain closed).
func clientLeft(r *http.Request, err error, drain <-chan struct{}) bool {
	if err == nil || r.Context().Err() == nil || !errors.Is(err, context.Canceled) || errors.Is(err, errDraining) || errors.Is(err, daemon.ErrStopping) {
		return false
	}
	select {
	case <-drain: // fleetd stops: whatever it cut short is not the caller's doing
		return false
	default:
		return true
	}
}

// markLeft notes on r that its caller left, for the tailnet's record.
func markLeft(r *http.Request, err error, drain <-chan struct{}) {
	if gone, _ := r.Context().Value(goneKey{}).(*bool); gone != nil && clientLeft(r, err, drain) {
		*gone = true
	}
}

// unanswered is a long poll's result that says nothing: it ran out of time
// or was cut short. One that carries an answer is delivered even as fleetd
// drains, since handing it over may have moved a cursor.
func unanswered(v any, err error) bool {
	switch v := v.(type) {
	case daemon.WaitResult:
		return err != nil || v.Reason == "timeout"
	case daemon.AskReply:
		return err != nil || v.TimedOut
	case daemon.CallReply:
		return err != nil || v.Result == nil
	}
	return err != nil
}

// answer writes what a handler returned, with the status its error stands for.
func answer(w http.ResponseWriter, v any, err error) {
	if _, done := v.(streamed); done && err == nil {
		return // the handler wrote the response itself
	}
	var held *daemon.Held
	if errors.As(err, &held) { // taken, to be delivered later: not a failure
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "queued": true, "why": held.Error()})
		return
	}
	var token *daemon.ClaudeTokenError
	if errors.As(err, &token) {
		writeCoded(w, token)
		return
	}
	if err != nil {
		code := http.StatusInternalServerError
		if be, ok := err.(badRequest); ok {
			code, err = http.StatusBadRequest, be.error
		}
		if errors.Is(err, daemon.ErrNoTask) || errors.Is(err, ledger.ErrNoSecret) || errors.Is(err, daemon.ErrNoGrant) {
			err = notFound{err}
		}
		if errors.Is(err, daemon.ErrForbidden) {
			err = forbidden{err}
		}
		if errors.Is(err, daemon.ErrBadInput) {
			code = http.StatusBadRequest
		}
		if errors.Is(err, daemon.ErrRefused) {
			code = http.StatusForbidden
		}
		if errors.Is(err, daemon.ErrMemoryOff) || errors.Is(err, errNotBuilt) {
			code = http.StatusNotImplemented
		}
		if errors.Is(err, daemon.ErrGone) {
			code = http.StatusGone
		}
		if errors.Is(err, errDraining) || errors.Is(err, daemon.ErrStopping) || errors.Is(err, daemon.ErrAssistantAway) {
			code = http.StatusServiceUnavailable
		}
		if ue, ok := err.(unauthorized); ok {
			code, err = http.StatusUnauthorized, ue.error
		}
		if ue, ok := err.(unavailable); ok {
			code, err = http.StatusServiceUnavailable, ue.error
		}
		if ue, ok := err.(unsupported); ok {
			code, err = http.StatusUnsupportedMediaType, ue.error
		}
		if te, ok := err.(tooMany); ok {
			code, err = http.StatusTooManyRequests, te.error
		}
		if _, big := err.(tooLarge); big || errors.Is(err, filexfer.ErrTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		var ot overTailscale
		if errors.As(err, &ot) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(fleetapi.Refusal{Error: err.Error(), Use: fleetapi.UseTailscale})
			return
		}
		if rc, ok := err.(requestConflict); ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(rc.with)
			return
		}
		if errors.Is(err, daemon.ErrConflict) {
			code = http.StatusConflict
			var known namedConflict
			if errors.As(err, &known) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "code": known.code})
				return
			}
			var nf *daemon.NoFreeAgent
			if errors.As(err, &nf) { // say why each agent was passed over
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "candidates": nf.Candidates})
				return
			}
		}
		if ne, ok := err.(notFound); ok {
			code, err = http.StatusNotFound, ne.error
		}
		if fe, ok := err.(forbidden); ok {
			code, err = http.StatusForbidden, fe.error
		}
		writeErr(w, code, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if c, ok := v.(created); ok {
		w.WriteHeader(http.StatusCreated)
		v = c.v
	}
	_ = json.NewEncoder(w).Encode(v)
}

func handler(ops Ops, tok Tokens, orch func() *outbound.Quota, drain <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	// long is a handler that holds its request open: fleetd draining cuts it
	// short with errDraining unless it already has its answer.
	long := func(h func(w http.ResponseWriter, r *http.Request) (any, error)) func(w http.ResponseWriter, r *http.Request) (any, error) {
		return func(w http.ResponseWriter, r *http.Request) (any, error) {
			ctx, cancel := context.WithCancelCause(r.Context())
			defer cancel(nil)
			go func() {
				select {
				case <-drain:
					cancel(errDraining)
				case <-ctx.Done():
				}
			}()
			v, err := h(w, r.WithContext(ctx))
			if errors.Is(context.Cause(ctx), errDraining) && unanswered(v, err) {
				return nil, errDraining
			}
			return v, err
		}
	}
	started := time.Now()
	var index []Route
	may := map[scope][]string{}
	inGroups := memberRoutes(ops)
	noFleet := isDeskOnly(ops) // deskonly.go
	route := func(pattern string, h func(w http.ResponseWriter, r *http.Request) (any, error), allowed ...scope) {
		if noFleet && !deskRoutesOnly[pattern] {
			return
		}
		allowed = withSandboxScope(pattern, allowed)
		tagged := slices.Contains(allowed, guest) // a guest device may ask this by its tag
		forMember := inGroups[pattern]
		if forMember != nil && allow.InTable(pattern) {
			allowed = and(allowed, member)
		}
		names := make([]string, len(allowed))
		for i, a := range allowed {
			names[i] = string(a)
			may[a] = append(may[a], pattern)
		}
		index = append(index, Route{Route: pattern, Scopes: names})
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if crossSite(r) {
				writeErr(w, http.StatusForbidden, fmt.Errorf("a request from a web page (%s): fleetd's API takes none", cmp.Or(r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"))))
				return
			}
			defer notifierOf(ops).looks(r)()
			s := tok.scope(r)
			r = r.WithContext(asked(r, s))
			isOperator, leadOfToken := s == operator, ""
			if c := callerOf(r); c != nil {
				s = c.scope() // the tailnet: who, not a token
				isOperator = c.Role == "admin"
			}
			if slices.Contains(allowed, callback) {
				s, isOperator = callback, false // its handler checks the caller
			}
			if slices.Contains(allowed, tailscale) {
				s, isOperator = tailscale, false // so does this one's
			}
			if s == none {
				writeErr(w, http.StatusUnauthorized, fmt.Errorf("a fleet token is required (FLEET_TOKEN)"))
				return
			}
			switch s {
			case operator:
				s = full
			case lead:
				st, project, ok := tok.leadStanding(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
				if !ok { // taken away since tok.scope looked
					writeErr(w, http.StatusUnauthorized, errLeadOver)
					return
				}
				leadOfToken = project
				if st != nil {
					r = r.WithContext(context.WithValue(r.Context(), standingKey{}, st))
				}
				if !leadMay(r.Method, pattern, allowed) {
					writeErr(w, http.StatusForbidden, fmt.Errorf("a project lead's token may read, run tasks and queue merges; not %s", pattern))
					return
				}
				s = full
			}
			if forMember != nil && (s == member || s == guest) {
				c := callerOf(r)
				given := c.given(pattern)
				if s == member && !given { // its groups have not this one
					writeErr(w, http.StatusForbidden, c.refuses(strings.Join(allow.For(pattern), " or "), ""))
					return
				}
				if given {
					var own func(http.ResponseWriter, *http.Request) (any, error)
					if s == guest && tagged {
						own = h
					}
					v, err := long(live(asMember(forMember, own)))(w, r.WithContext(context.WithValue(r.Context(), scopeKey{}, s)))
					markLeft(r, err, drain)
					answer(w, v, err)
					return
				}
			}
			if !slices.Contains(allowed, s) {
				who := fmt.Sprintf("this token (scope %s)", s)
				if c := callerOf(r); c != nil {
					who = fmt.Sprintf("%s (%s)", c.Login, c.Role)
				}
				writeErr(w, http.StatusForbidden, fmt.Errorf("%s may: %s", who, strings.Join(may[s], ", ")))
				return
			}
			ctx := context.WithValue(r.Context(), scopeKey{}, s)
			ctx = context.WithValue(ctx, operatorKey{}, isOperator)
			if leadOfToken != "" {
				ctx = context.WithValue(ctx, leadKey{}, leadOfToken)
				if n, err := opsAs[leadNamer](ops); err == nil {
					ctx = context.WithValue(ctx, leadNameKey{}, n.LeadName(leadOfToken))
				}
			}
			v, err := h(w, r.WithContext(ctx))
			markLeft(r, err, drain)
			answer(w, v, err)
		})
	}
	ok := map[string]bool{"ok": true}

	if m := deskMemoryOf(ops); m != nil {
		mux.HandleFunc("POST /v1/desk/memory", m.serve) // by a key of its own
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		out := map[string]any{"version": Version, "uptime_s": int64(time.Since(started).Seconds())}
		if noFleet {
			out["kind"] = "desk" // a client knows it before it sends a token
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	route("GET /v1", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return index, nil
	}, and(everyone, guest)...)
	route("GET /v1/whoami", func(w http.ResponseWriter, r *http.Request) (any, error) {
		s := scopeOf(r)
		name := ledger.Operator
		if s == relay || s == sandbox {
			name = "agent"
			if a, ok := verifiedAgent(r); ok {
				name = a // the worker its container's key proved
			}
		}
		if isOperator(r) && callerOf(r) == nil {
			s = operator
		}
		if _, ok := leadOf(r); ok {
			s, name = lead, leadName(r)
		}
		out := map[string]any{"scope": string(s), "name": name}
		if (s == full || s == relay || s == operator) && karmaxOff(ops) != nil {
			out["karmax"] = "off" // fleetctl mcp offers no karmax tool then
		}
		if k := memoryKind(r, ops); k != "" && !noFleet {
			out["memory"] = k
		}
		if c := callerOf(r); c != nil {
			out["name"], out["device"], out["role"] = c.Login, c.Device, c.Role
			if s == guest {
				out["lent"] = strings.Join(c.Lent, ",")
			}
			if g, a := c.chat().says(); a != "" {
				out["groups"], out["access"] = g, a
			}
			if g := groupsOf(ops); s == full && g.Warning() != "" {
				out["warning"] = g.Warning()
			}
			claudeTokenAsks(out, r, ops)
			if r.URL.Query().Get("detail") == "1" && c.Named { // a key of its own type, for whoever asks for it
				more := map[string]any{"allow": c.detail()}
				for k, v := range out {
					more[k] = v
				}
				return more, nil
			}
		}
		return out, nil
	}, append(slices.Clone(everyone), guest, member)...)
	route("GET /v1/status", func(w http.ResponseWriter, r *http.Request) (any, error) {
		rows := ops.Status(time.Now())
		if all, lent := lentAgents(r); !all {
			out := map[string]any{"agents": newSight(r, ops).blank(lentRows(rows, lent))} // a guest's agents, and nothing of the orchestrator
			return out, nil
		}
		out := map[string]any{"agents": newSight(r, ops).blank(rows)}
		_, lead := leadOf(r)
		if w, ok := innerOps(ops).(interface{ Warnings() []string }); ok && !lead && len(w.Warnings()) > 0 {
			out["warnings"] = w.Warnings() // a lead that can act as the operator: the TUI's banner
		}
		if orch != nil {
			if q := orch(); q != nil {
				out["orchestrator"] = q
			}
		}
		return out, nil
	}, and(everyone, guest)...)
	route("POST /v1/tell", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, To, Text, Kind string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if !ledger.ValidKind(in.Kind) {
			return nil, badRequest{fmt.Errorf("kind %q: want report, question or progress", in.Kind)}
		}
		switch scopeOf(r) {
		case console:
			in.From = ledger.Operator // the console is the operator's keyboard
		case sandbox:
			var err error
			if in.From, err = sandboxTell(r, ops, in.From, in.To); err != nil {
				return nil, err
			}
		case relay:
			if ledger.IsPerson(in.From) {
				return nil, forbidden{fmt.Errorf("an agent does not speak as %s: only that person does", in.From)}
			}
			// An agent tells only with its key, and as itself only.
			name, ok := verifiedAgent(r)
			if !ok {
				return nil, forbidden{fmt.Errorf("an agent proves who it is with its FLEET_AGENT_KEY (%s) to tell", identity.Header)}
			}
			if in.From != "" && in.From != name {
				return nil, forbidden{fmt.Errorf("this is %s's key: it does not speak as %s", name, in.From)}
			}
			in.From = name
		}
		asLead(r, &in.From)
		if in.From == "" || in.To == "" || strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("tell needs from, to and text")}
		}
		if _, lead := leadOf(r); lead && ops.IsWorker(in.To) { // a word goes into the session it is in
			if err := mayAct(r, ops, steer, subject{Agent: in.To}); err != nil {
				return nil, err
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		return ok, ops.TellKind(ctx, in.From, in.To, in.Text, in.Kind, time.Now())
	}, everyone...)
	route("POST "+fleetapi.PathKarmaxAsk, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, Text, Timeout string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if scopeOf(r) == console {
			in.From = ledger.Operator // the console is the operator's keyboard
		}
		if in.From == "" || strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("a question for the orchestrator needs from and text")}
		}
		timeout := daemon.DefaultOrchestratorAskTimeout
		if in.Timeout != "" {
			var err error
			if timeout, err = time.ParseDuration(in.Timeout); err != nil || timeout <= 0 {
				return nil, badRequest{fmt.Errorf("timeout %q: want a duration like 10m", in.Timeout)}
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout+3*time.Minute)
		defer cancel()
		return ops.AskOrchestrator(ctx, in.From, in.Text, timeout, time.Now())
	})), readers...)
	route("POST /v1/ask", long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var err error
		var in struct{ From, Text, Timeout string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.From, err = provenFrom(r, in.From); err != nil {
			return nil, err
		}
		if in.From == "" || strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("ask needs from and text")}
		}
		timeout := daemon.DefaultAskTimeout
		if in.Timeout != "" {
			if timeout, err = time.ParseDuration(in.Timeout); err != nil || timeout <= 0 {
				return nil, badRequest{fmt.Errorf("timeout %q: want a duration like 30m", in.Timeout)}
			}
		}
		// It holds the request open for the answer, and may wait for nothing
		// else: its question is the agent's own, under the agent's own task.
		ctx, cancel := context.WithTimeout(r.Context(), timeout+time.Minute)
		defer cancel()
		return ops.Ask(ctx, in.From, in.Text, timeout, time.Now())
	})), relay)
	route("POST /v1/assign", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Agent, Task, From, Brief string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Agent == "" || in.Task == "" {
			return nil, badRequest{fmt.Errorf("assign needs agent and task")}
		}
		if in.From == "" {
			in.From = ledger.Operator
		}
		asLead(r, &in.From)
		if err := mayAct(r, ops, names, subject{Task: in.Task}); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		if _, lead := leadOf(r); lead { // never over what an agent holds or leaves on its screen
			return ok, newSight(r, ops).refusal(ops.AssignFree(ctx, in.Agent, in.Task, in.From, in.Brief, time.Now()))
		}
		return ok, ops.Assign(ctx, in.Agent, in.Task, in.From, in.Brief, time.Now())
	}, fullOnly...)
	route("POST /v1/run", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Brief, Repo, Agent, From, Task, Queue, Model, Project, Kind, Branch string
			Attach                                                              bool
			Skills                                                              []string
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Brief) == "" {
			return nil, badRequest{fmt.Errorf("run needs a brief")}
		}
		if in.Repo != "" && !repoPath.MatchString(in.Repo) {
			return nil, badRequest{fmt.Errorf("repo %q: want a relative path of plain names under the code directory", in.Repo)}
		}
		var queue time.Duration
		if in.Queue != "" {
			var err error
			if queue, err = time.ParseDuration(in.Queue); err != nil || queue < 0 {
				return nil, badRequest{fmt.Errorf("queue %q: want a duration like 30m", in.Queue)}
			}
		}
		limit := 0
		var among []string
		if c := callerOf(r); c != nil && scopeOf(r) == guest {
			in.From, limit = memberFrom(c, in.From), c.MaxOpen // a guest runs as themselves (or a session of theirs), and only so many
			if _, among = lentAgents(r); len(among) == 0 {
				return nil, forbidden{fmt.Errorf("no agents are lent to this device: ask the fleet's operator (fleetctl access lend)")}
			}
			if in.Agent != "" && !mayUseAgent(r, in.Agent) {
				return nil, forbidden{fmt.Errorf("%s is not lent to this device: yours are %s", in.Agent, strings.Join(among, ", "))}
			}
		}
		asLead(r, &in.From)
		if scopeOf(r) != full && (in.Project != "" || in.Kind != "" || in.Branch != "" || len(in.Skills) > 0) {
			return nil, forbidden{fmt.Errorf("a task's branch, skills and a project's library are the operator's side's to give")}
		}
		if err := leadProject(r, in.Project); err != nil {
			return nil, err
		}
		if err := mayAct(r, ops, names, subject{Task: in.Task}); err != nil {
			return nil, err
		}
		if g, err := opsAs[ProjectCloseOps](ops); err == nil && in.Project != "" {
			if err := g.ProjectWritable(in.Project); err != nil {
				return nil, err
			}
		}
		// still is asked as the run is placed, which may be long after it was
		// asked for: who may run it, and on what, is as it is then.
		still := func() ([]string, error) {
			switch err := standingOf(r).read(); {
			case isUnreadable(err) && !isAdmin(r):
				return nil, fmt.Errorf("%w: %v", daemon.ErrConflict, err) // a queued run looks again
			case err != nil && !isUnreadable(err):
				return nil, forbidden{err}
			}
			if scopeOf(r) != guest {
				return nil, nil
			}
			_, lent := lentAgents(r)
			if len(lent) == 0 || in.Agent != "" && !mayUseAgent(r, in.Agent) {
				return nil, forbidden{errUnlent}
			}
			return lent, nil
		}
		// A queued run holds the request open for the queue time.
		ctx, cancel := context.WithTimeout(r.Context(), queue+daemon.FreshHold+3*time.Minute)
		defer cancel()
		rep, err := ops.Run(ctx, daemon.RunRequest{Brief: in.Brief, Repo: in.Repo, Agent: in.Agent, From: in.From,
			Task: in.Task, Model: in.Model, Queue: queue, Limit: limit, Attach: in.Attach,
			Among: among, Still: still, AdminWork: adminScope(r), Skills: in.Skills, Project: in.Project, Kind: in.Kind, Branch: in.Branch}, time.Now())
		return rep, newSight(r, ops).refusal(err)
	}, and(fullOnly, guest)...)
	route("GET /v1/pick", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if all, lent := lentAgents(r); !all {
			if len(lent) == 0 {
				return daemon.PickReply{Candidates: []daemon.Candidate{}}, nil // nothing lent: nobody to pick
			}
			return newSight(r, ops).pick(ops.PickAmong(r.URL.Query().Get("repo"), lent, time.Now())), nil
		}
		return newSight(r, ops).pick(ops.Pick(r.URL.Query().Get("repo"), time.Now())), nil
	}, and(readers, guest)...)
	route("POST /v1/done", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Agent, Task, Outcome, Branch, PR string
			KeepSession                      bool `json:"keep_session"`
			Learned                          []string
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Agent == "" && in.Task == "" {
			return nil, badRequest{fmt.Errorf("done needs agent or task")}
		}
		if err := mayAct(r, ops, closes, subject{Task: in.Task}); err != nil {
			return nil, err
		}
		if !adminScope(r) {
			in.Agent = "" // the task's own agent, not one a lead or a guest names
		}
		learned, err := learnedDone(r, ops, in.Task, in.Outcome, in.Learned) // leadmemory.go
		if err != nil {
			return nil, err
		}
		end := ops.Done
		if in.KeepSession {
			end = ops.Close
		}
		if err := end(in.Agent, in.Task, in.Outcome, in.Branch, in.PR, time.Now()); err != nil {
			return nil, err
		}
		learned()
		return ok, nil
	}, and(fullOnly, guest)...)
	route("POST /v1/tasks/{id}/followup", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, Text string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("followup needs text")}
		}
		if err := mayAct(r, ops, steer, subject{Task: r.PathValue("id")}); err != nil {
			return nil, err
		}
		if in.From == "" {
			in.From = ledger.Operator
		}
		if c := callerOf(r); c != nil && scopeOf(r) == guest {
			in.From = memberFrom(c, in.From)
		}
		asLead(r, &in.From)
		ctx, cancel := context.WithTimeout(r.Context(), daemon.FreshHold+3*time.Minute)
		defer cancel()
		return followup(ctx, ops, r.PathValue("id"), in.From, in.Text)
	}, and(fullOnly, guest)...)
	route("POST /v1/tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, Reason string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := mayAct(r, ops, stops, subject{Task: r.PathValue("id")}); err != nil {
			return nil, err
		}
		if in.From == "" {
			in.From = ledger.Operator
		}
		if c := callerOf(r); c != nil && scopeOf(r) == guest {
			in.From = memberFrom(c, in.From)
		}
		asLead(r, &in.From)
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		return ok, ops.Cancel(ctx, r.PathValue("id"), in.From, in.Reason, time.Now())
	}, and(fullOnly, guest)...)
	route("POST /v1/tasks/{id}/answer", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, Text string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("answer needs text")}
		}
		id := r.PathValue("id")
		if err := mayAct(r, ops, steer, subject{Task: id}); err != nil && !leadHanded(r, ops, id) {
			return nil, err
		}
		if in.From == "" && scopeOf(r) != relay {
			in.From = ledger.Operator
		}
		switch c := callerOf(r); {
		case c != nil && scopeOf(r) == guest:
			in.From = memberFrom(c, in.From)
		case scopeOf(r) == relay:
			// An agent answers only what it assigned: a peer's question, not a
			// task someone else gave (mayAct).
			var err error
			if in.From, err = provenFrom(r, in.From); err != nil {
				return nil, err
			}
		}
		asLead(r, &in.From)
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		blocked, err := ops.Answer(ctx, id, in.From, in.Text, time.Now())
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "answered": blocked}, nil
	}, and(and(fullOnly, relay), guest)...)

	route("POST /v1/tasks/{id}/brief", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ From, Repo, Brief string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := mayAct(r, ops, steer, subject{Task: r.PathValue("id")}); err != nil {
			return nil, err
		}
		if c := callerOf(r); c != nil && scopeOf(r) == guest {
			in.From = memberFrom(c, in.From)
		}
		asLead(r, &in.From)
		ctx, cancel := context.WithTimeout(r.Context(), daemon.FreshHold+3*time.Minute)
		defer cancel()
		rep, err := ops.Brief(ctx, r.PathValue("id"), in.From, in.Repo, in.Brief, time.Now())
		if err != nil {
			return nil, newSight(r, ops).refusal(err)
		}
		return struct {
			OK bool `json:"ok"`
			daemon.RunReply
		}{true, rep}, nil
	}, and(fullOnly, guest)...)
	route("PUT /v1/agents/{agent}/files", func(w http.ResponseWriter, r *http.Request) (any, error) {
		agent := r.PathValue("agent")
		if err := mayAct(r, ops, steer, subject{Agent: agent}); err != nil {
			return nil, err
		}
		ctx, cancel := whileSeen(r.Context(), r, ops, subject{Agent: agent})
		defer cancel()
		defer stopReading(ctx, w)()
		n, err := ops.PutFiles(ctx, agent, r.URL.Query().Get("path"), r.Body)
		return map[string]any{"ok": true, "bytes": n}, because(ctx, err)
	}, and(fullOnly, guest)...)
	route("GET /v1/agents/{agent}/files", func(w http.ResponseWriter, r *http.Request) (any, error) {
		agent := r.PathValue("agent")
		if err := maySee(r, ops, subject{Agent: agent}); err != nil {
			return nil, err
		}
		w.Header().Set("Trailer", "X-Fleet-Error")
		sw := &startWriter{w: w, contentType: "application/x-tar"}
		ctx, cancel := whileSeen(r.Context(), r, ops, subject{Agent: agent})
		defer cancel()
		err := because(ctx, ops.GetFiles(ctx, agent, r.URL.Query().Get("path"), sw))
		if err != nil && !sw.started {
			return nil, err
		}
		if err != nil { // the status is sent: the trailer says why the stream stops
			w.Header().Set("X-Fleet-Error", oneLine(err.Error()))
		}
		sw.start()
		return streamed{}, nil
	}, and(fullOnly, guest)...)
	route("POST /v1/agents/{agent}/rsh", func(w http.ResponseWriter, r *http.Request) (any, error) {
		// Both ways at once: the command reads the request while it writes
		// the response.
		if err := mayAct(r, ops, steer, subject{Agent: r.PathValue("agent")}); err != nil {
			return nil, err
		}
		_ = http.NewResponseController(w).EnableFullDuplex()
		w.Header().Set("Trailer", "X-Fleet-Exit, X-Fleet-Stderr, X-Fleet-Error")
		sw := &startWriter{w: w, contentType: "application/octet-stream", flush: true}
		if r.Header.Get("Expect") != "" {
			// Go (1.26.11 on) takes the body's lock to write the header of
			// a 100-continue request, and a blocked read below holds it: an
			// older fleetctl's rsync would wait for ever. An empty read sends
			// the 100 Continue and returns at the body's first chunk; the
			// header then goes while no read holds the lock.
			_, _ = r.Body.Read(nil)
			sw.start()
			_ = http.NewResponseController(w).Flush()
		}
		ctx, cancel := whileSeen(r.Context(), r, ops, subject{Agent: r.PathValue("agent")})
		defer cancel()
		defer stopReading(ctx, w)()
		res, err := ops.Rsh(ctx, r.PathValue("agent"), r.URL.Query()["arg"], r.Body, sw)
		err = because(ctx, err)
		if err != nil && !sw.started {
			return nil, err
		}
		if err != nil {
			w.Header().Set("X-Fleet-Error", oneLine(err.Error()))
		}
		sw.start()
		w.Header().Set("X-Fleet-Exit", strconv.Itoa(res.Exit))
		w.Header().Set("X-Fleet-Stderr", url.QueryEscape(res.Stderr))
		return streamed{}, nil
	}, and(fullOnly, guest)...)
	route("POST /v1/rotate", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Agent  string
			DryRun bool `json:"dry_run"`
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		plan, err := ops.Rotate(in.Agent, in.DryRun, time.Now())
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "dry_run": in.DryRun, "closes": plan.Closes, "when": plan.When}, nil
	}, readers...)
	route("POST /v1/enable", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Agent string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return ok, ops.Enable(in.Agent)
	}, fullOnly...)
	route("GET /v1/agents/{agent}/model", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.Model(r.PathValue("agent"))
	}, readers...)
	route("POST /v1/agents/{agent}/model", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Model string
			Reset bool
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Reset == (in.Model != "") {
			return nil, badRequest{fmt.Errorf("model needs a model, or reset")}
		}
		return ok, ops.SetModel(r.PathValue("agent"), in.Model, time.Now())
	}, fullOnly...)
	route("POST /v1/restore", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Archive, Agent string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Archive == "" {
			return nil, badRequest{fmt.Errorf("restore needs archive")}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		return ok, ops.Restore(ctx, in.Archive, in.Agent, time.Now())
	}, fullOnly...)
	route("GET /v1/inbox", func(w http.ResponseWriter, r *http.Request) (any, error) {
		after, err := intParam(r, "after")
		if err != nil {
			return nil, err
		}
		to := r.URL.Query().Get("to") // a session's inbox; the operator's by default
		if to == "" {
			to = ledger.Operator
		}
		if _, ok := leadOf(r); ok {
			to = leadName(r) // a lead reads its own inbox only
		}
		msgs, err := ops.InboxOf(to, after)
		if msgs == nil {
			msgs = []ledger.Relay{}
		}
		return msgs, err
	}, readers...)
	route("GET /v1/wait", long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		after, err := intParam(r, "after")
		if err != nil {
			return nil, err
		}
		timeout := 30 * time.Minute
		if s := q.Get("timeout"); s != "" {
			if timeout, err = time.ParseDuration(s); err != nil || timeout <= 0 {
				return nil, badRequest{fmt.Errorf("timeout %q: want e.g. 30m", s)}
			}
		}
		if q.Get("agent") == "" && q.Get("task") == "" {
			return nil, badRequest{fmt.Errorf("wait needs agent or task")}
		}
		// A guest waits on a task of theirs (own needs one): by agent alone
		// is the operator's inbox.
		agent := q.Get("agent")
		if err := own(r, ops, q.Get("task")); err != nil {
			return nil, err
		}
		if scopeOf(r) == guest || scopeOf(r) == sandbox {
			agent = ""
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		if p, ok := leadOf(r); ok {
			ctx = daemon.LeadWaits(ctx, p)
		}
		if reader := q.Get("new"); reader != "" {
			// Only what this reader has not been handed: their cursor, kept here.
			if c := callerOf(r); c != nil && scopeOf(r) == guest {
				reader = memberFrom(c, reader)
			}
			if scopeOf(r) == sandbox {
				reader, _ = verifiedAgent(r)
			}
			return handed(w, r)(ops.WaitNew(ctx, agent, q.Get("task"), reader))
		}
		return handed(w, r)(ops.Wait(ctx, agent, q.Get("task"), after))
	})), and(readers, guest)...)
	route("GET /v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := own(r, ops, r.PathValue("id")); err != nil {
			return nil, err
		}
		res, err := ops.Result(r.PathValue("id"))
		if p, ok := leadOf(r); ok && err == nil {
			if l, err := opsAs[leadReader](ops); err == nil {
				l.LeadRead(p, res.Task.ID, res.Reports)
			}
		}
		return res, err
	}, and(readers, guest)...)
	route("GET /v1/guide", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]string{"text": guide.Text()}, nil
	}, and(readers, guest)...)
	route("GET /v1/events", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		after, err := intParam(r, "after")
		if err != nil {
			return nil, err
		}
		limit, err := intParam(r, "limit")
		if err != nil {
			return nil, err
		}
		newest, err := intParam(r, "newest")
		if err != nil {
			return nil, err
		}
		// A cursor reads the ledger from its start unless told otherwise;
		// without one the window is the last two hours.
		def := "2h"
		if q.Has("after") {
			def = ""
		}
		since, err := sinceParam(r, def)
		if err != nil {
			return nil, err
		}
		eq := daemon.EventsQuery{Agent: q.Get("agent"), Since: since, After: after, Kinds: splitList(q.Get("kinds")), Limit: int(limit)}
		if newest > 0 {
			eq.Newest, eq.Limit = true, int(newest)
		}
		if eq.Agent != "" && !mayUseAgent(r, eq.Agent) && scopeOf(r) == guest {
			return nil, forbidden{fmt.Errorf("%s is not lent to this device", eq.Agent)}
		}
		return newSight(r, ops).events(eq)
	}, and(readers, guest)...)
	route("GET /v1/usage", func(w http.ResponseWriter, r *http.Request) (any, error) {
		since, err := sinceParam(r, "7d")
		if err != nil {
			return nil, err
		}
		by := r.URL.Query().Get("by")
		all, lent := lentAgents(r)
		if !all {
			by = "agent" // a guest's own agents' usage, never the fleet's by model
		}
		rows, err := ops.Usage(by, since)
		if err != nil {
			return nil, badRequest{err}
		}
		if !all {
			rows = slices.DeleteFunc(rows, func(u ledger.UsageRow) bool { return !slices.Contains(lent, identity.Base(u.Key)) })
		}
		return rows, nil
	}, and(readers, guest)...)
	route("GET /v1/history", func(w http.ResponseWriter, r *http.Request) (any, error) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		return newSight(r, ops).history(r.URL.Query().Get("agent"), n)
	}, readers...)
	route("POST "+fleetapi.PathQuotaRefresh, func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]bool{"ok": true}, ops.RefreshQuota(r.Context())
	}, readers...)
	route("GET "+api.PathList, func(http.ResponseWriter, *http.Request) (any, error) {
		o, err := opsAs[interface{ DevpodList() (api.List, error) }](ops)
		if err != nil {
			return nil, err
		}
		l, err := o.DevpodList()
		if err != nil {
			return nil, notFound{err}
		}
		return l, nil
	}, full)
	claudeTokenRoutes(route, ops)
	peopleRoutes(route, ops)
	route("DELETE "+api.PathList+"/{owner}", func(_ http.ResponseWriter, r *http.Request) (any, error) {
		o, err := opsAs[interface {
			EndDevpod(ctx context.Context, owner, by string) error
		}](ops)
		if err != nil {
			return nil, err
		}
		by := "operator"
		if c := callerOf(r); c != nil && c.Login != "" {
			by = c.Login
		}
		if err := o.EndDevpod(r.Context(), r.PathValue("owner"), by); errors.Is(err, daemon.ErrNoDevpod) {
			return nil, notFound{err}
		} else if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}, full)
	route("GET /v1/quota", func(w http.ResponseWriter, r *http.Request) (any, error) {
		qs, err := ops.Quota()
		if all, lent := lentAgents(r); !all && err == nil {
			mine := map[string]bool{} // the accounts of the guest's agents
			for _, row := range lentRows(ops.Status(time.Now()), lent) {
				mine[row.Account] = true
			}
			for k := range qs {
				if !mine[k] {
					delete(qs, k)
				}
			}
		}
		return qs, err
	}, and(readers, guest)...)
	route("GET /v1/tasks", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		n, err := intParam(r, "n")
		if err != nil {
			return nil, err
		}
		var by string
		if c := callerOf(r); c != nil && scopeOf(r) == guest {
			by = c.Login // a guest's own
		}
		if _, ok := leadOf(r); ok {
			by = leadName(r) // a lead's own
		}
		ts, err := ops.Tasks(q.Get("open") == "1" || q.Get("open") == "true", q.Get("agent"), by, int(n))
		return newSight(r, ops).tasksSeen(ts), err
	}, and(readers, guest)...)
	route("GET /v1/activity", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		var since time.Time
		if q.Get("since") != "" {
			var err error
			if since, err = sinceParam(r, ""); err != nil {
				return nil, err
			}
		}
		var bucket time.Duration
		if s := q.Get("bucket"); s != "" {
			var err error
			if bucket, err = time.ParseDuration(s); err != nil || bucket < time.Second {
				return nil, badRequest{fmt.Errorf("bucket %q: want e.g. 15m", s)}
			}
		}
		a, err := ops.Activity(since, bucket, time.Now())
		if all, lent := lentAgents(r); !all && err == nil {
			for k := range a.Agents {
				if !slices.Contains(lent, identity.Base(k)) {
					delete(a.Agents, k)
				}
			}
		}
		return a, err
	}, and(readers, guest)...)
	route("GET /v1/today", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.Today(time.Now())
	}, readers...)
	route("GET /v1/peek", func(w http.ResponseWriter, r *http.Request) (any, error) {
		agent := r.URL.Query().Get("agent")
		if agent == "" {
			return nil, badRequest{fmt.Errorf("peek needs agent")}
		}
		n, err := intParam(r, "n")
		if err != nil {
			return nil, err
		}
		if err := maySee(r, ops, subject{Screen: agent}); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		text, err := ops.Peek(ctx, agent, int(n))
		if err := maySee(r, ops, subject{Screen: agent}); err != nil {
			return nil, err // it went on to other work while the screen was read
		}
		return map[string]string{"agent": agent, "text": text}, err
	}, and(readers, guest)...)
	route("POST /v1/prompt", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Agent, Text string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Agent == "" || strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("prompt needs agent and text")}
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
		defer cancel()
		return ok, ops.Prompt(ctx, in.Agent, in.Text)
	}, readers...)
	route("GET /v1/archives", func(w http.ResponseWriter, r *http.Request) (any, error) {
		since, err := sinceParam(r, "")
		if err != nil {
			return nil, err
		}
		ms, err := ops.Archives(since)
		return newSight(r, ops).archives(ms), err
	}, readers...)
	route("GET /v1/archives/{id...}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.Archive(r.PathValue("id"))
	}, fullOnly...)
	route("DELETE /v1/archives", func(w http.ResponseWriter, r *http.Request) (any, error) {
		older := r.URL.Query().Get("older")
		if older == "" {
			return nil, badRequest{fmt.Errorf("prune needs older, e.g. 180d (archives are otherwise kept forever)")}
		}
		before, err := ParseSince(older, time.Now())
		if err != nil {
			return nil, badRequest{err}
		}
		n, err := ops.PruneArchives(before)
		return map[string]int{"removed": n}, err
	}, fullOnly...)
	// A pass walks every agent's /work and caches: minutes. It is the
	// fleet's, not the caller's: one who gives up (or fleetd stopping) is
	// answered at once, and the pass goes on to its end.
	route("POST "+fleetapi.PathCleanup, long(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.CleanupRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		type result struct {
			rep fleetapi.CleanupReport
			err error
		}
		done := make(chan result, 1)
		go func() {
			var x result
			x.err = panics.Caught("the cleanup", log.Printf, func() (err error) {
				x.rep, err = ops.Cleanup(r.Context(), in.DryRun, time.Now())
				return err
			})
			done <- x
		}()
		select {
		case x := <-done:
			return x.rep, x.err
		case <-r.Context().Done():
			return nil, context.Cause(r.Context())
		}
	}), fullOnly...)
	route("POST "+fleetapi.PathCleanupRelease, long(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.CleanupRelease
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Target) == "" {
			return nil, badRequest{fmt.Errorf("release needs a task or a worktree's path")}
		}
		wo, err := opsAs[WorktreeOps](ops)
		if err != nil {
			return nil, err
		}
		return wo.ReleaseWorktrees(r.Context(), in.Target, in.Drop, time.Now())
	}), fullOnly...)
	route("GET /v1/memory/recall", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := hostKept(r, ops); err != nil {
			return nil, err
		}
		shared, none := sharedFor(r, ops)
		q := r.URL.Query().Get("q")
		limit, err := intParam(r, "limit")
		var own []memory.Memory
		if err == nil {
			var ok bool
			if own, ok, err = agentNotes(r, ops, q, int(limit)); err != nil { // leadmemory.go
				return nil, err
			}
			if none != nil && ok && strings.TrimSpace(q) != "" { // its project's notes, and nothing else
				return &memory.Result{Query: q, Namespace: memory.AskedProject, Asked: memory.AskedProject, Memories: append([]memory.Memory{}, own...)}, nil
			}
		}
		if none != nil {
			return nil, none
		}
		if strings.TrimSpace(q) == "" {
			return nil, badRequest{fmt.Errorf("recall needs q, what to search for")}
		}
		if err != nil {
			return nil, err
		}
		var res *memory.Result
		if shared != nil {
			res, err = peopleMemoryOf(ops).recall(r.Context(), *shared, q, int(limit))
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
			defer cancel()
			res, err = ops.Recall(ctx, callerAgent(r), q, int(limit))
		}
		if err != nil && len(own) > 0 {
			return &memory.Result{Query: q, Namespace: memory.AskedProject, Asked: memory.AskedProject, Memories: own}, nil
		}
		if err == nil && res != nil {
			res.Memories = append(own, res.Memories...)
		}
		return res, err
	}, full, relay)
	route("POST /v1/memory/suggest", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := hostKept(r, ops); err != nil {
			return nil, err
		}
		shared, err := sharedFor(r, ops)
		if err != nil {
			return nil, err
		}
		var in struct{ From, Text, Why string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{fmt.Errorf("suggest needs text, the fact to keep")}
		}
		if name, ok := verifiedAgent(r); ok && scopeOf(r) == relay {
			in.From = name
		}
		if in.From == "" {
			in.From = ledger.Operator
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
		defer cancel()
		if shared != nil {
			if c := callerOf(r); c != nil {
				in.From = c.Login // a person speaks for themselves
			}
			return peopleMemoryOf(ops).suggest(ctx, in.From, in.Text, in.Why)
		}
		to, err := ops.Suggest(ctx, callerAgent(r), in.From, in.Text, in.Why, time.Now())
		return map[string]any{"ok": err == nil, "to": to}, err
	}, full, relay)
	// Secrets: the full scope keeps and grants them; an agent reads one it is
	// granted, as the agent its identity says (never a name it sends), and
	// fleetd decides the rest from the ledger (daemon.SecretRead). A value
	// is only ever in a put's body and a read's answer.
	route("POST /v1/secrets", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Name       string
			Value      []byte
			AllowShort bool `json:"allow_short"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(&in); err != nil {
			return nil, badRequest{fmt.Errorf("bad JSON body: want name and a base64 value")} // the decoder's words may quote it
		}
		warn, err := ops.SecretPut(in.Name, in.Value, in.AllowShort, time.Now())
		return warned(warn), err
	}, fullOnly...)
	route("GET /v1/secrets", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.Secrets(time.Now())
	}, fullOnly...)
	route("POST /v1/secrets/{name}/grant", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Task, Agent, Project, TTL, From string
			Yes                             bool // to a task a project's lead gave, too
		}
		if err := body(r, &in); err != nil {
			return nil, err
		}
		var ttl time.Duration
		if in.TTL != "" {
			var err error
			if ttl, err = time.ParseDuration(in.TTL); err != nil || ttl <= 0 {
				return nil, badRequest{fmt.Errorf("ttl %q: want a duration like 2h", in.TTL)}
			}
		}
		by := ledger.Operator
		if c := callerOf(r); c != nil {
			by = c.Login
		} else if in.From != "" && !strings.Contains(in.From, "@") { // a session or the orchestrator: a person is their device
			by = in.From
		}
		if in.Project != "" {
			if in.Task != "" || in.Agent != "" {
				return nil, badRequest{fmt.Errorf("grant to a task, an agent or a project, one of them")}
			}
			if err := ops.SecretGrantProject(r.PathValue("name"), in.Project, by, ttl, time.Now()); err != nil {
				return nil, err
			}
			return warned(ops.SecretWarning(r.PathValue("name"))), nil
		}
		grant := ops.SecretGrant
		if in.Yes {
			grant = ops.SecretGrantLead
		}
		if err := grant(r.PathValue("name"), in.Task, in.Agent, by, ttl, time.Now()); err != nil {
			return nil, err
		}
		return warned(ops.SecretWarning(r.PathValue("name"))), nil
	}, fullOnly...)
	route("POST /v1/secrets/{name}/revoke", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct{ Task, Agent, Project string }
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if in.Project != "" {
			if in.Task != "" || in.Agent != "" {
				return nil, badRequest{fmt.Errorf("revoke from a task, an agent or a project, one of them")}
			}
			return ok, ops.SecretRevokeProject(r.PathValue("name"), in.Project)
		}
		return ok, ops.SecretRevoke(r.PathValue("name"), in.Task, in.Agent)
	}, fullOnly...)
	route("GET /v1/secrets/audit", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var since time.Time
		if v := r.URL.Query().Get("since"); v != "" {
			var err error
			if since, err = time.Parse(time.RFC3339, v); err != nil {
				return nil, badRequest{fmt.Errorf("since %q: want an RFC 3339 time", v)}
			}
		}
		return ops.SecretAudit(r.URL.Query().Get("name"), since)
	}, fullOnly...)
	route("DELETE /v1/secrets/{name}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ok, ops.SecretRemove(r.PathValue("name"))
	}, fullOnly...)
	route("POST /v1/secrets/{name}/read", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := operatorWork(r, ops); err != nil {
			return nil, err
		}
		agent, verified := verifiedAgent(r)
		if !verified {
			return nil, forbidden{fmt.Errorf("a secret is read by a verified agent only: this request's agent identity does not check out")}
		}
		v, err := ops.SecretRead(agent, r.PathValue("name"), time.Now())
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": r.PathValue("name"), "value": v}, nil
	}, relay)
	hostRoute := func(name string, run func(ctx context.Context, hosts []string) (string, error)) {
		route("POST /v1/"+name, func(w http.ResponseWriter, r *http.Request) (any, error) {
			var in struct{ Hosts []string }
			if r.ContentLength != 0 {
				if err := body(r, &in); err != nil {
					return nil, err
				}
			}
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
			defer cancel()
			out, err := run(ctx, in.Hosts)
			if err != nil {
				return nil, fmt.Errorf("%w\n%s", err, out) // what ran and said is part of the failure
			}
			return map[string]any{"ok": true, "output": out}, nil
		}, fullOnly...)
	}
	gatewayRoutes(route, long, ops)
	watchRoutes(route, long, ops)
	accessRoutes(route, ops)
	explainRoutes(route, ops)
	boardRoute(route, ops)
	approvalRoutes(route, long, ops)
	lanRoutes(route, ops)
	notifyRoutes(route, long, ops)
	requestRoutes(route, ops)
	extensionRoutes(route, ops, long)
	hostRoute("up", ops.Up)
	hostRoute("down", ops.Down)
	hostRoute("render", func(ctx context.Context, _ []string) (string, error) { return ops.Render() })

	// Terminals and screen previews (term.go, screens.go).
	termRoutes(route, long, ops)
	screensRoutes(route, ops)
	awsRoutes(route, ops)
	repoRoutes(route, ops) // aws.go
	deskRoutes(route, long, ops)
	chatRoutes(route, long, ops)          // chat.go
	chatFileRoutes(route, long, ops, tok) // chatfiles.go
	fileRoutes(route, ops)
	skillRoutes(route, ops)
	skillLibRoutes(route, ops) // skilllib.go
	karmaxNotesRoutes(route, ops)
	projectRoutes(route, ops)  // projects.go
	jobRoutes(route, ops)      // jobs.go
	diffRoutes(route, ops)     // diff.go
	viewFileRoutes(route, ops) // viewfile.go

	return recovered(withSandbox(tok, ops.IsWorker, withAgent(tok, ops.IsWorker, chatFilesList(attachOf(ops), mux))))
}

type agentKey struct{}

// withAgent checks an agent's key (identity) on every request that carries
// one, and refuses one that does not verify: a request either proves which
// agent it is from or does not claim to be one. The key is its container's,
// so it verifies any name of that agent's: the name must also be a worker
// fleet.yaml has (no agent-03:9 when agent-03 has two slots).
func withAgent(tok Tokens, isWorker func(string) bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.Header.Get(identity.Header)
		if v == "" {
			h.ServeHTTP(w, r)
			return
		}
		name, ok := identity.Verify(tok.Full, v)
		if !ok {
			writeErr(w, http.StatusForbidden, fmt.Errorf("%s does not verify: an agent sends its own FLEET_AGENT_KEY (fleetctl render writes it)", identity.Header))
			return
		}
		if !isWorker(name) {
			writeErr(w, http.StatusForbidden, fmt.Errorf("%s verifies, but %s is no worker of fleet.yaml: a slot is <agent>:k for k up to its slots", identity.Header, name))
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), agentKey{}, name)))
	})
}

// verifiedAgent is the agent (worker) a request proved it is from, with its
// container's key. Every route that hands an agent the operator's data asks
// it, never the name an agent sends.
func verifiedAgent(r *http.Request) (string, bool) {
	name, ok := r.Context().Value(agentKey{}).(string)
	return name, ok && name != ""
}

// provenFrom is the sender of an agent's request: the agent's verified name
// when it proved one (a different body "from" is refused), else what the body
// says, as before keys were rendered. Other scopes' names pass through.
func provenFrom(r *http.Request, asked string) (string, error) {
	if s := scopeOf(r); s != relay && s != sandbox {
		return asked, nil
	}
	if name, ok := verifiedAgent(r); ok {
		if asked != "" && asked != name {
			return "", forbidden{fmt.Errorf("this is %s's key: it does not speak as %s", name, asked)}
		}
		return name, nil
	}
	return asked, nil
}

// taskAssigner is who gave an open task, from the ledger.
func taskAssigner(ops Ops, task string) (string, error) {
	t, err := ops.TaskAgent(task)
	if err != nil {
		return "", err
	}
	if !t.Closed.IsZero() {
		return "", fmt.Errorf("task %s is closed", task)
	}
	return t.Assigner, nil
}

// operatorWork guards the operator's personal data (memory, secrets, the
// KARMAX gateway): the full scope may use it (the full token, an admin
// device); an agent only while its current task, per the ledger, is admin
// work (assigned with the full scope) and it is no sandbox; a guest and the
// console never.
func operatorWork(r *http.Request, ops Ops) error {
	switch scopeOf(r) {
	case full:
		return nil
	case relay:
	default:
		return forbidden{fmt.Errorf("the operator's personal data is not for scope %s", scopeOf(r))}
	}
	name, ok := verifiedAgent(r)
	if !ok {
		return forbidden{fmt.Errorf("an agent proves who it is with its FLEET_AGENT_KEY (%s) to use the operator's data", identity.Header)}
	}
	if ops.Sandbox(name) {
		return forbidden{fmt.Errorf("%s is a sandbox: the operator's data is never for it", name)}
	}
	var task string
	for _, row := range ops.Status(time.Now()) {
		if row.Agent == name {
			task = row.Task
		}
	}
	if task == "" {
		return forbidden{fmt.Errorf("%s has no task: the operator's data is only for work the operator gave", name)}
	}
	t, err := ops.TaskAgent(task)
	if err != nil {
		return forbidden{fmt.Errorf("%s: %v", name, err)}
	}
	if !t.Closed.IsZero() {
		return forbidden{fmt.Errorf("%s: task %s is closed", name, task)}
	}
	if !t.AdminWork {
		return forbidden{fmt.Errorf("task %s came from %s, not the operator's side: the operator's data is not for it", task, t.Assigner)}
	}
	return nil
}

type scopeKey struct{}

// Caller is who a request on the tailnet listener is from, set by Tailnet:
// it stands in for a token. Role is "admin" or "guest", the device's tag.
type Caller struct {
	Login, Name, Role string
	// MaxOpen is how many open tasks a guest may hold.
	MaxOpen int
	// Device is the tailnet name, shown; StableID is what the tag binds.
	Device, StableID string
	// Shared: the device is another tailnet's.
	Shared bool
	// Lent is a guest device's agents.
	Lent []string
	// Groups are the groups of customize.yaml the caller is in: the chat API's rights.
	Groups []Grant
	// Person is who they are to a session they write to.
	Person who.Person
	// Via is the way the request came: "" over Tailscale, wayLAN over the
	// local network by the device's own key (lan.go).
	Via string
	// Named is a request that called fleetd by its own address or name: a web
	// page led to that address has another.
	Named bool
	// Own is a request from fleetd's own machine: it has no right on the chat API.
	Own bool
}

type callerKey struct{}

func callerOf(r *http.Request) *Caller {
	if st := standingOf(r); st != nil {
		if c := st.caller(); c != nil {
			return c
		}
	}
	c, _ := r.Context().Value(callerKey{}).(*Caller)
	return c
}

func (c *Caller) scope() scope {
	switch c.Role {
	case "admin":
		return full
	case "guest":
		return guest
	case string(fleetapi.RoleGroup):
		return member
	}
	return none
}

// own refuses a guest a task someone else asked for, and a sandbox any task
// but its own. Everyone else may.
func own(r *http.Request, ops Ops, task string) error {
	if err := leadOwns(r, ops, task); err != nil {
		return err
	}
	if scopeOf(r) == sandbox {
		return sandboxOwns(r, ops, task)
	}
	c := callerOf(r)
	if c == nil || scopeOf(r) != guest {
		return nil
	}
	if task == "" {
		return badRequest{fmt.Errorf("name the task (--task)")}
	}
	t, err := ops.TaskAgent(task)
	if err != nil {
		return hidden(err, "task", task)
	}
	if !ledger.OwnedBy(t.Assigner, c.Login) {
		return notYours("task", task)
	}
	return nil
}

// memberFrom is the name a guest's request is made under: their login, or a
// session of theirs (login/session), which they may name by the session alone.
// It is never someone else's.
func memberFrom(c *Caller, asked string) string {
	name := asked
	if ledger.OwnedBy(asked, c.Login) && len(asked) > len(c.Login) {
		name = asked[len(c.Login)+1:]
	}
	if asked == ledger.Operator || !sessionName.MatchString(name) {
		return c.Login // someone else's name, a path, or what a terminal or an agent would read as more than a name
	}
	return c.Login + "/" + name
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9._ -]{1,64}$`)

// ownLent is own, and for a guest also that the task's agent is still lent
// to its device: what sends words into an agent (a follow-up, an answer, a
// brief) needs both.
func ownLent(r *http.Request, ops Ops, task string) error {
	if err := own(r, ops, task); err != nil || scopeOf(r) != guest {
		return err
	}
	t, err := ops.TaskAgent(task)
	if err != nil {
		return err
	}
	if !mayUseAgent(r, t.Agent) {
		return forbidden{fmt.Errorf("task %s is on %s, which is no longer lent to this device", task, t.Agent)}
	}
	return nil
}

// handed writes the answer of a wait that must know whether its caller got it (WaitResult.Written).
func handed(w http.ResponseWriter, r *http.Request) func(daemon.WaitResult, error) (any, error) {
	return func(res daemon.WaitResult, err error) (any, error) {
		if err != nil || res.Written == nil {
			return res, err
		}
		ok := false
		defer func() { res.Written(ok) }()
		b, err := json.Marshal(res)
		if err != nil {
			return nil, err
		}
		if r.Context().Err() != nil {
			return streamed{}, nil
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(append(b, '\n')); err != nil {
			return streamed{}, nil
		}
		err = http.NewResponseController(w).Flush()
		ok = (err == nil || errors.Is(err, http.ErrNotSupported)) && r.Context().Err() == nil
		return streamed{}, nil
	}
}

// streamed is a handler's answer when it has written the response itself.
type streamed struct{}

// startWriter sends the status and headers with the first byte written, so
// that a failure before any can still be an error response. flush sends
// each write on its way, for a stream both ways.
type startWriter struct {
	w           http.ResponseWriter
	contentType string
	flush       bool
	started     bool
}

func (s *startWriter) start() {
	if !s.started {
		s.started = true
		s.w.Header().Set("Content-Type", s.contentType)
		s.w.WriteHeader(http.StatusOK)
	}
}

func (s *startWriter) Write(p []byte) (int, error) {
	s.start()
	n, err := s.w.Write(p)
	if s.flush && err == nil {
		_ = http.NewResponseController(s.w).Flush()
	}
	return n, err
}

// oneLine is text fit for a header value.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func scopeOf(r *http.Request) scope {
	s, _ := r.Context().Value(scopeKey{}).(scope)
	return s
}

type operatorKey struct{}

// isOperator says the caller was verified as the operator: the operator's
// token, or an admin device on the tailnet. The full token is not.
func isOperator(r *http.Request) bool {
	ok, _ := r.Context().Value(operatorKey{}).(bool)
	return ok
}

type leadKey struct{}

// leadOf is the project whose lead's token the caller holds.
func leadOf(r *http.Request) (string, bool) {
	p, ok := r.Context().Value(leadKey{}).(string)
	return p, ok && p != ""
}

// leadReader hears that a project's lead read a task back (*daemon.Fleet).
type leadReader interface {
	LeadRead(project, task string, reports []ledger.Relay)
}

type leadNameKey struct{}

// leadNamer is fleetd's name of a project's lead (*daemon.Fleet).
type leadNamer interface{ LeadName(project string) string }

// leadName is the name of the lead whose token the caller holds: its session's, as the ledger has it.
func leadName(r *http.Request) string {
	if n, ok := r.Context().Value(leadNameKey{}).(string); ok && n != "" {
		return n
	}
	p, _ := leadOf(r)
	return fleetapi.LeadPrefix + p
}

// asLead makes a lead's request its own: it speaks as its session (leadName), never as a name it gives.
func asLead(r *http.Request, from *string) {
	if _, ok := leadOf(r); ok {
		*from = leadName(r)
	}
}

// adminScope says a run is the operator's side's (RunRequest.AdminWork): the
// full scope, and not a project lead's token, which handlers see as full.
func adminScope(r *http.Request) bool {
	_, isLead := leadOf(r)
	return scopeOf(r) == full && !isLead
}

// taskProjects is fleetd's tasks.project lookup (*daemon.Fleet).
type taskProjects interface {
	TaskProject(task string) (string, bool)
}

// leadOwns refuses a project lead's token a task it did not give: the
// operator's, another project's, or fleetd's own (a merge review).
func leadOwns(r *http.Request, ops Ops, task string) error {
	p, ok := leadOf(r)
	if !ok {
		return nil
	}
	if task == "" {
		return forbidden{fmt.Errorf("a project lead names the task: it reaches only its own")}
	}
	if err := maySee(r, ops, subject{Task: task}); err != nil {
		return err
	}
	t, err := ops.TaskAgent(task)
	if err != nil {
		return hidden(err, "task", task)
	}
	if t.Assigner != leadName(r) { // its project's, so it may know of it
		return forbidden{fmt.Errorf("task %s was not given by project %s's lead", task, p)}
	}
	return nil
}

// leadHanded says that fleetd gave the caller, a project's lead, the open question on a task of its project that somebody
// else gave and is not there to answer (daemon.Fleet.HandedToLead): it may answer that, and steers the task no further.
func leadHanded(r *http.Request, ops Ops, task string) bool {
	p, ok := leadOf(r)
	if !ok || maySee(r, ops, subject{Task: task}) != nil {
		return false
	}
	of, err := opsAs[interface {
		HandedToLead(project, task string) bool
	}](ops)
	return err == nil && of.HandedToLead(p, task)
}

// leadCloses refuses a project lead's token the end of a task outside its project. A task filed under the project is
// its own whoever gave it, except fleetd's; one filed under none is its own only if the lead gave it (leadWork).
func leadCloses(r *http.Request, ops Ops, task string) error {
	if task == "" {
		return forbidden{fmt.Errorf("a project lead names the task (--task): it closes only its project's")}
	}
	if err := maySee(r, ops, subject{Task: task}); err != nil {
		return err
	}
	t, err := ops.TaskAgent(task)
	if err != nil {
		return hidden(err, "task", task)
	}
	if t.Assigner == "fleetd" {
		return forbidden{fmt.Errorf("task %s is fleetd's: it closes its own reviews", task)}
	}
	// Done rotates the agent's session, which by now may be on someone else's task.
	if !t.Closed.IsZero() {
		return fmt.Errorf("%w: task %s is already closed", daemon.ErrConflict, task)
	}
	return nil
}

// leadProject refuses a project lead's token a project that is not its own; "" is no project.
func leadProject(r *http.Request, project string) error {
	if p, ok := leadOf(r); ok && project != "" && project != p {
		return forbidden{fmt.Errorf("project %s is not %s's: a lead reaches its own project only", project, leadName(r))}
	}
	return nil
}

// leadWrites are the writes a project lead's token may make: run and steer
// tasks, its project's plan and threads, jobs and the merge queue.
var leadWrites = map[string]bool{
	"POST /v1/run": true, "POST /v1/assign": true, "POST /v1/tell": true, "POST /v1/done": true,
	"POST /v1/tasks/{id}/followup": true, "POST /v1/tasks/{id}/cancel": true, "POST /v1/tasks/{id}/brief": true,
	"POST /v1/tasks/{id}/answer":  true,
	"POST " + fleetapi.PathMerges: true, "POST " + fleetapi.PathProject + "{id}/import": true,
	"POST " + fleetapi.PathProject + "{id}/dispatch": true, "POST " + fleetapi.PathProject + "{id}/task": true, "POST " + fleetapi.PathThreads: true,
	"POST " + fleetapi.PathBlock: true, "POST " + fleetapi.PathPark: true,
	"POST " + fleetapi.PathRequests: true, "POST " + fleetapi.PathRequest + "{id}/withdraw": true, "POST " + fleetapi.PathRequest + "{id}/change": true,
	"POST " + fleetapi.PathJobs: true, "POST " + fleetapi.PathJob + "{id}/cancel": true,
}

// leadReadsNot are the console's reads a lead's token may not make: the operator's own notes.
var leadReadsNot = map[string]bool{"GET " + fleetapi.PathKarmaxNotes: true}

// leadMay says a lead's token may use a route: one of leadWrites, or a read the console may make too.
func leadMay(method, pattern string, allowed []scope) bool {
	if leadReadsNot[pattern] {
		return false
	}
	if leadWrites[pattern] {
		return slices.Contains(allowed, full)
	}
	return method == http.MethodGet && slices.Contains(allowed, console) && slices.Contains(allowed, full)
}

// splitList is a comma list without blanks.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func intParam(r *http.Request, name string) (int64, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, badRequest{fmt.Errorf("%s %q: want a non-negative integer", name, s)}
	}
	return n, nil
}

type badRequest struct{ error }

// warned is a done write's answer, with what it warns of when that is not "".
func warned(warning string) map[string]any {
	if warning == "" {
		return map[string]any{"ok": true}
	}
	return map[string]any{"ok": true, "warning": warning}
}

type forbidden struct{ error }

type notFound struct{ error }

type unauthorized struct{ error }

type tooMany struct{ error }

// crossSite is a request a web page made: a browser says where the page is
// from (Origin), or how it got here (Sec-Fetch-Site). The tailnet says who
// a request is from, not what sent it, so any page the operator opens could
// otherwise act as them (post to the desk, run a task), even one that
// rebinds its own name to fleetd's address. No page of fleetd's calls its
// API: fleetctl sends neither header, and fleetctl desk's window reaches
// fleetd through fleetctl, which drops them.
func crossSite(r *http.Request) bool {
	if r.Header.Get("Origin") != "" {
		return true
	}
	s := r.Header.Get("Sec-Fetch-Site")
	return s != "" && s != "none"
}

func body(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return badRequest{fmt.Errorf("bad JSON body: %w", err)}
	}
	return notFleetd(v)
}

func sinceParam(r *http.Request, def string) (time.Time, error) {
	s := r.URL.Query().Get("since")
	if s == "" {
		s = def
	}
	t, err := ParseSince(s, time.Now())
	if err != nil {
		return t, badRequest{err}
	}
	return t, nil
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// ParseSince reads "30m", "2h", "7d" (ago) or an RFC 3339 time. Empty is the
// beginning of time.
func ParseSince(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err == nil && n >= 0 {
			return now.Add(-time.Duration(n) * 24 * time.Hour), nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return time.Time{}, fmt.Errorf("since %q: want 30m, 2h, 7d or an RFC 3339 time", s)
	}
	return now.Add(-d), nil
}
