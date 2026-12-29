package api

import (
	"errors"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"slices"

	"github.com/MelloB1989/karmax/pkg/karmahelper"

	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/loopregistry"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/views"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Version is reported by /api/ping so clients can sanity-check the server.
const Version = "0.2.0"

// Server is the HTTP API the KARMAX phone app talks to. It binds to 0.0.0.0 so
// it is reachable over both the LAN and Tailscale.
type Server struct {
	jev   func(days int) (jevgate.Status, error) // jev.go
	addr  string
	port  int
	token string
	// browserToken is a second, narrower credential: a caller authenticated
	// with it reaches ONLY the routes in browserScopedRoutes, and through them
	// ONLY the tools in browserScopedTools, never the full surface s.token
	// grants. "" means no scoped token was configured —
	// scoped auth is simply unavailable, not silently widened.
	browserToken string
	// workerToken is the credential of the sessions that do the operator's work
	// (see workerscope.go).
	workerToken string
	// sessionSource and onPaired: see SetSessionSource and SetOnPaired.
	sessionSource  func(run string) memory.Source
	sessionCircle  func(run string) (circle.Circle, bool)
	sessionActor   func(run string) (work.Actor, bool)
	sessionTurn    func(sessiontoken.Bearer) context.Context
	sessionShown   func(sessiontoken.Bearer) *memory.Turn
	sessionNotes   func(run string) *memory.Turn
	toldFellBack   sync.Once
	strictSessions bool
	onPaired       func(store.Device)
	agents         *agent.Registry
	store          *store.Store
	scheduler      *scheduler.Scheduler
	mem            *memory.ManagerFactory
	shareJudge     memory.ShareJudge
	cfg            *config.KarmaxConfig
	log            *zap.Logger
	httpSrv        *http.Server
	views          *views.Store
	viewWaits      chan struct{} // one for each request that waits for a view to change
	stopping       chan struct{} // closed when the server shuts down
	mdns           *mdnsAd
	runLoop        func(name string) (bool, error)                                                                                          // injected: run a loopkit loop by name
	listLoops      func() []LoopInfo                                                                                                        // injected: the daemon's ACTIVE loops
	loopsChanged   func()                                                                                                                   // injected: re-apply what can change without a restart
	loopHealth     func() (any, error)                                                                                                      // injected: per-loop run health
	systemHealth   func() (any, error)                                                                                                      // injected: what went wrong lately
	chatTurn       func(ctx context.Context, conversationID, message string, opts ChatTurnOptions, onEvent func(ChatEvent)) (string, error) // injected: run one watched harness turn
	chatCommand    func(message string) (string, bool)
	// registryCache holds the public loop registry's index for a few minutes
	// at a time — see internal/loopregistry.IndexCache and loops_registry.go.
	registryCache *loopregistry.IndexCache
	// runApproved carries out an approved proposal's action; nil runs it as
	// a turn of the default agent (runApproval). A field so a test can watch.
	runApproved func(ctx context.Context, prompt string) (string, error)
	// fleet is the door of a fleetd to the approvals: fleetapprovals.go.
	fleet fleetDoor
	// See OnApprovals. Nil asks and tells nobody.
	askAgain     func(store.StoredProposal)
	tellOperator func(p store.StoredProposal, text string)
	// devices is the bookkeeping for paired phones — see device.go.
	devices *deviceState
	// identity is the instance secret paired phones check the daemon by —
	// see identity.go.
	identity instanceIdentity
	// startedAt: a signed request stamped before this is refused, so one
	// captured before a restart cannot be replayed after it (the nonce
	// cache is memory only).
	startedAt time.Time
	// asks is the operator ask service — see asks.go.
	asks *opsask.Service
	// people writes to one person at a time — see peopleasks.go.
	people *opsask.People
	work   workRoutes // see work.go
}

// ChatTurnOptions is one turn's own request to override the chat kind's
// standing choices — a client picking a brain or an effort level for this
// message, not a config change. Empty Model means "the chat kind's configured
// model"; empty Effort means no --effort flag at all, not some CLI default
// named "" — see handleChatStream's validation and harness.Options.
type ChatTurnOptions struct {
	Model  string
	Effort string
}

// ChatEvent is one thing worth telling a streaming chat client while a turn is
// still running. It is this package's own type, not harness.Event, because
// internal/api must not import internal/harness — the runtime adapter that
// wires SetChatTurn is where a harness.Event becomes one of these.
type ChatEvent struct {
	Kind string
	// Text carries the payload for three different Kinds — "message",
	// "thought" and "error" — never all at once, so a client must switch on
	// Kind before reading it.
	Text  string
	Tool  *ChatTool
	Plan  []ChatPlanEntry
	JobID string
	// Model, DurationMS and CostUSD carry a "meta" event's footer facts as
	// their own typed fields rather than smuggled through Text/JobID, so a
	// numeric duration never has to round-trip through a string.
	Model      string
	DurationMS int64
	CostUSD    float64
}

// ChatTool is a tool call on its way to a client. A "tool" carries all of it;
// a "tool_update" carries only ID, Status and Output, and the client merges by
// id — which is what makes two calls to one tool two lines.
type ChatTool struct {
	ID        string         `json:"id"`
	Title     string         `json:"title,omitempty"`
	Kind      string         `json:"kind,omitempty"`
	Status    string         `json:"status"`
	Locations []ChatLocation `json:"locations,omitempty"`
	Output    string         `json:"output,omitempty"`
	// Input is the tool_use call's own input — set only on a "tool" event
	// (the announcement); a "tool_update" carries no input, only what the
	// call resolved to, the same asymmetry Output already has.
	Input json.RawMessage `json:"input,omitempty"`
}

// ChatLocation is a file a tool call touched.
type ChatLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// ChatPlanEntry is one line of the agent's plan.
type ChatPlanEntry struct {
	Content    string `json:"content"`
	Status     string `json:"status"`
	ActiveForm string `json:"activeForm,omitempty"`
	Priority   string `json:"priority,omitempty"`
}

// LoopInfo describes one loop for GET /api/loops — originally only the
// running ones; extended (additively, so an old client reading a new
// server's response still parses) to cover every tier the runtime knows
// about, including ones the operator has turned off.
type LoopInfo struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Schedule    string   `json:"schedule"`
	Webhook     string   `json:"webhook,omitempty"`
	Events      []string `json:"events,omitempty"`
	// Kind distinguishes how this loop runs: "recipe" (interpreted YAML, hot-
	// reloaded), "workflow" (signed WASM, needs a restart), "compiled" (built
	// into this binary via the loopkit SDK), or "prompt" (a scheduled prompt
	// fired straight at an agent — karmax.yaml's `loops:`, no loop code at all).
	Kind string `json:"kind,omitempty"`
	// Enabled is deliberately NOT omitempty: a disabled loop must read
	// "enabled": false, and omitempty on a bool would drop exactly that value
	// (Go's encoding/json treats false as the zero value) — the one case this
	// field exists to show.
	Enabled bool `json:"enabled"`
}

// SetShareJudge gives the model that says which notes are the organisation's.
func (s *Server) SetShareJudge(j memory.ShareJudge) { s.shareJudge = j }

// SetRunLoop wires the manual loop-run callback (POST /api/loops/{name}/run).
func (s *Server) SetRunLoop(fn func(name string) (bool, error)) { s.runLoop = fn }

// SetLoopHealth wires the per-loop health report (GET /api/loops/health).
// Separate from the loop listing because health is about RUNS — what succeeded,
// what is failing, and what has gone quiet — which the static listing cannot
// express.
func (s *Server) SetLoopHealth(fn func() (any, error)) { s.loopHealth = fn }

// SetSystemHealth wires what went wrong lately outside the loops, served
// beside them under "system".
func (s *Server) SetSystemHealth(fn func() (any, error)) { s.systemHealth = fn }

// SetLoopsChanged wires what runs after a loop is enabled or disabled, so the
// tiers that can pick the change up live (recipes) do so without a restart.
func (s *Server) SetLoopsChanged(fn func()) { s.loopsChanged = fn }

// SetListLoops wires the live loop listing (GET /api/loops). This is the
// daemon's truth — it includes runtime-registered loops (e.g. cold-scan) and
// excludes operator-disabled ones, unlike a CLI process's local registry.
func (s *Server) SetListLoops(fn func() []LoopInfo) { s.listLoops = fn }

// SetChatTurn wires the streaming chat turn (POST /api/chat/stream). The
// runtime adapts a harness.Event stream into ChatEvent so this package never
// needs to import the harness for it.
func (s *Server) SetChatTurn(fn func(ctx context.Context, conversationID, message string, opts ChatTurnOptions, onEvent func(ChatEvent)) (string, error)) {
	s.chatTurn = fn
}

// SetChatCommand installs what answers a chat message in code, before any
// model reads it. It gets only what the operator wrote in the app.
func (s *Server) SetChatCommand(fn func(message string) (reply string, handled bool)) {
	s.chatCommand = fn
}

// New builds the API server. token (from KARMAX_API_TOKEN) gates everything
// except /api/ping; an empty token disables auth (development only).
// browserToken, when non-empty, is a second bearer credential accepted
// alongside token — but a request authenticated with it may only use the
// routes in browserScopedRoutes and call the tools in browserScopedTools
// (see auth and handleCallTool). It exists so a
// harness KARMAX spawns can be handed something that reaches this engine's
// API without also being able to drive every connector.
func New(addr string, port int, token string, browserToken string, agents *agent.Registry, s *store.Store, sched *scheduler.Scheduler, mem *memory.ManagerFactory, cfg *config.KarmaxConfig, log *zap.Logger) *Server {
	srv := &Server{addr: addr, port: port, token: strings.TrimSpace(token), browserToken: strings.TrimSpace(browserToken), agents: agents, store: s, scheduler: sched, mem: mem, cfg: cfg, log: log,
		registryCache: loopregistry.NewIndexCache(5 * time.Minute), devices: newDeviceState(), startedAt: time.Now(),
		viewWaits: make(chan struct{}, maxViewWaits), stopping: make(chan struct{})}

	// Routes wrapped in appAuth (and chatAuth) are the ones a paired phone's
	// device token may use (see device.go); auth alone refuses that token.
	// Chat is the exception that matters: through chatAuth a phone talks to
	// the agent with the operator's authority, and the agent can use every
	// tool it has. Nothing else a phone reaches runs a tool directly, changes
	// configuration, rewrites memory or erases a record.
	mux := http.NewServeMux()
	mux.HandleFunc("/api/ping", srv.handlePing)
	// A goroutine dump for the machine's own operator. The alternative was
	// SIGQUIT, which dumps and then kills the process — a diagnostic that
	// destroys the state it is diagnosing. Loopback only: a stack trace is a
	// map of the program.
	mux.HandleFunc("/debug/goroutines", func(w http.ResponseWriter, r *http.Request) {
		// Behind a local reverse proxy (`tailscale serve`) a tailnet peer's
		// request arrives from loopback too; a forwarded one is not local.
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() || isForwarded(r) {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_ = pprof.Lookup("goroutine").WriteTo(w, 2)
	})
	mux.HandleFunc("/api/chat", srv.chatAuth(srv.handleChat))
	mux.HandleFunc("POST /api/chat/stream", srv.chatAuth(srv.handleChatStream))
	mux.HandleFunc("GET /api/chat/options", srv.chatAuth(srv.handleChatOptions))
	mux.HandleFunc("GET /api/chat/conversations", srv.chatAuth(srv.handleChatConversations))
	mux.HandleFunc("GET /api/chat/conversations/{id}", srv.chatAuth(srv.handleChatHistory))
	mux.HandleFunc("DELETE /api/chat/conversations/{id}", srv.auth(srv.handleChatDelete))
	mux.HandleFunc("/api/messages", srv.chatAuth(srv.handleMessages))
	mux.HandleFunc("POST /api/conversation/reset", srv.auth(srv.handleResetConversation))
	mux.HandleFunc("/api/push/register", srv.appAuth(srv.handlePushRegister))
	mux.HandleFunc("GET /api/proposals", srv.appAuth(srv.handleProposals))
	mux.HandleFunc("POST /api/proposals/{id}/decision", srv.appAuth(srv.handleProposalDecision))
	mux.HandleFunc("GET /api/fleet/approvals", srv.fleetAuth(srv.handleFleetApprovals))
	mux.HandleFunc("POST /api/fleet/approvals/{id}/decision", srv.fleetAuth(srv.handleFleetDecision))
	mux.HandleFunc("GET /api/notifications", srv.appAuth(srv.handleNotifications))
	mux.HandleFunc("POST /api/notifications/read-all", srv.appAuth(srv.handleReadAllNotifications))
	mux.HandleFunc("GET /api/reviews", srv.appAuth(srv.handleListReviews))
	mux.HandleFunc("POST /api/reviews/{id}/answer", srv.auth(srv.handleAnswerReview))
	mux.HandleFunc("POST /api/notifications/{id}/read", srv.appAuth(srv.handleReadNotification))
	mux.HandleFunc("GET /api/activity", srv.appAuth(srv.handleActivity))
	mux.HandleFunc("POST /api/jobs/{id}/run", srv.auth(srv.handleRunJob))
	mux.HandleFunc("POST /api/jobs/{id}/yearly", srv.auth(srv.handleSettleJob((*scheduler.Scheduler).KeepYearly)))
	mux.HandleFunc("POST /api/jobs/{id}/retire", srv.auth(srv.handleSettleJob((*scheduler.Scheduler).Retire)))
	mux.HandleFunc("POST /api/loops/{name}/run", srv.auth(srv.handleRunLoop))
	mux.HandleFunc("POST /api/loops/{name}/enable", srv.auth(srv.handleEnableLoop))
	mux.HandleFunc("POST /api/loops/{name}/disable", srv.auth(srv.handleDisableLoop))
	mux.HandleFunc("GET /api/loops", srv.auth(srv.handleListLoops))
	mux.HandleFunc("GET /api/loops/health", srv.auth(srv.handleLoopHealth))
	// Registry routes are registered before /api/loops/{name}/... below them
	// would otherwise shadow: Go's ServeMux prefers the more specific pattern
	// regardless of registration order, but "registry" here is a literal path
	// segment competing with {name}, and the more specific literal always wins
	// — kept in this order anyway because that IS the resolution a reader
	// would expect, not because it is load-bearing.
	mux.HandleFunc("GET /api/loops/registry", srv.auth(srv.handleLoopsRegistryList))
	mux.HandleFunc("GET /api/loops/registry/{name}", srv.auth(srv.handleLoopsRegistryDetail))
	mux.HandleFunc("POST /api/loops/registry/{name}/install", srv.auth(srv.handleLoopsRegistryInstall))
	mux.HandleFunc("DELETE /api/loops/registry/{name}", srv.auth(srv.handleLoopsRegistryUninstall))
	mux.HandleFunc("GET /api/memory/tree", srv.appAuth(srv.handleMemoryTree))
	mux.HandleFunc("GET /api/memory/entries", srv.appAuth(srv.handleMemoryEntries))
	mux.HandleFunc("POST /api/memory/recall", srv.auth(srv.handleSessionRecall))
	mux.HandleFunc("POST /api/memory/save", srv.auth(srv.handleSessionSave))
	mux.HandleFunc("POST /api/memory/recall-for", srv.auth(srv.handleRecallFor))
	mux.HandleFunc("POST /api/memory/keep-for", srv.auth(srv.handleKeepFor))
	mux.HandleFunc("POST /api/memory/open", srv.auth(srv.handleOpenMemory))
	mux.HandleFunc("GET /api/memory/cleanup/question", srv.auth(srv.handleCleanupQuestion))
	mux.HandleFunc("POST /api/memory/cleanup/answer", srv.auth(srv.handleCleanupAnswer))
	mux.HandleFunc("GET /api/memory/marks", srv.auth(srv.handleMemoryMarks))
	mux.HandleFunc("POST /api/memory/marks/undo", srv.auth(srv.handleUndoMarks))
	mux.HandleFunc("GET /api/memory/graph", srv.appAuth(srv.handleMemoryGraph))
	mux.HandleFunc("POST /api/memory/graph/rebuild", srv.auth(srv.handleRebuildGraph))
	mux.HandleFunc("POST /api/contacts/sync", srv.appAuth(srv.handleSyncContacts))
	mux.HandleFunc("GET /api/contacts", srv.appAuth(srv.handleGetContacts))
	mux.HandleFunc("DELETE /api/memory/entries/{id}", srv.auth(srv.handleDeleteMemoryEntry))
	mux.HandleFunc("GET /api/profile", srv.appAuth(srv.handleGetProfile))
	mux.HandleFunc("PUT /api/profile", srv.auth(srv.handlePutProfile))
	mux.HandleFunc("GET /api/device/actions", srv.appAuth(srv.handleDeviceActions))
	mux.HandleFunc("POST /api/device/actions/{id}/complete", srv.appAuth(srv.handleCompleteDeviceAction))
	mux.HandleFunc("GET /api/integrations", srv.appAuth(srv.handleIntegrations))
	mux.HandleFunc("GET /api/access", srv.auth(srv.handleGetAccess))
	mux.HandleFunc("PUT /api/access", srv.auth(srv.handlePutAccess))
	mux.HandleFunc("GET /api/browser", srv.auth(srv.handleBrowserStatus))
	mux.HandleFunc("POST /api/browser/start", srv.auth(srv.handleBrowserStart))
	mux.HandleFunc("POST /api/browser/open", srv.auth(srv.handleBrowserOpen))
	mux.HandleFunc("POST /api/browser/stop", srv.auth(srv.handleBrowserStop))
	mux.HandleFunc("GET /api/tools", srv.auth(srv.handleListTools))
	mux.HandleFunc("POST /api/tools/{name}", srv.auth(srv.handleCallTool))
	mux.HandleFunc("GET /api/tasks/{taskId}/transcript", srv.auth(srv.handleTaskTranscript))
	srv.registerDeviceRoutes(mux)
	srv.registerAskRoutes(mux)
	srv.registerWorkRoutes(mux)
	srv.registerViewRoutes(mux)
	mux.HandleFunc("GET /api/jev", srv.auth(srv.handleJev))

	srv.httpSrv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	srv.httpSrv.RegisterOnShutdown(sync.OnceFunc(func() { close(srv.stopping) }))
	return srv
}

func (s *Server) Start(ctx context.Context) error {
	s.mdns = advertiseMDNS(s.port, s.log)
	s.startGraphMaintainer(ctx)

	go func() {
		<-ctx.Done()
		s.Stop()
	}()

	s.log.Info("api server listening", zap.String("addr", s.addr), zap.Bool("auth", s.token != ""))
	if err := s.httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *Server) Stop() {
	s.mdns.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.httpSrv.Shutdown(ctx)
}

// toolScope says how much of the tool surface a request may use, decided
// once by auth() and carried on the request context from there.
type toolScope int

const (
	// scopeFull is the operator's own unrestricted token (s.token) — every
	// route, every tool. It is also what a request gets when auth is
	// disabled entirely (s.token == "", development only): that has always
	// meant unrestricted, and stays that way.
	scopeFull toolScope = iota
	// scopeBrowserOnly is a request authenticated with s.browserToken: only
	// the routes in browserScopedRoutes (see auth) and the tools in
	// browserScopedTools (see handleCallTool and handleListTools) are
	// permitted.
	scopeBrowserOnly
	// scopeWorker is a request authenticated with s.workerToken: the routes in
	// workerRoutes and the tools in workerTools.
	scopeWorker
	// scopeDevice is a paired phone's own token: only the routes wrapped in
	// appAuth, and no tool at all.
	scopeDevice
)

// browserScopedRoutes are the only routes a browser-scoped token may use, as
// the mux patterns they are registered under, each with what it may ask there.
// auth() refuses it on every other one, so a new route is closed to it until
// somebody adds the route here.
//
// Every `karmax browser` command goes through the tool routes, which check the
// tool against browserScopedTools themselves; /api/browser* is the desktop
// app's, which holds the full token. The third is `karmax memory search`:
// every session may read the operator's memory.
//
// What a session is told it may run (ClaudeCodeTool's prompt) has to match.
var browserScopedRoutes = map[string]func(*http.Request) bool{
	"GET /api/tools":          func(*http.Request) bool { return true },
	"POST /api/tools/{name}":  func(*http.Request) bool { return true },
	"GET /api/memory/entries": isMemorySearch,
	"POST /api/memory/recall": func(*http.Request) bool { return true },
	"POST /api/memory/save":   func(*http.Request) bool { return true }, // the operator's work alone: handleSessionSave
}

// sessionSearchLimit is how many memories one search from a session returns:
// what `karmax memory search` asks for.
const sessionSearchLimit = 25

// isMemorySearch reports whether a request for the memory entries is a search
// and no more. Without a query the same route lists the whole store, which is
// `karmax memory export`; without a limit it uses a larger one of its own.
func isMemorySearch(r *http.Request) bool {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	return r.Method == http.MethodGet && len(q) == 2 && len(q["q"]) == 1 && len(q["limit"]) == 1 &&
		strings.TrimSpace(q.Get("q")) != "" && err == nil && limit > 0 && limit <= sessionSearchLimit
}

// browserScopedTools is every tool a browser-scoped token may run.
// Connectors (WhatsApp, email, ...), shell.exec, and every harness.* control
// tool must stay out of it — widening this list beyond a tool that has been
// checked this way is exactly the mistake a second token exists to prevent.
var browserScopedTools = map[string]bool{
	"browser": true,
	// Every session may show the operator a page. The store checks it, and it
	// reaches nobody else. With this token it changes only what it saved
	// (views.OnlyOwn). Reading one back and removing one are not here.
	tools.CanonicalName("views.list"): true,
	tools.CanonicalName("views.save"): true,
}

// scopeAllowsTool reports whether a caller granted scope may invoke the
// named tool. scopeFull always may; scopeBrowserOnly only for the allowlist
// above, matched the same way agent.Agent.ExecuteTool matches names (dotted
// or canonical).
func scopeAllowsTool(scope toolScope, name string) bool {
	if scope == scopeFull {
		return true
	}
	if scope == scopeDevice {
		return false
	}
	if scope == scopeWorker {
		_, ok := workerActions(name)
		return ok
	}
	return browserScopedTools[tools.CanonicalName(name)]
}

// filterManifestsForScope narrows a tool listing to what the given scope may
// actually call — so GET /api/tools never advertises a tool POST
// /api/tools/{name} would then 403 on.
func filterManifestsForScope(scope toolScope, manifests []tools.ToolManifest) []tools.ToolManifest {
	if scope == scopeFull {
		return manifests
	}
	out := make([]tools.ToolManifest, 0, len(manifests))
	if scope == scopeDevice {
		return out
	}
	for _, m := range manifests {
		if !scopeAllowsTool(scope, m.Name) {
			continue
		}
		if scope == scopeWorker {
			m = workerManifest(m)
		}
		out = append(out, m)
	}
	return out
}

// scopeCtxKey is the request-context key auth() tags a request's granted
// scope under.
type scopeCtxKey struct{}

type sessionCtxKey struct{}

// apiSession is who a session's request is from: whom the session answers now,
// and its name in the record of live work, zero where the token names no run
// that still goes on.
type apiSession struct {
	// same reports that the session is still on the turn of the request.
	same func() bool
	who  memory.Asker
	from memory.Source
	by   work.Actor
}

// SetSessionSource gives the server where the work of one of the supervisor's
// sessions comes from, by its run. Call it before the server starts.
// strict has a session read memory as its asker although memory scopes are off.
func (s *Server) SetSessionSource(fn func(run string) memory.Source, strict bool) {
	s.sessionSource, s.strictSessions = fn, strict
}

// SetSessionCircle gives the server whom one run of a session answers now, false
// when that is not known. Call it before the server starts.
func (s *Server) SetSessionCircle(fn func(run string) (circle.Circle, bool)) { s.sessionCircle = fn }

// SetSessionActor gives the server the name one run of a session has in the
// record of live work, false when that run is over. Call it before the server
// starts; without it no session may use the record.
func (s *Server) SetSessionActor(fn func(run string) (work.Actor, bool)) { s.sessionActor = fn }

// SetSessionTurn gives the server the context of the turn a session of an
// agent's is on now, nil for none: what that session sends is that turn's. It
// changes no rights. Call it before the server starts.
func (s *Server) SetSessionTurn(fn func(sessiontoken.Bearer) context.Context) { s.sessionTurn = fn }

// SetSessionShown gives the server the turn that notes what a session is shown
// of memory here, nil for none. Call it before the server starts.
func (s *Server) SetSessionShown(fn func(sessiontoken.Bearer) *memory.Turn) { s.sessionShown = fn }

// SetSessionNotes gives the server where one run of a session notes what its
// turn was shown of memory, nil between turns: for the sessions SetSessionTurn
// says nothing of. Call it before the server starts.
func (s *Server) SetSessionNotes(fn func(run string) *memory.Turn) { s.sessionNotes = fn }

// asSession keeps with a request who the session that makes it works for.
//
// Source, context and notes are asked for one after the other. When the turn
// changes meanwhile they are of two turns, and the request is then nobody's.
//
// Whatever route or tool the request is for, the memories it changes are those
// the turn may change (memory.MayTakeAway).
func (s *Server) asSession(ctx context.Context, b sessiontoken.Bearer) context.Context {
	ctx = s.asSessionInTurn(ctx, b)
	return memory.WithTurnOf(ctx, memory.SourceFrom(writingFor(ctx)))
}

func (s *Server) asSessionInTurn(ctx context.Context, b sessiontoken.Bearer) context.Context {
	before := s.turnOf(b)
	as := s.asSessionNow(ctx, b)
	is := sessionOf(as)
	is.same = func() bool { return before.same(s.turnOf(b)) }
	if !is.same() {
		is.who, is.from = memory.Asker{Strict: s.strictSessions}, memory.Source{}
		return context.WithValue(memory.InTurn(ctx, new(memory.Turn)), sessionCtxKey{}, is)
	}
	return context.WithValue(as, sessionCtxKey{}, is)
}

// sessionTurnMark tells one turn of a session from the next.
type sessionTurnMark struct {
	notes  *memory.Turn
	agents *memory.Turn // of SetSessionTurn
	from   memory.Source
}

func (a sessionTurnMark) same(b sessionTurnMark) bool {
	return a.notes == b.notes && a.agents == b.agents && reflect.DeepEqual(a.from, b.from)
}

func (s *Server) turnOf(b sessiontoken.Bearer) (m sessionTurnMark) {
	if s.sessionTurn != nil {
		if turn := s.sessionTurn(b); turn != nil {
			m.agents, m.from = memory.TurnFrom(turn), memory.SourceFrom(turn)
		}
	}
	if b.Session == "" {
		return m
	}
	if s.sessionNotes != nil {
		m.notes = s.sessionNotes(b.Session)
	}
	if s.sessionSource != nil {
		m.from = s.sessionSource(b.Session)
	}
	return m
}

// turnOver reports that the session a request is from is no longer on the turn
// it was judged for, and so must not be handed what that turn may be told.
func turnOver(ctx context.Context) bool {
	is := sessionOf(ctx)
	return is.same != nil && !is.same()
}

const turnOverText = "The turn this was asked in is over, so it is not answered. Ask again if you still need it."

func (s *Server) asSessionNow(ctx context.Context, b sessiontoken.Bearer) context.Context {
	var from memory.Source
	switch {
	case b.Source != nil:
		from = *b.Source
	case b.Session != "" && s.sessionSource != nil:
		from = s.sessionSource(b.Session)
	}
	is := apiSession{who: from.Asker(), from: from}
	is.who.Strict = s.strictSessions
	if b.Session != "" && s.sessionActor != nil {
		if by, ok := s.sessionActor(b.Session); ok {
			is.by = by
		}
	}
	// Whom the session answers. A name that proves nothing leaves the request
	// without a circle, and so without a model or a session to start.
	switch {
	case !circle.Gated(): // with KARMAX_PEOPLE off no request has one
	case b.Source != nil && b.Source.Operator:
		ctx = circle.With(ctx, circle.TheOperator)
	case b.Source != nil && b.Source.Conversation != "":
		ctx = circle.With(ctx, circle.OfTurn(*b.Source, "", false, false))
	case b.Session != "" && s.sessionCircle != nil:
		if c, ok := s.sessionCircle(b.Session); ok {
			ctx = circle.With(ctx, c)
		}
	}
	var turn context.Context
	if s.sessionTurn != nil {
		if turn = s.sessionTurn(b); turn != nil {
			is.from.Unasked = memory.SourceFrom(turn).Unasked // its token may be from an earlier turn
		}
	}
	ctx = context.WithValue(ctx, sessionCtxKey{}, is)
	if s.sessionShown != nil {
		if t := s.sessionShown(b); t != nil {
			ctx = memory.InTurn(ctx, t)
		}
	}
	if turn != nil {
		ctx = agent.FromSession(ctx, turn)
		if t := memory.TurnFrom(turn); t != nil {
			ctx = memory.InTurn(ctx, t)
		}
	}
	if b.Session != "" && s.sessionNotes != nil && memory.TurnFrom(ctx) == nil {
		ctx = memory.InTurn(ctx, s.sessionNotes(b.Session))
	}
	return ctx
}

// asker is who reads memory with a request: the operator with their own token
// or phone, and with a session's token whoever that session answers now. Nobody
// known is told only what everybody may read.
func asker(ctx context.Context) memory.Asker {
	switch scopeFromContext(ctx) {
	case scopeFull, scopeDevice:
		return memory.TheOperator
	}
	return sessionOf(ctx).who
}

// sessionOf is the session a request is from, zero for the operator's.
func sessionOf(ctx context.Context) apiSession {
	is, _ := ctx.Value(sessionCtxKey{}).(apiSession)
	return is
}

// scopeFromContext reports the scope a request was authenticated with.
// Deny-by-default: a context nobody tagged — a handler reached some way
// other than through auth() below, as a couple of tests do directly — comes
// back scopeBrowserOnly, the narrower of the two. scopeFull is only ever
// returned for a context auth() itself tagged that way, at the one place a
// full-token (or auth-disabled) request is verified.
func scopeFromContext(ctx context.Context) toolScope {
	if sc, ok := ctx.Value(scopeCtxKey{}).(toolScope); ok {
		return sc
	}
	return scopeBrowserOnly
}

// sessionTokenRefusal is what a browser-scoped token hears on a route it may
// not use. The caller is a model that will read it, so it says what the token
// is for.
const sessionTokenRefusal = "a session KARMAX started may only search memory, use the browser tool, and list and save views; this needs the operator"

// auth wraps a handler with bearer-token authentication when a token is set,
// and tags the request context with which of the two tokens (if either)
// authenticated it — see toolScope. The browser-scoped token is refused here,
// for appAuth and chatAuth too, on anything browserScopedRoutes does not allow.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" {
			// Auth disabled entirely (development only) — unrestricted, as
			// before this change.
			next(w, r.WithContext(memory.WithEveryMemory(circle.Own(context.WithValue(r.Context(), scopeCtxKey{}, scopeFull), circle.ByApp))))
			return
		}

		header := r.Header.Get("Authorization")
		supplied := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		hasBearer := strings.HasPrefix(header, "Bearer ")
		// A session's token says behind it which session shows it.
		shared, session := sessiontoken.Read(supplied)

		switch {
		case hasBearer && supplied == s.token:
			next(w, r.WithContext(memory.WithEveryMemory(circle.Own(context.WithValue(r.Context(), scopeCtxKey{}, scopeFull), circle.ByApp))))
		case hasBearer && s.browserToken != "" && shared == s.browserToken:
			// r.Pattern is what the mux matched, never what the caller wrote;
			// it is empty, and so refused, for a request no mux routed.
			ctx := s.asSession(r.Context(), session)
			if allows := browserScopedRoutes[r.Pattern]; (allows == nil || !allows(r)) && !sessionMayWork(ctx, r.Pattern) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": sessionTokenRefusal})
				return
			}
			next(w, r.WithContext(context.WithValue(ctx, scopeCtxKey{}, scopeBrowserOnly)))
		case hasBearer && s.workerToken != "" && shared == s.workerToken:
			ctx := s.asSession(r.Context(), session)
			if allows := workerRoutes[r.Pattern]; (allows == nil || !allows(r)) && !sessionMayWork(ctx, r.Pattern) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": workerRefusal})
				return
			}
			next(w, r.WithContext(context.WithValue(ctx, scopeCtxKey{}, scopeWorker)))
		case !hasBearer && isSigned(r):
			// A paired phone's signed request on a route that is not one of
			// the app's: a signed 403 if the signature is good, so the phone
			// does not think it is unpaired; verifySigned answers otherwise.
			if _, key, nonce, ok := s.verifySigned(w, r); ok {
				writeSigned(w, key, nonce, http.StatusForbidden, map[string]any{"error": "not available to a paired device"})
			}
		default:
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		}
	}
}

// BrowserToken returns the browser-scoped token this server was built with
// (New's browserToken parameter), or "" if none was configured.
func (s *Server) BrowserToken() string { return s.browserToken }

// BaseURL is where this server can be reached over loopback — the other half
// of what a spawned harness needs to call back into it (see
// internal/tools/builtin/claude_code.go's EngineAPIURL/EngineBrowserToken).
func (s *Server) BaseURL() string { return fmt.Sprintf("http://localhost:%d", s.port) }

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	agentID := ""
	if a := s.defaultAgent(); a != nil {
		agentID = a.Def().ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service":   "karmax",
		"version":   Version,
		"agent":     agentID,
		"auth":      s.token != "",
		"addresses": localAddresses(s.port),
		"time":      time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		Message string `json:"message"`
		Agent   string `json:"agent"`
		// As names the org member this turn is on behalf of. Per-user
		// connectors refuse to act for nobody, so without this there is no way
		// to exercise them outside a real chat message.
		As string `json:"as"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "message is required"})
		return
	}
	device, isDevice := deviceFromContext(r.Context())
	if isDevice && (strings.TrimSpace(req.Agent) != "" || strings.TrimSpace(req.As) != "") {
		// A phone speaks as the operator who paired it, to the default agent.
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "a paired device speaks as the operator only: agent and as are not accepted"})
		return
	}
	ag := s.resolveAgent(req.Agent)
	if ag == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no agent available"})
		return
	}

	if s.chatCommand != nil && strings.TrimSpace(req.As) == "" {
		if reply, ok := s.chatCommand(req.Message); ok {
			aid := ag.Def().ID
			_ = s.store.AppendAppMessage(store.StoredAppMessage{ID: uuid.New().String(), AgentID: aid, Role: "user", Content: req.Message})
			_ = s.store.AppendAppMessage(store.StoredAppMessage{ID: uuid.New().String(), AgentID: aid, Role: "assistant", Content: reply})
			writeJSON(w, http.StatusOK, map[string]any{"reply": reply, "agent": aid})
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	if isDevice {
		// Revoking the phone stops this turn.
		var stop func()
		ctx, stop = s.devices.watch(ctx, device.ID)
		defer stop()
	}
	if member := strings.TrimSpace(req.As); member != "" {
		ctx = connectorkit.WithActor(ctx, member)
		ctx = memory.WithTurnOf(ctx, memory.Source{})
		if circle.Gated() { // a member's turn, whoever carries it here
			ctx = circle.With(ctx, circle.Circle{Kind: circle.Person, Conversation: "app:member/" + member})
		}
	}
	// The operator asking in the app is a request: journalled before the turn
	// starts, and continued as a task (the reply then says so) when the turn
	// cannot finish it; the result reaches them in the app.
	request := agent.NewRequest("chat-"+uuid.New().String(), agent.RequestChat)
	request.Asked, request.Where = req.Message, "the operator, in the KARMAX app"
	request.Operator = strings.TrimSpace(req.As) == ""
	ctx = agent.WithRequest(ctx, request)
	if isDevice {
		// So revoking the phone also cancels a task this request becomes.
		if err := s.store.RecordDeviceRequest(device.ID, request.ID); err != nil {
			s.log.Warn("could not record a device request", zap.Error(err))
		}
	}

	if strings.TrimSpace(req.As) == "" { // else it is a member's turn, not the operator's
		ctx = memory.WithSource(ctx, memory.Internal("app"))
	}
	reply, err := ag.Chat(ctx, req.Message)
	if err != nil {
		s.log.Error("api chat failed", zap.String("agent", ag.Def().ID), zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	// Record the app conversation turn (separate from the agent's working history).
	aid := ag.Def().ID
	_ = s.store.AppendAppMessage(store.StoredAppMessage{ID: uuid.New().String(), AgentID: aid, Role: "user", Content: req.Message})
	_ = s.store.AppendAppMessage(store.StoredAppMessage{ID: uuid.New().String(), AgentID: aid, Role: "assistant", Content: reply})

	writeJSON(w, http.StatusOK, map[string]any{"reply": reply, "agent": aid})
}

// handleResetConversation clears the phone-app conversation thread (the agent's
// memory and working history are untouched — KARMAX still remembers everything).
func (s *Server) handleResetConversation(w http.ResponseWriter, r *http.Request) {
	ag := s.resolveAgent(r.URL.Query().Get("agent"))
	if ag == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no agent available"})
		return
	}
	if err := s.store.ClearAppMessages(ag.Def().ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reset": true, "agent": ag.Def().ID})
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	ag := s.resolveAgent(r.URL.Query().Get("agent"))
	if ag == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no agent available"})
		return
	}
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	msgs, err := s.store.LoadAppMessages(ag.Def().ID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == "tool" {
			continue
		}
		out = append(out, map[string]any{
			"role":       m.Role,
			"content":    m.Content,
			"created_at": m.CreatedAt.Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": ag.Def().ID, "messages": out})
}

func (s *Server) handlePushRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	var req struct {
		Token    string `json:"token"`
		Platform string `json:"platform"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Token) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "token is required"})
		return
	}
	deviceID := ""
	if d, ok := deviceFromContext(r.Context()); ok {
		deviceID = d.ID
	}
	if err := s.store.RegisterDevicePushToken(req.Token, req.Platform, deviceID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"registered": true})
}

func (s *Server) handleProposals(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	limit := 50
	if status == "pending" {
		limit = 10000 // what waits for an answer has to be there to be answered
	}
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	ps, err := s.store.ListProposals(status, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(ps))
	for _, p := range ps {
		out = append(out, proposalJSON(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposals": out})
}

func (s *Server) handleProposalDecision(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Decision string `json:"decision"`
		Edit     string `json:"edit"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}

	p, err := s.store.GetProposal(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if p == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "proposal not found"})
		return
	}
	if p.Status != "pending" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "already " + p.Status, "proposal": proposalJSON(*p)})
		return
	}

	if req.Decision != "approve" && req.Decision != "reject" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "decision must be 'approve' or 'reject'"})
		return
	}
	if p.Kind == WorkProposal && req.Decision == "approve" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": ErrOwnChatOnly.Error()})
		return
	}
	device, isDevice := deviceFromContext(r.Context())
	if isDevice && req.Decision == "approve" && time.Since(device.CreatedAt) < NewPhoneWait {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "this phone was paired less than a day ago and cannot approve anything yet; it can from " +
			device.CreatedAt.Add(NewPhoneWait).Local().Format("2 Jan 15:04") + ". Approve it in your own chat"})
		return
	}
	if p.Kind == HowtoProposal && req.Decision == "approve" && !isDevice {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": ErrProvenOnly.Error()})
		return
	}
	if isDevice {
		if status, msg := s.devicePolicyForDecision(*p, req.Decision, req.Edit, req.Note); status != 0 {
			writeJSON(w, status, map[string]any{"error": msg})
			return
		}
	}
	if p.Kind == HowtoProposal && req.Decision == "approve" && strings.TrimSpace(req.Edit) != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "a how-to is approved as it stands; reject it and tell it anew to change it"})
		return
	}
	if req.Decision == "approve" && p.Kind != HowtoProposal && !s.canRunApproval() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "no agent available"})
		return
	}
	// Decided only if still pending: the operator on WhatsApp or the policy
	// may have decided it since it was read, and its action must run once.
	won, err := s.recordDecision(*p, req.Decision, req.Edit, req.Note, "")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !won {
		updated, _ := s.store.GetProposal(id)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "already " + updated.Status, "proposal": proposalJSON(*updated)})
		return
	}
	if err := s.actOnDecision(*p, req.Decision, req.Note); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	updated, _ := s.store.GetProposal(id)
	writeJSON(w, http.StatusOK, map[string]any{"proposal": proposalJSON(*updated)})
}

// devicePolicyForDecision is what a paired phone may decide: a plain approve
// or reject of a pending proposal. Not an edit — approve-with-edit runs the
// edited text as the operator's instruction. An approval only of a proposal
// the classifier recorded as OFF the hard floor (store.FloorOff): one on it,
// or not yet classified, or created where nothing classifies, is the
// operator's to approve on WhatsApp or with the full token — unless
// api.device.approve_hard_floor says a phone may. Not a note while chat is
// off for phones: a note reaches the agent as the operator's words, which
// would be chat by another door. 0 means allowed.
func (s *Server) devicePolicyForDecision(p store.StoredProposal, decision, edit, note string) (int, string) {
	cfg := s.deviceCfg()
	if strings.TrimSpace(edit) != "" {
		return http.StatusForbidden, "a paired phone cannot approve with an edit; approve or reject as proposed, or edit with the full token"
	}
	if strings.TrimSpace(note) != "" && !cfg.chat {
		return http.StatusForbidden, "a note reaches the agent as your words, and chat from a paired phone is off (api.device.chat)"
	}
	if decision == "approve" && p.Kind != HowtoProposal && !cfg.approveHardFloor && p.Floor != store.FloorOff {
		why := "it is on the hard floor (" + p.Floor + ")"
		if p.Floor == "" {
			why = "it has not been classified as off the hard floor"
		}
		return http.StatusForbidden, "a paired phone may not approve this: " + why + ". Approve it on WhatsApp or with the full token (or set api.device.approve_hard_floor)."
	}
	return 0, ""
}

// ErrAlreadyDecided is a decision on a proposal someone has already decided.
var ErrAlreadyDecided = errors.New("proposal is already decided")

// ByPolicy is who decided a proposal the operating policy cleared: under
// "act, then report", one that is not on the hard floor needs no one's yes.
const ByPolicy = "policy (act, then report)"

// DecideProposal is DecideShown for a caller that showed nobody the proposal:
// the operating policy (ByPolicy).
func (s *Server) DecideProposal(id, decision, note, by string) error {
	p, err := s.store.GetProposal(id)
	if err != nil {
		return err
	}
	if p == nil {
		return errors.New("proposal not found")
	}
	return s.DecideShown(*p, decision, note, by)
}

// DecideShown is the app's decision for a caller that is not the app, with who
// decided recorded. A yes is to the text of p and no other: when the proposal
// says something else by now, nothing is approved.
func (s *Server) DecideShown(p store.StoredProposal, decision, note, by string) error {
	if p.Status != "pending" {
		return fmt.Errorf("%w: %s", ErrAlreadyDecided, p.Status)
	}
	if decision != "approve" && decision != "reject" {
		return errors.New("decision must be 'approve' or 'reject'")
	}
	if p.Kind == WorkProposal && decision == "approve" {
		return ErrOwnChatOnly
	}
	if p.Kind == HowtoProposal && decision == "approve" && by == ByPolicy {
		return errors.New("only the operator approves a how-to")
	}
	// Nothing to carry it out: left pending rather than approved and stuck.
	if decision == "approve" && p.Kind != HowtoProposal && !s.canRunApproval() {
		return errors.New("no agent available")
	}
	won, err := s.recordDecision(p, decision, "", note, by)
	if err != nil {
		return err
	}
	if !won {
		return fmt.Errorf("%w by someone else just now, or its text changed", ErrAlreadyDecided)
	}
	return s.actOnDecision(p, decision, note)
}

// recordDecision writes a decision down if nobody was faster. With a yes to
// something KARMAX carries out goes that it is still to be done, so that a crash
// between the two loses neither.
func (s *Server) recordDecision(p store.StoredProposal, decision, edit, note, by string) (won bool, err error) {
	if decision != "approve" || p.Kind == HowtoProposal {
		return s.store.DecideProposalIfPending(p.ID, decidedStatus(decision), note, by)
	}
	if strings.TrimSpace(edit) == "" {
		edit = ""
	}
	return s.store.AgreeProposal(p, edit, note, by)
}

func decidedStatus(decision string) string {
	if decision == "approve" {
		return "approved"
	}
	return "rejected"
}

// actOnDecision carries out a decision already recorded: an approval runs the
// action, a reject with a note is fed back so the agent can rework it, and a
// bare reject just drops it.
func (s *Server) actOnDecision(p store.StoredProposal, decision, note string) error {
	id := p.ID
	if p.Kind == HowtoProposal {
		return nil // answerHowtos in the runtime acts on what is recorded
	}
	if decision == "reject" {
		// Reject WITH feedback = revise, not drop: feed the feedback back to the
		// agent so it reworks its approach and (if still sensible) submits a NEW
		// proposal via the propose tool. Plain reject (no note) just drops it.
		if strings.TrimSpace(note) != "" {
			if ag := s.resolveAgent(""); ag != nil {
				prompt := fmt.Sprintf(
					"The operator REJECTED your proposed action and left feedback. Rework your approach using that feedback. If a revised action still makes sense, call the `propose` tool to submit a NEW proposal that incorporates the feedback (do not repeat the rejected version). If the feedback means they don't want this at all, just acknowledge and do not re-propose.\n\nRejected title: %s\nRejected action: %s\nOperator feedback: %s",
					safety.MaskCommands(p.Title), safety.MaskCommands(p.ProposedAction), note,
				)
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
					defer cancel()
					if _, gerr := ag.Chat(circle.Own(memory.WithSource(ctx, memory.Internal("app")), circle.ByApp), prompt); gerr != nil {
						s.log.Warn("proposal revision failed", zap.String("proposal", id), zap.Error(gerr))
					}
				}()
			}
		}
		return nil
	}

	if !s.canRunApproval() {
		_ = s.store.SetProposalResult(id, "failed", "no agent available")
		return errors.New("no agent available")
	}
	// Execute in the background so the decision request returns immediately;
	// the app polls and sees the status flip to executed/failed.
	go s.carryOut(id)
	return nil
}

// carryOut does what was agreed to, once: only the caller that takes it from
// agreed to running does.
func (s *Server) carryOut(id string) {
	fail := func(what string, err error) {
		s.log.Error(what, zap.String("proposal", id), zap.Error(err))
	}
	p, err := s.store.GetProposal(id)
	if err != nil || p == nil {
		fail("an approved action could not be read, so it is not done yet", err)
		return
	}
	action, same := p.Agreed()
	if !same {
		if again, err := s.store.ReopenProposal(id); err != nil || !again {
			fail("an approval whose text changed could not be asked for again; it is not done", err)
		} else if s.askAgain != nil {
			s.askAgain(*p)
		}
		return
	}
	if won, err := s.store.MoveRun(id, store.RunAgreed, store.RunRunning, ""); err != nil || !won {
		if err != nil {
			fail("an approved action could not be begun; it is after the next start", err)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	reply, err := s.runApproval(ctx, approvalPrompt(p.Title, action, p.DecisionNote, p.DecidedBy))
	switch {
	case err != nil && ctx.Err() != nil:
		s.endUnknown(*p, "it took more than 5 minutes and was cut off")
		return
	case err != nil:
		err = s.store.SetProposalResult(id, "failed", err.Error())
	default:
		err = s.store.SetProposalResult(id, "executed", reply)
	}
	if err != nil {
		fail("what came of an approved action could not be kept; after the next start it counts as unknown", err)
	}
}

// endUnknown tells the operator of an action that may or may not be done, and
// has it never begin again by itself. They are told first: told twice is better
// than never.
func (s *Server) endUnknown(p store.StoredProposal, why string) {
	if s.tellOperator != nil {
		s.tellOperator(p, "Not known whether this was done: \""+p.Title+"\". You approved it, and "+why+". KARMAX does not do it again by itself: look, and ask for it again if it is missing.")
	}
	if _, err := s.store.MoveRun(p.ID, store.RunRunning, store.RunUnknown, "not known whether it was done: "+why); err != nil {
		s.log.Error("could not record that an approved action may or may not be done", zap.String("proposal", p.ID), zap.Error(err))
	}
}

// OnApprovals sets how the operator is asked again for an approval whose text
// changed after their yes, and how they are told of one.
func (s *Server) OnApprovals(askAgain func(store.StoredProposal), tell func(p store.StoredProposal, text string)) {
	s.askAgain, s.tellOperator = askAgain, tell
}

// ResumeApprovals goes on with the approvals of a KARMAX that stopped: what was
// agreed to and not begun is done now; what was begun is not done a second time.
// Call it once, at the start, before anything can be approved.
//
// What was approved before KARMAX kept the state of a run, and is not done, is
// not known to be done or not: the operator is told in one message, then it
// becomes unknown, and it is not done. A how-to has no run.
func (s *Server) ResumeApprovals() error {
	begun, err := s.store.ProposalsRunning(store.RunRunning)
	if err != nil {
		return err
	}
	agreed, err := s.store.ProposalsRunning(store.RunAgreed)
	if err != nil {
		return err
	}
	before, err := s.store.ProposalsRunning("")
	if err != nil {
		return err
	}
	go func() {
		s.endBeforeRuns(before)
		for _, p := range begun {
			s.endUnknown(p, "KARMAX stopped while it was being done")
		}
		for _, p := range agreed {
			if p.Kind != WorkProposal { // the record of work carries its own out
				s.carryOut(p.ID)
			}
		}
	}()
	return nil
}

// endBeforeRuns makes unknown what was approved before runs were kept and is
// not done, and tells the operator of all of it in one message. They are told
// first, then it is marked: a process that stops between the two tells again
// at its next start, and told twice is better than never. What another process
// has marked already is not told again.
func (s *Server) endBeforeRuns(ps []store.StoredProposal) {
	var open []store.StoredProposal
	for _, p := range ps {
		if p.Kind == HowtoProposal {
			continue
		}
		if now, err := s.store.GetProposal(p.ID); err != nil || now == nil || now.Status != "approved" || now.RunState != "" {
			continue
		}
		open = append(open, p)
	}
	if len(open) == 0 {
		return
	}
	// Only what was approved in the last week is named; all of it is marked.
	recent := slices.DeleteFunc(slices.Clone(open), func(p store.StoredProposal) bool {
		return p.DecidedAt != nil && time.Since(*p.DecidedAt) > unknownToldWithin
	})
	if s.tellOperator != nil && len(recent) > 0 {
		var b strings.Builder
		b.WriteString("Not known whether these were done. You approved them before KARMAX was updated, and KARMAX does not do them again by itself: look, and ask for any that is missing.")
		for _, p := range recent {
			b.WriteString("\n- " + clipTitle(p.Title))
		}
		s.tellOperator(recent[0], b.String())
	}
	for _, p := range open {
		if _, err := s.store.MoveRun(p.ID, "", store.RunUnknown, "not known whether it was done: it was approved before KARMAX kept whether an approval was carried out, and was not done again"); err != nil {
			s.log.Error("could not record that an approved action may or may not be done", zap.String("proposal", p.ID), zap.Error(err))
		}
	}
}

// unknownToldWithin is how recently an approval of unknown outcome must have
// been approved for the operator to be told of it.
const unknownToldWithin = 7 * 24 * time.Hour

// clipTitle is a title short enough for a list.
func clipTitle(t string) string {
	t = safety.MaskCommands(strings.TrimSpace(t))
	if r := []rune(t); len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return t
}

// approvalPrompt is what the agent is told to carry out. An action cleared by
// the operating policy is not the operator's approval and is not presented as
// one: the agent is told why no one was asked, and to stop at anything on the
// hard floor rather than do it on the policy's word.
func approvalPrompt(title, action, note, by string) string {
	if by == ByPolicy {
		prompt := fmt.Sprintf("A proposal raised for the operator needs no approval under their standing policy (act, then report): "+
			"it is not on the hard floor. Carry it out now using your tools, then say in a sentence or two exactly what you did — "+
			"what you send as the operator is reported to them. If doing it would in fact touch the hard floor, do not do that part: "+
			"call `propose` with `floor` set to the rule instead.\n\nTitle: %s\nAction: %s", title, action)
		if strings.TrimSpace(note) != "" {
			prompt += "\nWhy no one was asked: " + note
		}
		return prompt
	}
	prompt := fmt.Sprintf(
		"The operator APPROVED this proposed action. Execute it now using your tools, then confirm exactly what you did.\n\nTitle: %s\nAction: %s",
		title, action,
	)
	// Only the app's note is part of what they agreed to. What they wrote in a
	// chat was an answer to the text as it stood.
	if by == "" && strings.TrimSpace(note) != "" {
		prompt += "\nNote from the operator: " + note
	}
	return prompt
}

// canRunApproval reports whether an approved action has anything to run it.
func (s *Server) canRunApproval() bool {
	return s.runApproved != nil || s.resolveAgent("") != nil
}

// runApproval carries out an approved action as a turn of the default agent,
// and reports that turn as an event's turn is reported: what it sent as the
// operator reaches them per the operating policy.
func (s *Server) runApproval(ctx context.Context, prompt string) (string, error) {
	if s.runApproved != nil {
		return s.runApproved(ctx, prompt)
	}
	ag := s.resolveAgent("")
	if ag == nil {
		return "", errors.New("no agent available")
	}
	since := time.Now().Truncate(time.Second)
	// The operator approved it.
	reply, err := ag.Chat(circle.Own(memory.WithSource(ctx, memory.Internal("app")), circle.ByApp), prompt)
	ag.ReportTurn(since, reply)
	return reply, err
}

func proposalJSON(p store.StoredProposal) map[string]any {
	m := map[string]any{
		"id":         p.ID,
		"kind":       p.Kind,
		"title":      p.Title,
		"summary":    p.Summary,
		"context":    p.Context,
		"action":     p.ProposedAction,
		"status":     p.Status,
		"run":        p.RunState,
		"note":       p.DecisionNote,
		"result":     p.Result,
		"created_at": p.CreatedAt.Format(time.RFC3339),
	}
	if p.DecidedAt != nil {
		m["decided_at"] = p.DecidedAt.Format(time.RFC3339)
	}
	return m
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	ns, err := s.store.ListNotifications(limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	unread, _ := s.store.CountUnreadNotifications()
	out := make([]map[string]any, 0, len(ns))
	for _, n := range ns {
		out = append(out, notificationJSON(n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": out, "unread": unread})
}

func (s *Server) handleReadNotification(w http.ResponseWriter, r *http.Request) {
	if err := s.store.MarkNotificationRead(r.PathValue("id")); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	unread, _ := s.store.CountUnreadNotifications()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unread": unread})
}

func (s *Server) handleReadAllNotifications(w http.ResponseWriter, r *http.Request) {
	if err := s.store.MarkAllNotificationsRead(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "unread": 0})
}

func notificationJSON(n store.StoredNotification) map[string]any {
	m := map[string]any{
		"id":         n.ID,
		"kind":       n.Kind,
		"title":      n.Title,
		"body":       n.Body,
		"data":       n.Data,
		"read":       n.ReadAt != nil,
		"created_at": n.CreatedAt.Format(time.RFC3339),
	}
	if n.ReadAt != nil {
		m["read_at"] = n.ReadAt.Format(time.RFC3339)
	}
	return m
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	jobs := s.scheduler.ListJobs()
	jobsOut := make([]map[string]any, 0, len(jobs))
	for _, j := range jobs {
		m := map[string]any{"id": j.ID, "name": j.Name, "cron": j.Cron, "agent": j.AgentID, "enabled": j.Enabled, "run_count": j.RunCount}
		if j.NextRun != nil {
			m["next_run"] = j.NextRun.Format(time.RFC3339)
		}
		if j.LastRun != nil {
			m["last_run"] = j.LastRun.Format(time.RFC3339)
		}
		jobsOut = append(jobsOut, m)
	}

	webhooks := make([]map[string]any, 0)
	if whs, err := s.store.ListWebhookEvents(20); err == nil {
		for _, wh := range whs {
			webhooks = append(webhooks, map[string]any{"id": wh.ID, "route": wh.Route, "method": wh.Method, "received_at": wh.ReceivedAt.Format(time.RFC3339)})
		}
	}

	sessions := make([]map[string]any, 0)
	if ag := s.defaultAgent(); ag != nil {
		if cs, err := s.store.ListCodingSessions(ag.Def().ID); err == nil {
			for _, c := range cs {
				sessions = append(sessions, map[string]any{"id": c.ID, "tool": c.ToolType, "description": c.Description, "status": c.Status, "session_id": c.SessionID, "updated_at": c.UpdatedAt.Format(time.RFC3339)})
			}
		}
	}

	events := make([]map[string]any, 0)
	if evs, err := s.store.RecentLogEvents(store.DefaultWorkspace, "", 30); err == nil {
		for _, e := range evs {
			events = append(events, map[string]any{"id": e.ID, "kind": e.Kind, "agent": e.AgentID, "created_at": e.CreatedAt.Format(time.RFC3339)})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":            jobsOut,
		"webhooks":        webhooks,
		"coding_sessions": sessions,
		"events":          events,
	})
}

func (s *Server) handleRunJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.scheduler.RunJobNow(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ran": id})
}

// handleSettleJob takes the operator's word on a job that names one date.
func (s *Server) handleSettleJob(settle func(*scheduler.Scheduler, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := settle(s.scheduler, id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": id})
	}
}

// handleListLoops returns the loops actually running in this daemon.
func (s *Server) handleListLoops(w http.ResponseWriter, r *http.Request) {
	if s.listLoops == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "loops not available"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"loops": s.listLoops()})
}

// handleRunLoop runs a loopkit loop by name on demand (manual trigger).
func (s *Server) handleRunLoop(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.runLoop == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "loops not available"})
		return
	}
	ran, err := s.runLoop(name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ran {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such loop: " + name})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ran": name})
}

func (s *Server) defaultNamespace() string {
	ag := s.defaultAgent()
	if ag == nil {
		return ""
	}
	ns := ag.Def().Memory.Namespace
	if ns == "" {
		ns = ag.Def().ID
	}
	return ns
}

// handleListReviews returns the open staleness check-ins for the app's review
// inbox. Answering one (here or via WhatsApp) closes it everywhere.
func (s *Server) handleListReviews(w http.ResponseWriter, r *http.Request) {
	ns := s.defaultNamespace()
	reviews, err := s.store.ListOpenReviews(ns, 50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(reviews))
	for _, rv := range reviews {
		var opts []string
		_ = json.Unmarshal([]byte(rv.Options), &opts)
		out = append(out, map[string]any{
			"id": rv.ID, "kind": rv.TargetKind, "question": rv.Question,
			"options": opts, "created_at": rv.CreatedAt.Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": out})
}

// handleAnswerReview resolves a review from the app: records the answer, closes
// it, and applies the consequence to the underlying memory (keep/update/forget).
func (s *Server) handleAnswerReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Answer     string `json:"answer"`
		Resolution string `json:"resolution"` // kept | updated | forgotten | done | dropped
		NewContent string `json:"new_content"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	rv, err := s.store.GetReview(id)
	if err != nil || rv == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "review not found"})
		return
	}
	if !rv.Answerable() {
		// Answered already. One that expired unanswered still takes an answer.
		writeJSON(w, http.StatusOK, map[string]any{"status": "already_resolved"})
		return
	}
	status := "resolved"
	if req.Resolution == "dropped" || req.Resolution == "forgotten" {
		status = "dismissed"
	}
	var mgr *memory.Manager
	if rv.TargetKind == "memory" && rv.TargetID != "" {
		mgr = s.memManager()
	}
	about := mgr != nil
	kept := "" // why memory did not change, when it should have
	// That a matter is done says nothing about how it is done.
	keep := about && req.Resolution != "forgotten" && mgr.HoldsHowto(rv.TargetID)
	if about && !keep && (req.Resolution == "forgotten" || req.Resolution == "done" || req.Resolution == "dropped") {
		// Only when the handle names one fact — see ForgetFact. A staleness
		// answer is not consent to erase a whole subject.
		gone, err := mgr.ForgetFact(r.Context(), rv.TargetID)
		switch {
		case errors.Is(err, memory.ErrReplaced):
			// The answer was about the fact before: the question stays open.
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "status": rv.Status})
			return
		case err != nil && !errors.Is(err, memory.ErrNotStored):
			kept = "the memory could not be removed: " + err.Error()
		case err == nil && !gone:
			kept = "the memory was kept: it holds several facts and only one was asked about"
		}
	}
	if err := s.store.ResolveReview(id, status, req.Answer, req.Resolution); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	// Apply to memory (reminders just close).
	//
	// Through the manager: the operator has just said this fact is no longer
	// true, and deleting a row in a store nothing reads would answer "done"
	// while leaving it to be recalled tomorrow.
	if about && req.Resolution == "updated" && strings.TrimSpace(req.NewContent) != "" {
		// Correct, not Update — see ForgetFact for why a handle that names a
		// subject must not be replaced wholesale.
		if _, err := mgr.Correct(memory.WithEveryMemory(memory.WithSource(r.Context(), memory.Correction())), rv.TargetID, strings.TrimSpace(req.NewContent)); err != nil {
			kept = "the memory could not be updated: " + err.Error()
		}
	}
	out := map[string]any{"status": status, "resolution": req.Resolution}
	if kept != "" {
		out["memory"] = kept
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) memManager() *memory.Manager {
	ag := s.defaultAgent()
	if ag == nil || s.mem == nil {
		return nil
	}
	return s.mem.For(ag.Def().ID, s.defaultNamespace())
}

func (s *Server) handleMemoryTree(w http.ResponseWriter, r *http.Request) {
	ns := s.defaultNamespace()
	// A missing tree (fresh namespace) is not an error — return an empty tree.
	var treeJSON string
	if s.mem != nil {
		treeJSON, _ = s.mem.For("", ns).As(memory.TheOperator).Tree()
	}
	var tree any
	if treeJSON != "" {
		_ = json.Unmarshal([]byte(treeJSON), &tree)
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": ns, "tree": tree})
}

func (s *Server) handleMemoryEntries(w http.ResponseWriter, r *http.Request) {
	ns := s.defaultNamespace()
	limit := 100
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	// Asked of the memory manager, not of SQLite.
	//
	// This read the table directly, which was the same thing while SQLite held
	// the memories. Once GitLoom became the store it stopped being the same
	// thing at all: the table still holds everything written before the move
	// and nothing since, so the app would show a snapshot frozen at the cutover
	// and look like memory had simply stopped working.
	mgr := s.mem.For("", ns).As(asker(r.Context()))
	var (
		results []memory.SearchResult
		recent  []memory.MemoryEntry
		err     error
	)
	if q != "" {
		results, err = mgr.Search(r.Context(), memory.Query{Text: q, TopK: limit, Exact: true})
	} else {
		recent, err = mgr.Recent(r.Context(), limit)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if turnOver(r.Context()) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": turnOverText})
		return
	}
	for _, r := range results {
		recent = append(recent, r.Entry)
	}

	out := make([]map[string]any, 0, len(recent))
	for _, e := range recent {
		created := ""
		if !e.CreatedAt.IsZero() {
			created = e.CreatedAt.Format(time.RFC3339)
		}
		out = append(out, map[string]any{
			"id":         e.ID,
			"role":       e.Role,
			"content":    e.Content,
			"tags":       e.Tags,
			"created_at": created,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"namespace": ns, "entries": out})
}

func (s *Server) handleDeleteMemoryEntry(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	mgr := s.memManager()
	if mgr == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "memory is not configured"})
		return
	}
	// The manager removes it from whichever store holds it. Deleting the row
	// was the same thing only while the row WAS the memory.
	if err := mgr.Forget(r.Context(), id); errors.Is(err, memory.ErrReplaced) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

// handleMemoryMarks lists what the decision model thinks of the notes, the last
// first. Only for the operator: a mark quotes both notes.
func (s *Server) handleMemoryMarks(w http.ResponseWriter, r *http.Request) {
	mgr := s.memManager()
	if mgr == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "memory is not configured"})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	marks, err := mgr.Marks(time.Time{}, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"marks": marks})
}

func (s *Server) handleUndoMarks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string    `json:"id"`
		Since time.Time `json:"since"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || (req.ID == "") == req.Since.IsZero() {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "give an id or a time, and not both"})
		return
	}
	mgr := s.memManager()
	if mgr == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "memory is not configured"})
		return
	}
	n, err := mgr.UndoMarks(r.Context(), req.ID, req.Since)
	if errors.Is(err, memory.ErrNoMark) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	} else if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "undone": n})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"undone": n})
}

func (s *Server) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	mgr := s.memManager()
	if mgr == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "memory not available"})
		return
	}
	content, err := mgr.ReadProfile()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": content})
}

func (s *Server) handlePutProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	mgr := s.memManager()
	if mgr == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "memory not available"})
		return
	}
	if err := mgr.WriteProfile(req.Content); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true})
}

func (s *Server) handleDeviceActions(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = n
		}
	}
	var (
		actions []store.StoredDeviceAction
		err     error
	)
	if status == "pending" {
		// What a phone is about to carry out: first expire what waited too
		// long, then hand over the rest oldest first, a bounded batch at a
		// time, so a phone back after weeks does not fire a backlog at once.
		dc := s.deviceCfg()
		if n, xerr := s.store.ExpireDeviceActions(time.Now().Add(-dc.actionMaxAge)); xerr != nil {
			s.log.Warn("expire device actions failed", zap.Error(xerr))
		} else if n > 0 {
			s.log.Info("expired stale device actions", zap.Int64("count", n))
		}
		actions, err = s.store.PendingDeviceActions(min(limit, dc.actionsPerSync))
	} else {
		actions, err = s.store.ListDeviceActions(status, limit)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := make([]map[string]any, 0, len(actions))
	for _, a := range actions {
		var payload any
		_ = json.Unmarshal([]byte(a.Payload), &payload)
		out = append(out, map[string]any{
			"id":         a.ID,
			"kind":       a.Kind,
			"payload":    payload,
			"status":     a.Status,
			"result":     a.Result,
			"created_at": a.CreatedAt.Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": out})
}

func (s *Server) handleCompleteDeviceAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Status string `json:"status"`
		Result string `json:"result"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	status := req.Status
	if status == "" {
		status = "done"
	}
	if status != "done" && status != "failed" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "status must be done or failed"})
		return
	}
	if err := s.store.CompleteDeviceAction(id, status, req.Result); err != nil {
		if errors.Is(err, store.ErrDeviceActionNotPending) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": status})
}

func (s *Server) handleIntegrations(w http.ResponseWriter, r *http.Request) {
	out := make([]map[string]any, 0, 8)
	add := func(id, name, status, detail string) {
		out = append(out, map[string]any{"id": id, "name": name, "status": status, "detail": detail})
	}

	// WhatsApp (wacli) — live check.
	waPath, waConfigured := "", false
	if s.cfg != nil {
		for _, ch := range s.cfg.Comms.Channels {
			if ch.Type == "whatsapp" {
				waConfigured = true
				if p := ch.Settings["wacli_path"]; p != "" {
					waPath = p
				}
			}
		}
	}
	if waConfigured {
		if waPath == "" {
			waPath = hostpaths.Wacli()
		}
		status, detail := "disconnected", "wacli not responding"
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		raw, err := exec.CommandContext(ctx, waPath, "status").CombinedOutput()
		cancel()
		txt := strings.ToLower(strings.TrimSpace(string(raw)))
		switch {
		case err == nil && (strings.Contains(txt, "connected") || strings.Contains(txt, "online") || strings.Contains(txt, "logged in") || strings.Contains(txt, "ready")):
			status, detail = "connected", "wacli online"
		case err == nil:
			detail = firstLine(string(raw))
		}
		add("whatsapp", "WhatsApp", status, detail)
	} else {
		add("whatsapp", "WhatsApp", "off", "not configured")
	}

	// Google, through gogcli.
	if gog := lookGoogleCLI(); gog != "" {
		add("google", "Google", "available", gog)
	} else {
		add("google", "Google", "missing", "install gogcli and run `gog auth add`")
	}

	// Coding harnesses
	if p, err := exec.LookPath("claude"); err == nil {
		add("claude_code", "Claude Code", "available", p)
	} else {
		add("claude_code", "Claude Code", "missing", "claude CLI not on PATH")
	}
	if p, err := exec.LookPath("codex"); err == nil {
		add("codex", "Codex", "available", p)
	} else {
		add("codex", "Codex", "missing", "codex CLI not on PATH")
	}

	// AI gateway
	base := ""
	if s.cfg != nil {
		base = s.cfg.AI.Providers["anthropic"].BaseURL
	}
	if base == "" {
		base = os.Getenv("ANTHROPIC_BASE_URL")
	}
	if base != "" {
		status := "offline"
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/v1/models", nil); err == nil {
			if resp, derr := http.DefaultClient.Do(req); derr == nil {
				resp.Body.Close()
				status = "online"
			}
		}
		cancel()
		add("gateway", "AI gateway", status, base)
	} else {
		add("gateway", "AI gateway", "unknown", "no base url")
	}

	// Phone push
	if toks, err := s.store.ListPushTokens(); err == nil && len(toks) > 0 {
		add("push", "Phone push", "registered", fmt.Sprintf("%d device(s)", len(toks)))
	} else {
		add("push", "Phone push", "none", "open the app to register")
	}

	// ntfy
	if topic := os.Getenv("NTFY_TOPIC"); topic != "" {
		add("ntfy", "ntfy", "configured", topic)
	} else {
		add("ntfy", "ntfy", "off", "NTFY_TOPIC not set")
	}

	// Details carry paths, base URLs and the ntfy topic, which is in effect
	// a credential (anyone who knows it can post to the operator). A paired
	// phone gets name and status only.
	if _, isDevice := deviceFromContext(r.Context()); isDevice {
		for _, it := range out {
			it["detail"] = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"integrations": out})
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120]
	}
	if s == "" {
		return "no output"
	}
	return s
}

// lookGoogleCLI reports where gogcli is, or "" if this host has no Google CLI.
func lookGoogleCLI() string { return runnable(hostpaths.Gog(), "gog") }

// runnable reports a resolved path only when something is actually there.
//
// hostpaths falls back to the bare command name when it finds nothing, so a
// path equal to the name proves nothing on its own.
func runnable(p, name string) string {
	if p == name {
		if _, err := exec.LookPath(p); err != nil {
			return ""
		}
		return p
	}
	if _, err := os.Stat(p); err != nil {
		if _, lerr := exec.LookPath(p); lerr != nil {
			return ""
		}
	}
	return p
}

// handleListTools returns the manifest of every tool the (default or named)
// agent's model runs with — the full harness toolset, including agent-scoped
// memory/profile tools and MCP tools.
func (s *Server) handleListTools(w http.ResponseWriter, r *http.Request) {
	ag := s.resolveAgent(r.URL.Query().Get("agent"))
	if ag == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no agent available"})
		return
	}
	manifests := filterManifestsForScope(scopeFromContext(r.Context()), ag.ToolManifests())
	out := make([]map[string]any, 0, len(manifests))
	for _, m := range manifests {
		var params any
		_ = json.Unmarshal(m.Parameters, &params)
		out = append(out, map[string]any{
			"name":        m.Name,
			"description": m.Description,
			"parameters":  params,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": ag.Def().ID, "tools": out})
}

// executeAgentTool calls ag.ExecuteTool. It exists as a package-level var,
// rather than being called directly, purely so a test can substitute a spy
// and prove a scope-denied request never reaches it — see
// internal/api/tool_scope_test.go.
var executeAgentTool = func(ctx context.Context, ag *agent.Agent, name string, input map[string]any) (tools.ToolResult, error) {
	return ag.ExecuteTool(ctx, name, input)
}

// handleCallTool executes one of the agent's tools by name with a JSON input
// body — the exact call the harness model would make. This is what gives the
// karmax CLI (and delegated coding harnesses) full parity with the harness.
func (s *Server) handleCallTool(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// A turn-scoped call is authorised by its turn token, not by the caller's
	// scope: the token names exactly the tools one Claude Code turn was given,
	// only that turn's prompt ever carries it, and it dies with the turn. The
	// scope gate below governs the agent's registry, which a turn token cannot
	// reach at all.
	if turn := strings.TrimSpace(r.URL.Query().Get("turn")); turn != "" {
		s.handleTurnTool(w, r, turn, name)
		return
	}

	// The scope gate: checked before anything else touches the agent or the
	// request body, so a scoped token calling a tool outside its allowlist
	// never reaches ExecuteTool — see toolScope and browserScopedTools above.
	if scope := scopeFromContext(r.Context()); !scopeAllowsTool(scope, name) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": fmt.Sprintf("tool %q is not permitted for this token's scope", name),
		})
		return
	}

	ag := s.resolveAgent(r.URL.Query().Get("agent"))
	if ag == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no agent available"})
		return
	}

	input := map[string]any{}
	if r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body: " + err.Error()})
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &input); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "input must be a JSON object: " + err.Error()})
				return
			}
		}
	}

	if scopeFromContext(r.Context()) == scopeWorker && !workerAllowsInput(name, input) {
		actions, _ := workerActions(name)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": fmt.Sprintf("%s: only action %s here; %s",
			name, strings.Join(actions, " or "), workerRefusal)})
		return
	}

	who := asker(r.Context())
	if why := s.withheld(memory.WithAsker(r.Context(), who), name, input); why != "" {
		agent.NoteRefused(r.Context(), name)
		writeJSON(w, http.StatusForbidden, map[string]any{"error": name + ": " + why})
		return
	}

	// Tool runs can be slow (coding harness delegation) — allow a generous window.
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Minute)
	defer cancel()
	// What a tool reads from memory it reads as whoever the caller answers.
	ctx = memory.WithAsker(ctx, who)
	// Per-user connectors refuse to act for nobody. ?as= names the member, the
	// same way an inbound message's sender would.
	if member := strings.TrimSpace(r.URL.Query().Get("as")); member != "" {
		ctx = connectorkit.WithActor(ctx, member)
	} else if s.ownToken(r) && savingTools[tools.CanonicalName(name)] {
		ctx = memory.WithOwnToken(ctx)
	}
	if savingTools[tools.CanonicalName(name)] {
		ctx = writingFor(ctx)
		if sessionOf(ctx).from.Operator {
			ctx = memory.WithOperatorsEdit(ctx)
		}
	}
	if scopeFromContext(r.Context()) != scopeFull && tools.CanonicalName(name) == tools.CanonicalName("memory.forget") {
		ctx = writingFor(ctx)
	}
	// A caller that sends in bulk (a clean-up, a backfill) says so, and what
	// it changes in memory goes after what anyone asks for now.
	if r.URL.Query().Get("priority") == "low" {
		ctx = memory.WithLowPriority(ctx)
	}

	ctx = views.WithCaller(ctx, callerName(ctx))
	if scopeFromContext(ctx) == scopeBrowserOnly {
		ctx = views.OnlyOwn(ctx)
	}
	res, err := executeAgentTool(ctx, ag, name, input)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if res.IsError {
		writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": false, "error": res.Error})
		return
	}
	if strings.HasPrefix(tools.CanonicalName(name), "memory") && turnOver(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": false, "error": "it ran, but the turn it was asked in is over, so its answer is not given"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": true, "output": res.Output})
}

// savingTools are the tools that do more for the operator's own token: they
// may be told where a fact came from, and keep where a corrected one did. No
// other is told of it, as some start a turn that would answer with it. A
// session's token saves with them for its turn (writingFor), and of these rights
// has the second alone, in the operator's turn.
var savingTools = map[string]bool{tools.CanonicalName("memory.ingest"): true, tools.CanonicalName("memory.correct"): true}

// ownToken reports a request that shows the operator's own token. With no token
// configured everybody has every right, and nobody has shown whose they are.
func (s *Server) ownToken(r *http.Request) bool {
	return s.token != "" && scopeFromContext(r.Context()) == scopeFull
}

// handleTurnTool runs a tool granted to one running Claude Code turn.
func (s *Server) handleTurnTool(w http.ResponseWriter, r *http.Request, turn, name string) {
	input := map[string]any{}
	if r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read body: " + err.Error()})
			return
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &input); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "input must be a JSON object: " + err.Error()})
				return
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Minute)
	defer cancel()
	if member := strings.TrimSpace(r.URL.Query().Get("as")); member != "" {
		ctx = connectorkit.WithActor(ctx, member)
	}
	if asker(ctx).Strict { // whom the turn answers is the turn's to say
		ctx = memory.WithStrict(ctx)
	}
	res, err := karmahelper.CallTurnTool(ctx, turn, name, input)
	switch {
	case errors.Is(err, karmahelper.ErrUnknownTurn):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "that --turn token belongs to no running turn"})
		return
	case errors.Is(err, karmahelper.ErrNotInTurn):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": fmt.Sprintf("tool %q was not granted to this turn", name)})
		return
	case err != nil:
		writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": false, "error": err.Error()})
		return
	}
	if res.IsError {
		writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": false, "error": res.Error})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tool": name, "ok": true, "output": res.Output})
}

func (s *Server) defaultAgent() *agent.Agent {
	agents := s.agents.List()
	if len(agents) == 0 {
		return nil
	}
	return agents[0]
}

func (s *Server) resolveAgent(id string) *agent.Agent {
	if strings.TrimSpace(id) != "" {
		if a, ok := s.agents.Get(id); ok {
			return a
		}
		return nil
	}
	return s.defaultAgent()
}

// brainName is the harness CLI the config selected ("claude" or "codex"),
// read from the same config the harness was built with.
func (s *Server) brainName() string {
	if s.cfg != nil && strings.TrimSpace(s.cfg.Harness.Binary) != "" {
		return s.cfg.Harness.Binary
	}
	return "claude"
}

// localAddresses returns the http base URLs a client can use to reach KARMAX
// after first contact: the stable mDNS name plus the host's real LAN IPv4s
// (physical WiFi/Ethernet — docker/bridge/VPN interfaces are excluded, since a
// phone on the same WiFi can't reach those and would just waste probes on them).
func localAddresses(port int) []string {
	out := []string{fmt.Sprintf("http://%s.local:%d", mdnsHost(), port)}
	for _, ip := range localIPv4s() {
		out = append(out, fmt.Sprintf("http://%s:%d", ip, port))
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// handleLoopHealth reports what each loop has actually been doing: when it last
// succeeded, whether it is failing, and whether it has gone dark.
//
// This is the endpoint that would have made three days of missing memory-merge
// runs visible on the first morning instead of the third.
func (s *Server) handleLoopHealth(w http.ResponseWriter, r *http.Request) {
	if s.loopHealth == nil {
		writeJSON(w, http.StatusServiceUnavailable,
			map[string]any{"error": "loop health is not available"})
		return
	}
	report, err := s.loopHealth()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{"loops": report}
	// What this process runs with: a shell's environment may say otherwise.
	out["memory_people_dirs"] = memory.PeopleDirsFromEnv().String()
	if s.store != nil {
		if writes, err := memory.OutboxStatusOf(s.store); err != nil {
			out["memory_writes"] = "could not be read: " + err.Error()
		} else if line := writes.Line(time.Now()); line != "" {
			out["memory_writes"] = line
		}
		if line := memory.MarksLine(s.store, s.defaultNamespace()); line != "" {
			out["memory_marks"] = line
		}
		if line := chatmemory.CaptureLine(s.store, time.Now()); line != "" {
			out["memory_capture"] = line
		}
	}
	if s.systemHealth != nil {
		if system, err := s.systemHealth(); err != nil {
			out["system_error"] = err.Error()
		} else {
			out["system"] = system
		}
	}
	writeJSON(w, http.StatusOK, out)
}
