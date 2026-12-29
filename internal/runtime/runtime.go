package runtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/broker"
	"github.com/MelloB1989/karmax/internal/browser"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/callarchive"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/slack"
	"github.com/MelloB1989/karmax/internal/comms/webhookchat"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/connectors"
	githubconn "github.com/MelloB1989/karmax/internal/connectors/github"
	googleconn "github.com/MelloB1989/karmax/internal/connectors/google"
	googleworkspaceconn "github.com/MelloB1989/karmax/internal/connectors/googleworkspace"
	linkedinconn "github.com/MelloB1989/karmax/internal/connectors/linkedin"
	lyznconn "github.com/MelloB1989/karmax/internal/connectors/lyzn"
	slackconn "github.com/MelloB1989/karmax/internal/connectors/slack"
	xconn "github.com/MelloB1989/karmax/internal/connectors/x"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/hostpaths"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/integrations"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/mcp"
	"github.com/MelloB1989/karmax/internal/memmerge"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/resources"
	"github.com/MelloB1989/karmax/internal/review"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"github.com/MelloB1989/karmax/internal/tracker"
	"github.com/MelloB1989/karmax/internal/views"
	"github.com/MelloB1989/karmax/internal/voice"
	"github.com/MelloB1989/karmax/internal/wasmloop"
	"github.com/MelloB1989/karmax/internal/webhook"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	wacli "github.com/MelloB1989/wacli/tools"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

type KarmaxRuntime struct {
	// deskFor replaces the fleet's own command as the way to the operator's sessions; tests set it.
	deskFor func() desk
	// callerBookFor replaces wacli as the record of a caller's number; tests set it.
	callerBookFor func() callerBook
	cfg           *config.KarmaxConfig
	log           *zap.Logger
	store         *store.Store
	bus           *bus.Log
	memory        *memory.ManagerFactory
	tools         *tools.Registry
	mcpBridge     *mcp.MCPBridge
	agents        *agent.Registry
	scheduler     *scheduler.Scheduler
	webhooks      *webhook.WebhookServer
	comms         *comms.Manager
	api           *api.Server
	// decideShown decides an approval from the operator's chat; api.DecideShown
	// when nil. A test sets its own.
	decideShown func(p store.StoredProposal, decision, note, by string) error
	// google is the Google Calendar and Chat sources (googlesource.go).
	google *googleSources
	// memorySynced names the event sources a memory loop reads whole; their
	// turns act without filing again (chatmemoryhost.go, reflexhost.go).
	memorySynced *memorySync

	// who is the one answer to "who is speaking": the operator's name and
	// accounts and the linked account KARMAX sends from. See internal/identity.
	who *identity.Directory
	// people decides who a message is from by its sender, on every channel.
	people *identity.People
	// circles are the sessions of other people and groups (circlehost.go).
	circles *circleHost
	// operatorChats are the operator's own chats, as configured.
	operatorChats []string
	// labelSpeaker says who wrote each message of a WhatsApp thread.
	labelSpeaker builtin.SpeakerLabeller

	// apiBrowserToken and apiBaseURL let a harness this instance spawns (for a
	// loop or a LYZN task — see loophost.go's HarnessWith) call back into this
	// engine's own local API for `karmax browser ...` without ever holding
	// the operator's full API token. apiBrowserToken is scoped server-side to
	// that and `karmax memory search` (internal/api's browserScopedRoutes); both are ""
	// when the API server is disabled (cfg.API.Enabled == false).
	apiBrowserToken string
	apiBaseURL      string
	// apiWorkerToken is what the sessions doing the operator's work get instead
	// (sessionEnv; internal/api's workerscope.go).
	apiWorkerToken string

	// broker decides what each loop, peer and connector may do.
	broker *broker.Broker

	// connectors are the integrations the operator has enabled.
	connectors *connectors.Host

	// clock fires durable timers into the log — "continue on Thursday".
	clock *clock.Clock

	// harness runs coding harnesses as long-lived conversations. Nil when the
	// feature is off, and every caller treats nil as "use the API path".
	// resources probes the machines KARMAX may use (resourceshost.go); nil
	// when resources.off. loopNames and the secrets cache feed the self block
	// without a disk read per turn.
	resources     *resources.Monitor
	loopNames     atomic.Value // []string
	loopNamesAt   atomic.Value // time.Time
	loopNamesBusy atomic.Bool
	loopsBuilt    atomic.Bool
	secretsMu     sync.Mutex
	secretsAt     time.Time
	secretsCache  []string

	// packs builds what KARMAX's own sessions are told (packhost.go).
	packs packHost

	harness *harness.Supervisor

	conversationsOnce sync.Once
	conversationsOf   *memory.Conversations // see conversations

	harnessBreaker *harness.Breaker
	// brainWatch hears every harness turn and tells the operator when the brain is out.
	brainWatch *brainWatch
	// browserMCPCache holds the last --mcp-config probe, refreshed on the
	// browser's own start/stop signal rather than once per turn. Nil exactly
	// when harness is nil.
	browserMCPCache *browserMCPCache

	// routedKinds are the event kinds that reach agent inboxes, computed at
	// construction and consumed once the runtime starts.
	routedKinds []bus.EventKind

	// recipeLoops are the YAML recipes currently loaded from disk.
	recipeMu sync.RWMutex
	// recipeCtx is the context startRecipes runs the watcher under, kept so an
	// enable or disable from the API can re-apply the recipes on the spot.
	recipeCtx   context.Context
	recipeLoops map[string]*recipes.Recipe

	// wasmRunners hold the compiled signed loops, released on shutdown.
	wasmRunners []*wasmloop.Runner

	// wasmByName resolves a workflow so the tools it provides can be lent to
	// the agent for one turn.
	providedMu sync.RWMutex
	wasmByName map[string]*wasmloop.Runner

	// attributions link work a workflow started to the workflow, so a turn
	// arriving later — a delegation completing — can still be traced back.
	attributions *attributions

	// loopkit runtime state (set by startLoopkitLoops)
	loopkitLoops     map[string]loopkit.Loop
	loopWebhooks     map[string]string // webhook route -> loop name
	loopDefaultAgent string
	// loopKinds are the bus event kinds some loaded loop listens on.
	loopKinds atomic.Pointer[map[bus.EventKind]bool]

	// waChannel is kept so voice can teach it to answer incoming calls once the
	// brain is up — the channel is built long before the brain is.
	waChannel *whatsapp.WhatsAppChannel

	taskHooks taskHooks
	// taskKick wakes the task runner early, when a request has just become a
	// task (requests.go).
	taskKick     chan struct{}
	taskKickOnce sync.Once
	// owedMu keeps two deliveries of owed results from racing on one row.
	owedMu sync.Mutex
	// taskRounds are the task rounds in flight (taskrunner.go).
	taskRounds taskRounds
	// messageOperator delivers text to the operator's own chat, for things
	// that finish after whoever asked for them has gone — a call that ended
	// before the task it handed off came back. Nil when there is no channel.
	messageOperator func(text string) error
	// reportOperator delivers a turn's report there, as a notice.
	reportOperator func(text string) error
	// parkedMu keeps two answers to the list of parked work apart (parked.go).
	parkedMu sync.Mutex
	// postOperator is both, for text that an answer has to be matched to.
	postOperator func(producer, text string) (id string, err error)
	// attention decides what reaches the operator now, what waits for the
	// end of quiet hours or a digest, and learns from how they react.
	attention *attention.Engine
	// mirror takes approvals and notices to the operator's chat. Nil before it
	// is installed.
	mirror *operatorMirror

	// voice holds the voice integrations this instance can place calls through.
	voice *voice.Registry
	// callArchive keeps every call's audio, transcript and logs; nil while unconfigured.
	callArchive atomic.Pointer[callarchive.Archiver]

	// pending holds event triggers that arrived while a loop was running, so a
	// busy loop delays a message instead of destroying it.
	pending *pendingTriggers
	// loopsInFlight holds the name of every loop with a run of this process in
	// flight, and when that run began; see beginRun and LoopsRunning.
	loopsInFlight sync.Map
	// runLogs holds, per loop, the log lines of its run in flight; see looplog.go.
	runLogs sync.Map

	// reflex is System One: the cheap probability model every event is
	// screened by before anything expensive looks at it. Nil-safe — an
	// unconfigured reflex passes every event through untouched.
	reflex *reflex.Evaluator
	jev    *jevgate.Gate // what every paid call of reflex passes

	// policy is how KARMAX acts for the operator and when it reaches them.
	policy policy.Policy

	// startedAt is when this process came up. A loop that has not succeeded
	// yet is judged against this rather than against the epoch, so a restart
	// does not report every scheduled loop as dark.
	startedAt time.Time

	// sourceTools are lent to the turn handling an event from that source
	// (internal/sources): the Slack source's send-as-the-operator, for one.
	sourceToolsMu sync.Mutex
	sourceTools   map[string][]tools.Tool

	work     workHost      // the one record of live work (workhost.go)
	arrivals arrivals      // messages announced as they are recorded (arrivals.go)
	selfcare *selfcareHost // nil unless KARMAX_SELFCHECK (selfcarehost.go)
}

func New(cfg *config.KarmaxConfig, log *zap.Logger) (*KarmaxRuntime, error) {
	dataDir := cfg.Karmax.DataDir
	os.MkdirAll(dataDir, 0755)
	os.MkdirAll(filepath.Join(dataDir, "memory"), 0755)
	os.MkdirAll(filepath.Join(dataDir, "db"), 0755)

	fsscope.SetSendRules(sendRules(cfg))
	for _, w := range switches.Check() {
		log.Warn(w) // the switch, and the values it knows; never the value
	}

	s, err := store.New(cfg.DatabaseDSN(), log)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}

	// One workspace per daemon: multi-tenant packaging runs a separate KARMAX
	// per person, so the partition exists in the schema rather than in config.
	b := bus.NewLog(s, store.DefaultWorkspace, log)
	clk := clock.New(s, b, store.DefaultWorkspace, log)
	brk := broker.New(s, log)

	// Connectors are registered here and do nothing until the operator supplies
	// credentials and enables them.
	connHost := connectors.NewHost(s, b, brk, log)
	// Before any Register call: what this install manages is decided once, in
	// karmax.yaml, and everything below is filtered through it.
	connHost.Manage(cfg.Connectors)
	// One connector per GitHub account. The primary has no suffix, so a
	// single-account install is unchanged; additional accounts are named and
	// their tools qualified (github.issues@work), which is what lets the agent
	// act as the right identity rather than whichever token happened to load.
	connHost.Register(githubconn.New(""))
	for _, account := range splitCSV(os.Getenv("KARMAX_GITHUB_ACCOUNTS")) {
		connHost.Register(githubconn.New(account))
	}
	// LYZN hears a promise and this machine keeps it. Paired with a
	// six-character code rather than a key, because the product it talks to
	// has no login for a laptop to hold — the code is redeemed once, for a
	// token bound to this machine, and revoked from the phone that minted it.
	connHost.Register(lyznconn.New())
	// Slack is already wired as a COMMS CHANNEL — the thing that receives
	// mentions and replies in threads. That is a different subsystem, which is
	// why Slack never appeared on the Connectors page despite obviously being
	// connected. Registering it here does not replace the channel; it makes the
	// workspace visible where an operator looks for it, gives it a health check
	// that catches a missing app-level token, and adds the few tools that are
	// about the workspace rather than about a conversation.
	connHost.Register(slackconn.New())
	// Google is PER EMPLOYEE: the org registers one OAuth app and each person
	// authorises their own account against it. The host resolves whose token to
	// use from who is being acted for.
	connHost.Register(googleconn.New())

	// Renew an employee's Google token before it is used, and persist the new
	// one. Without this every connection would work for an hour and then start
	// failing with a 401 that reads like a revoked grant.
	connHost.SetUserRefresher(func(ctx context.Context, connector string, uc store.UserCredential) (store.UserCredential, error) {
		if connector != "google" || !uc.Expired() {
			return uc, nil
		}
		rec, err := s.Credential(connector)
		if err != nil || rec == nil {
			return uc, fmt.Errorf("the %s OAuth app is not configured", connector)
		}
		ts, err := googleconn.Refresh(ctx,
			connectorkit.Credentials{Config: rec.Config}, uc.RefreshToken)
		if err != nil {
			return uc, err
		}
		uc.AccessToken, uc.ExpiresAt = ts.AccessToken, &ts.Expiry
		// Google usually omits the refresh token on renewal; SaveUserCredential
		// keeps the stored one when it arrives empty.
		uc.RefreshToken = ts.RefreshToken
		if err := s.SaveUserCredential(uc); err != nil {
			log.Warn("could not persist a refreshed sign-in",
				zap.String("connector", connector), zap.String("member", uc.Member), zap.Error(err))
		}
		return uc, nil
	})
	// The public accounts. These are the only integrations that can make
	// something visible to strangers with nobody having read it, so both are
	// handed the list of names a post may not contain — built from this
	// operator's own contacts and memory, and consulted at the moment of
	// posting rather than trusted to whatever wrote the draft.
	forbidden := newForbiddenNames(s, log)
	socialLimit := newSocialLimiter(s)
	// Unconditional: their tools exist before either account is connected, so a
	// dry run can show what KARMAX would say without an X or LinkedIn account
	// existing yet. Publishing for real still needs real credentials.
	connHost.RegisterUnconditional(xconn.New(forbidden.Guard, socialLimit))
	connHost.RegisterUnconditional(linkedinconn.New(forbidden.Guard, socialLimit))
	// Google through the gog CLI, as a connector so it obeys the connectors:
	// allowlist and appears in `karmax login` like everything else.
	// Unconditional for the same reason its Auth is AuthCLI: there is no
	// credential for KARMAX to hold, so waiting for one would mean the tools
	// never appearing at all.
	gogRunner := &builtin.GogTool{Path: hostpaths.Gog(), DefaultAccount: os.Getenv("KARMAX_GOOGLE_ACCOUNT")}
	connHost.RegisterUnconditional(googleworkspaceconn.New(hostpaths.Gog(),
		func(ctx context.Context, in map[string]any) (any, error) {
			res, err := gogRunner.Execute(ctx, in)
			if err != nil {
				return nil, err
			}
			if res.IsError {
				// The output travels with the error on purpose: gog puts the
				// diagnosis in its body, and dropping it leaves the agent able
				// to say only "google failed".
				return res.Output, fmt.Errorf("%s", res.Error)
			}
			return res.Output, nil
		}))

	// Every connector is registered by now, so a name in `connectors:` that
	// matched nothing is a typo rather than a connector yet to come. Said out
	// loud, because an allowlist entry that silently matches nothing is
	// indistinguishable from one that is working.
	if unknown := connHost.UnknownDeclared(); len(unknown) > 0 {
		log.Warn("karmax.yaml names connectors this build does not have; they are being skipped",
			zap.Strings("connectors", unknown))
	}
	startedAt := time.Now()

	// Set provider env vars from config
	if p, ok := cfg.AI.Providers["anthropic"]; ok {
		if p.BaseURL != "" {
			os.Setenv("ANTHROPIC_BASE_URL", p.BaseURL)
		}
		if p.AuthToken != "" {
			os.Setenv("ANTHROPIC_AUTH_TOKEN", p.AuthToken)
		}
		if p.APIKey != "" {
			os.Setenv("ANTHROPIC_API_KEY", p.APIKey)
		}
	}

	// Set Google API key from config if present (for Gemini fallback)
	if p, ok := cfg.AI.Providers["google"]; ok {
		if p.APIKey != "" {
			os.Setenv("GOOGLE_API_KEY", p.APIKey)
		}
	}

	mcpBridge := mcp.NewBridge(log)
	for _, mcpCfg := range cfg.MCPs {
		if err := mcpBridge.AddServer(mcpCfg); err != nil {
			log.Error("failed to add MCP server", zap.String("id", mcpCfg.ID), zap.Error(err))
		}
	}

	// Create comms manager
	commsMgr := comms.NewManager(b, s, log)
	commsMgr.SetSpool(filepath.Join(dataDir, "db"))

	// Capture WhatsApp settings so the whatsapp.read tool can reuse them.
	waCLIPath := hostpaths.Wacli()
	waTarget := ""
	// Default agent for channel-originated notifications: the first configured
	// agent (channels can override via agent_id).
	waAgentID := ""
	if len(cfg.Agents) > 0 {
		waAgentID = cfg.Agents[0].ID
	}

	// WhatsApp is event-based: wacli pushes message events to KARMAX's webhook
	// endpoint (/comms/whatsapp, mounted below). KARMAX does NOT register or
	// scope that webhook — it's managed in wacli (via the `wacli` agent tool or
	// CLI), so no chat is hardcoded. The optional HMAC secret must match the
	// wacli webhook's --secret (set WHATSAPP_WEBHOOK_SECRET; empty = no verify).
	waWebhookSecret := os.Getenv("WHATSAPP_WEBHOOK_SECRET")
	withholdSecrets(cfg, waWebhookSecret, log)
	var waChannel *whatsapp.WhatsAppChannel

	// Channel credentials come through the integration layer, so a token can be
	// in karmax.yaml OR obtained by `karmax login` — and the operator does not
	// have to know which one a given channel supports.
	integrationReg := integrations.Build(cfg, s)
	// So a browser sign-in that expires overnight renews itself rather than
	// turning into a connector that quietly stopped working.
	connHost.SetRefresher(integrationReg.Refresh)
	credential := func(id, field, fallback string) string {
		creds, _, err := integrationReg.Credentials(id)
		if err == nil {
			if v := strings.TrimSpace(creds.Get(field)); v != "" {
				return v
			}
		}
		return fallback
	}

	var webhookChannels []*webhookchat.Channel
	for _, chCfg := range cfg.Comms.Channels {
		switch chCfg.Type {
		case "slack":
			// Socket Mode: Slack dials out from us, so like Telegram this needs no
			// public URL. Two tokens — xapp- opens the socket, xoxb- posts messages.
			appToken := credential(chCfg.ID, "app_token", chCfg.Settings["app_token"])
			if appToken == "" {
				appToken = os.Getenv("SLACK_APP_TOKEN")
			}
			botToken := credential(chCfg.ID, "bot_token", chCfg.Token)
			if botToken == "" {
				botToken = os.Getenv("SLACK_BOT_TOKEN")
			}
			if unconfiguredChannel(log, chCfg.ID, "slack", appToken, botToken) {
				continue
			}
			ch := slack.New(chCfg.ID, appToken, botToken, log)
			if err := commsMgr.RegisterWithOptions(ch, chCfg.AgentID, comms.ChannelOptions{
				DND: dndEnabled(chCfg.Settings),
			}); err != nil {
				log.Error("failed to register comms channel",
					zap.String("id", chCfg.ID),
					zap.Error(err),
				)
			}
		case "whatsapp":
			wacliPath := chCfg.Settings["wacli_path"]
			if wacliPath == "" {
				wacliPath = hostpaths.Wacli()
			}
			targetChat := chCfg.Settings["target_chat"]
			waCLIPath = wacliPath
			waTarget = targetChat
			if chCfg.AgentID != "" {
				waAgentID = chCfg.AgentID
			}
			ch := whatsapp.New(chCfg.ID, wacliPath, targetChat, waWebhookSecret, log)
			ch.SetPacing(pacingFrom(cfg.Comms.Pacing))
			waChannel = ch
			if err := commsMgr.RegisterWithOptions(ch, chCfg.AgentID, comms.ChannelOptions{
				DND: dndEnabled(chCfg.Settings),
			}); err != nil {
				log.Error("failed to register comms channel",
					zap.String("id", chCfg.ID),
					zap.Error(err),
				)
			}
		case "webhook":
			// Any chat that speaks webhooks — Google Chat, Teams, Mattermost, a
			// Slack or Discord incoming webhook, or a custom bridge — by preset.
			ch := webhookchat.New(chCfg.ID, chCfg.Settings, log)
			if !ch.Configured() {
				log.Warn("webhook channel has no url; it can receive but not send", zap.String("id", chCfg.ID))
			}
			webhookChannels = append(webhookChannels, ch)
			if err := commsMgr.RegisterWithOptions(ch, chCfg.AgentID, comms.ChannelOptions{
				DND: dndEnabled(chCfg.Settings),
			}); err != nil {
				log.Error("failed to register comms channel",
					zap.String("id", chCfg.ID),
					zap.Error(err),
				)
			}
		default:
			log.Warn("unknown comms channel type", zap.String("type", chCfg.Type))
		}
	}

	// An answer addressed by a contact's name is matched to the chat it goes to
	// by asking the channel of its account to resolve the name the way a send
	// does (WhatsApp: resolveTarget); without this, a route answer sent by name
	// would not be seen as already in that chat, so a second would go.
	commsMgr.UseChannelNameResolver()

	// Operator identity: the operator's own chats (commands to KARMAX) vs
	// monitored third-party chats (proactive proxy). Comma-separated
	// phone/JID/@lid in WHATSAPP_OPERATOR_CHATS; falls back to WHATSAPP_TARGET.
	operatorChats := splitCSV(os.Getenv("WHATSAPP_OPERATOR_CHATS"))
	for i, c := range operatorChats {
		operatorChats[i] = comms.PlainNumber(c)
	}
	operatorFromFallback := false
	if len(operatorChats) == 0 && waTarget != "" {
		operatorChats = []string{waTarget}
		operatorFromFallback = true
	}
	// Logged because this one value decides, silently, whether a chat is a
	// command or something to watch — and the monitor loop reads the SAME
	// setting from the environment WITHOUT this fallback. When the fallback is
	// in play the two disagree: the agent hands the message to the loop, and
	// the loop, seeing an empty set, hands it back. Nobody answers, nothing is
	// logged.
	// Who is who, decided once from the same configuration: the operator's
	// name, their accounts (plus the LIDs their own chat has taught before),
	// and — once the bridge says — the linked account KARMAX sends from.
	// Everything that has to know who is speaking asks this.
	who := newIdentity(os.Getenv, operatorChats, s)
	waNames := chatmemory.NewWacli(hostpaths.WacliAPIURL())
	labelSpeaker := speakerLabeller(who, s.SentWhatsApp, waNames.Name)
	if waChannel != nil {
		waChannel.SetIdentity(who)
		waChannel.SetNames(func(jid string) string {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			return waNames.Name(ctx, jid)
		})
	}
	log.Info("operator identity resolved",
		zap.Int("operator_chats", len(operatorChats)),
		zap.Bool("from_whatsapp_target_fallback", operatorFromFallback),
		zap.Bool("operator_named", who.Name() != ""))

	people, err := newPeople(os.Getenv, who, s, log.Named("people"))
	if err == nil && people.Mode() == identity.ModeOn && waChannel != nil {
		err = people.CheckWhatsApp()
	}
	if err != nil {
		if errors.Is(err, identity.ErrNoOperator) || errors.Is(err, identity.ErrNoWhatsAppID) {
			tellSetup(s, waAgentID, setupNotice{key: "operator-setup:on-refused", title: "KARMAX did not start", body: err.Error()})
		}
		return nil, err
	}
	chatsOn := operatorChatsByChannel(cfg.Comms.Channels, operatorChats)
	if len(chatsOn) == 0 && people.Mode() != identity.ModeOn {
		log.Warn("no operator chat is configured, so KARMAX takes commands from nobody but the app; " +
			"set WHATSAPP_OPERATOR_CHATS to your own number, or operator_chats in another channel's settings")
	}
	if waChannel != nil && waWebhookSecret == "" && (len(operatorChats) > 0 || operatorLinkedOn(cfg.Comms.Channels, people)[waChannel.ID()]) {
		log.Warn("WHATSAPP_WEBHOOK_SECRET is not set, so anybody who can reach the WhatsApp webhook could write as you; " +
			"until it is set, to the wacli webhook's --secret, no WhatsApp message is taken for the operator's")
	}
	// What is meant for the operator goes to this chat, or nowhere.
	operatorChat := operatorChatOf(operatorChats, waTarget)
	if operatorChat == "" && len(operatorChats) > 0 {
		log.Warn("none of WHATSAPP_OPERATOR_CHATS is known to be a private chat, so what is meant for the operator alone " +
			"is not sent on WhatsApp; add your own number")
	}
	for _, a := range learnedAliases(s, operatorChats) {
		log.Info("identity: a WhatsApp id learned as the operator's, not configured; if it is not yours, run "+
			"`karmax people forget-alias "+a.ID+"` and restart", zap.String("learned_from", a.From))
	}
	// Now that the channel exists, the dry run has somewhere to send a draft.
	socialLimit.Preview = socialPreview(commsMgr, operatorChat, log)

	// Act-and-inform: messages KARMAX sends to people OTHER than the operator
	// don't need approval, but the operator is shown every one via an app push.
	// Replies to the operator's own chats are skipped (they see those directly).
	for _, chat := range operatorChats {
		commsMgr.RegisterOperatorTarget(chat)
	}
	commsMgr.SetOperatorAccounts(who.IsOperator)
	setAlertChats(commsMgr, operatorChats, waTarget)
	for _, on := range chatsOn {
		if on.kind != "whatsapp" {
			commsMgr.SetOperatorChats(on.channel, on.chats)
		}
	}
	alertNotices := setNamedAlertChats(commsMgr, cfg.Comms.Channels, log)
	commsMgr.SetProactiveNotifier(func(target, content string) {
		body := content
		if len(body) > 240 {
			body = body[:240] + "…"
		}
		builtin.PushAppNotification(s, waAgentID, "update", "Sent to "+target, body)
	})

	voiceReg := voice.NewRegistry()
	toolReg := tools.NewRegistry()
	registerBuiltinTools(toolReg)

	// Before the tools: a tool the Broker will refuse is worse than no tool,
	// because the agent offers it and then fails at the point of use.
	connHost.ReconcileGrants()

	// Enabled connectors contribute tools indistinguishable from the built-ins.
	for _, t := range connHost.Tools() {
		toolReg.Register(t)
	}

	// Register new builtin tools
	// Registered before the agents are built, because an agent binds its
	// toolset at construction. The runtime they need does not exist yet, so
	// they hold a reference that is filled in below.
	harnessRT := &harnessRef{}
	toolReg.Register(&harnessSendTool{ref: harnessRT})
	toolReg.Register(&harnessListTool{ref: harnessRT})
	toolReg.Register(&harnessCloseTool{ref: harnessRT})
	toolReg.Register(&harnessStopTool{ref: harnessRT})
	toolReg.Register(&harnessShowTool{ref: harnessRT})
	toolReg.Register(&harnessModelTool{ref: harnessRT})
	toolReg.Register(&harnessTranscriptTool{ref: harnessRT})
	toolReg.Register(&harnessPruneTool{ref: harnessRT})
	// What his own Claude Code sessions know, for answering someone.
	toolReg.Register(sessionsConsultTool(cfg, harnessRT))
	// The machines KARMAX may use, probed by the resource-monitor loop.
	resMon := newResourceMonitor(cfg.Resources)
	toolReg.Register(&resourcesStatusTool{mon: resMon})
	// Where the operator's phone last said it was, from the paired app.
	if src := whereabouts(s); src != nil {
		toolReg.Register(&agent.WhereaboutsTool{Source: src})
	}
	// Work the orchestrator hands to itself, and keeps until it is done.
	toolReg.Register(&taskCreateTool{ref: harnessRT, agentID: agentIDOf(cfg)})
	toolReg.Register(&taskListTool{ref: harnessRT})
	toolReg.Register(&taskUpdateTool{ref: harnessRT})

	// apiBrowserToken/apiBaseURL are minted here — before either
	// ClaudeCodeTool registration in this function needs them — and threaded
	// through to the API server itself further down, when cfg.API.Enabled.
	// See the KarmaxRuntime field doc above for what this is for.
	var apiBrowserToken, apiWorkerToken, apiBaseURL string
	if cfg.API.Enabled {
		for _, token := range []*string{&apiBrowserToken, &apiWorkerToken} {
			raw := make([]byte, 32)
			if _, err := rand.Read(raw); err != nil {
				return nil, fmt.Errorf("mint a session's API token: %w", err)
			}
			*token = base64.RawURLEncoding.EncodeToString(raw)
		}
		apiBaseURL = fmt.Sprintf("http://localhost:%d", cfg.API.Port)
		toolReg.Register(&builtin.ShellTool{SessionEnv: func(from memory.Source) []string {
			return apiEnv(apiBaseURL, sessiontoken.ForSource(apiWorkerToken, from))
		}})
	}

	// One browser for the whole instance: the window the operator signs into is
	// the window the harness attaches to.
	browserSession := browser.Shared(cfg.Karmax.DataDir)
	toolReg.Register(&builtin.ClaudeCodeTool{Store: s, AgentID: "", Browser: browserSession,
		DataDir: cfg.Karmax.DataDir, EngineAPIURL: apiBaseURL, EngineBrowserToken: apiBrowserToken})
	toolReg.Register(&builtin.BrowserTool{Session: browserSession})
	toolReg.Register(&builtin.SubagentTool{Store: s, AgentID: "", Registry: toolReg})
	// Wired after construction: the runner belongs to the runtime, which does
	// not exist yet here. See the assignment further down.
	recipeTool := &builtin.RecipeTool{}
	toolReg.Register(recipeTool)
	// Registered through the Google Workspace connector rather than here — see
	// the registration above. GogTool remains as the thing that actually runs
	// gog, because it owns the flag defaults and the exit-code reasons, and
	// gog_schema.go resolves the binary through it.
	toolReg.Register(&builtin.GogSchemaTool{Path: hostpaths.Gog()})
	toolReg.Register(&builtin.SelfRemindTool{Clock: clk, AgentID: ""})
	toolReg.Register(&builtin.CapabilitiesTool{Registry: toolReg, Store: s, AgentID: ""})
	toolReg.Register(&builtin.ToolSearchTool{Registry: toolReg})
	toolReg.Register(&builtin.VoiceCallTool{Voice: voiceReg})
	viewStore, err := views.Open(filepath.Join(cfg.Karmax.DataDir, "views"))
	if err != nil {
		// The rest of KARMAX does not need them; the tools and the routes say so.
		log.Error("views are off: their folder cannot be opened", zap.Error(err))
	}
	toolReg.Register(&builtin.ViewsListTool{Store: viewStore})
	toolReg.Register(&builtin.ViewsGetTool{Store: viewStore})
	toolReg.Register(&builtin.ViewsSaveTool{Store: viewStore})
	toolReg.Register(&builtin.ViewsRemoveTool{Store: viewStore})
	toolReg.Register(&builtin.CostTool{Store: s, BudgetUSDPerMonth: cfg.Karmax.BudgetUSDPerMonth})
	toolReg.Register(&builtin.CommsSendTool{
		SendFunc:         commsMgr.Send,
		SendContext:      commsMgr.SendContext,
		SendAgain:        commsMgr.SendAgain,
		DefaultChannelID: commsMgr.DefaultChannelID,
		KnownChannelID:   commsMgr.HasChannel,
		SentToDefault:    commsMgr.SentToDefault,
		HeardFromSince:   s.HeardFromSince,
	})
	// WhatsApp comes from wacli itself.
	//
	// It publishes its capabilities as karma tools — 29 of them, covering
	// messages, chats, contacts, calls, triggers, webhooks and media — so
	// KARMAX adopts them rather than hand-writing a wrapper per API call and
	// falling behind the moment wacli gains a feature. Four hand-written ones
	// were deleted to make room; wacli's are a superset.
	//
	// They go through the same registry as everything else, so the agent gets
	// them, a WASM workflow reaches them through the generic `tool` host
	// function, and the Broker gates them by name — none of which needed
	// changing, because tools were already the currency.
	//
	// Every message they return says who wrote it — the operator, KARMAX, or
	// someone else — from the account, so no reader of a thread has to work
	// that out from bare ids. Labelled after the guard, which recognises the
	// tools it wraps by type.
	waTools := builtin.AttributeSpeakers(builtin.GuardUntrusted(
		builtin.FromGoFunctionTools(wacli.All(wacli.New(hostpaths.WacliAPIURL()))),
		"WhatsApp, written by whoever sent it"), labelSpeaker)
	// A reply to another person goes through the channel, so it is paced and
	// kept in order with every other send to that chat.
	if waChannel != nil {
		waTools = builtin.RouteWhatsAppSend(waTools, waChannel)
	}
	for _, t := range waTools {
		toolReg.Register(t)
	}
	// KARMAX's own policy on top of wacli's facts: which of the watched chats
	// are third parties rather than the operator's own. wacli knows the
	// webhooks; the subtraction is ours.
	toolReg.Register(&builtin.WhatsAppMonitoredTool{Watch: s})
	toolReg.Register(&builtin.WhatsAppViewMediaTool{WacliPath: waCLIPath, Store: s, AgentID: waAgentID,
		EngineAPIURL: apiBaseURL, EngineBrowserToken: apiBrowserToken})
	// The memory model and the loop host each built one of these privately, so
	// the agent that actually talks to the operator was the only caller without
	// a way to read a chat — it had forty-six wacli tools it was never given and
	// a config asking for a name nobody had registered.
	toolReg.Register(&builtin.WhatsAppReadTool{WacliPath: waCLIPath, Store: s, Label: labelSpeaker})
	var waMonitorTool *builtin.WhatsAppMonitorTool
	if cfg.Webhooks.Enabled {
		waMonitorTool = &builtin.WhatsAppMonitorTool{
			WacliPath:  waCLIPath,
			WebhookURL: fmt.Sprintf("http://127.0.0.1:%d/comms/whatsapp", cfg.Webhooks.Port),
			Secret:     waWebhookSecret,
			Protected:  operatorChats,
			Watch:      s,
		}
		toolReg.Register(waMonitorTool)

		// Webhook health: enforce the single-secured-webhook invariant on a timer
		// AND at startup. A stray/secret-less webhook (e.g. added out-of-band via
		// the raw wacli tool) 401s on every delivery, silently dropping that
		// contact's messages — this collapses the set back to one secured webhook.
		loopkit.Register(loopkit.Loop{
			Name:        "webhook-health",
			Description: "Every 15m verifies the wacli→KARMAX webhook is a single webhook carrying the HMAC secret; reconciles stray/secret-less webhooks so no contact's messages are silently dropped (401).",
			Schedule:    loopkit.Every("15m"),
			Run: func(ctx context.Context, k loopkit.Kit) error {
				changed, n, err := waMonitorTool.Reconcile(ctx)
				if err != nil {
					k.Logf("webhook-health: reconcile failed: %v", err)
					return nil
				}
				if changed {
					k.Logf("webhook-health: reconciled %d fragmented/insecure webhook(s) into one secured webhook", n)
				}
				return nil
			},
		})
	}
	// Only expose notify.push (ntfy) to the agent when a topic is actually
	// configured — otherwise the tool can only ever fail, so we don't offer it.
	if ntfyTopic := os.Getenv("NTFY_TOPIC"); ntfyTopic != "" {
		toolReg.Register(&builtin.NtfyPushTool{Server: os.Getenv("NTFY_SERVER"), Topic: ntfyTopic})
	}
	toolReg.Register(&builtin.AppPushTool{Store: s})
	// People of the fleet other than the operator are fleetd's to reach.
	if u, tok := os.Getenv("FLEET_URL"), os.Getenv("FLEET_TOKEN"); u != "" && tok != "" {
		toolReg.Register(&builtin.AppNotifyTool{URL: u, Token: tok})
	}
	// The tool enforces the operating policy: under act-then-report it is for
	// the hard floor only.
	operating := policy.New(cfg.Policy)
	if bad := operating.Unread(); len(bad) > 0 {
		log.Warn("policy: could not read these settings; their defaults apply", zap.Strings("settings", bad))
	}
	toolReg.Register(&builtin.ProposeTool{Store: s, Policy: &operating})
	// Its sender is installed once the operator's channel is known, below.
	attn := attention.New(s, operating, nil, log.Named("attention"))
	brainW := newBrainWatch(s, operatorWhatsAppConfirmed(waChannel, operatorChat), func(kind, title, body string) {
		builtin.PushAppNotificationQuiet(s, waAgentID, kind, title, body)
	}, log.Named("brain"))
	toolReg.Register(&builtin.CalendarAddTool{Store: s})
	toolReg.Register(&builtin.ReminderAddTool{Store: s})
	toolReg.Register(&builtin.ContactAddTool{Store: s})
	toolReg.Register(&builtin.ContactUpdateTool{Store: s})

	// The scheduler (and its tool) must exist BEFORE agents resolve their tool
	// lists — registering scheduler.add afterwards silently dropped it from
	// every agent's toolset.
	sched := scheduler.New(s, b, log)
	toolReg.Register(&builtin.SchedulerTool{Scheduler: sched, Clock: clk, AgentID: ""})
	// What the operator has been building. KARMAX has recorded every delegated
	// engineering task since the first one; nothing could read them back.
	toolReg.Register(&builtin.ActivityTool{Store: s, AgentID: ""})
	// Registers a long-running background job as a tracked task before a turn
	// hands the work to a detached process — see longrun.go. task.start opens
	// the row, task.progress is the detached process's write-and-control-
	// signal, task.status is the pause button (and a plain read/list).
	toolReg.Register(&builtin.TaskStartTool{Store: s, AgentID: ""})
	toolReg.Register(&builtin.TaskProgressTool{Store: s})
	toolReg.Register(&builtin.TaskStatusTool{Store: s})

	memFactory := memory.NewFactory(filepath.Join(dataDir, "memory"), s, log)
	forbidden.attach(memFactory)
	if holdScopes(memFactory, chatsOn, people, log) {
		alertNotices = append(alertNotices, noOperatorForScopes)
	}
	memFactory.TellOperator(func(title, body string) { builtin.PushAppNotification(s, "", "alert", title, body) })

	// Long-term memory IS GitLoom when a key is configured. Without one KARMAX
	// stays entirely local, which is the self-hosted default and what an
	// open-source user gets with no account.
	var conversations *agent.Conversations
	if glCfg, ok := memory.GitLoomConfigFromEnv(defaultNamespace(cfg)); ok {
		memFactory.UseGitLoom(glCfg)
		// The same store also holds the operator's conversations with KARMAX,
		// which is what turns "what did we decide about Contoso" from something
		// the agent had to remember to write down into something it can read
		// back from what was actually said.
		model := ""
		if len(cfg.Agents) > 0 {
			model = cfg.Agents[0].Model
		}
		conversations = agent.NewConversations(agent.ConversationsConfig{
			APIKey: glCfg.APIKey, BaseURL: glCfg.BaseURL,
			Namespace: glCfg.Namespace, Model: model,
		}, log)
	} else {
		log.Info("memory: GitLoom not configured; long-term memory stays in the local database")
	}

	// Memory upkeep (the forgetting curve: TTL pruning + capacity cap) is a
	// regular loop — visible, disableable, and manually triggerable — not a
	// hidden goroutine. It needs the memory managers, so the runtime registers
	// it here rather than the marketplace hosting it.
	// Integration health, on a timer.
	//
	// A dead credential is otherwise found by whatever depended on it failing —
	// an expired Google token surfaced as a loop erroring at 4am, which is both
	// the worst time and the least informative place to learn it. Checked here
	// so `karmax integrations` and the app can say so first.
	loopkit.Register(loopkit.Loop{
		Name: "integration-health",
		Description: "Checks every connected integration's credentials against the provider, " +
			"so an expired token is visible before something depends on it.",
		Schedule: loopkit.Every("30m"),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			var broken []string
			for _, st := range integrationReg.CheckAll(ctx) {
				if st.Configured && !st.Healthy {
					broken = append(broken, st.ID+" ("+st.Error+")")
				}
			}
			if len(broken) > 0 {
				k.Logf("integration-health: %d not working — %s",
					len(broken), strings.Join(broken, "; "))
			}
			return nil
		},
	})

	// Short-term memory upkeep: drop KV entries whose TTL has passed. Reads
	// already hide expired rows, so this only keeps the table from growing.
	loopkit.Register(loopkit.Loop{
		Name:        "shortmem-sweep",
		Description: "Hourly sweep of expired short-term (KV) memories written by loops — the scratch store's garbage collector.",
		Schedule:    loopkit.Every("1h"),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			n, err := s.KVPurgeExpired()
			if err != nil {
				return err
			}
			if n > 0 {
				k.Logf("shortmem-sweep: purged %d expired short-term memories", n)
			}
			return nil
		},
	})

	loopkit.Register(loopkit.Loop{
		Name:        "memory-maintenance",
		Description: "Hourly forgetting pass over every memory namespace: prunes TTL-expired facts and enforces the capacity cap (least-valuable, non-pinned entries go first).",
		Schedule:    loopkit.Every("1h"),
		Run: func(ctx context.Context, k loopkit.Kit) error {
			removed := 0
			for _, m := range memFactory.Managers() {
				removed += m.Maintain()
			}
			if removed > 0 {
				k.Logf("memory-maintenance: forgot %d entries", removed)
			}
			return nil
		},
	})

	// Staleness review: the "is this still relevant?" check-ins that keep memory
	// current. Aggressive cadence, but capped + latched so it never spams. Needs
	// the store + the agent's model + the WhatsApp channel, so it's a runtime
	// loop like memory-maintenance.
	var googleSrc *googleSources
	var listenHooked []*listenHook
	memorySynced := newMemorySync()
	if len(cfg.Agents) > 0 {
		a0 := cfg.Agents[0]
		ns := a0.Memory.Namespace
		if ns == "" {
			ns = a0.ID
		}
		var fbs []karmahelper.FallbackModel
		for _, fb := range a0.FallbackModels {
			fbs = append(fbs, karmahelper.FallbackModel{Provider: fb.Provider, Model: fb.Model})
		}
		provider, model := a0.SummaryModel.Provider, a0.SummaryModel.Model
		if provider == "" {
			provider = a0.Provider
		}
		if model == "" {
			model = a0.Model
		}
		waChannelID, _ := commsMgr.FindChannelIDByType("whatsapp")
		reviewer := review.New(review.Config{
			Namespace: ns, AgentID: waAgentID, Provider: provider, Model: model, Fallbacks: fbs,
			WAChannelID: waChannelID, WATarget: waTarget, SendFunc: func(c, t, m string) error { return commsMgr.SendFrom(comms.ProducerLoop, c, t, m) },
			// Unanswered questions expire (default a week), so they cannot
			// hold the open-question cap and stop the loop asking.
			ExpireAfter: reviewExpireAfter(os.Getenv),
			// Answered by a warm session when one is available; the metered
			// path stays as the fallback and is used whenever it is not.
			Ask: func(ctx context.Context, key, prompt string) (string, bool) {
				// Late-bound: review is built before the runtime exists.
				return harnessRT.get().harnessAnswer(ctx, key, prompt)
			},
		}, s, memFactory.For(waAgentID, ns), log)
		loopkit.Register(loopkit.Loop{
			Name:        "memory-review",
			Description: "Finds stale, time-sensitive memories & reminders and asks the operator (app + WhatsApp) if each is still relevant — once per item, capped so it never spams.",
			Schedule:    loopkit.Every("45m"),
			Run: func(ctx context.Context, k loopkit.Kit) error {
				return reviewer.Tick(ctx)
			},
		})

		// Memory consolidation: an LLM merges duplicate / near-duplicate /
		// superseded entries within a category into one canonical fact. This is
		// the "keep memory clean as it grows" pass — stronger than the
		// write-time Jaccard dedup. Uses the memory model (strong reasoning);
		// one category per tick so each run stays cheap.
		mergeProvider, mergeModel := a0.MemoryModel.Provider, a0.MemoryModel.Model
		if mergeProvider == "" {
			mergeProvider = a0.Provider
		}
		if mergeModel == "" {
			mergeModel = a0.Model
		}
		merger := memmerge.New(memmerge.Config{
			Namespace: ns, Provider: mergeProvider, Model: mergeModel, Fallbacks: fbs,
			Sweep: switches.Level("KARMAX_MEMORY_MERGE_SWEEP"), MaxCalls: switches.Number("KARMAX_MEMORY_MERGE_CALLS"),
			Ask: func(ctx context.Context, key, prompt string) (string, bool) {
				return harnessRT.get().harnessAnswer(ctx, key, prompt)
			},
		}, s, memFactory.For(a0.ID, ns), log)
		loopkit.Register(loopkit.Loop{
			Name:        "memory-merge",
			Description: "Every few hours an LLM consolidates duplicate / near-duplicate / superseded memories in the largest category into a single canonical fact, keeping memory clean as it grows.",
			Schedule:    loopkit.Every("3h"),
			Run: func(ctx context.Context, k loopkit.Kit) error {
				n, err := merger.Tick(ctx)
				if err != nil {
					return err
				}
				if n > 0 {
					k.Logf("memory-merge: consolidated %d entries", n)
				}
				return nil
			},
		})

		// Chat services → memory: every conversation's new messages, the
		// operator's own included, set beside what memory already holds,
		// become facts added, corrected or retired — one loop per service,
		// over the same syncer. A chat never read before starts at the loop's
		// _SINCE, which is how the same loop backfills history. See
		// chatmemoryhost.go and internal/chatmemory.
		home, _ := os.UserHomeDir()
		chatMem := chatMemoryDeps{Store: s, Memory: memFactory.For(a0.ID, ns), Getenv: os.Getenv,
			Home: filepath.Join(home, ".karmax"), Log: log, Covered: memorySynced,
			Extract: newAPIExtract(a0.ExtractModel, os.Getenv).orElse(func(ctx context.Context, key, prompt string) (string, error) {
				return harnessRT.get().harnessExtract(ctx, key, prompt)
			}, log)}
		// The configured accounts, and the directory's answer, which includes
		// the LIDs it has learned.
		operatorIs := func(c *chatmemory.Config) { c.OperatorIDs, c.IsOperator = operatorChats, who.IsOperator }
		chatMem.Revisions = startRevisions(commsMgr, s, log) // edits and deletions → memory; see revisehost.go
		waMemory.start(chatMem, waNames, operatorIs,
			func(c chatmemory.Chat, text string, at time.Time) bool { return s.SentWhatsApp(c.ID, text, at) })
		// The operator's other WhatsApp accounts, which KARMAX reads into
		// memory and never speaks through. See listenaccounts.go.
		_, listenHooked = startListenAccounts(chatMem, waNames, hostpaths.WacliAPIURL(), operatorIs, listenHooks{
			Base: localWebhookBase(cfg.Webhooks.Host, cfg.Webhooks.Port),
			Run: func(loop string) {
				if rt := harnessRT.get(); rt != nil {
					_, _ = rt.RunLoopByName(loop)
				}
			}})

		// Google Calendar and Chat: every signed-in account's events to the
		// primary agent, and the actions to answer them. See googlesource.go.
		googleSrc = startGoogleSources(s, b, toolReg, integrationReg, a0.ID, log)
		chatMem.Revisions.google(googleSrc)
		// Google Chat → memory, through the same logins. While it runs, Chat
		// events are acted on but not filed again (sources.MemorySync).
		gchatMemory.start(chatMem, googleSrc.chatMemorySource(log), nil, gchatSentAs(s))

		// AWS: every usable profile's CloudWatch alarms and spend, as events
		// to the primary agent. KARMAX_SOURCE_AWS=off turns it off. See
		// awssource.go and internal/sources/aws.
		registerAWSSource(os.Getenv, home, s, b, a0.ID, toolReg, log)

		// GitHub → events, and acting as the right login: every account gh
		// is logged in to. Before the agents bind their tools. See
		// githubsource.go; KARMAX_SOURCE_GITHUB=off stops the polling.
		registerGitHubSource(os.Getenv, s, b, toolReg, integrationReg, a0.ID, log)

		// Every registered tool that sends as the operator records through
		// the one recorder (sentas.go), so its sends are told after.
		toolReg.GiveSentRecorder(recordSentAs(s, a0.ID))

		// Brain monitor: the ping that keeps brainWatch (brainmonitor.go) fed
		// when nothing else talks to the harness, on the cheapest kind and its
		// own key. Real turns reach the watch through the supervisor's OnTurn.
		// The alert is fixed text, confirmed by WhatsApp's message id; the
		// account refusing turns (an open breaker) counts as an outage.
		loopkit.Register(loopkit.Loop{
			Name:        "brain-monitor",
			Description: "Watches every turn of the harness (the agent's real brain) and pings it on the cheapest tier every few minutes. When turns keep failing — errors, timeouts, the account refusing them — it tells you once on WhatsApp, with the reason, and once more when it answers again.",
			Schedule:    loopkit.Every("10m"),
			Run: func(ctx context.Context, k loopkit.Kit) error {
				h := harnessRT.get()
				if h == nil || h.harness == nil {
					return nil // harness disabled: nothing to monitor
				}
				pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				brainW.probe(pctx, h.harness)
				brainW.flush(ctx) // an alert that did not go out is sent again
				return nil
			},
		})
	}

	agentReg := agent.NewRegistry(b, s, log)
	brainW.covered = func() bool {
		return slices.ContainsFunc(agentReg.List(), (*agent.Agent).OutageTold)
	}
	brainW.onBack = func() {
		for _, a := range agentReg.List() {
			a.ModelBack()
		}
	}

	for _, agentCfg := range cfg.Agents {
		def := configToAgentDef(agentCfg)

		var mem *memory.Manager
		if def.Memory.Enabled {
			mem = memFactory.For(def.ID, def.Memory.Namespace)
		} else {
			mem = memFactory.For(def.ID, def.ID)
		}

		agentTools, unresolved := toolReg.ResolveForAgent(def.Tools)
		// Agent-scoped tools (memory.*, comms.escalate, profile.update) are
		// injected per-agent in initModels, so they are expected to be absent
		// from the global registry. Only warn about genuinely unknown names,
		// and never drop the tools that did resolve.
		var unknownTools []string
		for _, name := range unresolved {
			if !tools.IsAgentScoped(name) {
				unknownTools = append(unknownTools, name)
			}
		}
		if len(unknownTools) > 0 {
			log.Warn("agent lists unknown tools (skipped)", zap.String("agent", def.ID), zap.Strings("tools", unknownTools))
			def.UnknownTools = unknownTools
		}

		var mcpTools []tools.Tool
		for _, mcpID := range def.MCPs {
			mt, err := mcpBridge.GetTools(mcpID)
			if err != nil {
				log.Warn("failed to get MCP tools", zap.String("agent", def.ID), zap.String("mcp", mcpID), zap.Error(err))
				continue
			}
			mcpTools = append(mcpTools, mt...)
		}

		a, err := agentReg.Register(def, mem, agentTools, mcpTools)
		if err != nil {
			log.Error("failed to register agent", zap.String("agent", def.ID), zap.Error(err))
			continue
		}

		// Two tiers of memory: the organisation's, shared by every agent,
		// recipe and workflow, and one per person that is only in play while
		// acting for them.
		//
		// Wired whether or not GitLoom is configured — the separation is about
		// who may read what, not about where it is stored.
		a.SetScopes(memory.NewScopes(memFactory, s, def.ID, defaultNamespace(cfg), log))

		// Wire comms send function into the agent
		a.SetCommsSend(commsMgr.Send)
		a.SetCommsSendContext(commsMgr.SendContext)
		a.SetStatusSend(func(channelID, target, content string) error {
			return commsMgr.SendFrom(comms.ProducerStatus, channelID, target, content)
		})
		a.SetCommsEscalate(commsMgr.RequestEscalation)

		for _, on := range chatsOn {
			a.AddOperatorChats(on.channel, on.kind, on.chats)
		}
		a.SetIdentity(who)
		// Nil when GitLoom is not configured, which the agent treats as "do not
		// archive" rather than as an error.
		a.SetConversations(conversations)

		// Inject available comms channel info into the agent for context building
		agentChannels := commsMgr.GetChannelsForAgent(agentCfg.ID)
		var channelInfos []agent.CommsChannelInfo
		for _, ch := range agentChannels {
			channelInfos = append(channelInfos, agent.CommsChannelInfo{
				KarmaxChannelID: ch.ID(),
				Type:            ch.Type(),
				DND:             commsMgr.ChannelDND(ch.ID()),
			})
		}
		a.SetCommsChannels(channelInfos)
	}

	whAddr := fmt.Sprintf("%s:%d", cfg.Webhooks.Host, cfg.Webhooks.Port)
	wh := webhook.New(whAddr, b, s, log)

	// Mount the WhatsApp event endpoint that wacli pushes message events to.
	if waChannel != nil {
		wh.AddHandler(whatsapp.WebhookPath, waChannel.HandleWebhook)
	}
	// Where a listen-only account's daemon says that a message arrived: it
	// makes that account's memory loop read sooner, and nothing else.
	for _, h := range listenHooked {
		wh.AddHandler(h.path, h.ServeHTTP)
	}
	for _, ch := range webhookChannels {
		wh.AddHandler(ch.InboundPath(), ch.HandleInbound)
	}

	// Issue trackers and code hosts are event sources, not conversations: each
	// delivery becomes one normalised tracker.event on the bus for loops to judge.
	// A platform is only mounted when its secret is set, so an unconfigured
	// endpoint doesn't sit there accepting anonymous POSTs.
	for _, t := range []struct {
		src    tracker.Source
		path   string
		secret string
	}{
		{tracker.GitHub, "/hooks/github", os.Getenv("GITHUB_WEBHOOK_SECRET")},
		{tracker.Jira, "/hooks/jira", os.Getenv("JIRA_WEBHOOK_TOKEN")},
		{tracker.YouTrack, "/hooks/youtrack", os.Getenv("YOUTRACK_WEBHOOK_TOKEN")},
	} {
		if t.secret == "" {
			continue
		}
		h := tracker.New(tracker.Config{
			Source:  t.src,
			Secret:  t.secret,
			AgentID: waAgentID,
		}, b, log)
		wh.AddHandler(t.path, h.ServeHTTP)
		log.Info("tracker webhook mounted",
			zap.String("source", string(t.src)), zap.String("path", t.path))
	}

	connHost.MountWebhooks(wh.AddHandler)

	// Operator-defined webhooks, dispatched from a lookup rather than the mux.
	// One handler for all of them is what lets an endpoint be created, edited
	// or deleted from the console and take effect on the next delivery — the
	// mux-registered routes below can only ever be set up at boot.
	webhook.NewCustomDispatcher(s, b, log).Mount(wh.AddHandler)

	wh.SameBodyOnce(cfg.Webhooks.SameBodyOnce)
	for _, route := range cfg.Webhooks.Routes {
		wh.AddRoute(webhook.WebhookRoute{
			Path:            route.Path,
			Method:          route.Method,
			AgentID:         route.AgentID,
			BusEvent:        route.BusEvent,
			Secret:          route.Secret,
			SignatureHeader: route.SignatureHeader,
			Response:        route.Response,
		})
	}

	var apiSrv *api.Server
	if cfg.API.Enabled {
		apiAddr := fmt.Sprintf("%s:%d", cfg.API.Host, cfg.API.Port)
		apiSrv = api.New(apiAddr, cfg.API.Port, os.Getenv("KARMAX_API_TOKEN"), apiBrowserToken, agentReg, s, sched, memFactory, cfg, log)
		apiSrv.SetWorkerToken(apiWorkerToken)
		apiSrv.SetViews(viewStore)
		if err := apiSrv.SetFleetToken(os.Getenv("KARMAX_FLEET_APPROVALS_TOKEN")); err != nil {
			log.Error("a fleetd can neither read nor decide the approvals", zap.Error(err))
		}
	}

	// Wire bus events to agent inboxes (webhooks, scheduled jobs, user-defined,
	// and comms messages). Webhook routes may remap their event to a custom
	// bus_event kind, and agents may declare extra event kinds in
	// triggers.events — subscribe to those too, or they are published and then
	// silently dropped.
	// EventTimerFired is here so the agent can wake ITSELF: self.remind arms a
	// durable timer, and without this the timer fired into the loops subscriber
	// only and the agent never heard about the reminder it set.
	routedKinds := append([]bus.EventKind(nil), agentRoutedKinds...)
	seenKinds := map[bus.EventKind]bool{}
	for _, k := range routedKinds {
		seenKinds[k] = true
	}
	for _, route := range cfg.Webhooks.Routes {
		if k := bus.EventKind(route.BusEvent); route.BusEvent != "" && !seenKinds[k] {
			seenKinds[k] = true
			routedKinds = append(routedKinds, k)
		}
	}
	for _, agentCfg := range cfg.Agents {
		for _, ev := range agentCfg.Triggers.Events {
			if k := bus.EventKind(ev); ev != "" && !seenKinds[k] {
				seenKinds[k] = true
				routedKinds = append(routedKinds, k)
			}
		}
	}
	rt := &KarmaxRuntime{
		cfg:          cfg,
		resources:    resMon,
		log:          log,
		store:        s,
		bus:          b,
		clock:        clk,
		broker:       brk,
		connectors:   connHost,
		recipeLoops:  map[string]*recipes.Recipe{},
		waChannel:    waChannel,
		who:          who,
		labelSpeaker: labelSpeaker,

		people:          people,
		operatorChats:   operatorChats,
		messageOperator: operatorSender(commsMgr, comms.ProducerLoop, operatorChat),
		reportOperator:  operatorSender(commsMgr, comms.ProducerNotice, operatorChat),
		postOperator:    operatorPoster(commsMgr, operatorChat),

		voice:        voiceReg,
		routedKinds:  routedKinds,
		policy:       operating,
		attention:    attn,
		brainWatch:   brainW,
		pending:      newPendingTriggers(),
		startedAt:    startedAt,
		wasmByName:   map[string]*wasmloop.Runner{},
		attributions: newAttributions(),
		memory:       memFactory,
		tools:        toolReg,
		mcpBridge:    mcpBridge,
		agents:       agentReg,
		scheduler:    sched,
		webhooks:     wh,
		comms:        commsMgr,
		api:          apiSrv,

		google:          googleSrc,
		memorySynced:    memorySynced,
		apiBrowserToken: apiBrowserToken,
		apiBaseURL:      apiBaseURL,
		apiWorkerToken:  apiWorkerToken,
	}
	if apiSrv != nil {
	}
	if googleSrc != nil {
		googleSrc.listens = rt.loopListens
	}
	rt.tellOperatorSetup(waAgentID, append(alertNotices,
		operatorNotices(cfg.Comms.Channels, chatsOn, operatorChats, waWebhookSecret, people)...))
	commsMgr.OnSharedAlertChat(func(channel, chat string) {
		tellSetup(rt.store, waAgentID, sharedAlertNotice(channel, chat))
	})
	recipeTool.Run, recipeTool.Test = rt.startRecipe, rt.testRecipe

	// Every model call in the process reports here, so the tracker measures
	// the bill rather than the parts of it somebody remembered to record.
	// Installed once: the meter is package-level in karmahelper because that
	// is the only place a session cannot avoid passing through.
	karmahelper.OnUsage(func(u karmahelper.Usage) {
		if err := s.RecordModelUsage(store.ModelUsage{
			AgentID: u.AgentID, Provider: u.Provider, Model: u.Model, Kind: u.Kind,
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		}); err != nil {
			log.Warn("could not record model usage", zap.Error(err))
		}
	})

	// Installed here rather than where the agents are registered, because it
	// closes over the runtime and the runtime does not exist until now.
	for _, a := range agentReg.List() {
		a.SetLentTools(rt.lentToolsForEvent)
		a.SetPeople(people)
		a.SetScreener(rt.screenEvent)
		a.SetDecider(rt.decide)
		rt.applyOperatingPolicy(a)
		a.SetAccounts(accountsFrom(integrationReg))
		a.SetSituation(rt.situation())
	}

	// The tools were registered before the agents; this is the runtime they
	// were waiting for.
	harnessRT.rt = rt

	// System One. An error here is a misconfiguration worth refusing to start
	// over; a missing key is not, and returns a nil evaluator that passes every
	// event straight through.
	if err = rt.openReflex(); err != nil {
		return nil, err
	}
	if rt.reflex != nil {
		log.Info("reflex screening is on",
			zap.String("model", cfg.Reflex.Model),
			zap.Float64("drop_threshold", rt.reflex.Thresholds().Drop))
	}

	// Pages and digests reach the operator as notices, like a turn's report;
	// without a channel they are kept in the app.
	attn.SetSender(func(text string) error {
		if rt.reportOperator != nil {
			return rt.reportOperator(text)
		}
		builtin.PushAppNotificationQuiet(s, waAgentID, "report", "For your attention", text)
		return nil
	})
	rt.installOperatorMirror(s, waAgentID, rt.messageOperator)
	peopleOn := people.Mode() == identity.ModeOn
	circle.SetGate(peopleOn, func(caller string, c circle.Circle, err error) {
		log.Warn("a model call or a session was refused", zap.String("caller", caller), zap.String("circle", string(c.Kind)), zap.Error(err))
	})
	circle.SetRecheck(recheckDelivery(s, connHost))
	if groups := sharedOperatorChats(chatsOn); peopleOn && len(groups) > 0 {
		log.Warn("a group is listed among the operator's chats: with KARMAX_PEOPLE=on it is answered as a group, "+
			"also when the operator writes there, and gets nothing of the operator's", zap.Int("groups", len(groups)))
	}
	strict, uncut := memoryRules(peopleOn, rt.scopes())
	toolscope.Set(toolscope.Rules{Config: cfg.ForOthers, Memory: uncut, People: peopleOn})
	if apiSrv != nil {
		apiSrv.SetSessionSource(rt.turnSource, strict)
		apiSrv.SetSessionActor(rt.runActor)
		apiSrv.SetSessionTurn(rt.sessionTurn)
		apiSrv.SetSessionShown(rt.sessionShown)
		apiSrv.SetSessionNotes(rt.sessionNotes)
		apiSrv.SetSessionCircle(rt.sessionCircle)
		apiSrv.SetOnPaired(rt.tellPaired)
	}

	// Event sources: each polls its accounts and publishes what happened as a
	// webhook.fired event, and stays off — saying what to run — until its
	// credentials exist. See internal/sources.
	rt.registerSlackSource(integrationReg)
	rt.registerPostHogSource(integrationReg)

	// The machines KARMAX may use, and the watch on its own disk.
	rt.registerResources()

	return rt, nil
}

// agentRoutedKinds reach agent inboxes whatever the config adds.
var agentRoutedKinds = []bus.EventKind{bus.EventWebhookFired, bus.EventScheduledJob, bus.EventUserDefined,
	bus.EventCommsMessage, bus.EventDelegationDone, bus.EventTimerFired}

func (rt *KarmaxRuntime) Start(ctx context.Context) error {
	rt.printBanner()

	// Started before anything can ask for a session, and it reaps the previous
	// process's orphans on the way up.
	rt.harness = rt.startHarness()
	rt.circles = rt.newCircleHost(rt.harness, rt.harnessRoot(), rt.cfg.Harness.Circles, rt.people != nil && rt.people.Mode() == identity.ModeOn)
	// Which account the bridge is linked to — KARMAX's own sends and the
	// operator typing on it. Asked in the background; the session brief is
	// rewritten when it answers.
	rt.learnLinkedAccount(ctx, hostpaths.WacliAPIURL())
	// Before anything can open a model session: every claude-code session
	// runs on the harness, and one opened before this would find no path.
	rt.wireClaudeCodeInference()
	if rt.harness != nil {
		rt.startHarnessReaper(ctx)
		// Brains are wired AFTER agents start, further down. An agent's API
		// session — the harness's fallback — does not exist until StartAll
		// runs initModels, and capturing it here captures nil.
	}

	rt.holdParked()
	rt.clock.Start(ctx)
	rt.connectors.StartPollers(ctx)
	// Keep the console's health column true without anyone clicking. A status
	// nobody has established is not a status, and one that resets on every
	// restart is worse — it teaches people the column means nothing.
	rt.connectors.StartProbing(ctx)
	rt.startJev(ctx)
	rt.startSelfcare(ctx) // before the recipes, whose versions it keeps
	rt.startRecipes(ctx)
	rt.startMemory(ctx, rt.memoryDecider()) // off unless switched on (memoryhost.go)
	// The agents' router starts once they run (startRouting); what comes
	// meanwhile waits in the log for it.
	rt.bus.Reserve(bus.SubAgentRouter)
	rt.startCriticalAlertLoop(ctx)
	rt.startAttentionSweep(ctx)
	rt.startCallArchive(ctx)
	rt.startDeadLetterAlerts()

	// Runs parked on an event: this daemon is answerable for them and would
	// otherwise silently drop them on restart.
	rt.startWaiters(ctx)

	if err := rt.mcpBridge.StartAll(ctx); err != nil {
		rt.log.Error("MCP bridge start error", zap.Error(err))
		rt.publishCritical("", "MCP bridge start error", map[string]any{"error": err.Error()})
	}

	// Operator asks: off until opsask.enabled; set before comms and the API start.
	if oc := rt.cfg.OpsAsk; oc.Enabled {
		if targets, err := opsask.TargetsFromChannels(rt.cfg.Comms.Channels); err != nil {
			rt.publishCritical("", "operator asks are off: "+err.Error(), nil)
		} else {
			asks := opsask.New(rt.store, rt.comms, opsask.Config{Targets: targets, CallbackHosts: oc.AllowedCallbackHosts()}, rt.log.Named("opsask"))
			rt.comms.SetInterceptor(asks.HandleInbound)
			go asks.Run(ctx)
			if rt.api != nil {
				rt.api.SetAsks(asks)
			}
		}
	}

	rt.startPeopleAsks(ctx)

	if err := rt.comms.StartAll(ctx); err != nil {
		rt.log.Error("comms start error", zap.Error(err))
		rt.publishCritical("", "comms start error", map[string]any{"error": err.Error()})
	}

	if err := rt.scheduler.Start(ctx); err != nil {
		rt.log.Error("scheduler start error", zap.Error(err))
		rt.publishCritical("", "scheduler start error", map[string]any{"error": err.Error()})
	}

	// Mounted once agents exist, because the relay answers as one of them.
	if rt.webhooks != nil {
		if a, ok := rt.agents.Get(rt.voiceAgentID()); ok {
			rt.mountVoice(rt.webhooks, a)
		}
	}

	for _, id := range rt.cfg.AutoStarted {
		rt.log.Info("agent has no triggers.run_on_start but a comms channel or webhook route delivers to it; starting it so messages are not dead-lettered",
			zap.String("agent", id))
	}
	rt.circlesBeforeLanes()
	rt.startAgents(ctx, func() {
		rt.startHowtos(ctx)

		// Owned work is driven forward on its own clock, not by whoever happens to
		// send the next message.
		rt.startTaskRunner(ctx)
		rt.tellNoLogin()
		rt.startParked(ctx)
		rt.startOneShots(ctx)
	}, func() {
		// Now that every agent has its API session, the harness can be given one
		// to fall back to. Wired before this point, the fallback is nil and a
		// declined turn — a tripped breaker, an exhausted window, expired auth —
		// returns an error instead of an answer, which is a silent agent.
		if rt.harness != nil {
			rt.wireHarnessBrains()
		}
		// A request a turn cannot finish continues as a task (requests.go). Only
		// with a harness to work tasks; without one, requests run as before.
		if owner := rt.requestOwner(); owner != nil {
			for _, a := range rt.agents.List() {
				a.SetTaskOwner(owner)
			}
		}
	})

	// Start health checks for all agents
	for _, a := range rt.agents.List() {
		a.StartHealthCheck(ctx)
	}

	// Register scheduler triggers from agent definitions. Stable IDs prevent
	// duplicate jobs from accumulating in the store across restarts.
	for _, agentCfg := range rt.cfg.Agents {
		for i, sched := range agentCfg.Triggers.Schedules {
			rt.scheduler.AddJob(scheduler.ScheduledJob{
				ID:      fmt.Sprintf("agent:%s:sched:%d", agentCfg.ID, i),
				Name:    fmt.Sprintf("%s-trigger", agentCfg.ID),
				Cron:    sched.Cron,
				AgentID: agentCfg.ID,
				Payload: sched.Payload,
				Enabled: true,
			})
		}
	}

	// Register declarative loops: each fires its prompt to the target agent.
	for _, loop := range rt.cfg.Loops {
		if loop.Enabled != nil && !*loop.Enabled || rt.reservedLoop(loop.Name) {
			continue
		}
		payload := map[string]any{
			"loop":   loop.Name,
			"prompt": loop.Prompt,
		}
		if loop.Harness != "" {
			payload["harness"] = loop.Harness
		}
		for k, v := range loop.Payload {
			if k == "loop" || k == "prompt" || k == "harness" {
				continue
			}
			payload[k] = v
		}
		if err := rt.scheduler.AddJob(scheduler.ScheduledJob{
			ID:      "loop:" + loop.Name,
			Name:    "loop:" + loop.Name,
			Cron:    loop.Cron,
			AgentID: loop.Agent,
			Payload: payload,
			Enabled: true,
		}); err != nil {
			rt.log.Error("failed to register loop", zap.String("loop", loop.Name), zap.Error(err))
		}
	}

	// Loops authored via the public loopkit SDK (third-party + installed).
	rt.startLoopkitLoops(ctx)

	// Drop persisted scheduler jobs for loops that no longer exist or are
	// disabled, so stale entries don't reload and fire as duplicates.
	rt.pruneStaleLoopJobs()

	// Dispatches retries for loops that failed, including ones that failed
	// before the last restart. This is what makes a failed run survive the
	// process rather than dying with the goroutine that logged it.
	go rt.retryWorker(ctx)

	// One out-of-band model path for EVERY karmahelper session in the process —
	// the agent, the summariser, the memory merger, the loops. Installed here
	// because karmahelper must not know about the harness; it only knows there
	// is a last resort. Without this the configured "fallback models" are not
	// redundancy at all: they share one base URL and die with one process.
	karmahelper.SetTransportFallback(rt.transportFallback)

	// Let the API run any loop on demand (manual trigger) and report the live
	// loop list (the daemon's truth — includes runtime-registered loops).
	if rt.api != nil {
		rt.api.SetRunLoop(rt.RunLoopByName)
		rt.api.SetChatTurn(rt.chatTurn)
		rt.api.SetChatCommand(rt.chatCommand)
		rt.api.SetLoopHealth(func() (any, error) { return rt.LoopHealthReport() })
		rt.api.SetSystemHealth(func() (any, error) { return rt.SystemHealthReport() })
		// listLoopInfos (loopinfo.go) covers every tier, including disabled
		// ones — this used to only walk rt.loopkitLoops, which misses the
		// recipe and prompt tiers entirely and drops anything disabled.
		rt.api.SetListLoops(rt.listLoopInfos)
		rt.api.SetLoopsChanged(rt.ReapplyRecipes)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	if rt.cfg.Webhooks.Enabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := rt.webhooks.Start(ctx); err != nil {
				errCh <- fmt.Errorf("webhook server: %w", err)
			}
		}()
	}

	if rt.api != nil {
		if err := rt.api.ResumeApprovals(); err != nil {
			rt.log.Error("could not go on with what was approved before the restart", zap.Error(err))
		}
		if rt.mirror != nil {
			go rt.mirror.showAgainAfterStart(ctx)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := rt.api.Start(ctx); err != nil {
				errCh <- fmt.Errorf("api server: %w", err)
			}
		}()
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case err := <-errCh:
				if err == nil {
					continue
				}
				rt.log.Error("runtime component failed", zap.Error(err))
				rt.publishCritical("", "runtime component failed", map[string]any{"error": err.Error()})
			}
		}
	}()

	<-ctx.Done()
	rt.log.Info("shutting down...")

	rt.agents.StopAll()
	rt.scheduler.Stop()
	rt.comms.StopAll()
	rt.mcpBridge.StopAll()
	rt.memory.StopAll()
	rt.webhooks.Stop()
	if rt.api != nil {
		rt.api.Stop()
	}
	rt.closeWasmLoops(context.Background())
	rt.jev.Close()
	rt.store.Close()

	wg.Wait()
	return nil
}

// transportFallback asks a one-off Claude Code run what no provider answered.
func (rt *KarmaxRuntime) transportFallback(c context.Context, prompt string) (string, error) {
	tool := &builtin.ClaudeCodeTool{Store: rt.store, AgentID: rt.loopDefaultAgent,
		MemoryMgr:    rt.memory.For(rt.loopDefaultAgent, rt.loopNamespace()),
		Browser:      browser.Shared(rt.cfg.Karmax.DataDir),
		DataDir:      rt.cfg.Karmax.DataDir,
		EngineAPIURL: rt.apiBaseURL, EngineBrowserToken: rt.apiBrowserToken}
	res, err := tool.Execute(c, map[string]any{"prompt": prompt, "ephemeral": true})
	if err != nil {
		return "", err
	}
	if res.IsError {
		return "", fmt.Errorf("harness: %s", res.Error)
	}
	out := loopToolField(res, "output")
	if strings.TrimSpace(out) == "" {
		return "", fmt.Errorf("harness returned nothing")
	}
	return out, nil
}

// startAgents starts the agents, then, in this order: announces what the
// process before left unread, runs then, has wire give the agents their
// engines, which lets their lanes go, and starts the routers. Announced
// before the lanes are let go, the unread are waited for by a turn the lanes
// took up from before.
func (rt *KarmaxRuntime) startAgents(ctx context.Context, then, wire func()) {
	if err := rt.agents.StartAll(ctx); err != nil {
		rt.log.Error("agent start error", zap.Error(err))
		rt.publishCritical("", "agent start error", map[string]any{"error": err.Error()})
	}
	rt.announceAtStart()
	then()
	wire()
	rt.startRouting(ctx)
}

// startRouting starts the record of work (off unless KARMAX_WORK is set),
// then the agents' router. Start calls it once the agents run, with their
// harness and task owner: until then routed events wait in the log (its
// starting point is reserved early, bus.Log.Reserve). Given to an agent not
// yet running, they were tried again and given up on, and its lanes could not
// be told they come. An agent that does not start, or starts later by itself,
// holds no one up.
func (rt *KarmaxRuntime) startRouting(ctx context.Context) {
	rt.startWork(ctx) // sets the placer the router uses
	rt.startAgentRouter(ctx)
}

// startAgentRouter delivers routed events to agent inboxes. No agent means
// nowhere to go, which is fine; one that is not running is tried again and then
// dead-lettered.
//
// Every delivery opens a turn row first. The bus advances its offset when this
// handler returns, and this handler returns as soon as the event is in an
// in-memory mailbox — so without the row, a crash between here and the end of
// the turn loses the work AND the event, because the subscriber resumes past
// it and nothing redelivers it. The row is what a restart finds and retries.
func (rt *KarmaxRuntime) startAgentRouter(ctx context.Context) {
	rt.announceAtStart() // again, for an agent that started meanwhile
	rt.bus.Consume(ctx, bus.SubAgentRouter, rt.routedKinds,
		func(_ context.Context, evt bus.Event) error { return rt.routeToAgent(evt) })
}

// routeToAgent is the router's handler for one event.
func (rt *KarmaxRuntime) routeToAgent(evt bus.Event) (err error) {
	defer func() {
		if err != nil {
			rt.failedOnce(evt)
			return
		}
		rt.letGo(evt)
	}()
	if evt.AgentID == "" {
		return nil
	}
	if age, stale := staleEvent(evt); stale {
		// Dropped rather than retried: a subscriber that falls behind
		// would otherwise replay weeks of conversation as if it had all
		// just arrived, and each replay costs a model turn it can never
		// catch up on. Answering a seven-week-old message is worse than
		// not answering it.
		rt.log.Warn("skipped an event too old to act on",
			zap.String("kind", string(evt.Kind)), zap.String("event", evt.ID),
			zap.Duration("age", age.Round(time.Minute)))
		return nil
	}
	a, ok := rt.agents.Get(evt.AgentID)
	if !ok {
		return nil
	}
	if circle.Gated() && circle.Unproven(evt) {
		return rt.parkDelivery(evt)
	}
	return rt.giveToAgent(a, evt)
}

// giveToAgent is routeToAgent once the event is known to be worth a turn.
func (rt *KarmaxRuntime) giveToAgent(a *agent.Agent, evt bus.Event) error {
	rt.notePerson(a, evt)
	if rt.peopleCommandMessage(evt) || rt.parkedMessage(evt) {
		return nil
	}
	// A delegation started for a request a task now owns reports to that
	// task, not to a turn that no longer knows who asked.
	if rt.delegationToTask(evt) {
		return nil
	}
	// Deciding who acts may take a while; a turn of the same chat waits for it.
	decided := rt.arrived(a, evt)
	var err error
	defer func() {
		if err != nil { // the router may hand it over again (failedOnce)
			rt.keepArrival(evt.ID, decided)
			return
		}
		decided()
	}()
	if !rt.workActs(a, evt) {
		// The matter's owner has it (workone.go): no turn here.
		return nil
	}
	err = rt.handTo(a, evt)
	return err
}

// handTo opens the turn of an event and hands the event to its agent.
func (rt *KarmaxRuntime) handTo(a *agent.Agent, evt bus.Event) error {
	if !rt.openTurn(evt) {
		// Already in flight — a redelivery of something still running.
		return nil
	}
	if err := a.Send(evt); err != nil {
		// It never reached the agent, so nothing will ever finish this
		// row. Close it here or the next restart would "resume" a turn
		// that never started. The bus hands it over again, and that is not
		// another attempt at a turn that never began.
		_ = rt.store.RefuseAgentTurn(evt.ID, err.Error())
		return err
	}
	return nil
}

// Freshness windows for routed events.
//
// A conversation is perishable: replying to a message fifteen minutes late is
// still a reply, an hour late is noise, and weeks late is a bug the operator
// experiences as the agent talking to itself about the past. Timers and
// scheduled work are different — those are meant to survive downtime and fire
// late, so they get a day, which still rejects a months-old replay.
const (
	commsFreshness   = 15 * time.Minute
	defaultFreshness = 24 * time.Hour
)

// staleEvent reports whether an event is too old to be worth acting on.
func staleEvent(evt bus.Event) (time.Duration, bool) {
	// A missing timestamp is not evidence of age, and dropping on it would
	// discard live work.
	if evt.Timestamp.IsZero() {
		return 0, false
	}
	limit := defaultFreshness
	switch evt.Kind {
	case bus.EventCommsMessage, bus.EventAgentMessage, bus.EventSystemCritical:
		limit = commsFreshness
	}
	age := time.Since(evt.Timestamp)
	return age, age > limit
}

// openTurn records a turn as running, reporting whether this caller owns it.
func (rt *KarmaxRuntime) openTurn(evt bus.Event) bool {
	payload, _ := json.Marshal(evt)
	owned, err := rt.store.StartAgentTurn(store.AgentTurn{
		ID:        uuid.New().String(),
		AgentID:   evt.AgentID,
		EventID:   evt.ID,
		EventKind: string(evt.Kind),
		EventJSON: string(payload),
		Attempt:   1,
	})
	if err != nil {
		// A journal that cannot be written is not a reason to drop the work:
		// losing the turn is strictly worse than losing its crash-safety.
		rt.log.Warn("could not journal agent turn; delivering anyway",
			zap.String("event", evt.ID), zap.Error(err))
		return true
	}
	if !owned {
		owned = rt.openAgain(evt, string(payload))
	}
	return owned
}

// openAgain opens the turn of an event again when its own turn ran (or still
// runs) but the event was given back to today's route since: its answer
// failed, and somebody must be able to take it. Once per giving back
// (Desk.TakeAgain); the journal's row of the event is reused.
func (rt *KarmaxRuntime) openAgain(evt bus.Event, payload string) bool {
	if !rt.oneActor() || !rt.workDesk().TakeAgain(evt.ID) {
		return false
	}
	_ = rt.store.FinishAgentTurn(evt.ID, store.TurnFailed, "its answer failed; given back to today's route")
	owned, err := rt.store.StartAgentTurn(store.AgentTurn{ID: uuid.New().String(), AgentID: evt.AgentID,
		EventID: evt.ID, EventKind: string(evt.Kind), EventJSON: payload, Attempt: 1})
	if err != nil {
		rt.log.Warn("could not journal a turn given back; delivering anyway", zap.String("event", evt.ID), zap.Error(err))
		return true
	}
	return owned
}

// resumeInterruptedTurns redelivers work the daemon was killed in the middle of.
//
// Modelled on resumeInterruptedRuns for loops. Anything still marked running at
// startup cannot be running — this process has only just begun — so it is reaped
// and handed back to its agent.
func (rt *KarmaxRuntime) resumeInterruptedTurns() {
	// Without lanes it is taken up however old it is, as it always was.
	laneCfg, _ := agent.LaneConfigFromEnv()
	lanesOn := laneCfg != nil
	attempts := maxTurnAttemptsOff
	if lanesOn {
		attempts = maxTurnAttempts
	}
	turns, err := rt.store.ReapStaleTurns(time.Now(), attempts)
	if err != nil {
		rt.log.Warn("could not reap interrupted turns", zap.Error(err))
		return
	}
	inOrder(turns)
	tooOld := map[string][]string{} // headlines, by agent
	cut := map[string][]string{}    // turns cut after they began to act, by agent
	lost := map[string][]string{}   // headlines the agent could not take, by agent
	var handOn []handing
	defer func() {
		for id, heads := range lost {
			if more := len(heads) - 10; more > 0 {
				heads = append(heads[:10], fmt.Sprintf("and %d more", more))
			}
			builtin.PushAppNotification(rt.store, id, "abandoned", "Not taken up again after a restart",
				fmt.Sprintf("KARMAX stopped while these were open, and could not take them up again. Ask again for what you still want:\n%s", strings.Join(heads, "\n")))
		}
		rt.tellCutShort()
		for id, lines := range cut {
			builtin.PushAppNotification(rt.store, id, "abandoned", "Stopped in the middle of a task",
				fmt.Sprintf("KARMAX stopped after it had begun %d turn(s). They will not be done again by themselves; check what was done, and ask again for the rest:\n%s",
					len(lines), strings.Join(lines, "\n")))
		}
		for id, heads := range tooOld {
			if more := len(heads) - 10; more > 0 {
				heads = append(heads[:10], fmt.Sprintf("and %d more", more))
			}
			builtin.PushAppNotification(rt.store, id, "abandoned", "Not taken up again after a restart",
				fmt.Sprintf("KARMAX stopped while these were open, and they are now too old to act on. Ask again for what you still want:\n%s", strings.Join(heads, "\n")))
		}
	}()
	for _, t := range turns {
		if t.Status == store.TurnDead && t.Acted != "" {
			// Begun, so never begun again: the operator decides what is left.
			// Only the lanes write it (agent.actsOnce), but a row of theirs is
			// read here whichever way the switch is now.
			if rt.turnAlreadySpoke(t) {
				rt.leftShort(t)
				_ = rt.store.FinishAgentTurn(t.EventID, store.TurnOK, "")
				continue
			}
			where, head := t.EventKind, ""
			var evt bus.Event
			if a, ok := rt.agents.Get(t.AgentID); ok && json.Unmarshal([]byte(t.EventJSON), &evt) == nil {
				where, head = a.FromWhere(evt), ": "+agent.EventHeadline(evt)
			}
			rt.log.Warn("not resuming a turn that had begun to act", zap.String("event", t.EventID), zap.String("acted", t.Acted))
			cut[t.AgentID] = append(cut[t.AgentID], "• "+where+head+" (turn "+t.EventID+", it had begun: "+t.Acted+")")
			_ = rt.store.ForgetTurnNote(t.EventID)
			continue
		}
		if t.Status == store.TurnDead {
			if rt.turnAlreadySpoke(t) || t.EventKind == string(bus.EventScheduledJob) {
				rt.leftShort(t)
			}
			_ = rt.store.ForgetTurnNote(t.EventID)
			rt.log.Error("giving up on a turn that keeps dying",
				zap.String("event", t.EventID), zap.String("kind", t.EventKind),
				zap.Int("attempts", t.Attempt))
			builtin.PushAppNotification(rt.store, t.AgentID, "alert",
				"A task was abandoned",
				fmt.Sprintf("%s kept failing across %d restarts and will not be retried.", t.EventKind, t.Attempt))
			continue
		}
		// A request whose caller died with the daemon — a workflow's ask, the
		// app's chat — has nobody to hand an answer back to and no event to
		// redeliver. It continues as a task, which replies where it came from.
		if t.EventKind == agent.RequestAsk || t.EventKind == agent.RequestChat {
			if rt.requestOwner() != nil && rt.recoverRequest(t) {
				rt.log.Info("an interrupted request continues as a task", zap.String("request", t.EventID))
			}
			continue
		}
		// A request a task already owns is that task's: the model handed it
		// over with task.create before the daemon went down.
		if task, found, _ := rt.store.GetTaskForRequest(t.EventID); found {
			rt.log.Info("not resuming a turn whose request a task owns",
				zap.String("event", t.EventID), zap.String("task", task.ID))
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnHandedOff, "continued as task "+task.ID)
			continue
		}
		var evt bus.Event
		if err := json.Unmarshal([]byte(t.EventJSON), &evt); err != nil {
			rt.log.Warn("interrupted turn has an unreadable event", zap.String("event", t.EventID))
			continue
		}
		a, ok := rt.agents.Get(t.AgentID)
		if !ok {
			continue
		}
		if circle.Gated() && circle.Unproven(evt) && !rt.turnAlreadySpoke(t) {
			if err := rt.parkDelivery(evt); err != nil {
				rt.log.Error("an interrupted delivery could not be parked", zap.String("event", evt.ID), zap.Error(err))
			}
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnFailed, "nothing proves who sent it; the operator is asked")
			continue
		}
		// A turn that already spoke is finished, whatever the journal says.
		//
		// Resuming exists so a turn interrupted mid-flight is not lost. It
		// cannot tell "died before doing anything" from "died after replying",
		// and replaying the second kind is what put four near-identical
		// messages in one contact's chat, answered the operator's message a
		// second time in different words an hour later, and created five
		// overlapping reminder jobs from a single request. The loop tier
		// already refuses to retry a run that has messaged somebody; agent
		// turns must refuse for the same reason. A person can repeat
		// themselves; they cannot un-receive a duplicate.
		// With lanes, one that said nothing can be too old: as old as what the router
		// would still hand over, and no older. An answer to this morning's
		// message can be worse than none.
		var age time.Duration
		state, _ := agent.StateOfLeft(func() (bool, error) { return rt.turnAlreadySpoke(t), nil }, func() (stale bool) {
			age, stale = staleEvent(evt)
			return stale && lanesOn
		})
		if state == agent.LeftAnswered {
			rt.leftShort(t)
			rt.log.Info("not resuming a turn that already replied",
				zap.String("event", t.EventID), zap.String("kind", t.EventKind))
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnOK, "")
			continue
		}
		if state == agent.LeftTooOld {
			rt.log.Warn("not resuming a turn too old to act on", zap.String("event", t.EventID),
				zap.String("kind", t.EventKind), zap.Duration("age", age.Round(time.Minute)))
			_ = rt.store.FinishAgentTurn(t.EventID, store.TurnFailed, "too old to take up after a restart: "+age.Round(time.Minute).String())
			tooOld[t.AgentID] = append(tooOld[t.AgentID], "• "+a.FromWhere(evt)+": "+agent.EventHeadline(evt))
			continue
		}
		rt.log.Info("resuming a turn the daemon died during",
			zap.String("event", t.EventID), zap.String("kind", t.EventKind), zap.Int("attempt", t.Attempt+1))
		handOn = append(handOn, handing{a, evt})
	}
	// Only once every cut turn is judged are they handed on: an answer the
	// first of them gives, or the new start a hold writes, must not be taken
	// for one a later turn gave before the stop (turnAlreadySpoke).
	for _, h := range handOn {
		// It waits its turn in the agent, behind what came before it; its row
		// stays interrupted until then, and is marked running as it begins.
		if err := rt.store.HoldAgentTurn(h.evt.ID); err != nil {
			rt.log.Warn("could not journal a turn handed on", zap.String("event", h.evt.ID), zap.Error(err))
		}
	}
	for _, h := range handOn {
		evt := h.evt
		if err := h.a.SendResumed(evt, func() bool { return rt.takeUpTurn(evt) }); err != nil {
			rt.log.Warn("could not hand on a turn the daemon died during", zap.String("event", evt.ID), zap.Error(err))
			_ = rt.store.FinishAgentTurn(evt.ID, store.TurnFailed, err.Error())
			lost[h.a.Def().ID] = append(lost[h.a.Def().ID], "• "+h.a.FromWhere(evt)+": "+agent.EventHeadline(evt))
		}
	}
}

// handing is a cut turn a restart hands on to its agent.
type handing struct {
	a   *agent.Agent
	evt bus.Event
}

// takeUpTurn marks the turn of an event a restart handed on running, as it
// begins.
func (rt *KarmaxRuntime) takeUpTurn(evt bus.Event) bool {
	ok, err := rt.store.TakeUpAgentTurn(evt.ID)
	if err != nil {
		// As openTurn: losing the turn is worse than losing its crash-safety.
		rt.log.Warn("could not journal a turn taken up; delivering anyway", zap.String("event", evt.ID), zap.Error(err))
		return true
	}
	return ok
}

// inOrder sorts cut turns by when their events came. The journal's order is
// when each turn last began, and a turn that waited behind others through a
// second kill began later than the one cut while it waited, though its event
// came after.
func inOrder(turns []store.AgentTurn) {
	at := make(map[string]time.Time, len(turns))
	for _, t := range turns {
		var evt bus.Event
		if json.Unmarshal([]byte(t.EventJSON), &evt) == nil && !evt.Timestamp.IsZero() {
			at[t.EventID] = evt.Timestamp
		} else {
			at[t.EventID] = t.StartedAt
		}
	}
	sort.SliceStable(turns, func(i, j int) bool { return at[turns[i].EventID].Before(at[turns[j].EventID]) })
}

// maxTurnAttempts bounds how many restarts one event may survive: a turn that
// surely did nothing is run again once, and one that began to act never
// (store.MarkTurnActed).
const maxTurnAttempts = 2

// maxTurnAttemptsOff is the bound without lanes, as it was before them: an
// event that crashes the daemon three times is not going to work the fourth.
const maxTurnAttemptsOff = 3

// startDeadLetterAlerts: a dead letter means something that should have
// happened did not, so it gets the same alert a dead loop run does.
func (rt *KarmaxRuntime) startDeadLetterAlerts() {
	rt.bus.OnDeadLetter(func(d store.DeadLetter) {
		builtin.PushAppNotification(rt.store, rt.loopDefaultAgent, "alert",
			fmt.Sprintf("Event %q was never processed", d.Kind),
			truncErr(fmt.Sprintf("%s gave up after %d attempts: %s",
				d.Subscriber, d.Attempts, d.LastError), 300))
	})
}

func (rt *KarmaxRuntime) startCriticalAlertLoop(ctx context.Context) {
	rt.bus.Consume(ctx, bus.SubCritical, []bus.EventKind{bus.EventSystemCritical},
		func(_ context.Context, evt bus.Event) error {
			if attempted, _ := evt.Payload["alternative_alert_attempted"].(bool); attempted {
				return nil
			}
			// An alert is a "something is wrong now" signal. Re-sent days later
			// it is noise about a condition that has long since resolved or been
			// superseded — and a subscriber catching up on a backlog sends every
			// one of them, which the operator experiences as the alert spamming.
			if age, stale := staleEvent(evt); stale {
				rt.log.Warn("skipped a critical alert too old to send",
					zap.String("event", evt.ID), zap.Duration("age", age.Round(time.Minute)))
				return nil
			}
			return rt.raiseCritical(evt)
		})
}

// setAlertChats tells comms where alerts may go: the operator's chats, starting
// with the channel's target_chat when that is one of them.
func setAlertChats(mgr *comms.Manager, operatorChats []string, targetChat string) {
	chats := append([]string(nil), operatorChats...)
	for i, c := range chats {
		if n := normalizeChat(c); n != "" && n == normalizeChat(targetChat) {
			chats[0], chats[i] = chats[i], chats[0]
			break
		}
	}
	for _, ch := range mgr.List() {
		if ch.Type() == "whatsapp" {
			mgr.SetOperatorChats(ch.ID(), chats)
		}
	}
}

// raiseCritical tells the operator about a critical system event: always on
// record in the app, and on WhatsApp (or another live channel) when the
// operating policy sends urgent items there — a critical alert is urgent by
// nature.
func (rt *KarmaxRuntime) raiseCritical(evt bus.Event) error {
	message, _ := evt.Payload["message"].(string)
	if message == "" {
		message = "KARMAX critical system event"
	}
	builtin.PushAppNotificationQuiet(rt.store, evt.AgentID, "alert", "Critical KARMAX alert", message)
	if !rt.policy.ToWhatsApp(policy.Urgent) {
		return nil
	}
	primary, _ := evt.Payload["karmax_channel_id"].(string)
	// Returned, not logged: an undelivered critical alert is what the
	// retry and dead-letter path is for.
	if err := rt.comms.AlertAlternative(evt.AgentID, primary, "Critical KARMAX alert: "+message); err != nil {
		return fmt.Errorf("alternative channel alert for %s: %w", evt.AgentID, err)
	}
	if rt.attention != nil {
		// Critical whatever anything has learned: recorded so the week's
		// count of pages is whole, never so it can be learned away.
		it := attention.Item{ID: "critical:" + evt.ID, Source: "karmax", Type: "critical", Title: message, Critical: true}
		rt.attention.Paged(it, attention.Decision{Level: attention.Critical, Reason: "critical system alert"})
	}
	return nil
}

func (rt *KarmaxRuntime) publishCritical(agentID, message string, fields map[string]any) {
	payload := map[string]any{
		"severity": "critical",
		"message":  message,
	}
	for k, v := range fields {
		payload[k] = v
	}
	rt.bus.Publish(bus.NewEvent(bus.EventSystemCritical, agentID, payload).By(bus.CauseRecord))
}

func (rt *KarmaxRuntime) printBanner() {
	agentCount := len(rt.agents.List())
	toolCount := len(rt.tools.List())
	mcpToolCounts := rt.mcpBridge.ServerToolCount()
	totalMCPTools := 0
	for _, c := range mcpToolCounts {
		totalMCPTools += c
	}
	commsCount := len(rt.comms.List())

	fmt.Println()
	fmt.Println("  karmax v0.2.0  |  data:", rt.cfg.Karmax.DataDir, " |  db:", rt.store.Kind())
	fmt.Println("  -------------------------------------------------")
	fmt.Printf("  + %s store    (migrations applied)\n", rt.store.Kind())
	fmt.Printf("  + MCP bridge      (%d servers)\n", len(rt.cfg.MCPs))
	fmt.Printf("  + Tool registry   (%d built-in + %d MCP tools)\n", toolCount, totalMCPTools)
	fmt.Printf("  + Memory manager  (%d namespaces)\n", len(rt.memory.List()))
	fmt.Printf("  + Comms channels  (%d channels)\n", commsCount)
	fmt.Printf("  + %d agents loaded\n", agentCount)

	for _, a := range rt.agents.List() {
		snap := a.Snapshot()
		triggers := ""
		if len(snap.Def.Triggers.Webhooks) > 0 {
			triggers += fmt.Sprintf("webhooks%v", snap.Def.Triggers.Webhooks)
		}
		if len(snap.Def.Triggers.Schedules) > 0 {
			for _, s := range snap.Def.Triggers.Schedules {
				triggers += fmt.Sprintf(" cron[%s]", s.Cron)
			}
		}
		if snap.Def.Triggers.RunOnStart {
			triggers += " run_on_start"
		}
		if triggers == "" {
			triggers = "manual"
		}
		fmt.Printf("    > %-18s [%s]   (%s)\n", snap.ID, snap.Status, triggers)
	}

	fmt.Printf("  + Scheduler        (%d jobs)\n", len(rt.scheduler.ListJobs()))
	if rt.cfg.Webhooks.Enabled {
		fmt.Printf("  + Webhook server   http://%s:%d\n", rt.cfg.Webhooks.Host, rt.cfg.Webhooks.Port)
	}
	if rt.cfg.API.Enabled {
		fmt.Printf("  + API server       http://%s:%d  (phone app)\n", rt.cfg.API.Host, rt.cfg.API.Port)
	}
	fmt.Println("  -------------------------------------------------")
	fmt.Println("  karmax is running. Press Ctrl+C to stop.")
	fmt.Println()
}

func registerBuiltinTools(reg *tools.Registry) {
	reg.Register(&builtin.HTTPTool{})
	reg.Register(&builtin.ShellTool{})
	reg.Register(&builtin.FileReadTool{})
	reg.Register(&builtin.FileWriteTool{})
	reg.Register(&builtin.FileListTool{})
	reg.Register(&builtin.EmailTool{})
	reg.Register(&builtin.NotifyTool{})
}

// splitCSV splits a comma-separated env value into trimmed non-empty parts.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func dndEnabled(settings map[string]string) bool {
	for _, key := range []string{"dnd", "do_not_disturb", "do-not-disturb"} {
		switch strings.ToLower(strings.TrimSpace(settings[key])) {
		case "1", "true", "yes", "on":
			return true
		}
	}
	return false
}

func configToAgentDef(cfg config.AgentDefConfig) agent.AgentDef {
	def := agent.AgentDef{
		ID:                   cfg.ID,
		Name:                 cfg.Name,
		Description:          cfg.Description,
		Tags:                 cfg.Tags,
		SystemPrompt:         cfg.SystemPrompt,
		Model:                cfg.Model,
		Provider:             cfg.Provider,
		Temperature:          cfg.Temperature,
		MaxTokens:            cfg.MaxTokens,
		Tools:                cfg.Tools,
		CoreTools:            cfg.CoreTools,
		MCPs:                 cfg.MCPs,
		HarnessKind:          cfg.HarnessKind,
		RestartPolicy:        agent.RestartPolicy(cfg.RestartPolicy),
		MaxRestarts:          cfg.MaxRestarts,
		Env:                  cfg.Env,
		CompactionThreshold:  cfg.CompactionThreshold,
		CompactionKeepRecent: cfg.CompactionKeepRecent,
		MemoryModelCfg: agent.ModelConfig{
			Model:    cfg.MemoryModel.Model,
			Provider: cfg.MemoryModel.Provider,
		},
		SummaryModelCfg: agent.ModelConfig{
			Model:    cfg.SummaryModel.Model,
			Provider: cfg.SummaryModel.Provider,
		},
		VoiceModelCfg: agent.ModelConfig{
			Model:    cfg.VoiceModel.Model,
			Provider: cfg.VoiceModel.Provider,
		},
		VoiceFallbackModels: voiceFallbackDefs(cfg.VoiceFallbacks),
		VoiceBedrockKeyEnv:  cfg.VoiceBedrockKeyEnv,
		VoiceBedrockRegion:  cfg.VoiceBedrockRegion,
		VoiceBudgetUSD:      cfg.VoiceBudgetUSD,
		Memory: agent.AgentMemoryConfig{
			Enabled:    cfg.Memory.Enabled,
			Namespace:  cfg.Memory.Namespace,
			MaxEntries: cfg.Memory.MaxEntries,
			Summarize:  cfg.Memory.Summarize,
		},
		HealthCheck: agent.HealthCheckConfig{
			IntervalSeconds: cfg.HealthCheck.IntervalSeconds,
			ToolName:        cfg.HealthCheck.ToolName,
			ToolInput:       cfg.HealthCheck.ToolInput,
			PingPrompt:      cfg.HealthCheck.PingPrompt,
		},
		Triggers: agent.AgentTriggers{
			Webhooks:   cfg.Triggers.Webhooks,
			Events:     cfg.Triggers.Events,
			RunOnStart: cfg.Triggers.RunOnStart,
		},
	}

	for _, s := range cfg.Triggers.Schedules {
		def.Triggers.Schedules = append(def.Triggers.Schedules, agent.ScheduleTrigger{
			Cron:    s.Cron,
			Payload: s.Payload,
		})
	}

	for _, fb := range cfg.FallbackModels {
		def.FallbackModels = append(def.FallbackModels, agent.FallbackModelDef{
			Provider: fb.Provider,
			Model:    fb.Model,
		})
	}

	return def
}

// defaultNamespace is the memory namespace the first agent uses, which is what
// a GitLoom namespace defaults to when none is configured explicitly.
func defaultNamespace(cfg *config.KarmaxConfig) string {
	if len(cfg.Agents) == 0 {
		return "karmax"
	}
	if ns := cfg.Agents[0].Memory.Namespace; ns != "" {
		return ns
	}
	return cfg.Agents[0].ID
}

// unconfiguredChannel reports a channel that is declared but has no credentials
// yet, so it can be skipped rather than started and failed.
//
// A channel in karmax.yaml with its token still unset is somebody who has not
// finished setting it up — not a fault. Started anyway it fails, and a failed
// channel publishes a critical AND sends an alert down another channel, so
// three placeholder blocks become three alerts on the operator's phone about
// work they had not begun. It still appears in `karmax integrations` as not
// connected, which is where "you have not finished this" belongs.
func unconfiguredChannel(log *zap.Logger, id, kind string, tokens ...string) bool {
	for _, t := range tokens {
		if strings.TrimSpace(t) != "" {
			continue
		}
		log.Info("channel is configured but has no credentials yet; not starting it",
			zap.String("id", id), zap.String("type", kind),
			zap.String("next", "karmax login "+id))
		return true
	}
	return false
}

// leftShort notes a cut turn that had spoken and is not run again, so that its
// asker is told if that was no answer (agent.LeftShort).
func (rt *KarmaxRuntime) leftShort(t store.AgentTurn) {
	var evt bus.Event
	err := json.Unmarshal([]byte(t.EventJSON), &evt)
	if err == nil {
		err = agent.LeftShort(rt.store, t.AgentID, []bus.Event{evt})
	}
	if err != nil {
		rt.log.Warn("could not note a question that was cut off", zap.String("event", t.EventID), zap.Error(err))
	}
}

// tellCutShort tells those whose question a restart cut off, or has today's
// route take up what an owner left.
func (rt *KarmaxRuntime) tellCutShort() {
	if rt.agents == nil {
		return
	}
	agent.TellCutShort(rt.store, rt.agents.Get, func(event string, turns []string) error {
		if !rt.oneActor() {
			return nil
		}
		return rt.workDesk().CutShort(rt.workCtx(), event, turns)
	}, rt.log)
}

// turnAlreadySpoke reports whether this turn put a message in the chat it was
// answering before the daemon died.
//
// The comms store is the evidence: every outbound message is recorded there
// with its target and time. Whose one to the triggering chat is, after the turn
// began, is judged as a stop judges it (agent.SpokeBeforeStart).
//
// Only chat-shaped turns can be judged this way. A scheduled job or a timer
// has no chat to check, and those are safe to retry — nobody has heard them.
//
// The row is written when the message arrives, and a chat's messages are
// answered one at a time: what was said while an earlier one was still open
// answered that one.
func (rt *KarmaxRuntime) turnAlreadySpoke(t store.AgentTurn) bool {
	if t.EventKind != string(bus.EventCommsMessage) {
		return false
	}
	chatID := chatOfTurn(t)
	if chatID == "" {
		return false
	}
	// Messages are recorded to the second.
	since := t.StartedAt.Truncate(time.Second)
	earlier, err := rt.store.TurnsOpenWhen(t)
	if err != nil {
		rt.log.Warn("could not tell what an interrupted turn had waited for", zap.String("event", t.EventID), zap.Error(err))
	}
	for _, o := range earlier {
		if chatOfTurn(o) != chatID {
			continue
		}
		// The second it ended in is its own: its answer was the last thing it did.
		if end := o.FinishedAt.Truncate(time.Second).Add(time.Second); end.After(since) {
			since = end
		}
	}
	// Unreadable history is not evidence of silence, but it is not evidence
	// of speech either. Resuming is the behaviour that loses nothing. A list
	// that broke off may still hold the answer.
	msgs, _ := rt.store.ListChannelMessages(chatID, 20)
	var said []store.StoredChannelMessage
	for _, m := range msgs {
		// Only an answer counts. The slow-turn "on it" goes out six seconds
		// into every long turn, and counting it as the reply left a request
		// the daemon died during unanswered for good.
		if m.Direction == string(comms.Outbound) && !m.CreatedAt.Before(since) &&
			comms.IsAnswerProducer(m.SenderID) {
			said = append(said, m)
		}
	}
	return agent.SpokeBeforeStart(rt.store, rt.log, t, said)
}

// chatOfTurn is the chat a journalled message came from.
func chatOfTurn(t store.AgentTurn) string {
	var evt bus.Event
	if json.Unmarshal([]byte(t.EventJSON), &evt) != nil {
		return ""
	}
	id, _ := evt.Payload["channel_id"].(string)
	return strings.TrimSpace(id)
}

// voiceFallbackDefs converts the configured call fallbacks.
func voiceFallbackDefs(in []config.FallbackModelConfig) []agent.FallbackModelDef {
	out := make([]agent.FallbackModelDef, 0, len(in))
	for _, f := range in {
		out = append(out, agent.FallbackModelDef{Provider: f.Provider, Model: f.Model})
	}
	return out
}

// pacingFrom reads comms.pacing: on unless switched off, each unset number its
// default.
func pacingFrom(c config.PacingConfig) comms.Pacing {
	p := comms.DefaultPacing()
	p.Enabled = c.Enabled == nil || *c.Enabled
	sec := func(v float64, into *time.Duration) {
		if v > 0 {
			*into = time.Duration(v * float64(time.Second))
		}
	}
	sec(c.ColdPauseSeconds, &p.ColdPause)
	sec(c.WarmPauseSeconds, &p.WarmPause)
	sec(c.WarmWindowSeconds, &p.WarmWindow)
	sec(c.MinTypingSeconds, &p.MinTyping)
	sec(c.MaxTypingSeconds, &p.MaxTyping)
	if c.TypingCharsPerSecond > 0 {
		p.TypingCPS = c.TypingCharsPerSecond
	}
	return p
}
