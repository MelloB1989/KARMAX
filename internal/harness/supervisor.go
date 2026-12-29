package harness

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/google/uuid"
)

// Policy is how one kind of session behaves. Everything here is configuration,
// so a new use-case adds a kind and never edits this package.
type Policy struct {
	Model       string
	Idle        time.Duration
	MaxTurns    int
	TurnTimeout time.Duration
	// MaxCostUSD is retained for the record but no longer closes a session.
	// The harness bills against a subscription, so a dollar figure is a
	// diagnostic, not a budget — capping on it would stop useful work for a
	// number nobody is charged.
	MaxCostUSD float64
	Ephemeral  bool
	// Launch is an argv prefix the binary is run under — docker exec, ssh,
	// podman, kubectl — with "{workdir}" replaced by the session's working
	// directory. Empty runs the binary directly, as every kind always has.
	//
	// The process's environment is the prefix's, not the session's: a prefix
	// that crosses into a container or another host carries its own.
	Launch []string
	// Name is passed as --name, so other sessions can address this one by a
	// name that outlives any one session id. Empty passes no flag.
	Name string
	// Resident sessions are never idle-reaped, never evicted and not counted
	// in MaxLive, and one that dies is brought back by ReviveResident. A
	// session other sessions message must stay up: a closed one has no inbox,
	// and every message to it bounces.
	Resident bool
	// InheritMCP lets this kind's sessions start the MCP servers in the
	// operator's own Claude Code config. Off, a session gets only what KARMAX
	// passes it (--strict-mcp-config): those servers are the operator's
	// tools, started as a process tree per session whether or not a session
	// ever calls one.
	InheritMCP bool
	// Plugins and Skills, when not nil, replace Config.Plugins and
	// Config.Skills for this kind's sessions; an empty list gives it none.
	Plugins []string
	Skills  []string
	// InheritUserConfig lets this kind's sessions load the operator's own
	// Claude Code user config: every plugin, skill and hook in it, and its
	// settings. Off, a session loads its workdir's project config (CLAUDE.md
	// among it) and only what Plugins, Skills and Config.Settings give it.
	InheritUserConfig bool
}

// Store is what the supervisor needs to remember sessions across restarts.
type Store interface {
	SaveHarnessSession(h SessionRecord) error
	RecordHarnessTurn(key string, costUSD float64, in, out, cacheRead int64, at time.Time) error
	SetHarnessState(key, state, lastErr string, at time.Time) error
	GetHarnessSession(key string) (*SessionRecord, error)
	ListHarnessSessions(states ...string) ([]SessionRecord, error)
	DeleteHarnessSession(key string) error
}

// Session states, mirroring the store's own vocabulary.
const (
	HarnessStarting = "starting"
	HarnessLive     = "live"
	HarnessIdle     = "idle"
	HarnessDead     = "dead"
	HarnessClosed   = "closed"
)

// SessionRecord mirrors the stored row, kept here so this package does not
// depend on the store's concrete types.
type SessionRecord struct {
	Key              string
	HarnessSessionID string
	Kind             string
	Model            string
	PID              int
	State            string
	Workdir          string
	StartedAt        time.Time
	LastActivityAt   time.Time
	Turns            int
	CostUSD          float64
	InputTokens      int64
	OutputTokens     int64
	CacheRead        int64
	LastError        string
}

// Config parameterises the supervisor.
type Config struct {
	Binary      string
	WorkdirRoot string
	MaxLive     int
	Policies    map[string]Policy
	Env         []string
	// SessionEnv adds to Env what only one session is told, such as its name.
	// run names this one start of it; see TurnContext.
	SessionEnv func(key, kind, run string) []string
	// KeepApart reports that what a turn may be told depends on whom it is for.
	// A process in which somebody else's turn may have left something running is
	// then not used for the next one: it is closed, and the conversation resumed
	// in a new run. Nil is never.
	KeepApart func() bool
	// CheapModel is the tier every session drops to once KARMAX is past its
	// share of the account's window. It is not a lesser engine to fall out to
	// — it is the same one, thinking less hard, which is what keeps the agent
	// answering at all now that there is nothing else behind it.
	CheapModel string
	// FallbackModel is handed to the CLI so it degrades on its own when a
	// model is overloaded, without a round trip through here.
	FallbackModel string
	// OnlyMCPConfig, when set, is the --mcp-config every session starts with
	// under --strict-mcp-config: these servers and no others. Without it a
	// session also starts every MCP server in the operator's own Claude
	// config and plugins — processes per session that KARMAX never calls.
	OnlyMCPConfig string
	// MemoryServer is the name in OnlyMCPConfig that KARMAX's memory server has
	// when it stands in for another; see Session.notesItself.
	MemoryServer string
	// Plugins are the Claude Code plugins a session loads, and the only ones:
	// an installed plugin's id (name@marketplace), or a plugin's directory.
	// Sessions do not load the operator's own plugins, skills or hooks (see
	// Policy.InheritUserConfig): one put its start-up prompt into every
	// session, another ran its hooks on every shell command.
	Plugins []string
	// Skills are skill directories a session loads, under their own names.
	Skills []string
	// SkillsRoot is where each set of Skills is gathered for the CLI to read.
	// Empty is WorkdirRoot/.skills.
	SkillsRoot string
	// Settings are Claude Code settings every session starts with, passed as
	// --settings — what a session would otherwise have taken from the
	// operator's own settings, such as effortLevel.
	Settings map[string]any
	// Guard is appended to every session's system prompt: the standing rules
	// for a session KARMAX starts, such as where heavy work may run. Fixed
	// text — a change respawns live sessions on their next turn.
	Guard string
	// Limits caps each session's CPU and memory. Empty runs them unlimited.
	Limits Limits
	// ScopeCheck says whether Limits can be applied here. Nil tries
	// systemd-run when the supervisor is made, and again every scopeRetry
	// while it fails.
	ScopeCheck ScopeCheck
	// Systemctl stops a scoped session's unit. Nil runs systemctl --user.
	Systemctl Systemctl
	// UnitPrefix starts the name of every scope unit this supervisor makes,
	// and is what its reap stops: unique to the instance (UnitPrefixFor), or
	// two daemons on one account would stop each other's sessions. Empty
	// derives one from WorkdirRoot.
	UnitPrefix string
	// PreviousUnitPrefixes are prefixes this instance used before (its
	// install id had to be made again): the reap stops their units too.
	PreviousUnitPrefixes []string
	// OnBackgroundTurn hears every turn a session ran that no caller is
	// waiting for and none claimed — a message from another session arriving
	// while it was idle starts one; the rest of a turn whose caller gave up
	// without an OnLate is one too (Turn.Late). The turn is already accounted
	// (usage, breaker, audit) before this is called. Nil drops it after
	// accounting.
	OnBackgroundTurn func(key, kind string, t Turn)
	// OnSend hears of every turn before it is written to its session, with the
	// context of whoever asked for it, and gives the context the turn runs
	// under. The store has the session's row by then.
	OnSend func(ctx context.Context, key string) context.Context
	// OnTurn hears how every SendWith ended, nil error for a turn that answered.
	OnTurn func(key, kind string, err error)
	// TranscriptGone says a conversation's transcript is no longer on disk, so a
	// local session starts over instead of resuming nothing. Nil assumes it is there.
	TranscriptGone func(sessionID string) bool
}

// Supervisor owns every live harness session.
type Supervisor struct {
	cfg     Config
	store   Store
	breaker *Breaker
	log     Logger
	audit   func(sessionKey string, tc ToolCall)

	mu   sync.Mutex
	live map[string]*Session
	// starting counts the sessions on their way into live that count in MaxLive.
	starting int
	// over is set while more sessions are up than MaxLive, so it is said once.
	over bool
	// runs is every process started that may still work, by its run; one that
	// was let go of is no longer live but may be finishing a turn.
	runs map[string]*Session

	// opening serialises open per key: two callers resuming the same dead
	// session at once (ReviveResident and a message, at daemon start) would
	// otherwise spawn two processes on one transcript and lose track of one.
	opening sync.Map // key → *sync.Mutex

	// limiter holds sessions to Config.Limits; nil when there are none.
	limiter *limiter
	// units starts the name of every scope unit this supervisor makes;
	// spawns numbers them, so no two spawns share a unit name.
	units  string
	spawns atomic.Uint64
	// started numbers the runs.
	started atomic.Uint64
}

func (s *Supervisor) keyLock(key string) *sync.Mutex {
	m, _ := s.opening.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// Logger is the small slice of logging this package needs.
type Logger interface {
	Info(msg string, kv ...any)
	Warn(msg string, kv ...any)
}

func New(cfg Config, st Store, br *Breaker, log Logger, audit func(string, ToolCall)) *Supervisor {
	if cfg.MaxLive <= 0 {
		cfg.MaxLive = 6
	}
	if cfg.Binary == "" {
		cfg.Binary = "claude"
	}
	s := &Supervisor{
		cfg: cfg, store: st, breaker: br, log: log, audit: audit,
		live: map[string]*Session{}, runs: map[string]*Session{},
	}
	s.limiter = newLimiter(cfg.Limits, cfg.ScopeCheck, log)
	s.units = cfg.UnitPrefix
	if s.units == "" {
		s.units = UnitPrefixFor(cfg.WorkdirRoot)
	}
	if s.cfg.Systemctl == nil {
		s.cfg.Systemctl = defaultSystemctl
	}
	return s
}

// ErrBreakerOpen is returned when quota policy forbids a harness call, so the
// caller can fall back rather than fail.
type ErrBreakerOpen struct{ Reason string }

func (e ErrBreakerOpen) Error() string { return "harness unavailable: " + e.Reason }

// Options let a workflow shape its own session without core knowing why.
//
// Both fields exist because a harness reads its environment from the directory
// it runs in: CLAUDE.md files are loaded from the working directory AND every
// parent, and they all merge. So a workflow that wants its sessions to know who
// they work for, which tools to reach for and what to remember writes that file
// and points its sessions at that directory — no core change, no core knowledge
// of the use-case.
type Options struct {
	// Workdir overrides where the session runs. Empty uses the default under
	// the supervisor's root.
	Workdir string
	// Instructions is written to CLAUDE.md in the workdir before the first
	// spawn. Rewritten when it changes, so a workflow can evolve its own
	// standing instructions without restarting anything.
	Instructions string
	// Model overrides the kind's model for this session. The point of the
	// kinds is that a use-case picks a tier once; the point of this is that an
	// operator at a terminal, or a task that turns out to be harder than its
	// kind assumed, can ask for a better brain without inventing a kind.
	//
	// Applied when the process is spawned, so it takes effect on a new session
	// or on the next resume — never mid-conversation, which is not a thing a
	// running process can do.
	Model string
	// Thinking asks for the reasoning stream, which is off by default.
	//
	// Applied when the process is spawned, so like Model it takes effect on a
	// new session or on the next resume. A conversation is a session, which is
	// why per-conversation is the granularity this can honestly offer.
	Thinking bool
	// Effort is the CLI's --effort level for this turn. Empty means no flag
	// at all, not some CLI-chosen default named "". Like Model, a live session
	// spawned with a different value is closed and respawned with --resume
	// before this turn runs — see open().
	Effort string
	// SessionID names a new session rather than letting one be minted.
	//
	// The chat needs the id it hands a client to BE the id of the transcript
	// on disk, because a conversation is its harness session: an id the caller
	// cannot predict is a conversation it can never list, reopen or delete.
	// Ignored when an existing session is being resumed — that one already has
	// an id, and it wins.
	SessionID string
	// OnEvent watches the turn as it happens. Nil behaves exactly as before,
	// which is what keeps every existing caller out of this change.
	OnEvent func(Event)
	// MCPConfig grants the tools in this JSON --mcp-config blob, such as the
	// operator's browser. Empty grants none.
	MCPConfig string
	// SystemPrompt is appended to the CLI's system prompt for this session
	// (--append-system-prompt). Unlike Instructions it is maintained, not
	// seeded: it is read from the config on every open, and a live session
	// whose prompt differs is respawned (transcript kept) before the turn.
	SystemPrompt string
	// OnLate hears the rest of this turn if it finishes after SendWith has
	// given up on it (the caller's context or the turn timeout ran out once
	// it was written): what the session said and did from then on, with its
	// final text, marked Late. Called off the session's reader, after the
	// turn is accounted. Nil leaves such a turn to OnBackgroundTurn.
	OnLate func(Turn)
	// ToldEnd: a turn given up on that ends while its session is closed is told
	// to the caller whole. SendWith returns its calls of that time too, and only
	// after OnLate is done with it. Without it such a turn is Unsure.
	ToldEnd bool
	// OnWrite is called right before the turn is written to the session, after
	// every wait for it: until then the turn has done nothing. A turn that goes
	// to a second process calls it again.
	OnWrite func()
	// Confine starts the session confined to one circle (confine.go): its
	// workdir is the confinement's, and Workdir, Instructions, MCPConfig and
	// SessionEnv are not used. A key is confined or not for its whole life.
	Confine *Confine
	// Past is asked, with the turn's text, what to put before it when the
	// session starts without a transcript. Nil, or an empty answer, is nothing.
	Past func(text string) string
}

// Send is the whole caller-facing surface: give it a key and a message.
//
// Opening, resuming and reaping are consequences of this call, not separate
// things a caller has to remember to do.
func (s *Supervisor) Send(ctx context.Context, key, kind, text string) (Turn, error) {
	return s.SendWith(ctx, key, kind, text, Options{})
}

// SendWith is Send with the workflow's own working directory and standing
// instructions.
func (s *Supervisor) SendWith(ctx context.Context, key, kind, text string, opt Options) (Turn, error) {
	t, err := s.sendWith(ctx, key, kind, text, opt)
	if s.cfg.OnTurn != nil {
		s.cfg.OnTurn(key, kind, err)
	}
	return t, err
}

// policyOf is the policy of one session. That of another chat (circle.SessionKeyFor)
// is never resident and has no name: only the operator's is what others write to.
func (s *Supervisor) policyOf(key, kind string) Policy {
	p := s.policy(kind)
	if _, others := circle.SessionKeyOf(key); others && (p.Resident || p.Name != "") {
		p.Resident, p.Name = false, ""
		if p.Idle <= 0 {
			p.Idle = othersIdle
		}
	}
	return p
}

// othersIdle closes another chat's session of a kind that itself never idles out.
const othersIdle = 10 * time.Minute

func (s *Supervisor) sendWith(ctx context.Context, key, kind, text string, opt Options) (Turn, error) {
	decision := s.breaker.Decide()
	if !decision.Allow {
		return Turn{}, ErrBreakerOpen{Reason: decision.Reason}
	}
	pol := s.policyOf(key, kind)

	// Past our share, everything runs on the cheap tier rather than not
	// running. An explicit per-call model still wins: a caller that asked for
	// a specific brain gets it, and the share is spent on what was asked for.
	if decision.Degrade && opt.Model == "" && s.cfg.CheapModel != "" {
		opt.Model = s.cfg.CheapModel
	}

	sess, err := s.open(ctx, key, kind, pol, opt)
	if err != nil {
		return Turn{}, err
	}

	onSend := func() {
		if s.cfg.OnSend != nil {
			ctx = s.cfg.OnSend(ctx, key)
		}
	}
	if n := sess.endedJobs; n > 0 {
		sess.endedJobs = 0
		text = fmt.Sprintf("[KARMAX started this session's process over before this turn. %d background command(s) that an earlier turn started ended with it, unless they were done.]\n\n%s", n, text)
	}
	onSend()
	first := sess.fresh.CompareAndSwap(true, false)
	turn, err := sess.send(ctx, withPast(first, text, opt), pol.TurnTimeout, opt.OnEvent, opt.OnLate, opt.OnWrite)
	if conversationGone(sess, err) {
		// The CLI cleans old transcripts up; resuming one it no longer has failed on every turn after.
		s.log.Warn("harness: the conversation it resumed is gone; starting it over", "key", key,
			"said", clipWords(sess.stderr.String()))
		s.kill(key, HarnessDead, err.Error())
		_ = s.store.DeleteHarnessSession(key)
		if sess, err = s.open(ctx, key, kind, pol, opt); err != nil {
			return Turn{}, err
		}
		onSend()
		first = sess.fresh.CompareAndSwap(true, false)
		turn, err = sess.send(ctx, withPast(first, text, opt), pol.TurnTimeout, opt.OnEvent, opt.OnLate, opt.OnWrite)
	}

	if first && (errors.Is(err, ErrNothingWritten) || errors.Is(err, ErrTurnNotSent)) {
		sess.fresh.Store(true) // it was not told
	}

	// Quota is reported per turn, so the breaker learns from every call
	// including the ones that fail.
	s.breaker.Observe(turn.Limits)

	if s.audit != nil {
		for _, tc := range turn.ToolCalls {
			s.audit(key, tc)
		}
	}

	now := time.Now()
	if errors.Is(err, ErrSessionBusy) || errors.Is(err, ErrTurnNotSent) {
		// Nothing was written and nothing failed: the session is busy with a
		// turn someone else asked for, or this caller ran out of time before
		// it wrote anything. Killing it would lose the other turn, or a
		// healthy session for nothing.
		return turn, err
	}
	if err != nil {
		// A scope that failed after the settle wait shows up here, as a
		// session that died mid-turn with systemd-run's words on its stderr.
		// It is blamed as at spawn; the next call resumes unlimited.
		if sess.Limit != nil && sess.hasExited() {
			if why := sess.stderr.String(); scopeFailure(why) && scopeUnavailable(why) {
				s.limiter.failed(time.Now(), why)
			}
		}
		if sess.hasExited() {
			if why := clipWords(sess.stderr.String()); why != "" {
				err = fmt.Errorf("%w (it said: %s)", err, why)
			}
		}
		// A failed turn leaves a process that may still be mid-thought. Drop it
		// and let the next call resume the transcript instead.
		s.kill(key, HarnessDead, err.Error())
		// It may have gone on until it was closed.
		after := sess.afterClose(opt.ToldEnd)
		if s.audit != nil {
			for _, tc := range after.calls {
				s.audit(key, tc)
			}
		}
		turn.ToolCalls = append(append(turn.ToolCalls, after.told...), after.calls...)
		turn.Unsure = after.unsure
		return turn, err
	}

	_ = s.store.RecordHarnessTurn(key, turn.CostUSD, turn.Usage.InputTokens,
		turn.Usage.OutputTokens, turn.Usage.CacheReadTokens, now)

	// Per-session circuit breakers. One runaway conversation must not be able
	// to drain a window that the whole account shares.
	if rec, _ := s.store.GetHarnessSession(key); rec != nil {
		if pol.MaxTurns > 0 && rec.Turns >= pol.MaxTurns {
			s.log.Warn("harness: closing a session at its turn limit", "key", key, "turns", rec.Turns)
			s.Close(key)
		}
	}
	return turn, nil
}

// withPast is a turn's text, after Options.Past for the first turn of a session
// that has no transcript.
func withPast(first bool, text string, opt Options) string {
	if !first || opt.Past == nil {
		return text
	}
	if past := strings.TrimSpace(opt.Past(text)); past != "" {
		return past + "\n\n" + text
	}
	return text
}

// background accounts a turn no caller was waiting for, exactly as SendWith
// accounts one it was asked for, then hands it to whoever it belongs to: the
// caller that gave up on it (claim, its Options.OnLate), or else
// OnBackgroundTurn.
func (s *Supervisor) background(key, kind string, t Turn, claim func(Turn)) {
	s.breaker.Observe(t.Limits)
	if s.audit != nil {
		for _, tc := range t.ToolCalls {
			s.audit(key, tc)
		}
	}
	_ = s.store.RecordHarnessTurn(key, t.CostUSD, t.Usage.InputTokens,
		t.Usage.OutputTokens, t.Usage.CacheReadTokens, time.Now())
	s.log.Info("harness: a session ran a turn no caller was waiting for", "key", key, "kind", kind,
		"tools", len(t.ToolCalls), "late", t.Late, "claimed", claim != nil)
	if claim != nil {
		claim(t)
		return
	}
	if s.cfg.OnBackgroundTurn != nil {
		s.cfg.OnBackgroundTurn(key, kind, t)
	}
}

// needsRespawn reports whether a live session must restart before this turn
// to honour the model and effort the turn itself asked for.
//
// Only a turn's own request counts. The policy's model moves whenever the
// breaker degrades or restores a tier, and a warm session is deliberately kept
// through that (see open) — so a turn naming no model changes nothing, unless
// an earlier turn pinned the session to one, which "no model" now undoes.
func needsRespawn(sess *Session, model, effort, systemPrompt string) bool {
	if effort != sess.Effort || systemPrompt != sess.SystemPrompt {
		return true
	}
	if model != "" {
		return model != sess.Model
	}
	return sess.Pinned
}

// open returns a usable session, reusing, resuming or creating in that order.
//
// The order is the crash-safety story. A live process is reused; a dead one
// whose transcript we know is resumed, which brings its context back; only a
// genuinely new key starts cold.
func (s *Supervisor) open(ctx context.Context, key, kind string, pol Policy, opt Options) (*Session, error) {
	l := s.keyLock(key)
	l.Lock()
	defer l.Unlock()
	return s.openLocked(ctx, key, kind, pol, opt)
}

// openLocked is open, with the key's lock held by the caller.
func (s *Supervisor) openLocked(ctx context.Context, key, kind string, pol Policy, opt Options) (*Session, error) {
	// Every turn and every start of a session comes through here, a warm one
	// too: whose it is has to be known, and only the operator's is unconfined.
	reach := circle.Whole
	if opt.Confine != nil {
		reach = circle.Cut
	}
	if err := circle.Allow(ctx, "session "+kind, reach); err != nil {
		return nil, err
	}
	requested := strings.TrimSpace(opt.Model)
	wantModel := pol.Model
	if requested != "" {
		wantModel = requested
	}
	wantEffort := strings.TrimSpace(opt.Effort)
	opt.SystemPrompt = withGuard(opt.SystemPrompt, s.cfg.Guard)

	// A live process is reused whatever model it was started on. Killing a warm
	// session to change tier would pay ~12.7k tokens of cold start to save a
	// fraction of one turn, which is the opposite of what degrading is for.
	//
	// That does NOT hold when the turn itself asked for a different --model or
	// --effort (needsRespawn): the CLI reads both once, at spawn, so the session
	// is closed and falls through to the resume path below — the CLI session id
	// and its transcript survive, only the process restarts with new flags. A
	// session mid-turn is never closed for this; its next turn switches.
	//
	// Nor does it hold when somebody else's turn may have left something running
	// in the process (leftovers): that would be answered as this turn is.
	endedJobs := 0
	s.mu.Lock()
	if sess, ok := s.live[key]; ok && sess.Alive() {
		apart := sess.leftovers(ctx)
		if sess.Busy() || !apart && !needsRespawn(sess, requested, wantEffort, opt.SystemPrompt) && sess.Confine.sameTools(opt.Confine) {
			// Claimed here, under the same lock CloseIfIdle checks Busy() under —
			// not left for Send to set once it starts. The caller unlocks and
			// returns this pointer to whoever asked, who then calls Send in its
			// own time; without the claim, the session sits in s.live looking
			// idle for that whole gap, and a concurrent CloseIfIdle can win it.
			sess.claim()
			s.mu.Unlock()
			return sess, nil
		}
		delete(s.live, key)
		s.mu.Unlock()
		if apart {
			endedJobs = sess.jobsLeft()
			s.log.Info("harness: starting a session's process over, as an earlier turn for somebody else may have left something running in it; that ends now",
				"key", key, "background_commands", endedJobs)
		}
		sess.Close()
	} else {
		dead := s.live[key]
		delete(s.live, key)
		s.mu.Unlock()
		// A CLI that died on its own leaves its scope behind while anything it
		// started is still running in it: stop that, as Close would have.
		if dead != nil && dead.Unit != "" {
			s.stopUnit(dead.Unit)
		}
	}

	rec, err := s.store.GetHarnessSession(key)
	if err != nil {
		return nil, err
	}

	// Only a session that has completed a turn has a transcript to resume.
	//
	// The row is written before the spawn, for crash safety, so a process that
	// died during its very first turn leaves a record naming a conversation
	// Claude Code never wrote. Resuming that fails at once, and it failed on
	// every attempt after: api/main/nexus spent four days answering nothing,
	// zero turns completed, each message failing in two seconds with
	// error_during_execution — and an operator's message went unanswered.
	// Such a record is started over under a fresh id; there is nothing in it
	// to lose.
	// An ephemeral session writes no transcript, so there is never one to resume.
	resume := rec != nil && rec.HarnessSessionID != "" && rec.Turns > 0 && !pol.Ephemeral
	// A session at its turn limit starts over; resuming it reloads the whole transcript on every message.
	if resume && pol.MaxTurns > 0 && rec.Turns >= pol.MaxTurns {
		s.log.Info("harness: starting a fresh session past the turn limit", "key", key, "turns", rec.Turns)
		resume = false
		opt.SessionID = ""
	}
	if resume && len(pol.Launch) == 0 && opt.Confine == nil && s.cfg.TranscriptGone != nil && s.cfg.TranscriptGone(rec.HarnessSessionID) {
		s.log.Warn("harness: the session's transcript is gone; starting it over", "key", key, "session", rec.HarnessSessionID)
		resume = false
	}
	id := ""
	switch {
	case resume:
		id = rec.HarnessSessionID
	case strings.TrimSpace(opt.SessionID) != "":
		id = strings.TrimSpace(opt.SessionID)
	default:
		id = uuid.New().String()
	}

	if (opt.Confine != nil) != IsConfinedKey(key) {
		return nil, fmt.Errorf("harness: %s: a confined key opens only confined, and only a confined key does", key)
	}
	workdir := strings.TrimSpace(opt.Workdir)
	if opt.Confine != nil {
		if err := opt.Confine.prepare(); err != nil {
			return nil, err
		}
		workdir = opt.Confine.Workdir()
	} else if workdir == "" {
		workdir = filepath.Join(s.cfg.WorkdirRoot, sanitize(key))
	}
	if opt.Confine == nil && isHome(workdir, s.cfg.Env) {
		// Never the operator's home: its transcripts would pile up among theirs.
		workdir = filepath.Join(s.cfg.WorkdirRoot, sanitize(kind))
	}
	build := func(limit []string, unit string) *Session {
		sess := &Session{Key: key, Kind: kind, ID: id, Model: wantModel, Pinned: requested != "",
			Effort: wantEffort, Thinking: opt.Thinking, MCPConfig: opt.MCPConfig, SystemPrompt: opt.SystemPrompt,
			Name: pol.Name, Launch: pol.Launch, InheritMCP: pol.InheritMCP, Ephemeral: pol.Ephemeral,
			OnlyMCPConfig: s.cfg.OnlyMCPConfig, MemoryServer: s.cfg.MemoryServer, Limit: limit, Unit: unit, stopUnit: s.stopUnit}
		s.customise(sess, pol)
		if opt.Confine != nil {
			// Nothing of the operator's: no plugins, skills, settings or servers.
			sess.Confine, sess.MCPConfig, sess.OnlyMCPConfig, sess.MemoryServer = opt.Confine, "", "", ""
			sess.Settings, sess.PluginDirs, sess.SkillsDir = "", nil, ""
			sess.InheritMCP, sess.InheritUserConfig, sess.Launch = false, false, nil
		}
		sess.keepsApart = s.cfg.KeepApart
		sess.onBackground = func(t Turn, claim func(Turn)) { s.background(key, kind, t, claim) }
		sess.onStep = func(own bool, since time.Duration) {
			switch {
			case !own:
				s.log.Info("harness: a turn is written to a session", "key", key, "kind", kind)
			case since >= 0:
				s.log.Info("harness: a session began a turn of its own just after a turn was written to it", "key", key, "kind", kind, "after_ms", since.Milliseconds())
			default:
				s.log.Info("harness: a session began a turn of its own", "key", key, "kind", kind)
			}
		}
		return sess
	}
	var sess *Session
	if p := s.limiter.prefix(time.Now()); p != nil {
		unit := unitName(s.units, key, id, s.spawns.Add(1))
		sess = build(withUnit(p, unit), unit)
	} else {
		sess = build(nil, "")
	}

	// Written BEFORE the spawn. A crash in between leaves a row the startup
	// sweep can find; the reverse leaves a process nothing knows about.
	now := time.Now()
	started := now
	if rec != nil {
		started = rec.StartedAt
	}
	if err := s.store.SaveHarnessSession(SessionRecord{
		Key: key, HarnessSessionID: id, Kind: kind, Model: wantModel,
		State: HarnessStarting, Workdir: workdir,
		StartedAt: started, LastActivityAt: now,
	}); err != nil {
		return nil, err
	}

	arrived := s.makeWay(pol)
	defer arrived()

	// Written before the spawn, because the harness reads it as it starts.
	if opt.Confine != nil {
		opt.Instructions = "" // the confined CLI reads no project file
	}
	if err := writeInstructions(workdir, opt.Instructions); err != nil {
		s.log.Warn("harness: could not write session instructions",
			"key", key, "workdir", workdir, "err", err.Error())
	}

	env := slices.Clip(s.cfg.Env) // shared by every session, so appending must copy
	run := "run-" + strconv.FormatUint(s.started.Add(1), 10)
	if s.cfg.SessionEnv != nil && opt.Confine == nil {
		env = append(env, s.cfg.SessionEnv(key, kind, run)...)
	}
	if _, others := circle.SessionKeyOf(key); others {
		// The CLI's own memory is by directory, which a workflow may share.
		env = append(env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	err = spawn(ctx, s.cfg.Binary, sess, workdir, resume, env, s.cfg.FallbackModel)
	if err == nil && sess.Limit != nil && sess.diedWithin(scopeSettle) {
		// The scope could not be made: run this session unlimited. Only when
		// the scope mechanism itself failed is it set aside for every
		// session for a while (limiter.failed); a refusal about this one
		// unit is this session's alone.
		why := sess.stderr.String()
		sess.Close()
		plain := build(nil, "")
		if err = spawn(ctx, s.cfg.Binary, plain, workdir, resume, env, s.cfg.FallbackModel); err == nil {
			if plain.diedWithin(scopeSettle) {
				// It was not the scope: the session dies either way, and says
				// so on its first turn as it always has.
				s.log.Warn("harness: a session died at once with and without its scope", "key", key, "stderr", strings.TrimSpace(plain.stderr.String()))
			} else if scopeUnavailable(why) {
				s.limiter.failed(time.Now(), why)
			} else {
				s.log.Warn("harness: systemd refused this session's scope unit; this session runs unlimited", "key", key, "stderr", strings.TrimSpace(why))
			}
		}
		sess = plain
	}
	if err != nil {
		s.breaker.TripOn(fmt.Sprintf("could not start %s: %v", s.cfg.Binary, err))
		_ = s.store.SetHarnessState(key, HarnessDead, err.Error(), time.Now())
		return nil, err
	}

	_ = s.store.SaveHarnessSession(SessionRecord{
		Key: key, HarnessSessionID: sess.ID, Kind: kind, Model: wantModel,
		PID: sess.PID(), State: HarnessLive, Workdir: workdir,
		StartedAt: started, LastActivityAt: time.Now(),
	})

	s.mu.Lock()
	sess.claim() // same reasoning as the reuse path above
	sess.endedJobs = endedJobs
	sess.fresh.Store(!resume)
	maps.DeleteFunc(s.runs, func(_ string, old *Session) bool { return old.hasExited() })
	s.runs[run] = sess
	s.live[key] = sess
	s.mu.Unlock()
	arrived()

	s.log.Info("harness: session open", "key", key, "kind", kind,
		"model", wantModel, "resumed", resume, "pid", sess.PID())
	return sess, nil
}

// makeWay counts a session that is about to start in MaxLive, and closes what is
// over the limit with it. Sessions that start at the same moment see each other
// so. arrived takes it out again, once the session is up or has failed to start.
func (s *Supervisor) makeWay(pol Policy) (arrived func()) {
	n := 1
	if pol.Resident {
		n = 0
	}
	s.mu.Lock()
	s.starting += n
	s.mu.Unlock()
	s.evictOver()
	return sync.OnceFunc(func() {
		s.mu.Lock()
		s.starting -= n
		s.mu.Unlock()
	})
}

// overLimit is how many sessions are up or starting beyond MaxLive.
func (s *Supervisor) overLimit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.starting - s.cfg.MaxLive
	for _, sess := range s.live {
		if !s.policyOf(sess.Key, sess.Kind).Resident {
			n++
		}
	}
	if n <= 0 {
		s.over = false
	}
	return n
}

// evictOver closes idle sessions until no more than MaxLive are up: other
// people's first, the operator's chat with an agent last, and of each the least
// recently used first.
//
// Without a cap, one busy chat spawns processes until the machine gives out.
//
// Picks its victim with CloseIfIdle, not a bare Busy check followed by
// Close: a session that looked idle when this loop read Busy(key) can start
// a brand new, unrelated turn before the loop gets around to closing it —
// evicting one conversation's cold start would then kill a completely
// different conversation's in-flight turn. CloseIfIdle closes the TOCTOU
// gap by checking Busy and removing the session from the live table in one
// critical section, so there is nothing for a concurrent open() to land in
// between. A candidate that turns out busy by the time it is checked is
// skipped, exactly as if it had looked busy from the start — the next
// candidate is tried instead. A turn in line for a session counts as busy.
func (s *Supervisor) evictOver() {
	if s.overLimit() <= 0 {
		return
	}
	recs, err := s.store.ListHarnessSessions(HarnessLive, HarnessIdle)
	if err != nil {
		s.log.Warn("harness: could not read which sessions to close at the session cap", "err", err.Error())
		return
	}
	sort.Slice(recs, func(i, j int) bool {
		if a, b := lastToGo(recs[i].Key), lastToGo(recs[j].Key); a != b {
			return a < b
		}
		return recs[i].LastActivityAt.Before(recs[j].LastActivityAt)
	})
	s.mu.Lock()
	up := maps.Clone(s.live)
	s.mu.Unlock()
	for _, r := range recs {
		if s.policyOf(r.Key, r.Kind).Resident || up[r.Key] == nil {
			continue // a row nothing runs for makes no room
		}
		if s.CloseIfIdle(r.Key) {
			s.log.Info("harness: over the session cap, closed an idle session", "key", r.Key)
			if s.overLimit() <= 0 {
				return
			}
		}
	}
	// Every session left is genuinely busy right now, not merely idle-looking.
	// Decision: exceed MaxLive rather than force a close — closing any of them
	// here would either race the exact TOCTOU this function exists to avoid (if
	// picked before it finishes its own turn) or kill a turn outright (if picked
	// correctly, while busy). A session finishing its turn naturally, a moment
	// later, is a far cheaper fix than a killed turn, and the cap is a soft
	// resource limit, not a correctness one. The reaper closes what is over once
	// it is idle.
	n := s.overLimit()
	s.mu.Lock()
	say := n > 0 && !s.over
	s.over = n > 0
	s.mu.Unlock()
	if say {
		s.log.Warn("harness: more sessions than max_live, as every one is busy; no turn waits for it, and the reaper closes them when they are idle",
			"max_live", s.cfg.MaxLive)
	}
}

// lastToGo orders sessions for closing at the cap: another person's or group's,
// then what KARMAX runs for the operator, then the operator's chat with an agent.
func lastToGo(key string) int {
	if _, others := circle.SessionKeyOf(key); others || IsConfinedKey(key) {
		return 0
	}
	if strings.HasPrefix(key, "agent:") {
		return 2
	}
	return 1
}

// Close ends a session unconditionally. Ephemeral kinds forget it entirely.
// A resident session is left revivable: every caller of Close is on its way
// to a next turn (a model change, the turn limit), not ending the
// conversation.
func (s *Supervisor) Close(key string) { s.closeKey(key, false) }

// Retire is the operator closing a session on purpose: exactly Close, except
// that a resident session stays closed until someone writes to it.
func (s *Supervisor) Retire(key string) { s.closeKey(key, true) }

func (s *Supervisor) closeKey(key string, retire bool) {
	s.mu.Lock()
	sess := s.live[key]
	delete(s.live, key)
	s.mu.Unlock()
	s.teardown(key, sess, retire)
}

// CloseIfIdle closes key only if it is not busy, checking Busy and removing
// it from the live table in the same critical section — so nothing can
// start a turn on it in the gap between deciding it is safe to close and
// actually closing it, the way a separate Busy() call followed by Close()
// could. Reports whether it actually closed (or cleaned up) anything.
//
// This alone is not the whole fix: it is only as safe as Busy() is
// up-to-date, and open() is what keeps it that way — claiming a session busy
// under s.mu the moment it is handed back for reuse, not leaving that for
// Send to do once it gets around to running. See Session.claim.
//
// A key not present in the live table at all (ok is false) is not a reason
// to refuse: nothing is running, so there is no turn to protect and no
// TOCTOU to have — Reap and evictOver both iterate the STORE's Live/Idle
// rows, which can name a key the live table no longer has an entry for
// (already dead, never re-added). Treating that as "safe to close" runs
// teardown with a nil session, which only reconciles the store's state; the
// alternative — refusing and leaving the row claiming Live forever — is
// worse than either scanning is worth guarding against.
//
// Shares Close's own shape for the slow part: the map mutation happens under
// s.mu, the actual teardown (sess.Close(), which waits up to 3s for a SIGINT
// before SIGKILL) happens after releasing it, so one stuck process being torn
// down never blocks every other session — including a concurrent open() on
// a different key.
func (s *Supervisor) CloseIfIdle(key string) bool {
	s.mu.Lock()
	sess, ok := s.live[key]
	if ok && sess.Busy() {
		s.mu.Unlock()
		return false
	}
	delete(s.live, key)
	s.mu.Unlock()
	s.teardown(key, sess, false) // sess is nil when !ok; teardown already handles that
	return true
}

// teardown is the slow, unlocked part Close and CloseIfIdle share: stop the
// process, then record or forget the session.
func (s *Supervisor) teardown(key string, sess *Session, retire bool) {
	if sess != nil {
		sess.Close()
	}
	s.ifNotReopened(key, func() { s.recordClosed(key, retire) })
}

// ifNotReopened runs record, which writes down that the session of key is over,
// unless the key was opened again while its process ended: the row and the
// directory are the new session's then. It never waits for the key's lock, as
// a session that is opening closes others for room while it holds its own.
// Whoever holds this one is opening the key and writes the row; if that comes
// to nothing, the reaper closes the row.
func (s *Supervisor) ifNotReopened(key string, record func()) {
	l := s.keyLock(key)
	if !l.TryLock() {
		return
	}
	defer l.Unlock()
	s.mu.Lock()
	_, reopened := s.live[key]
	s.mu.Unlock()
	if !reopened {
		record()
	}
}

// recordClosed records or forgets a session whose process has ended.
func (s *Supervisor) recordClosed(key string, retire bool) {
	rec, _ := s.store.GetHarnessSession(key)
	if rec != nil && s.policyOf(rec.Key, rec.Kind).Ephemeral {
		_ = s.store.DeleteHarnessSession(key)
		// Only the session's own directory: a shared or caller-given one is not its to delete.
		if rec.Workdir != "" && rec.Workdir == filepath.Join(s.cfg.WorkdirRoot, sanitize(key)) {
			_ = os.RemoveAll(rec.Workdir)
		}
		return
	}
	if rec != nil && !retire && s.policyOf(rec.Key, rec.Kind).Resident {
		// Dead, not closed, so ReviveResident binds its inbox again.
		_ = s.store.SetHarnessState(key, HarnessDead, "closed; a resident session comes back", time.Now())
		return
	}
	_ = s.store.SetHarnessState(key, HarnessClosed, "", time.Now())
}

// Busy reports whether a session has a turn in flight, so a caller outside
// this package can tell a live session from one safe to close.
func (s *Supervisor) Busy(key string) bool {
	s.mu.Lock()
	sess := s.live[key]
	s.mu.Unlock()
	return sess.Busy()
}

func (s *Supervisor) kill(key, state, reason string) {
	s.mu.Lock()
	sess := s.live[key]
	delete(s.live, key)
	s.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	s.ifNotReopened(key, func() { _ = s.store.SetHarnessState(key, state, reason, time.Now()) })
}

// Reap closes sessions that have gone quiet past their kind's idle window.
//
// Runs every minute, against every session (startHarnessReaper), so this is
// the call site F1 called the most dangerous of the two: closes via
// CloseIfIdle, not a bare Busy check followed by Close, for the same reason
// evictOver does — a session that was idle when LastActivityAt was read
// can start a fresh turn before the close actually happens, and a plain
// Busy-then-Close has no way to notice that in between. A session that
// loses that race is simply left alone; being a minute past its idle
// window is not going anywhere, so the next tick reaps it instead.
func (s *Supervisor) Reap(now time.Time) {
	recs, err := s.store.ListHarnessSessions(HarnessLive, HarnessIdle)
	if err != nil {
		return
	}
	for _, r := range recs {
		pol := s.policyOf(r.Key, r.Kind)
		if pol.Resident || pol.Idle <= 0 || now.Sub(r.LastActivityAt) <= pol.Idle {
			continue
		}
		if s.CloseIfIdle(r.Key) {
			s.log.Info("harness: closed an idle session", "key", r.Key,
				"idle_for", now.Sub(r.LastActivityAt).Round(time.Second).String())
		}
		// Busy sessions are left for the next tick, a minute later — a long
		// turn does not update LastActivityAt until it finishes, so without
		// this the reaper would go after the session doing the most work.
	}
	s.evictOver() // what a burst of turns left up beyond MaxLive
}

// ReviveResident restarts every resident session that is not running, so its
// inbox is bound again without waiting for someone to message it.
//
// "Not running" is a dead row (a failed turn, a crash, a daemon restart) or a
// live one whose process has gone. A closed row is left alone: closing is what
// an operator does on purpose. The session comes back on its stored workdir
// and resumes its transcript, and is left idle — no turn is run.
func (s *Supervisor) ReviveResident(ctx context.Context) {
	recs, err := s.store.ListHarnessSessions(HarnessDead, HarnessLive, HarnessIdle)
	if err != nil {
		return
	}
	for _, r := range recs {
		pol := s.policyOf(r.Key, r.Kind)
		if !pol.Resident || IsConfinedKey(r.Key) {
			continue // a confined session comes back only with its confinement, on its next turn
		}
		s.reviveOne(ctx, r, pol)
	}
}

func (s *Supervisor) reviveOne(ctx context.Context, r SessionRecord, pol Policy) {
	// Checked under the key's lock: a message that opened it a moment ago
	// has a live session, and that one is its caller's, not ours to touch.
	l := s.keyLock(r.Key)
	l.Lock()
	defer l.Unlock()
	s.mu.Lock()
	running := s.live[r.Key].Alive()
	s.mu.Unlock()
	if running {
		return
	}
	// The gate let only the operator open a session that is not confined.
	ctx = circle.Own(ctx, circle.ByUpkeep)
	sess, err := s.openLocked(ctx, r.Key, r.Kind, pol, Options{Workdir: r.Workdir})
	if err != nil {
		s.log.Warn("harness: could not revive a resident session", "key", r.Key, "err", err.Error())
		return
	}
	sess.release()
	s.log.Info("harness: revived a resident session", "key", r.Key)
}

// ReapOrphans runs at startup, when every pid in the table belongs to a process
// this daemon no longer owns.
//
// The rows are marked dead rather than deleted: the transcript is still there,
// so the next message resumes the conversation instead of starting one.
func (s *Supervisor) ReapOrphans() {
	recs, err := s.store.ListHarnessSessions(HarnessStarting, HarnessLive, HarnessIdle)
	if err != nil {
		return
	}
	// Scoped sessions live outside this daemon's cgroup: a crash or restart
	// did not end them, nor what they started. Their units are stopped by
	// this instance's prefix — whether or not limits are still configured,
	// since the last run may have had them.
	globs := []string{s.units + "*.scope"}
	for _, p := range s.cfg.PreviousUnitPrefixes {
		if validUnitPrefix(p) && p != s.units {
			globs = append(globs, p+"*.scope")
		}
	}
	stopUnits(s.cfg.Systemctl, globs...)
	for _, r := range recs {
		if r.PID > 0 {
			if p, err := os.FindProcess(r.PID); err == nil {
				_ = p.Kill() // best effort: it is not ours to talk to any more
			}
		}
		_ = s.store.SetHarnessState(r.Key, HarnessDead, "daemon restarted", time.Now())
	}
	if len(recs) > 0 {
		s.log.Info("harness: marked sessions dead after a restart", "count", len(recs))
	}
}

// Live reports the keys with a running process, for the CLI.
func (s *Supervisor) Live() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.live))
	for k, sess := range s.live {
		if sess.Alive() {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TurnContext is the context of whoever asked for the turn one run of a session
// is on, for its values alone: it may have ended. run is what Config.SessionEnv
// was told. Nil when it is on none, or on one nobody asked for. A run that was
// let go of while it still works keeps its own caller, whatever the session's
// next run does.
func (s *Supervisor) TurnContext(run string) context.Context {
	s.mu.Lock()
	sess := s.runs[run]
	s.mu.Unlock()
	if sess == nil || sess.hasExited() {
		return nil
	}
	return sess.turnContext()
}

// TurnContextOf is TurnContext for the only run of a session, by its key. Nil
// also while a run that was let go of still works beside the next one: which of
// the two asks cannot be told from the key.
func (s *Supervisor) TurnContextOf(key string) context.Context {
	s.mu.Lock()
	var runs []*Session
	for _, sess := range s.runs {
		if sess.Key == key {
			runs = append(runs, sess)
		}
	}
	s.mu.Unlock()
	runs = slices.DeleteFunc(runs, func(sess *Session) bool { return sess.hasExited() })
	if len(runs) != 1 {
		return nil
	}
	return runs[0].turnContext()
}

// Run is the session one run belongs to, false once its process has ended.
func (s *Supervisor) Run(run string) (key, kind string, ok bool) {
	s.mu.Lock()
	sess := s.runs[run]
	s.mu.Unlock()
	if sess == nil || sess.hasExited() {
		return "", "", false
	}
	return sess.Key, sess.Kind, true
}

// Shutdown closes every live session, so a daemon stop does not leak processes.
//
// A resident session's row is marked dead rather than closed: the daemon
// stopping is not an operator closing it, and the next start revives it.
func (s *Supervisor) Shutdown() {
	for _, k := range s.Live() {
		s.mu.Lock()
		sess := s.live[k]
		s.mu.Unlock()
		if sess != nil && s.policyOf(sess.Key, sess.Kind).Resident {
			s.kill(k, HarnessDead, "daemon stopped")
			continue
		}
		s.Close(k)
	}
}

// spawnGrace covers starting or resuming a process before a turn is written.
const spawnGrace = 30 * time.Second

// TurnBudget is the longest SendWith can take for kind: waiting out the turn
// ahead of it (a caller's, or one the session started by itself — at most
// the kind's TurnTimeout), waiting until the process takes the written line up,
// which a turn of the session's own may delay (TurnTimeout again), the turn
// itself (a third), and starting the process. A caller bounding the call with less cuts off turns the kind's
// own configuration still allows.
func (s *Supervisor) TurnBudget(kind string) time.Duration {
	return 3*s.policy(kind).TurnTimeout + spawnGrace
}

func (s *Supervisor) policy(kind string) Policy {
	if p, ok := s.cfg.Policies[kind]; ok {
		return withDefaults(p)
	}
	// Same footgun as CheapModel itself (harnesshost.go): a kind nobody
	// configured must not fall through to whatever the CLI defaults to.
	// Cheap-by-default applies to every unconfigured kind, chat included --
	// an operator who wants better for one pins it, and that config always
	// wins over this fallback.
	return withDefaults(Policy{Model: s.cfg.CheapModel})
}

// DefaultMaxTurns bounds a kind whose policy names no max_turns.
//
// Zero used to mean "never start over", so a kind nobody thought to limit kept
// one transcript forever and every turn re-read all of it. The health check's
// session is the case that showed it: a one-word ping every ten minutes had
// grown to 5,471 turns and 266k tokens read per ping. A negative max_turns is
// still the way to ask for a transcript that never ends.
const DefaultMaxTurns = 200

func withDefaults(p Policy) Policy {
	if p.TurnTimeout <= 0 {
		p.TurnTimeout = 2 * time.Minute
	}
	if p.Idle <= 0 {
		p.Idle = 10 * time.Minute
	}
	if p.MaxTurns == 0 {
		p.MaxTurns = DefaultMaxTurns
	}
	return p
}

// sanitize turns a session key into a directory name.
func sanitize(key string) string {
	out := make([]rune, 0, len(key))
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}

// writeInstructions puts a workflow's standing instructions where the harness
// will read them.
//
// CLAUDE.md is loaded from the working directory and every parent, and they
// merge — verified: a file three levels up still applied alongside the nearest
// one. So a shared file at a parent carries what every session needs and this
// one carries only what is particular to the workflow.
//
// SEEDED, NOT MAINTAINED. The file is written once, when it does not exist, and
// never touched again — because the session owns it afterwards. A session that
// is told to keep notes about the conversation it is having writes them here,
// and rewriting the file on every open would erase everything it had learned
// between one message and the next. The workflow decides what a session starts
// knowing; the session decides what it goes on to know.
func writeInstructions(workdir, content string) error {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(workdir, "CLAUDE.md")
	if _, err := os.Stat(path); err == nil {
		return nil // the session's, now
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// stopUnit ends a closed session's scope unit and whatever is left in it.
func (s *Supervisor) stopUnit(unit string) { stopUnits(s.cfg.Systemctl, unit) }
