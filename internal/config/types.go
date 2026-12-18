package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/mcp"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/reflex"
)

type KarmaxConfig struct {
	Karmax   KarmaxCoreConfig      `yaml:"karmax"`
	Database DatabaseConfig        `yaml:"database"`
	Webhooks WebhooksConfig        `yaml:"webhooks"`
	API      APIConfig             `yaml:"api"`
	AI       AIConfig              `yaml:"ai"`
	MCPs     []mcp.MCPServerConfig `yaml:"mcps"`
	Comms    CommsConfig           `yaml:"comms"`
	Agents   []AgentDefConfig      `yaml:"agents"`
	Loops    []LoopConfig          `yaml:"loops"`
	ColdScan ColdScanConfig        `yaml:"cold_scan"`
	Harness  HarnessConfig         `yaml:"harness"`
	Reflex   reflex.Config         `yaml:"reflex"`
	Voice    VoiceConfig           `yaml:"voice"`
	// Policy is how KARMAX acts for the operator and when it reaches them:
	// act then report, the hard floor, and what reaches their WhatsApp.
	Policy policy.Config `yaml:"policy"`
	// Resources are the machines KARMAX may use, and the watch on its own.
	Resources ResourcesConfig `yaml:"resources"`
	// Which services this install manages. Omitted means every one compiled
	// in, so an upgrade never switches somebody's integrations off.
	Connectors   RegistryConfig `yaml:"connectors"`
	Integrations RegistryConfig `yaml:"integrations"`
	// CallArchive keeps every call's audio, transcript and logs; off until dir is set.
	CallArchive CallArchiveConfig `yaml:"call_archive"`
	// Meet is the assistant in Google Meet: joining from the calendar.
	Meet MeetConfig `yaml:"meet"`
	// Org is the organisation the assistant works for, when it works for one.
	Org OrgConfig `yaml:"org"`

	// AutoStarted names agents that did not set triggers.run_on_start but that
	// a comms channel or webhook route delivers to; Load switched them on. The
	// runtime logs it. Not part of the file.
	AutoStarted []string `yaml:"-"`
}

// HarnessConfig runs coding harnesses as long-lived conversations.
//
// Every field here is policy. A new use-case adds a kind; it does not edit the
// supervisor, which is the whole point of keeping this in configuration.
type HarnessConfig struct {
	// Enabled ships the feature dark until an operator turns it on.
	Enabled bool `yaml:"enabled"`
	// Binary is the harness CLI. Anything speaking the same stream-json
	// protocol works, which is how a second harness becomes a config change.
	Binary string `yaml:"binary"`
	// WindowShare is the fraction of the account's rate-limit windows KARMAX
	// may consume before dropping to the cheap tier and leaving the better
	// models for the operator's own interactive sessions.
	WindowShare float64 `yaml:"window_share"`
	// CheapModel is what every session runs on once past WindowShare.
	//
	// Not a lesser engine to fall out to — the same one, thinking less hard.
	// The harness is the only brain now, so there is nothing behind it: the
	// choice past our share is a cheaper model or no answer at all.
	CheapModel string `yaml:"cheap_model"`
	// FallbackModel is handed to the CLI's own --fallback-model, which covers
	// a single model being overloaded mid-turn — too fast for the breaker,
	// which only sees the account's quota between turns.
	FallbackModel string `yaml:"fallback_model"`
	// MaxLive caps concurrent sessions. Without it one busy chat spawns
	// processes until the machine gives out.
	MaxLive int `yaml:"max_live"`
	// WorkdirRoot is where each session runs, away from the repo.
	WorkdirRoot string `yaml:"workdir_root"`
	// Kinds are the per-use-case policies, keyed by kind name.
	Kinds map[string]HarnessKindConfig `yaml:"kinds"`
	// Limits caps the CPU and memory of every session KARMAX starts, so a
	// session's build cannot starve the host KARMAX runs on.
	Limits HarnessLimits `yaml:"limits"`
	// MCPServers, when set, are the only MCP servers a session runs, each in
	// Claude Code's own shape (type, command, args, env). Unset, a session
	// also starts every server in the operator's own Claude config and its
	// plugins, which is a set of processes per session that KARMAX never calls.
	MCPServers map[string]map[string]any `yaml:"mcp_servers"`
	// Plugins are the Claude Code plugins a session loads, and the only ones:
	// an installed plugin's id (name@marketplace), or a plugin's directory.
	// A session never loads the operator's own Claude Code user config — its
	// plugins, skills, hooks and settings — unless its kind sets
	// inherit_user_config.
	Plugins []string `yaml:"plugins"`
	// Skills are the operator's skills a session loads: a skill's name in
	// Claude Code's skills directory (~/.claude/skills, or under
	// $CLAUDE_CONFIG_DIR), or a skill's directory.
	Skills []string `yaml:"skills"`
	// Settings are Claude Code settings every session starts with, in Claude
	// Code's own shape (effortLevel, modelSettings, skillOverrides,
	// disableAllHooks, …): what a session would otherwise have taken from the
	// operator's own settings.
	Settings map[string]any `yaml:"settings"`

	// Exclusive makes the harness the only brain. Every model session that is
	// not a phone call runs on Claude Code, whatever provider it is
	// configured with; a turn the harness declines or fails is parked and
	// retried rather than handed to a metered API; and nothing but the call
	// path (and, past APIFallbackAfter, the agent-turn fallback) may reach a
	// model API. See docs/CLAUDE-ONLY-ORCHESTRATOR.md.
	Exclusive bool `yaml:"exclusive"`
	// APIFallbackAfter, in exclusive mode, is how long the harness must have
	// been unavailable without a break before agent turns may run on the
	// metered API (a duration such as "30m"). Empty or "0" means never. A
	// quota refusal whose window resets sooner than this is waited out.
	APIFallbackAfter string `yaml:"api_fallback_after"`
	// APIFallbackModel is the Anthropic model that fallback runs on. Empty
	// uses the agent's own model. The key is read from
	// KARMAX_FALLBACK_ANTHROPIC_API_KEY, and from nowhere else.
	APIFallbackModel string `yaml:"api_fallback_model"`
	// AlertSpace is a Google Chat space ("spaces/…") told when the harness
	// has been out for AlertAfter, when the API fallback engages, and when
	// the harness recovers: one message per change of state. Empty sends
	// none; the operator's app notification fires either way.
	AlertSpace string `yaml:"alert_space"`
	// AlertAfter is how long an outage lasts before it is announced
	// (default 10m).
	AlertAfter string `yaml:"alert_after"`
	// AlertSignature starts every alert, e.g. "Assistant (AI)". Default "KARMAX".
	AlertSignature string `yaml:"alert_signature"`
	// Conversations gives each conversation (a chat, a mail thread, an
	// issue) its own agent session. See docs/CONVERSATIONS.md.
	Conversations HarnessConversations `yaml:"conversations"`
}

// HarnessConversations is how an agent's conversations get sessions of
// their own: one per conversation, resumed by its next message after being
// closed, at most MaxLive running at once.
type HarnessConversations struct {
	// Enabled, unset, is on. Off, every turn shares the agent's one session.
	Enabled *bool `yaml:"enabled"`
	// MaxLive caps conversation sessions running at once and conversation
	// turns in flight at once (default 4); the least recently used idle one
	// is closed to make room, and stays resumable.
	MaxLive int `yaml:"max_live"`
	// Idle closes a conversation's session after this long without a turn
	// (a duration such as "30m"). Empty uses the agent kind's idle window.
	Idle string `yaml:"idle"`
}

// On reports whether conversations get sessions of their own.
func (c HarnessConversations) On() bool { return c.Enabled == nil || *c.Enabled }

// Live is MaxLive, defaulting to 4.
func (c HarnessConversations) Live() int {
	if c.MaxLive <= 0 {
		return 4
	}
	return c.MaxLive
}

// IdleWindow is Idle parsed; zero means the agent kind's own window.
func (c HarnessConversations) IdleWindow() time.Duration {
	d, _ := parseOptionalDuration(c.Idle)
	return d
}

// APIFallbackKeyEnv names the only variable the exclusive-mode API fallback
// reads its key from. Deliberately not ANTHROPIC_API_KEY, which every Claude
// Code session would inherit and bill to the API instead of the subscription.
const APIFallbackKeyEnv = "KARMAX_FALLBACK_ANTHROPIC_API_KEY"

// FallbackAfter is APIFallbackAfter parsed; zero means never.
func (h HarnessConfig) FallbackAfter() time.Duration {
	d, _ := parseOptionalDuration(h.APIFallbackAfter)
	return d
}

// AlertAfterDuration is AlertAfter parsed, defaulting to ten minutes.
func (h HarnessConfig) AlertAfterDuration() time.Duration {
	d, _ := parseOptionalDuration(h.AlertAfter)
	if d <= 0 {
		return 10 * time.Minute
	}
	return d
}

// parseOptionalDuration reads "", "0" or a Go duration.
func parseOptionalDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("must not be negative")
	}
	return d, nil
}

// MCPConfigJSON is MCPServers as a --mcp-config value, "" when none are set.
func (h HarnessConfig) MCPConfigJSON() (string, error) {
	if len(h.MCPServers) == 0 {
		return "", nil
	}
	b, err := json.Marshal(map[string]any{"mcpServers": h.MCPServers})
	if err != nil {
		return "", fmt.Errorf("harness.mcp_servers: %w", err)
	}
	return string(b), nil
}

// HarnessKindConfig is one session policy.
type HarnessKindConfig struct {
	Model       string  `yaml:"model"`
	Idle        string  `yaml:"idle"` // e.g. "10m"
	MaxTurns    int     `yaml:"max_turns"`
	TurnTimeout string  `yaml:"turn_timeout"` // e.g. "45s"
	MaxCostUSD  float64 `yaml:"max_cost_usd"`
	Ephemeral   bool    `yaml:"ephemeral"`
	// Launch is an argv prefix the CLI runs under, e.g.
	// [docker, exec, -i, -w, "{workdir}", karmax-brain] to run this kind's
	// sessions inside a container (see docs/AGENT-FLEET.md). Empty runs the
	// CLI directly.
	Launch []string `yaml:"launch"`
	// Name is passed to the CLI as --name: what other Claude Code sessions
	// call this one when they message it. Empty passes no flag.
	Name string `yaml:"name"`
	// Resident keeps this kind's sessions up: never idle-reaped, never
	// evicted, not counted in max_live, and revived if one dies. For a
	// session other sessions message, which has no inbox while it is down.
	Resident bool `yaml:"resident"`
	// InheritMCP lets this kind's sessions start the MCP servers in the
	// operator's own Claude Code config. Off (the default), a session gets
	// only the servers KARMAX itself passes it.
	InheritMCP bool `yaml:"inherit_mcp"`
	// Plugins and Skills, when set, replace harness.plugins and
	// harness.skills for this kind; an empty list gives it none.
	Plugins []string `yaml:"plugins"`
	Skills  []string `yaml:"skills"`
	// InheritUserConfig lets this kind's sessions load the operator's own
	// Claude Code user config: every plugin, skill and hook in it, and its
	// settings, as every session once did.
	InheritUserConfig bool `yaml:"inherit_user_config"`
}

// DatabaseConfig points the store at a backend. See store.ParseDSN for the
// accepted forms (postgres://, mysql://, a sqlite path).
type DatabaseConfig struct {
	// URL is the connection target. Empty keeps the SQLite file under
	// data_dir, which is what every existing install has.
	URL string `yaml:"url"`
}

// ColdScanConfig is DEPRECATED and ignored: cold-scan is now a marketplace
// loop (karmax loops install cold-scan), configured via KARMAX_LOOP_COLD_SCAN_*
// env keys. The struct remains only so older karmax.yaml files still parse.
type ColdScanConfig struct {
	Enabled          bool    `yaml:"enabled"`
	IntervalMinutes  int     `yaml:"interval_minutes"`    // default 20
	PerTick          int     `yaml:"per_tick"`            // chats per tick, default 4
	HotDays          int     `yaml:"hot_days"`            // active window, default 14
	MinGroupOwn      int     `yaml:"min_group_own"`       // min own msgs for a group, default 5
	MinGroupOwnRatio float64 `yaml:"min_group_own_ratio"` // min own-message fraction for a group, default 0.2
	WacliPath        string  `yaml:"wacli_path"`
}

// LoopConfig declares a recurring trigger that fires a prompt to an agent on a
// schedule. The agent decides what to do based on the prompt. Use `every` for
// simple intervals ("30m", "6h") or `cron` for a specific time
// (sec min hour dom mon dow).
type LoopConfig struct {
	Name    string         `yaml:"name"`
	Cron    string         `yaml:"cron"`
	Every   string         `yaml:"every"`
	Prompt  string         `yaml:"prompt"`
	Agent   string         `yaml:"agent"`   // defaults to the first agent
	Enabled *bool          `yaml:"enabled"` // defaults to true
	Payload map[string]any `yaml:"payload"` // optional extra context for the event
	// Harness, when set (e.g. "claude_code"), runs the loop prompt DIRECTLY
	// through that coding harness and ingests its output to memory, bypassing
	// the main model. Use for web-research loops that must keep working even
	// when the main model is rate-limited.
	Harness string `yaml:"harness"`
}

type CommsConfig struct {
	Channels []ChannelConfig `yaml:"channels"`
	Pacing   PacingConfig    `yaml:"pacing"`
}

// PacingConfig is how a chat channel delivers conversational text to people
// other than the operator so that it does not read as a bot: a pause, "typing…"
// for a time that fits the text. It never changes what is said or how it is
// divided, and the operator's own chat is never paced. Zero
// values mean the defaults noted on each field.
type PacingConfig struct {
	Enabled *bool `yaml:"enabled"` // defaults to true
	// ColdPauseSeconds is the wait before a message when the person has not
	// written lately (default 2); WarmPauseSeconds when they have
	// (default 0.8). WarmWindowSeconds is how recently
	// counts as lately (default 60).
	ColdPauseSeconds  float64 `yaml:"cold_pause_seconds"`
	WarmPauseSeconds  float64 `yaml:"warm_pause_seconds"`
	WarmWindowSeconds float64 `yaml:"warm_window_seconds"`
	// TypingCharsPerSecond is the typing speed shown (default 7), kept within
	// MinTypingSeconds (default 0.8) and MaxTypingSeconds (default 8).
	TypingCharsPerSecond float64 `yaml:"typing_chars_per_second"`
	MinTypingSeconds     float64 `yaml:"min_typing_seconds"`
	MaxTypingSeconds     float64 `yaml:"max_typing_seconds"`
}

type ChannelConfig struct {
	ID       string            `yaml:"id"`
	Type     string            `yaml:"type"`
	AgentID  string            `yaml:"agent_id"`
	Token    string            `yaml:"token"`
	Settings map[string]string `yaml:"settings"`
}

type KarmaxCoreConfig struct {
	Version   string `yaml:"version"`
	DataDir   string `yaml:"data_dir"`
	LogLevel  string `yaml:"log_level"`
	LogFormat string `yaml:"log_format"`
	// BudgetUSDPerMonth is what the operator is willing to spend on inference.
	// Nothing enforces it — it is the line the cost view and the agent measure
	// the run rate against, so "we are over" is a fact either can state rather
	// than a number only the operator remembers. Zero means no budget set.
	BudgetUSDPerMonth float64 `yaml:"budget_usd_per_month"`
	// OAuthCallbackPort is the loopback port the browser is redirected back to
	// when connecting an OAuth integration. Fixed rather than ephemeral because
	// providers match redirect URLs exactly against what you registered, so the
	// port has to be one you can register. Zero uses the default (9095).
	OAuthCallbackPort int `yaml:"oauth_callback_port"`
	// OAuthCallbackHost is the host in that URL. Defaults to 127.0.0.1; set it
	// to "localhost" for a provider that refuses the bare-IP form.
	OAuthCallbackHost string `yaml:"oauth_callback_host"`
}

// VoiceConfig says which voice integrations place and hold calls. With none
// listed there is one: WhatsApp calling through wacli, named "whatsapp".
type VoiceConfig struct {
	Providers []VoiceProviderConfig `yaml:"providers"`
	// Name is what the voice calls itself on a call, to every caller; empty
	// leaves it to the integration's own name for its voice, else KARMAX.
	Name string `yaml:"name"`
	// Persona is how the voice carries itself on a call with the operator:
	// its manner, what it calls them, the language it speaks. A call with
	// anyone else is not given it.
	Persona string `yaml:"persona"`
	// Greeting is what the voice says when the operator calls; empty keeps
	// the plain one.
	Greeting string `yaml:"greeting"`
	// StopOnName makes Name the only thing that interrupts the voice on the
	// operator's own calls: other talk over it, and noise, are let pass.
	StopOnName bool `yaml:"stop_on_name"`
}

// OrgConfig names the organisation the assistant works for. Both fields are
// optional: with none set, the assistant introduces and signs itself by its
// name alone, and nothing is judged internal by email domain.
type OrgConfig struct {
	// Name is how the assistant names the organisation ("Ada (AI) from Acme").
	Name string `yaml:"name"`
	// Domain is the organisation's email domain (example.com): the default for
	// meet.domain, and what "a colleague" means where the assistant follows up.
	Domain string `yaml:"domain"`
}

// MeetConfig is the assistant in Google Meet (the gmeet voice integration).
type MeetConfig struct {
	// AutoJoin joins, at their start time, meetings on the assistant's own calendar that it is
	// invited to, that have a Meet link, and that are internal: organised from Domain, with every
	// guest in Domain. Unset means on; it only acts when the gmeet integration is configured.
	AutoJoin *bool `yaml:"auto_join"`
	// Domain is the organisation's email domain (default org.domain); meetings with anyone outside
	// it are never joined, and the notes are emailed only to participants in it.
	Domain string `yaml:"domain"`
	// Account is the calendar read, by default the first signed-in account in Domain.
	Account string `yaml:"account"`
	// Command joins a meeting: Command join <url> --event ... It is an external helper that opens
	// the meeting in a browser and connects it to the gmeet integration's meet server; auto-join
	// stays off until it is set.
	Command string `yaml:"command"`
	// NameAliases are words live captions make of the assistant's name (voice.name), each one
	// heard as the name anywhere in a sentence: "Aida", "Ida" for "Ada". The name itself always is.
	NameAliases []string `yaml:"name_aliases"`
	// JoinEarlySeconds is how long before the start it joins (default 30); JoinLateMinutes is how
	// long after the start it still joins a meeting it has not joined (default 10).
	JoinEarlySeconds int `yaml:"join_early_seconds"`
	JoinLateMinutes  int `yaml:"join_late_minutes"`
}

// AutoJoinOn reads auto_join, which is on unless set false.
func (m MeetConfig) AutoJoinOn() bool { return m.AutoJoin == nil || *m.AutoJoin }

// CallArchiveConfig copies each recorded call into a permanent archive folder.
type CallArchiveConfig struct {
	// Dir is the archive; empty leaves the archive off.
	Dir string `yaml:"dir"`
	// Sources are the call recorders' folders, only ever read.
	Sources []string `yaml:"sources"`
	// FFmpeg is the encoder binary; a service's PATH may not hold it.
	FFmpeg string          `yaml:"ffmpeg"`
	Logs   CallArchiveLogs `yaml:"logs"`
}

// CallArchiveLogs are the service logs sliced into each call: karmax for every call, the rest by route.
type CallArchiveLogs struct {
	Karmax   []string `yaml:"karmax"`
	Phone    []string `yaml:"phone"`
	WhatsApp []string `yaml:"whatsapp"`
}

// VoiceProviderConfig is one voice integration: the name calls name it by,
// its kind (what this build can make: "wacli"), and that kind's own settings.
// A secret is named in settings by its environment variable, never written.
type VoiceProviderConfig struct {
	Name     string            `yaml:"name"`
	Kind     string            `yaml:"kind"`
	Settings map[string]string `yaml:"settings"`
}

type WebhooksConfig struct {
	Enabled bool   `yaml:"enabled"`
	Port    int    `yaml:"port"`
	Host    string `yaml:"host"`

	// PublicURL is the address a third party can reach this webhook server at,
	// used to render the callback URL an operator pastes into GitHub or Jira.
	//
	// Separate from console.public_url because they are usually different
	// addresses: the console is a browser destination and the webhook server is
	// a machine destination, and on this deployment they are not even the same
	// port. Falls back to console.public_url when unset, which is right when a
	// single proxy fronts both.
	PublicURL string               `yaml:"public_url"`
	Routes    []WebhookRouteConfig `yaml:"routes"`
}

// APIConfig configures the HTTP API the phone app talks to. It binds to
// 0.0.0.0 so it is reachable over both the LAN and Tailscale. Auth is via the
// KARMAX_API_TOKEN environment variable.
type APIConfig struct {
	Enabled bool            `yaml:"enabled"`
	Port    int             `yaml:"port"`
	Host    string          `yaml:"host"`
	Device  DeviceAPIConfig `yaml:"device"`
}

// DeviceAPIConfig is what the API does for a paired phone. Zero values mean
// the defaults noted on each field.
type DeviceAPIConfig struct {
	// URLs are base URLs handed to a phone at pairing, tried before the
	// addresses the daemon finds for itself (LAN, tailnet, MagicDNS) — e.g.
	// an https://<machine>.<tailnet>.ts.net name fronted by `tailscale serve`.
	// Keep them private to the tailnet: nothing here is meant to be public.
	URLs []string `yaml:"urls"`
	// PairCodeMinutes is how long a pairing code lives (default 10).
	PairCodeMinutes int `yaml:"pair_code_minutes"`
	// LocationRetentionDays bounds location history by age (default 30);
	// LocationMaxPoints by count (default 20000). The latest point is kept
	// whatever its age.
	LocationRetentionDays int `yaml:"location_retention_days"`
	LocationMaxPoints     int `yaml:"location_max_points"`
	// ActionMaxAgeHours: a queued on-device action not picked up within this
	// many hours expires instead of running (default 24).
	ActionMaxAgeHours int `yaml:"action_max_age_hours"`
	// ActionsPerSync caps how many queued actions one sync hands a phone
	// (default 20).
	ActionsPerSync int `yaml:"actions_per_sync"`
	// Chat lets a paired phone talk to the agent (default true). A phone
	// that may chat acts with the operator's authority through the agent,
	// which can use every tool the agent has. Set false to pair a phone for
	// location, notifications and approvals only.
	Chat *bool `yaml:"chat"`
	// ApproveHardFloor lets a paired phone approve a proposal on the hard
	// floor (payments, deletions, sharing secrets). Default false: those are
	// approved with the full token or on WhatsApp, not from a phone alone.
	ApproveHardFloor bool `yaml:"approve_hard_floor"`
	// RequirePrivateTransport (default true): a paired phone is answered only
	// over the tailnet, https (tailscale serve) or on the daemon's own
	// machine — never over plain LAN http, where anyone on the network can
	// read chats, approvals and location. Pairing too. Set false to allow
	// LAN http.
	RequirePrivateTransport *bool `yaml:"require_private_transport"`
}

type WebhookRouteConfig struct {
	Path            string         `yaml:"path"`
	Method          string         `yaml:"method"`
	AgentID         string         `yaml:"agent_id"`
	BusEvent        string         `yaml:"bus_event"`
	Secret          string         `yaml:"secret"`
	SignatureHeader string         `yaml:"signature_header"`
	Response        map[string]any `yaml:"response"`
}

type AIConfig struct {
	DefaultProvider string                    `yaml:"default_provider"`
	DefaultModel    string                    `yaml:"default_model"`
	Providers       map[string]ProviderConfig `yaml:"providers"`
}

type ProviderConfig struct {
	APIKey    string `yaml:"api_key"`
	BaseURL   string `yaml:"base_url"`
	AuthToken string `yaml:"auth_token"`
}

type AgentModelConfig struct {
	Model    string `yaml:"model"`
	Provider string `yaml:"provider"`
}

type FallbackModelConfig struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
}

type AgentDefConfig struct {
	ID           string   `yaml:"id"`
	Name         string   `yaml:"name"`
	Description  string   `yaml:"description"`
	Tags         []string `yaml:"tags"`
	SystemPrompt string   `yaml:"system_prompt"`
	// SystemPromptFile is read when the agent starts and placed ahead of
	// SystemPrompt, so a persona kept in a repo is never a stale inline copy.
	SystemPromptFile string   `yaml:"system_prompt_file"`
	Model            string   `yaml:"model"`
	Provider         string   `yaml:"provider"`
	Temperature      float32  `yaml:"temperature"`
	MaxTokens        int      `yaml:"max_tokens"`
	Tools            []string `yaml:"tools"`
	CoreTools        []string `yaml:"core_tools"`
	MCPs             []string `yaml:"mcps"`
	// HarnessKind is the harness.kinds entry this agent thinks in. Empty is
	// "agent". Lets one agent run as the fleet's orchestrator (a launched,
	// named, resident kind) without making every agent one.
	HarnessKind  string            `yaml:"harness_kind"`
	Memory       AgentMemoryConfig `yaml:"memory"`
	MemoryModel  AgentModelConfig  `yaml:"memory_model"`
	SummaryModel AgentModelConfig  `yaml:"summary_model"`
	// VoiceModel answers calls. Unset, calls use memory_model.
	VoiceModel AgentModelConfig `yaml:"voice_model"`
	// ExtractModel reads chats into memory. On provider "anthropic" each
	// batch is one call to the API; unset, it is a harness session.
	ExtractModel AgentModelConfig `yaml:"extract_model"`
	// VoiceFallbacks are tried in order when the call model fails, before
	// memory_model.
	VoiceFallbacks []FallbackModelConfig `yaml:"voice_fallback_models"`
	// VoiceBedrockKeyEnv names the env var holding the calls-only Bedrock API
	// key (default KARMAX_VOICE_BEDROCK_API_KEY); VoiceBedrockRegion defaults
	// to us-east-1; VoiceBudgetUSD is the hard lifetime spend cap for that
	// key, zero meaning no cap.
	VoiceBedrockKeyEnv   string                `yaml:"voice_bedrock_api_key_env"`
	VoiceBedrockRegion   string                `yaml:"voice_bedrock_region"`
	VoiceBudgetUSD       float64               `yaml:"voice_budget_usd"`
	FallbackModels       []FallbackModelConfig `yaml:"fallback_models"`
	CompactionThreshold  int                   `yaml:"compaction_threshold"`
	CompactionKeepRecent int                   `yaml:"compaction_keep_recent"`
	RestartPolicy        string                `yaml:"restart_policy"`
	MaxRestarts          int                   `yaml:"max_restarts"`
	HealthCheck          HealthCheckConfig     `yaml:"health_check"`
	Triggers             AgentTriggersConfig   `yaml:"triggers"`
	Env                  map[string]string     `yaml:"env"`
}

type AgentMemoryConfig struct {
	Enabled    bool   `yaml:"enabled"`
	Namespace  string `yaml:"namespace"`
	MaxEntries int    `yaml:"max_entries"`
	Summarize  bool   `yaml:"summarize"`
}

type HealthCheckConfig struct {
	IntervalSeconds int            `yaml:"interval_seconds"`
	ToolName        string         `yaml:"tool_name"`
	ToolInput       map[string]any `yaml:"tool_input"`
	PingPrompt      string         `yaml:"ping_prompt"`
}

type AgentTriggersConfig struct {
	Webhooks   []string                `yaml:"webhooks"`
	Schedules  []ScheduleTriggerConfig `yaml:"schedules"`
	Events     []string                `yaml:"events"`
	RunOnStart bool                    `yaml:"run_on_start"`
}

type ScheduleTriggerConfig struct {
	Cron    string         `yaml:"cron"`
	Payload map[string]any `yaml:"payload"`
}

// ResourcesConfig is what KARMAX knows about the machines it may use: its own
// host, where heavy work goes, and the rest. Each host is probed on a
// schedule; one that is off is reported down, never as a fault.
//
// With the section absent, all of it is on with defaults: the self host is
// probed, its disk is watched, sessions carry the heavy-work rule, and the
// tech-news digest feeds the news block. Each part switches off on its own.
type ResourcesConfig struct {
	// Off stops the resource monitor: no probes, no host lines in the
	// context, no Machines section in the session brief.
	Off bool `yaml:"off"`
	// SessionGuard "off" leaves the heavy-work rule out of the sessions
	// KARMAX starts (their system prompt and task briefs). On by default.
	SessionGuard string `yaml:"session_guard"`
	// Hosts are the machines, each reached over ssh with a key. A host with
	// the self role is this machine; when none is listed one is assumed.
	Hosts []ResourceHostConfig `yaml:"hosts"`
	// Every is how often the hosts are probed (default 5m); Timeout bounds
	// one probe (default 10s).
	Every   string `yaml:"every"`
	Timeout string `yaml:"timeout"`
	// SecretsDir holds one directory per secret group KARMAX can grant. Only
	// the directory names are ever read, never a file in them.
	SecretsDir string `yaml:"secrets_dir"`
	// DigestLoop is the loop whose latest output is the day's news in every
	// turn's context, by its own name (default tech-news; a recipe's name
	// matches its run as "recipe:<name>"). "off" keeps nothing.
	DigestLoop string `yaml:"digest_loop"`
	// HostWatch watches this machine's disk.
	HostWatch HostWatchConfig `yaml:"host_watch"`
}

// ResourceHostConfig is one machine.
type ResourceHostConfig struct {
	Name string `yaml:"name"`
	// SSH is an ssh destination ("user@host" or an alias from ~/.ssh/config).
	// Key authentication only: there is no field for a password, and a
	// destination carrying one is refused.
	SSH string `yaml:"ssh"`
	// Role is self, build, fleet or spare.
	Role  string `yaml:"role"`
	Notes string `yaml:"notes"`
}

// HostWatchConfig warns, at most once a day, before this machine's disk
// fills.
type HostWatchConfig struct {
	Off bool `yaml:"off"`
	// Every is how often the disk is read (default 15m).
	Every string `yaml:"every"`
	// The disk is low below MinFreePercent or MinFreeGB free, whichever is
	// the larger amount (defaults 10 and 20).
	MinFreePercent float64 `yaml:"min_free_percent"`
	MinFreeGB      float64 `yaml:"min_free_gb"`
}

// HarnessLimits caps each harness session's CPU and memory, with systemd's
// units: cpu_quota "200%" is two cores, memory_max "4G". Applied through a
// transient systemd scope; where none can be made, sessions run unlimited
// and the daemon logs a warning.
type HarnessLimits struct {
	CPUQuota  string `yaml:"cpu_quota"`
	MemoryMax string `yaml:"memory_max"`
}
