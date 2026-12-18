package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func Load(path string) (*KarmaxConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	expanded := expandEnvVars(string(data))

	var cfg KarmaxConfig
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	applyDefaults(&cfg)

	if err := validate(&cfg); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}

	routeAgents(&cfg)

	return &cfg, nil
}

// routeAgents makes sure an agent that something delivers messages to is
// running. An agent only starts at boot with triggers.run_on_start, and a
// stopped agent has no inbox: every chat message a channel routes to it is
// dead-lettered ("agent X is not running") and, under a harness provider, it
// has no API session for the harness to fall back to. Nobody writes agent_id on
// a channel meaning "and leave it off", so the route implies the start.
func routeAgents(cfg *KarmaxConfig) {
	routed := map[string]bool{}
	for _, ch := range cfg.Comms.Channels {
		if ch.AgentID != "" {
			routed[ch.AgentID] = true
		}
	}
	for _, rt := range cfg.Webhooks.Routes {
		if rt.AgentID != "" {
			routed[rt.AgentID] = true
		}
	}
	for i := range cfg.Agents {
		a := &cfg.Agents[i]
		if routed[a.ID] && !a.Triggers.RunOnStart {
			a.Triggers.RunOnStart = true
			cfg.AutoStarted = append(cfg.AutoStarted, a.ID)
		}
	}
}

// DatabaseDSN is what every store.New call site should pass. It is the one
// place the default SQLite path is computed, so a configured Database.URL
// actually takes effect everywhere the store gets opened.
func (c *KarmaxConfig) DatabaseDSN() string {
	// The env is read here too, not only in applyDefaults: `karmax doctor` has
	// to answer "which database?" even when the config file is the thing that
	// is broken, which is exactly when somebody is asking.
	if u := strings.TrimSpace(os.Getenv("KARMAX_DB_URL")); u != "" {
		return u
	}
	if c.Database.URL != "" {
		return c.Database.URL
	}
	return filepath.Join(c.Karmax.DataDir, "db", "karmax.db")
}

func expandEnvVars(s string) string {
	return os.Expand(s, func(key string) string {
		if val, ok := os.LookupEnv(key); ok {
			return val
		}
		return ""
	})
}

func applyDefaults(cfg *KarmaxConfig) {
	if cfg.Karmax.Version == "" {
		cfg.Karmax.Version = "1"
	}
	// KARMAX_DATA_DIR wins over the file so several tenants can share one
	// binary and one OS user, each with its own state directory.
	if d := strings.TrimSpace(os.Getenv("KARMAX_DATA_DIR")); d != "" {
		cfg.Karmax.DataDir = d
	}
	if cfg.Karmax.DataDir == "" {
		home, _ := os.UserHomeDir()
		cfg.Karmax.DataDir = home + "/.karmax"
	}
	if strings.HasPrefix(cfg.Karmax.DataDir, "~/") {
		home, _ := os.UserHomeDir()
		cfg.Karmax.DataDir = home + cfg.Karmax.DataDir[1:]
	}
	// KARMAX_DB_URL wins over the file, same reasoning as KARMAX_DATA_DIR: it
	// lets deployment config (a Postgres URL from a secrets manager) override
	// whatever karmax.yaml happens to say.
	if u := strings.TrimSpace(os.Getenv("KARMAX_DB_URL")); u != "" {
		cfg.Database.URL = u
	}
	if cfg.Karmax.LogLevel == "" {
		cfg.Karmax.LogLevel = "info"
	}
	if cfg.Karmax.LogFormat == "" {
		cfg.Karmax.LogFormat = "pretty"
	}
	// Per-tenant port overrides: every instance on a host must bind its own
	// API and webhook ports.
	if v := strings.TrimSpace(os.Getenv("KARMAX_API_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.API.Port = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("KARMAX_WEBHOOK_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Webhooks.Port = n
		}
	}
	if cfg.Webhooks.Port == 0 {
		cfg.Webhooks.Port = 9090
	}
	// Harness defaults. Every one of these is a policy an operator may want to
	// change; none of them is a thing the supervisor should decide for itself.
	if cfg.Harness.Binary == "" {
		cfg.Harness.Binary = "claude"
	}
	if cfg.Harness.WindowShare <= 0 || cfg.Harness.WindowShare > 1 {
		// A minority share by default: the rate-limit windows belong to the
		// account, and the operator's own sessions are the other claimant.
		cfg.Harness.WindowShare = 0.4
	}
	if cfg.Harness.MaxLive <= 0 {
		cfg.Harness.MaxLive = 6
	}
	if len(cfg.Harness.Kinds) == 0 {
		cfg.Harness.Kinds = map[string]HarnessKindConfig{
			// chat: answers a person, so latency matters and the idle window is
			// short enough that a finished conversation stops costing a process.
			"chat": {Model: "sonnet", Idle: "20m", MaxTurns: 200, TurnTimeout: "4m"},
			// agent: the orchestrator's own thinking; longer-lived, keeps its
			// transcript so a restart resumes rather than forgets.
			"agent": {Model: "sonnet", Idle: "30m", MaxTurns: 500, TurnTimeout: "12m"},
			// task: one heavy piece of work, then gone.
			"task": {Model: "opus", Idle: "5m", MaxTurns: 20, TurnTimeout: "20m"},
		}
	}

	if cfg.Webhooks.Host == "" {
		cfg.Webhooks.Host = "0.0.0.0"
	}
	if cfg.API.Port == 0 {
		cfg.API.Port = 9091
	}
	if cfg.API.Host == "" {
		cfg.API.Host = "0.0.0.0"
	}

	for i := range cfg.Agents {
		if cfg.Agents[i].Provider == "" {
			cfg.Agents[i].Provider = cfg.AI.DefaultProvider
		}
		if cfg.Agents[i].Model == "" {
			cfg.Agents[i].Model = cfg.AI.DefaultModel
		}
		if cfg.Agents[i].Temperature == 0 {
			cfg.Agents[i].Temperature = 0.7
		}
		if cfg.Agents[i].MaxTokens == 0 {
			cfg.Agents[i].MaxTokens = 4096
		}
		if cfg.Agents[i].RestartPolicy == "" {
			cfg.Agents[i].RestartPolicy = "on-failure"
		}
		if cfg.Agents[i].Memory.Namespace == "" {
			cfg.Agents[i].Memory.Namespace = cfg.Agents[i].ID
		}
		if cfg.Agents[i].HealthCheck.IntervalSeconds == 0 {
			cfg.Agents[i].HealthCheck.IntervalSeconds = 30
		}
		cfg.Agents[i].FallbackModels = ensureDefaultFallbacks(cfg.Agents[i].FallbackModels)
	}

	normalizeLoops(cfg)
	applyCallArchiveDefaults(&cfg.CallArchive, cfg.Karmax.DataDir)
}

// applyCallArchiveDefaults fills a configured archive from the installer's layout; an unset dir stays off.
func applyCallArchiveDefaults(c *CallArchiveConfig, dataDir string) {
	if strings.TrimSpace(c.Dir) == "" {
		c.Dir = ""
		return
	}
	home, _ := os.UserHomeDir()
	if len(c.Sources) == 0 && home != "" {
		c.Sources = []string{filepath.Join(home, ".wacli", "calls")}
	}
	if strings.TrimSpace(c.FFmpeg) == "" {
		c.FFmpeg = "ffmpeg"
	}
	if len(c.Logs.Karmax) == 0 {
		c.Logs.Karmax = []string{filepath.Join(dataDir, "karmax.log")}
	}
	if len(c.Logs.WhatsApp) == 0 {
		c.Logs.WhatsApp = []string{filepath.Join(dataDir, "wacli.log")}
	}
	c.Dir = ExpandHome(c.Dir)
	c.FFmpeg = ExpandHome(c.FFmpeg)
	for _, l := range []*[]string{&c.Sources, &c.Logs.Karmax, &c.Logs.Phone, &c.Logs.WhatsApp} {
		out := (*l)[:0]
		for _, p := range *l {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, ExpandHome(p))
			}
		}
		*l = out
	}
}

// ExpandHome turns a leading ~/ into the user's home directory.
func ExpandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// normalizeLoops fills loop defaults: a default agent (first agent), enabled=true,
// and translates the human-friendly `every` interval into an `@every` cron spec.
func normalizeLoops(cfg *KarmaxConfig) {
	defaultAgent := ""
	if len(cfg.Agents) > 0 {
		defaultAgent = cfg.Agents[0].ID
	}
	for i := range cfg.Loops {
		if cfg.Loops[i].Agent == "" {
			cfg.Loops[i].Agent = defaultAgent
		}
		if cfg.Loops[i].Enabled == nil {
			enabled := true
			cfg.Loops[i].Enabled = &enabled
		}
		if cfg.Loops[i].Cron == "" && strings.TrimSpace(cfg.Loops[i].Every) != "" {
			cfg.Loops[i].Cron = "@every " + strings.TrimSpace(cfg.Loops[i].Every)
		}
	}
}

// ensureDefaultFallbacks guarantees that the agent always has the standard
// fallback chain present. All fallbacks route through the local
// Anthropic-compatible gateway (provider "anthropic"), so no extra keys are
// required: claude-sonnet-4.6 first, then deepseek-3.2.
func ensureDefaultFallbacks(fallbacks []FallbackModelConfig) []FallbackModelConfig {
	defaults := []FallbackModelConfig{
		{Provider: "anthropic", Model: "claude-sonnet-4.6"},
		{Provider: "anthropic", Model: "deepseek-3.2"},
	}
	if len(fallbacks) == 0 {
		return defaults
	}

	out := append([]FallbackModelConfig(nil), fallbacks...)
	for _, def := range defaults {
		exists := false
		for _, fb := range out {
			if strings.EqualFold(fb.Provider, def.Provider) && strings.EqualFold(fb.Model, def.Model) {
				exists = true
				break
			}
		}
		if !exists {
			out = append(out, def)
		}
	}
	return out
}

func validate(cfg *KarmaxConfig) error {
	if err := validateResources(cfg.Resources); err != nil {
		return err
	}
	if err := validateHarnessExclusive(cfg); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, a := range cfg.Agents {
		if a.ID == "" {
			return fmt.Errorf("agent missing id")
		}
		if seen[a.ID] {
			return fmt.Errorf("duplicate agent id: %s", a.ID)
		}
		seen[a.ID] = true
	}

	for _, ch := range cfg.Comms.Channels {
		if ch.AgentID != "" && !seen[ch.AgentID] {
			return fmt.Errorf("comms channel %q routes to unknown agent %q (messages to it would be dead-lettered)", ch.ID, ch.AgentID)
		}
	}
	for _, rt := range cfg.Webhooks.Routes {
		if rt.AgentID != "" && !seen[rt.AgentID] {
			return fmt.Errorf("webhook route %q routes to unknown agent %q", rt.Path, rt.AgentID)
		}
	}

	for _, l := range cfg.Loops {
		if strings.TrimSpace(l.Name) == "" {
			return fmt.Errorf("loop missing name")
		}
		if strings.TrimSpace(l.Cron) == "" {
			return fmt.Errorf("loop %q must set cron or every", l.Name)
		}
		if strings.TrimSpace(l.Prompt) == "" {
			return fmt.Errorf("loop %q missing prompt", l.Name)
		}
		if l.Agent != "" && !seen[l.Agent] {
			return fmt.Errorf("loop %q references unknown agent %q", l.Name, l.Agent)
		}
	}

	return nil
}

func SaveDefault(path string) error {
	cfg := defaultConfig()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func defaultConfig() KarmaxConfig {
	return KarmaxConfig{
		Karmax: KarmaxCoreConfig{
			Version:   "1",
			DataDir:   "~/.karmax",
			LogLevel:  "info",
			LogFormat: "pretty",
		},
		Webhooks: WebhooksConfig{
			Enabled: true,
			Port:    9090,
			Host:    "0.0.0.0",
		},
		AI: AIConfig{
			DefaultProvider: "anthropic",
			DefaultModel:    "claude-opus-4.6",
			Providers: map[string]ProviderConfig{
				"anthropic": {
					APIKey:    "${ANTHROPIC_API_KEY}",
					BaseURL:   "${ANTHROPIC_BASE_URL}",
					AuthToken: "${ANTHROPIC_AUTH_TOKEN}",
				},
			},
		},
		Agents: []AgentDefConfig{
			{
				ID:           "hello-world",
				Name:         "Hello World Agent",
				Description:  "A sample agent that responds to greetings",
				SystemPrompt: "You are a friendly assistant. Respond helpfully and concisely.",
				Model:        "claude-opus-4.6",
				Provider:     "anthropic",
				Temperature:  0.7,
				MaxTokens:    1024,
				Memory: AgentMemoryConfig{
					Enabled:    true,
					Namespace:  "hello-world",
					MaxEntries: 50,
				},
				RestartPolicy:  "on-failure",
				FallbackModels: ensureDefaultFallbacks(nil),
				Triggers: AgentTriggersConfig{
					RunOnStart: true,
				},
			},
		},
	}
}

// validateResources refuses a host list KARMAX could not use safely: a host
// with no name or an unknown role, two of the same name, more than one self,
// or an ssh destination that is an option or carries a password.
func validateResources(rc ResourcesConfig) error {
	seen := map[string]bool{}
	selves := 0
	for i, h := range rc.Hosts {
		name := strings.TrimSpace(h.Name)
		if name == "" {
			return fmt.Errorf("resources.hosts[%d]: name is required", i)
		}
		if seen[name] {
			return fmt.Errorf("resources.hosts: duplicate host %q", name)
		}
		seen[name] = true
		switch h.Role {
		case "self":
			selves++
		case "build", "fleet", "spare":
			if strings.TrimSpace(h.SSH) == "" {
				return fmt.Errorf("resources.hosts %q: ssh is required for a %s host", name, h.Role)
			}
		default:
			return fmt.Errorf("resources.hosts %q: role must be self, build, fleet or spare, not %q", name, h.Role)
		}
		ssh := strings.TrimSpace(h.SSH)
		if strings.HasPrefix(ssh, "-") || strings.ContainsAny(ssh, " \t\n") {
			return fmt.Errorf("resources.hosts %q: ssh must be a destination like user@host, not %q", name, ssh)
		}
		dest := strings.TrimPrefix(ssh, "ssh://")
		if at := strings.LastIndex(dest, "@"); at > 0 && strings.Contains(dest[:at], ":") {
			return fmt.Errorf("resources.hosts %q: ssh must not carry a password; use key authentication", name)
		}
	}
	if selves > 1 {
		return fmt.Errorf("resources.hosts: only one host can have the self role")
	}
	if !validSwitch(rc.SessionGuard) {
		return fmt.Errorf("resources.session_guard must be on or off (or true/false), not %q", rc.SessionGuard)
	}
	if p := rc.HostWatch.MinFreePercent; p < 0 || p >= 100 {
		return fmt.Errorf("resources.host_watch.min_free_percent must be between 0 and 100")
	}
	return nil
}

// SwitchOff reports whether a switch's value turns it off: off, false, no or
// 0, in any case. Empty is on.
func SwitchOff(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false", "no", "0":
		return true
	}
	return false
}

func validSwitch(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "on", "true", "yes", "1", "off", "false", "no", "0":
		return true
	}
	return false
}

// validateHarnessExclusive refuses an exclusive-mode configuration that could
// not keep its promise: one with no harness to be exclusive to, durations that
// do not parse, an alert target that is not a Chat space, or a process-wide
// Anthropic credential, which every Claude Code session would inherit and
// bill to the API.
func validateHarnessExclusive(cfg *KarmaxConfig) error {
	h := cfg.Harness
	if _, err := parseOptionalDuration(h.APIFallbackAfter); err != nil {
		return fmt.Errorf("harness.api_fallback_after: %q is not a duration (e.g. 30m; 0 or empty for never): %v", h.APIFallbackAfter, err)
	}
	if _, err := parseOptionalDuration(h.AlertAfter); err != nil {
		return fmt.Errorf("harness.alert_after: %q is not a duration (e.g. 10m): %v", h.AlertAfter, err)
	}
	if _, err := parseOptionalDuration(h.Conversations.Idle); err != nil {
		return fmt.Errorf("harness.conversations.idle: %q is not a duration (e.g. 30m): %v", h.Conversations.Idle, err)
	}
	if h.Conversations.MaxLive < 0 {
		return fmt.Errorf("harness.conversations.max_live must not be negative")
	}
	if s := strings.TrimSpace(h.AlertSpace); s != "" && (!strings.HasPrefix(s, "spaces/") || strings.ContainsAny(s, " \t\n")) {
		return fmt.Errorf("harness.alert_space must be a Google Chat space name like spaces/AAAA, not %q", s)
	}
	if !h.Exclusive {
		if strings.TrimSpace(h.APIFallbackAfter) != "" && h.FallbackAfter() > 0 {
			return fmt.Errorf("harness.api_fallback_after only applies with harness.exclusive: true")
		}
		return nil
	}
	if !h.Enabled {
		return fmt.Errorf("harness.exclusive needs harness.enabled: true (there is no other brain to run on)")
	}
	if p, ok := cfg.AI.Providers["anthropic"]; ok {
		if strings.TrimSpace(p.APIKey) != "" || strings.TrimSpace(p.AuthToken) != "" {
			return fmt.Errorf("harness.exclusive: ai.providers.anthropic.api_key and auth_token must be empty; " +
				"a process-wide Anthropic key reaches every Claude Code session (put a fallback key in " + APIFallbackKeyEnv + ")")
		}
	}
	return nil
}
