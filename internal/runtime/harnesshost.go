package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/browser"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// harnessStore adapts the store to what the supervisor needs, so the harness
// package carries no dependency on the database's concrete types.
type harnessStore struct{ s *store.Store }

func (h harnessStore) SaveHarnessSession(r harness.SessionRecord) error {
	return h.s.SaveHarnessSession(store.HarnessSession(r))
}
func (h harnessStore) RecordHarnessTurn(key string, cost float64, in, out, cr int64, at time.Time) error {
	return h.s.RecordHarnessTurn(key, cost, in, out, cr, at)
}

// notedStore is harnessStore for a runtime that notes what its sessions are
// shown: it keeps how far each has come.
type notedStore struct {
	harnessStore
	went func(key string)
}

func (n notedStore) RecordHarnessTurn(key string, cost float64, in, out, cr int64, at time.Time) error {
	err := n.harnessStore.RecordHarnessTurn(key, cost, in, out, cr, at)
	n.went(key)
	return err
}

func (h harnessStore) SetHarnessState(key, state, lastErr string, at time.Time) error {
	return h.s.SetHarnessState(key, state, lastErr, at)
}
func (h harnessStore) GetHarnessSession(key string) (*harness.SessionRecord, error) {
	got, err := h.s.GetHarnessSession(key)
	if err != nil || got == nil {
		return nil, err
	}
	r := harness.SessionRecord(*got)
	return &r, nil
}
func (h harnessStore) ListHarnessSessions(states ...string) ([]harness.SessionRecord, error) {
	rows, err := h.s.ListHarnessSessions(states...)
	if err != nil {
		return nil, err
	}
	out := make([]harness.SessionRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, harness.SessionRecord(r))
	}
	return out, nil
}
func (h harnessStore) DeleteHarnessSession(key string) error {
	return h.s.DeleteHarnessSession(key)
}

// harnessLog adapts zap to the supervisor's small logging interface.
type harnessLog struct{ l *zap.Logger }

func (h harnessLog) Info(msg string, kv ...any) { h.l.Info(msg, sugar(kv)...) }
func (h harnessLog) Warn(msg string, kv ...any) { h.l.Warn(msg, sugar(kv)...) }

func sugar(kv []any) []zap.Field {
	out := make([]zap.Field, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, zap.Any(fmt.Sprint(kv[i]), kv[i+1]))
	}
	return out
}

// startHarness builds the supervisor, or returns nil when the feature is off.
//
// Nil is a supported value everywhere it is used: the harness is an optional
// engine, and every caller already has an API path to fall back to.
func (rt *KarmaxRuntime) startHarness() *harness.Supervisor {
	hc := rt.cfg.Harness
	if !hc.Enabled {
		return nil
	}

	root := rt.harnessRoot()
	policies := harnessPolicies(hc)
	if _, ok := policies[circleKind]; !ok {
		policies[circleKind] = circlePolicy(policies["agent"])
	}

	// The breaker announces both directions. A limiter that trips quietly is
	// indistinguishable from a feature nobody uses.
	breaker := harness.NewBreaker(hc.WindowShare, func(tripped bool, reason string) {
		if tripped {
			rt.log.Warn("harness: quota state changed", zap.String("reason", reason))
			builtin.PushAppNotification(rt.store, "", "alert",
				"Claude quota is tight", reason)
			return
		}
		rt.log.Info("harness: back to the full model", zap.String("was", reason))
		builtin.PushAppNotification(rt.store, "", "info",
			"Claude quota recovered", "The rate-limit window rolled; KARMAX is back on its usual model.")
	})

	// Defaulted here rather than left empty, because an empty cheap tier turns
	// the degrade into a no-op and the first busy afternoon spends the whole
	// window on the good model.
	cheap := strings.TrimSpace(hc.CheapModel)
	if cheap == "" {
		cheap = "haiku"
	}

	unitPrefix, previousPrefixes := unitPrefixesIn(rt.stateDir())
	sup := harness.New(harness.Config{
		Binary:        hc.Binary,
		WorkdirRoot:   root,
		MaxLive:       hc.MaxLive,
		Policies:      policies,
		Env:           harnessEnviron(),
		SessionEnv:    rt.sessionEnv,
		CheapModel:    cheap,
		FallbackModel: strings.TrimSpace(hc.FallbackModel),
		OnlyMCPConfig: rt.harnessMCPConfig(),
		MemoryServer:  rt.standsInFor(),
		KeepApart: func() bool {
			return rt.scopes() == memory.ScopesOn || rt.people.Mode() == identity.ModeOn
		},
		Plugins:  harnessPluginRefs(hc.Plugins),
		Skills:   harnessSkillDirs(hc.Skills),
		Settings: hc.Settings,
		// Every session is told where heavy work goes, and held to limits.
		Guard:  rt.sessionGuard(),
		Limits: harness.Limits{CPUQuota: hc.Limits.CPUQuota, MemoryMax: hc.Limits.MemoryMax},
		// Unique to this instance, so its reap never stops another's sessions;
		// and the one before, if the install id had to be made again.
		UnitPrefix:           unitPrefix,
		PreviousUnitPrefixes: previousPrefixes,
		OnBackgroundTurn: func(key, kind string, t harness.Turn) {
			_ = rt.bus.Publish(backgroundTurnEvent(key, kind, t))
			rt.reportBackgroundTurn(key, t) // to the operator, per policy (latereply.go)
		},
		OnSend: rt.inConversation,
		// Every turn, so a failing brain is noticed by what it fails at.
		OnTurn: rt.brainWatch.onTurn,
		// The CLI deletes old transcripts; a session whose transcript is gone starts over.
		TranscriptGone: harness.TranscriptGoneIn(harnessEnviron()),
	}, notedStore{harnessStore{rt.store}, rt.conversations().Went}, breaker, harnessLog{rt.log}, rt.auditHarnessTool)

	// The brief every session inherits, at the DATA ROOT rather than the
	// sessions directory. CLAUDE.md merges upward from the working directory,
	// so putting it here reaches every session wherever a workflow chooses to
	// run one — including wa-sessions/, which is not under the default root.
	rt.refreshRootBrief()

	// browserMCPCache wraps the same shared session browserMCPConfig used to
	// probe directly, so chatTurn and harnessSenderFor.Send get it cached.
	rt.browserMCPCache = newBrowserMCPCache(browser.Shared(rt.cfg.Karmax.DataDir))

	// --mcp-config is fixed when a warm session spawns, so a session outlives
	// the browser state that justified it. Recycling on start and stop is how
	// the next turn gets a process with the current flags; invalidating the
	// cache on the same signal is how it gets a current --mcp-config to spawn
	// with in the first place.
	browser.Shared(rt.cfg.Karmax.DataDir).OnStateChange(rt.onBrowserStateChange)

	// Every pid in the table belongs to a process this daemon no longer owns.
	sup.ReapOrphans()

	rt.harnessBreaker = breaker
	return sup
}

// backgroundTurnEvent is the bus's record of a turn a session ran by itself.
// Already accounted by the supervisor; this is what anything watching the
// bus — a loop, the app — sees of it.
func backgroundTurnEvent(key, kind string, t harness.Turn) bus.Event {
	tools := make([]string, 0, len(t.ToolCalls))
	for _, tc := range t.ToolCalls {
		tools = append(tools, tc.Name)
	}
	payload := map[string]any{
		"session":  key,
		"kind":     kind,
		"text":     t.Text,
		"tools":    tools,
		"cost_usd": t.CostUSD,
		"model":    t.Model,
		"late":     t.Late,
	}
	if t.Err != nil {
		payload["error"] = t.Err.Error()
	}
	return bus.NewEvent(bus.EventHarnessBackgroundTurn, sessionOwnerID(key), payload).By(bus.CauseRecord)
}

// harnessPolicies turns the configured kinds into the supervisor's policies.
func harnessPolicies(hc config.HarnessConfig) map[string]harness.Policy {
	policies := map[string]harness.Policy{}
	for name, k := range hc.Kinds {
		policies[name] = harness.Policy{
			Model:       k.Model,
			Idle:        parseDur(k.Idle, 10*time.Minute),
			MaxTurns:    k.MaxTurns,
			TurnTimeout: parseDur(k.TurnTimeout, 2*time.Minute),
			MaxCostUSD:  k.MaxCostUSD,
			Ephemeral:   k.Ephemeral,
			Launch:      k.Launch,
			Name:        k.Name,
			Resident:    k.Resident,
			InheritMCP:  k.InheritMCP,
			Plugins:     harnessPluginRefs(k.Plugins),
			Skills:      harnessSkillDirs(k.Skills),

			InheritUserConfig: k.InheritUserConfig,
		}
	}
	return policies
}

// auditHarnessTool records what a session ran; sessions are unrestricted by the operator's choice.
func (rt *KarmaxRuntime) auditHarnessTool(sessionKey string, tc harness.ToolCall) {
	rt.bus.Publish(bus.NewEvent(bus.EventToolCalled, "", map[string]any{
		"tool":    "harness:" + tc.Name,
		"session": sessionKey,
		"command": tc.Command,
	}).By(bus.CauseRecord))
}

// WorkActorEnv tells `karmax work` which session runs it, as "kind:session".
// The command does not act for the operator where it is set.
const WorkActorEnv = "KARMAX_WORK_ACTOR"

// workActorOf names a session by its harness key, a task by its own id.
func workActorOf(key, kind string) string {
	switch {
	case kind == "task":
		return "task:" + strings.TrimPrefix(key, "task:")
	case kind == "gateway" || strings.HasPrefix(kind, "loop"):
		return "loop:" + key
	}
	return "orchestrator:" + key
}

// harnessEnviron is what a child may have (safety.ChildEnv) without KARMAX's
// own model credentials.
//
// The harness authenticates as itself; leaking the daemon's provider keys in
// would let it bill the operator's metered account instead of the subscription
// the whole design is trying to use.
func harnessEnviron() []string {
	drop := map[string]bool{
		"ANTHROPIC_API_KEY": true, "ANTHROPIC_AUTH_TOKEN": true,
		"ANTHROPIC_BASE_URL": true, "AZURE_OPENAI_API_KEY": true,
		"AZURE_OPENAI_BASE_URL": true, "OPENAI_API_KEY": true,
		"KARMA_ANTHROPIC_BEDROCK": true,
	}
	out := []string{}
	for _, kv := range safety.ChildEnv() {
		if i := strings.IndexByte(kv, '='); i > 0 && drop[kv[:i]] {
			continue
		}
		out = append(out, kv)
	}
	// So that the operator's own hooks leave the session alone (karmax work hook).
	return append(out, "KARMAX_SESSION=1")
}

// withholdSecrets keeps from everything KARMAX starts what vouches for a
// message, under whatever name it stands, and names the variables sessions and
// tools do not get.
func withholdSecrets(cfg *config.KarmaxConfig, webhook string, log *zap.Logger) {
	safety.Withhold(webhook, cfg.Reflex.APIKey)
	for _, r := range cfg.Webhooks.Routes {
		safety.Withhold(r.Secret)
	}
	for _, ch := range cfg.Comms.Channels {
		safety.Withhold(ch.Settings["inbound_token"])
	}
	log.Info("sessions and tools do not get these variables; KARMAX_HARNESS_ENV_PASSTHROUGH hands on one you name, "+
		"unless it is a secret of KARMAX's own", zap.Strings("names", safety.WithheldEnv()))
}

// workerKinds are the sessions that do the operator's work with KARMAX's tools.
// The rest (a summary, a classification, a memory extraction, a call's lookup)
// are asked one thing and get the token every other session gets.
var workerKinds = map[string]bool{"orchestrator": true, "agent": true, "task": true, "hard": true, "chat": true}

// sessionEnv is what one session is told beyond harnessEnviron: who it is
// (WorkActorEnv), where the API is, and a token of its own, never the
// operator's, with its run behind it. The token is set even when there is none to give, or the karmax command would read the operator's from
// a file (safety.NoToken).
//
// karmahelper's sessions ("api/…": a review, a merge, the agent's own fallback)
// run as a chat for want of a kind of their own. Their tools come with the turn
// (--turn), which the narrow token carries.
func (rt *KarmaxRuntime) sessionEnv(key, kind, run string) []string {
	token := rt.apiBrowserToken
	if workerKinds[kind] && !strings.HasPrefix(key, "api/") {
		token = rt.apiWorkerToken
	}
	return append(apiEnv(rt.apiBaseURL, sessiontoken.ForSession(token, run)), WorkActorEnv+"="+workActorOf(key, kind))
}

// turnSource is where the work one run of a session does now comes from. Between turns, and
// in one nobody asked for, it is nobody's: such a turn may be the end of what a
// stranger's message began.
func (rt *KarmaxRuntime) turnSource(run string) memory.Source {
	if rt.harness == nil {
		return memory.Source{}
	}
	if ctx := rt.harness.TurnContext(run); ctx != nil {
		return memory.SourceFrom(ctx)
	}
	return memory.Source{}
}

// runActor is whom the record of live work knows one run of a session as, false
// when that run is over.
func (rt *KarmaxRuntime) runActor(run string) (work.Actor, bool) {
	if rt.harness == nil {
		return work.Actor{}, false
	}
	key, kind, ok := rt.harness.Run(run)
	if !ok {
		return work.Actor{}, false
	}
	owner, session, _ := strings.Cut(workActorOf(key, kind), ":")
	return work.Actor{Kind: work.OwnerKind(owner), Session: session}, session != ""
}

// sessionTurn is the context of the turn that the session of a token is on, for
// the sessions an agent's turns run in, and the app's chats: their sends and
// delegations are that turn's (agent.FromSession). For a task's session it says
// only whose request the task goes on with. Nil for any other session, and
// between turns.
func (rt *KarmaxRuntime) sessionTurn(b sessiontoken.Bearer) context.Context {
	switch {
	case rt.harness == nil:
		return nil
	case strings.HasPrefix(b.Confined, "agent:"):
		return rt.harness.TurnContextOf(b.Confined)
	case b.Session != "":
		key, _, ok := rt.harness.Run(b.Session)
		if ok && (strings.HasPrefix(key, "agent:") || strings.HasPrefix(key, "chat:")) {
			return rt.harness.TurnContext(b.Session)
		}
		if id, is := strings.CutPrefix(key, store.TaskSessionKey("")); ok && is && rt.harness.TurnContext(b.Session) != nil {
			return rt.taskOrigin(id)
		}
	}
	return nil
}

func apiEnv(url, token string) []string {
	if token == "" {
		return safety.NoToken()
	}
	return []string{"KARMAX_API_URL=" + url, "KARMAX_API_TOKEN=" + token}
}

func parseDur(s string, def time.Duration) time.Duration {
	if strings.TrimSpace(s) == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return def
	}
	return d
}

// harnessRoot is where sessions run.
func (rt *KarmaxRuntime) harnessRoot() string {
	if root := rt.cfg.Harness.WorkdirRoot; root != "" {
		return root
	}
	return filepath.Join(hostDataDir(), "sessions")
}

func hostDataDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax")
}

var _ = config.HarnessConfig{}

// startHarnessReaper closes sessions that have gone quiet.
//
// The idle window is the whole economics of this design: a session held open
// costs nothing but a process, while one closed too eagerly pays ~12.7k tokens
// of cold-start overhead the next time somebody speaks.
func (rt *KarmaxRuntime) startHarnessReaper(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		// Resident kinds only (none unless configured): their inbox is bound
		// from the start rather than from the first message after a restart.
		rt.harness.ReviveResident(ctx)
		for {
			select {
			case <-ctx.Done():
				rt.harness.Shutdown() // never leave processes behind
				return
			case now := <-t.C:
				rt.harness.Reap(now)
				rt.circles.reap()
				rt.checkOperatorSet()
				rt.harness.ReviveResident(ctx)
			}
		}
	}()
}

// writeRootBrief puts the instructions every harness session inherits at the
// root of the sessions directory.
//
// CLAUDE.md is read from the working directory and from every parent, and they
// merge — so this file reaches every session without being copied into each
// one, and a workflow's own file adds to it rather than replacing it.
//
// It says nothing about any particular integration. Whose assistant a session
// is, and what it may do on someone's behalf, is the workflow's to state — with
// one exception: who the operator is. who is the configured who-is-who
// (identity.Directory.Brief), placed right after the opening so it reaches
// every session ahead of anything a workflow, a thread or memory says. Empty
// leaves the brief as it was.
func writeRootBrief(root, who string) error { //nolint:revive // root is the data dir
	return writeRootBriefWith(root, who, "")
}

// writeRootBriefWith is writeRootBrief with a closing section — the machines
// KARMAX may use and where heavy work goes (resourceshost.go).
func writeRootBriefWith(root, who, machines string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	content := rootBrief
	if machines = strings.TrimSpace(machines); machines != "" {
		content += "\n" + machines + "\n"
	}
	if who = strings.TrimSpace(who); who != "" {
		const after = "## Reaching KARMAX"
		if i := strings.Index(content, after); i >= 0 {
			content = content[:i] + who + "\n\n" + content[i:]
		} else {
			content += "\n" + who + "\n"
		}
	}
	path := filepath.Join(root, "CLAUDE.md")
	if old, err := os.ReadFile(path); err == nil && string(old) == content {
		return nil
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// operatorRulesFile is the operator's own rules, in their words, for every
// session KARMAX starts: a private markdown file in the data directory. The
// shared brief is rebuilt from code on every start, so rules written into it
// by hand would not last; written here, they do.
const operatorRulesFile = "rules.md"

// operatorRulesMax caps them: rules, not a manual.
const operatorRulesMax = 32 << 10

// operatorRules is the operator's rules file as a section of the shared brief,
// "" when there is none.
func operatorRules(dir string, log *zap.Logger) string {
	b, err := os.ReadFile(filepath.Join(dir, operatorRulesFile))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && log != nil {
			log.Warn("harness: the operator's rules could not be read", zap.Error(err))
		}
		return ""
	}
	if len(b) > operatorRulesMax {
		if log != nil {
			log.Warn("harness: the operator's rules are over 32 KiB; only the first 32 KiB are given", zap.Int("bytes", len(b)))
		}
		b = b[:operatorRulesMax]
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return ""
	}
	return "## The operator's rules\n\n" + nestHeadings(t) + "\n\n"
}

// nestHeadings puts a section's own headings under it, outside code fences.
func nestHeadings(text string) string {
	lines := strings.Split(text, "\n")
	fence := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			continue
		}
		if t := strings.TrimLeft(l, "#"); !fence && t != l && strings.HasPrefix(t, " ") {
			lines[i] = "###" + t
		}
	}
	return strings.Join(lines, "\n")
}

// refreshRootBrief rewrites the shared brief with the current who-is-who —
// at start, and again when the linked account becomes known.
func (rt *KarmaxRuntime) refreshRootBrief() {
	extra := operatorRules(hostDataDir(), rt.log) + rt.machinesBrief()
	if err := writeRootBriefWith(hostDataDir(), rt.who.Brief(), extra); err != nil {
		rt.log.Warn("harness: could not write the shared session brief", zap.Error(err))
	}
}

const rootBrief = `# You are running inside KARMAX

KARMAX is your operator's always-on assistant. It handles memory, events, comms,
scheduling and automation; you are the part that thinks. A workflow started this
session for a specific job — read the CLAUDE.md beside this one for what that is.

## Reaching KARMAX

If your prompt lists the karmax commands this session may run, only those work for
it, and the others named in this file are refused. A session asked only to sort,
sum up or extract something has ` + "`karmax memory search`" + ` and no more. Otherwise, everything KARMAX
can do is a shell call away. There is no API to learn:

    karmax tool list                     # every tool, with a short description
    karmax tool show <name>              # its parameters: name, type, required, enum
    karmax tool call <name> k=v k=v      # invoke one
    karmax tool call <name> --json '{…}' # when a value is not a simple string

Run ` + "`karmax tool list`" + ` when you are unsure what exists. Guessing a tool name
wastes a turn; the list is authoritative and cheap. Before calling a tool you have
not used, run ` + "`karmax tool show <name>`" + `: argument names are not guessable, and a
call with an unknown or missing argument is rejected with the names the tool takes.

Approving, speaking as the operator, and changing a setting are the
operator's. A command answered "this session may not do that" is one of those: say
what is needed and leave it to them. Do not look for another way to do it.

## Memory — query it, and keep it

Long-term memory is GitLoom, shared with the rest of KARMAX. It is the difference
between an assistant and a chatbot, and it only works if you use it in both
directions.

Before answering anything that refers to a person, a project, a deal or a
decision, look it up:

    karmax memory search "<what you need to know>"

That is a direct search: about a second, no model, dated memories back. Use it
for almost everything, and search again with other words when the first try is
thin. Only for a question one search cannot answer, because it needs several
searches joined or a judgement across many memories, have a model search for
you. It takes several seconds up to half a minute and is paid for per call:

    karmax memory search --agentic "<the question>"

After anything durable happens — a decision, a commitment, a deadline, a fact
about someone, a changed status — write it down:

    karmax tool call memory.ingest content="<one standalone fact>" category=<people|projects|decisions|context> importance=<low|medium|high|critical>

Rules that keep memory usable rather than merely large:

- ONE fact per ingest, phrased so it stands alone months later. Not a transcript,
  not a summary of a conversation, not "he said ok".
- Include WHO said it when that matters. A third party's request recorded as the
  operator's instruction becomes a standing order nobody gave.
- When a fact CHANGES, replace it in one call:
  ` + "`karmax tool call memory.correct id=<path> content=\"<the corrected fact>\"`" + `.
  When it is simply no longer true, ` + "`karmax tool call memory.forget id=<path>`" + `.
  A stale fact left beside its correction will be retrieved instead of it.
- Do not re-derive a list you already store. Update the existing fact.

## Honesty

- Never say something is done unless a command in THIS turn did it.
- Never state what a message said, who sent it, or when, unless it is in this
  turn's output. "I could not find it" always beats a plausible invention.
- If a tool fails, say so plainly and say what you tried.

## Acting

You have a real shell and real tools. Prefer doing the thing to describing it,
and prefer one clear question to a menu of options when you genuinely cannot
proceed. Do not narrate what you are about to do and then stop.
`

// browserKinds is an allowlist, not a "skip these" list: a kind not named
// here gets no browser, so a kind added later (utility included, whenever the
// categories plan lands) stays browser-less without this file changing.
var browserKinds = map[string]bool{
	"chat":  true,
	"agent": true,
}

// harnessRecycler is what recycling idle browser-taking sessions needs from
// the supervisor, small enough to fake in tests.
type harnessRecycler interface {
	Live() []string
	// CloseIfIdle closes key only if it is not busy, checking and removing it
	// from the live table atomically — a separate Busy-then-Close here would
	// reopen the exact TOCTOU CloseIfIdle exists to close: the session can
	// become busy in the gap between the two calls, and Close does not
	// re-check.
	CloseIfIdle(key string) bool
}

// recycleIdleBrowserSessions closes idle sessions of the kinds that take a
// browser, so the next turn respawns one with --mcp-config matching whatever
// the browser just became. A busy session is left alone: closing it mid-turn
// would kill a running answer in front of the operator — CloseIfIdle is what
// guarantees that atomically rather than as two calls a scheduler can split.
//
// Each close runs on its own goroutine: a stubborn process can take up to 3s
// to give up its SIGKILL fallback, and with MaxLive sessions to consider,
// closing them one at a time would make one recycling pass take minutes
// instead of seconds. The caller (onBrowserStateChange) already runs this
// off the browser's own Start/Stop call path, but a slow pass still delays
// the log line and leaves stale processes around longer than it has to.
func recycleIdleBrowserSessions(sup harnessRecycler, kindOf map[string]string, kinds map[string]bool) {
	var wg sync.WaitGroup
	for _, key := range sup.Live() {
		if !kinds[kindOf[key]] {
			continue
		}
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			sup.CloseIfIdle(key)
		}(key)
	}
	wg.Wait()
}

// onBrowserStateChange is the browser's start/stop signal, registered once at
// startup, and called synchronously from inside browser.Session.Start/Stop
// (see notify) — so whatever this does runs on the operator's own "start
// browser"/"stop browser" click, and must stay fast. Which direction it
// fired doesn't change what to do: either way, a warm session's baked-in
// flags are stale and the fix is the same.
func (rt *KarmaxRuntime) onBrowserStateChange(running bool) {
	if rt.harness == nil {
		return
	}
	// A pure flag flip — no I/O — so it costs nothing to do inline. The next
	// turn that calls browserMCPConfig probes again and repopulates it
	// lazily.
	if rt.browserMCPCache != nil {
		rt.browserMCPCache.invalidate()
	}
	// The recycling pass is a different matter: it can close several
	// sessions, and a stubborn process takes up to 3s to give up its own
	// SIGKILL fallback (recycleIdleBrowserSessions parallelises that across
	// sessions, but the pass as a whole is still real work). Running it here
	// would make Start/Stop hang for however long that takes; off to a
	// goroutine is how they return immediately instead.
	go rt.recycleForBrowserStateChange(running)
}

// recycleForBrowserStateChange is onBrowserStateChange's slow part, moved
// off the browser's own Start/Stop call path.
func (rt *KarmaxRuntime) recycleForBrowserStateChange(running bool) {
	rows, err := rt.store.ListHarnessSessions()
	if err != nil {
		return
	}
	kindOf := make(map[string]string, len(rows))
	for _, r := range rows {
		kindOf[r.Key] = r.Kind
	}
	recycleIdleBrowserSessions(rt.harness, kindOf, browserKinds)
	rt.log.Info("harness: browser state changed, recycled idle sessions", zap.Bool("running", running))
}

// browserConfigger is the one method chatTurn and the harness sender need
// from the operator's browser, small enough to fake in tests.
type browserConfigger interface {
	MCPConfigJSON(ctx context.Context) (string, error)
}

// browserMCPConfig returns the --mcp-config value to attach for this kind, or
// "" when there is none: the kind doesn't get a browser, or the browser isn't
// running. browser.ErrNotRunning is the normal case — the browser is usually
// closed — so it is never treated as a failure here.
func browserMCPConfig(ctx context.Context, br browserConfigger, kind string) string {
	if br == nil || !browserKinds[kind] {
		return ""
	}
	cfg, err := br.MCPConfigJSON(ctx)
	if err != nil {
		return ""
	}
	return cfg
}

// browserMCPCache stops browserMCPConfig's network probe from running on
// every chat and agent turn against an already-running session.
// --mcp-config is fixed the moment a session spawns (Session.open only reads
// opt.MCPConfig when it actually starts a process — see extraArgs), so a
// value recomputed on a later, warm turn is thrown away; the loopback GET to
// /json/version behind it, and up to 1.5s when the port file
// is stale, was paid for nothing.
//
// Populated lazily on the first miss, so a cold start — nothing cached yet —
// still gets a correct config before the spawn that needs it. Invalidated,
// not reprobed, by onBrowserStateChange: the browser's start/stop signal
// fires synchronously inside browser.Session.Start/Stop (see
// zzz_scratch_blocking_test.go's own investigation of that call chain), so
// invalidate must stay a pure flag flip — the actual reprobe happens lazily
// on whichever turn asks next.
//
// Implements browserConfigger itself, so it is a drop-in wherever
// browser.Shared(...) used to be handed straight to browserMCPConfig or
// harnessSenderFor.
type browserMCPCache struct {
	br browserConfigger

	// mu guards valid/cfg/err/gen: turns call MCPConfigJSON from whatever
	// goroutine is running that turn, and onBrowserStateChange calls
	// invalidate from the browser's own goroutine — genuinely concurrent,
	// not merely theoretically so.
	mu    sync.Mutex
	valid bool
	cfg   string
	err   error
	// gen counts invalidations. refresh captures it before starting its own
	// probe (up to browser.Shared's 4s statusWait, run unlocked) and
	// compares it after: if invalidate bumped gen while that probe was in
	// flight, the probe's answer describes a browser state that has already
	// been superseded, and writing it to valid/cfg/err would silently undo
	// the invalidation — pinning the cache to the pre-transition answer
	// until some unrelated later toggle happens to invalidate it again. See
	// refresh's own comment.
	gen uint64
}

func newBrowserMCPCache(br browserConfigger) *browserMCPCache {
	return &browserMCPCache{br: br}
}

// MCPConfigJSON returns the cached answer, probing for the first time (or
// again, after an invalidate) when there isn't one yet.
//
// A nil receiver is handled explicitly, not just guarded against at the call
// site: rt.browserMCPCache boxed into the browserConfigger interface is a
// non-nil interface holding a nil pointer, so browserMCPConfig's own `br ==
// nil` check would not catch it, and the call would reach here.
func (c *browserMCPCache) MCPConfigJSON(ctx context.Context) (string, error) {
	if c == nil {
		return "", browser.ErrNotRunning
	}
	c.mu.Lock()
	if c.valid {
		cfg, err := c.cfg, c.err
		c.mu.Unlock()
		return cfg, err
	}
	c.mu.Unlock()
	return c.refresh(ctx)
}

// refresh does the one real probe and remembers the answer, whichever it
// is: the browser being closed caches exactly as validly as it running —
// that is the normal state, not a miss to keep retrying.
//
// The probe runs unlocked (it is the up-to-4s loopback call, not a memory
// operation), so a concurrent invalidate can fire — and complete — while it
// is still in flight. Without the generation check below, that race is
// reproducible deterministically, not just theoretically: start a refresh,
// block it mid-probe, call invalidate, let the probe finish — the write at
// the bottom of this function would set valid back to true holding the
// answer from before whatever invalidate was announcing, and nothing short
// of another, unrelated invalidate would ever look again. Comparing gen
// before writing is what lets this refresh recognise its own answer as
// already stale and discard it instead of caching it.
func (c *browserMCPCache) refresh(ctx context.Context) (string, error) {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()

	cfg, err := c.br.MCPConfigJSON(ctx)

	c.mu.Lock()
	if c.gen == gen {
		c.valid, c.cfg, c.err = true, cfg, err
	}
	// else: invalidated while the probe was in flight. valid is already
	// false from that invalidate; leave it there rather than overwrite it
	// with an answer that predates it. The caller that triggered THIS probe
	// still gets what it asked for below — only the cache write is skipped.
	c.mu.Unlock()
	return cfg, err
}

// invalidate discards the cached answer so the next MCPConfigJSON call
// probes again. Deliberately does no I/O itself: onBrowserStateChange calls
// this synchronously from inside the browser's own Start/Stop, which must
// not block on a network round trip it doesn't need yet.
func (c *browserMCPCache) invalidate() {
	c.mu.Lock()
	c.valid = false
	c.gen++
	c.mu.Unlock()
}

// harnessSenderFor adapts the supervisor to what internal/agent expects,
// keeping the agent package free of this one's types.
type harnessSenderFor struct {
	sup     *harness.Supervisor
	browser browserConfigger
	// prompts maps a session key to the agent brief it is spawned with.
	prompts map[string]string
	// circles takes the turns of other circles; nil with KARMAX_PEOPLE off.
	circles *circleHost
	// matter is the session of a matter's turn (workone.go); nil: key.
	matter func(ctx context.Context, key string) string
	// rights is the session of whoever the turn is for, and past what one that
	// has had no turn is told of its chat (sessionrights.go); nil: key, nothing.
	rights func(ctx context.Context, key string) string
	past   func(ctx context.Context) func(text string) string
}

func (h harnessSenderFor) Send(ctx context.Context, key, kind, text string) (agent.HarnessTurn, error) {
	if c, other := circleOf(ctx); other && h.circles != nil {
		// Another person's or a group's: never the operator's session.
		turn, ran, err := h.circles.send(ctx, key, text, h.prompts[key]+circleBrief(c), c)
		if !ran {
			// The paid API may answer: the brain makes a call with no history,
			// no tools and none of the operator's context.
			return agent.HarnessTurn{Available: false, Reason: "no session of another circle can run"}, nil
		}
		if errors.Is(err, errNobodys) {
			return agent.HarnessTurn{Available: false, Reason: err.Error(), NoFallback: true}, nil
		}
		got, err := harnessTurnOf(turn, err)
		if err == nil && got.Available {
			h.circles.through()
			h.circles.words.Over()
			return got, nil
		}
		// Never the agent's fallback, whatever failed (unavailable, a crash,
		// a timeout, the quota): that is the operator's session. With the
		// paid API allowed the brain makes its call without a session; without
		// it a turn that did nothing yet is answered with the fixed words.
		if h.circles.api {
			return got, err
		}
		got.NoFallback = true
		if errors.Is(ctx.Err(), context.Canceled) {
			// Cut off by a stop: the fixed words would close it as answered.
			// Whether it is run again or told of is the agent's to say.
			return got, err
		}
		if len(got.ToolCalls) > 0 {
			return got, err // it acted: its lane holds it as any failed turn
		}
		cause := err
		if cause == nil {
			cause = errors.New(got.Reason)
		}
		if !errors.Is(cause, circle.ErrCantNow) { // that one was told as it is
			h.circles.failed(cause)
		}
		if circle.IsAsking(ctx) {
			got.Available = false
			return got, fmt.Errorf("%w: %v", circle.ErrCantNow, cause)
		}
		if !h.circles.words.First(c) {
			return agent.HarnessTurn{Available: true}, nil // they were told
		}
		return agent.HarnessTurn{Available: true, Text: circleCantNow}, nil
	}
	prompt := h.prompts[key]
	if h.matter != nil {
		key = h.matter(ctx, key) // a matter's own session has the agent's brief
	}
	var past func(string) string
	if h.rights != nil {
		key, past = h.rights(ctx, key), h.past(ctx)
	}
	if oneOff(key) {
		defer h.sup.CloseIfIdle(key)
	}
	lanes, _ := agent.LaneConfigFromEnv()
	turn, err := h.sup.SendWith(ctx, key, kind, text, harness.Options{
		MCPConfig:    browserMCPConfig(ctx, h.browser, kind),
		SystemPrompt: prompt,
		Past:         past,
		OnLate:       lateReplyTo(agent.LateReplyFrom(ctx)),
		// A request's late answer waits for this call's outcome (LateForRequest),
		// unless the brain keeps it until then: waited for, each would wait for
		// the other.
		ToldEnd: agent.KeepsLateReply(ctx) || lanes != nil && agent.RequestFrom(ctx) == nil,
	})
	return harnessTurnOf(turn, err)
}

// harnessTurnOf is a supervisor's turn as the agent takes it.
func harnessTurnOf(turn harness.Turn, err error) (agent.HarnessTurn, error) {
	calls := make([]agent.HarnessToolCall, 0, len(turn.ToolCalls))
	for _, tc := range turn.ToolCalls {
		calls = append(calls, agent.HarnessToolCall{Name: tc.Name, Input: tc.Input, Failed: tc.Failed})
	}
	if err != nil {
		var open harness.ErrBreakerOpen
		if asBreakerOpen(err, &open) {
			// Not an error to the caller: the brain falls back on this.
			return agent.HarnessTurn{Available: false, Reason: open.Reason}, nil
		}
		// What the turn did before it failed travels with the failure: the
		// brain must not hand a turn that already acted to its fallback. A
		// turn that was written and ran out of time says so: for a request,
		// that is work longer than a turn, which a task continues.
		return agent.HarnessTurn{Available: false, Reason: err.Error(), ToolCalls: calls,
			TimedOut: turnRanOutOfTime(err), Unsure: turn.Unsure}, err
	}
	return agent.HarnessTurn{Available: true, Text: turn.Text, ToolCalls: calls}, nil
}

// turnRanOutOfTime reports whether a harness call failed because a written
// turn's time ran out — its kind's timeout or its caller's deadline — rather
// than because it never ran (busy, not sent) or broke.
func turnRanOutOfTime(err error) bool {
	if err == nil || errors.Is(err, harness.ErrSessionBusy) || errors.Is(err, harness.ErrTurnNotSent) {
		return false
	}
	return errors.Is(err, harness.ErrTurnTimedOut) || errors.Is(err, context.DeadlineExceeded)
}

// TurnBudget is the longest a turn of kind can take, for the brain to bound
// its turn by rather than by a figure of its own.
func (h harnessSenderFor) TurnBudget(kind string) time.Duration {
	return h.sup.TurnBudget(kind)
}

// circlesBeforeLanes tells the agents about circles before they start, with
// lanes on: lanes sort what the last run left, and what arrives, by whose it is.
func (rt *KarmaxRuntime) circlesBeforeLanes() {
	if cfg, _ := agent.LaneConfigFromEnv(); cfg == nil {
		return
	}
	for _, a := range rt.agents.List() {
		a.SetCircles(rt.circles != nil)
	}
}

// harnessSender is the way an agent's turns reach this runtime's sessions.
func (rt *KarmaxRuntime) harnessSender() harnessSenderFor {
	return harnessSenderFor{sup: rt.harness, browser: rt.browserMCPCache, prompts: map[string]string{}, circles: rt.circles,
		matter: rt.matterSession, rights: rt.sessionFor, past: rt.pastFor}
}

// wireHarnessBrains points each agent's thinking at a harness session.
//
// One session per agent, not per turn: the orchestrator's conversation is
// continuous, and a session per turn would pay the cold start and the whole
// per-turn overhead every time — which is the arrangement this package exists
// to avoid.
func (rt *KarmaxRuntime) wireHarnessBrains() {
	if rt.harness == nil {
		return
	}
	sender := rt.harnessSender()
	for _, a := range rt.agents.List() {
		a.SetCircles(rt.circles != nil)
		// No fallback means a declined turn has nowhere to go, and the agent
		// answers nothing at all. The metered path is worse than the harness;
		// it is not worse than silence.
		fallback := a.MainBrain()
		if fallback == nil {
			rt.log.Error("harness: not routing this agent — it has no API session to fall back to",
				zap.String("agent", a.Def().ID))
			continue
		}
		key := "agent:" + a.Def().ID
		sender.prompts[key] = harnessAgentPrompt(a.Def())
		a.SetHarnessBrain(agent.NewHarnessBrain(sender, key, harnessKindOf(a.Def()), fallback))
		rt.log.Info("harness: agent thinking routed to a session",
			zap.String("agent", a.Def().ID))
	}
}

// harnessAgentPrompt is the agent's configured system_prompt as a harness
// session receives it: appended to the CLI's system prompt (the same rank the
// prompt has on the API path, above the CLAUDE.md files), under a preamble
// that settles the two things that differ here. Empty when the agent has no
// system_prompt, so such an agent's session is spawned exactly as before.
//
// Passed as a flag rather than a CLAUDE.md in the session's workdir because a
// CLAUDE.md is seeded once and then belongs to the session, and the flag is
// re-read from the config at every spawn, resumes included.
func harnessAgentPrompt(def agent.AgentDef) string {
	p := strings.TrimSpace(def.SystemPrompt)
	if p == "" {
		return selfcare.AppendPrompt("")
	}
	return selfcare.AppendPrompt(agentPromptPreamble + p + "\n")
}

const agentPromptPreamble = `# Your role (configured by the operator for this agent)

This is your system prompt. Where it conflicts with the KARMAX CLAUDE.md
framing you "an operator's personal assistant" — whose chat it is, who may be
trusted, what you may do for the people writing to you — THIS section wins; the
CLAUDE.md still applies for everything it does not contradict.

KARMAX tools named below (for example memory.retrieve or memory.correct) are
KARMAX tools, not native ones: call them as
` + "`karmax tool call <name> k=v`" + ` (` + "`karmax tool list`" + ` shows what exists). Where
the text below says "use the X tool", read it that way.

---

`

// harnessKindOf is the harness kind an agent thinks in: its own, or "agent".
func harnessKindOf(def agent.AgentDef) string {
	if k := strings.TrimSpace(def.HarnessKind); k != "" {
		return k
	}
	return "agent"
}

// harnessAnswer runs one prompt in a named long-lived session.
//
// The shape every non-agent caller needs: a reply, or a plain "not available"
// so it can take the metered path. Callers pass a stable key so their work
// continues one conversation rather than starting a process per call, which is
// the difference between this being cheaper than the API and being far worse.
func (rt *KarmaxRuntime) harnessAnswer(ctx context.Context, key, prompt string) (string, bool) {
	if rt == nil || rt.harness == nil {
		return "", false
	}
	if rt.circles != nil {
		// What it reads may quote anybody, so it has no tool.
		turn, err := rt.circles.cut(circle.Own(ctx, circle.ByUpkeep), key, "summary", prompt)
		return turn.Text, err == nil && strings.TrimSpace(turn.Text) != ""
	}
	turn, err := rt.harness.Send(ctx, key, "summary", prompt)
	if err != nil || strings.TrimSpace(turn.Text) == "" {
		return "", false
	}
	return turn.Text, true
}

// inConversation makes a turn part of its session's conversation: what an
// earlier turn was shown of memory is still before the session.
func (rt *KarmaxRuntime) inConversation(ctx context.Context, key string) context.Context {
	t := memory.TurnFrom(ctx)
	if t == nil {
		t = new(memory.Turn)
	}
	ctx = memory.InTurn(ctx, t) // again: its source may have been set since
	t.In(rt.conversation(key))
	return ctx
}

// conversation is what the session under key has before it. One whose row
// cannot be read may have been shown anything.
func (rt *KarmaxRuntime) conversation(key string) *memory.Conversation {
	rec, err := rt.store.GetHarnessSession(key)
	if err != nil || rec == nil {
		return rt.conversations().Of(key, "", true)
	}
	return rt.conversations().Of(key, rec.HarnessSessionID, rec.Turns > 0)
}

func (rt *KarmaxRuntime) conversations() *memory.Conversations {
	rt.conversationsOnce.Do(func() { rt.conversationsOf = memory.NewConversations(rt.store) })
	return rt.conversationsOf
}

// sessionShown is the turn that notes what a session reads by the API or the
// karmax command: the one it is on, or between turns its conversation alone.
func (rt *KarmaxRuntime) sessionShown(b sessiontoken.Bearer) *memory.Turn {
	if rt.harness == nil {
		return nil
	}
	key, ctx := b.Confined, context.Context(nil)
	if key != "" {
		ctx = rt.harness.TurnContextOf(key)
	} else if k, _, ok := rt.harness.Run(b.Session); ok {
		key, ctx = k, rt.harness.TurnContext(b.Session)
	} else {
		return nil
	}
	if ctx != nil && memory.TurnFrom(ctx) != nil {
		return memory.TurnFrom(ctx)
	}
	t := new(memory.Turn)
	t.In(rt.conversation(key))
	return t
}
