package config

import (
	"os"
	"testing"
)

func TestApplyDefaultsAddsFallbacks(t *testing.T) {
	cfg := &KarmaxConfig{
		AI: AIConfig{
			DefaultProvider: "anthropic",
			DefaultModel:    "claude-opus-4.6",
		},
		Agents: []AgentDefConfig{{ID: "agent-main"}},
	}

	applyDefaults(cfg)

	fallbacks := cfg.Agents[0].FallbackModels
	if len(fallbacks) != 2 {
		t.Fatalf("expected two default fallback models, got %d", len(fallbacks))
	}
	if fallbacks[0].Provider != "anthropic" || fallbacks[0].Model != "claude-sonnet-4.6" {
		t.Fatalf("unexpected first fallback: %+v", fallbacks[0])
	}
	if fallbacks[1].Provider != "anthropic" || fallbacks[1].Model != "deepseek-3.2" {
		t.Fatalf("unexpected second fallback: %+v", fallbacks[1])
	}
}

func TestApplyDefaultsPreservesAndAppendsFallbacks(t *testing.T) {
	cfg := &KarmaxConfig{
		Agents: []AgentDefConfig{{
			ID: "agent-main",
			FallbackModels: []FallbackModelConfig{{
				Provider: "openai",
				Model:    "gpt-4o-mini",
			}},
		}},
	}

	applyDefaults(cfg)

	fallbacks := cfg.Agents[0].FallbackModels
	if len(fallbacks) != 3 {
		t.Fatalf("expected custom fallback plus default fallbacks, got %d", len(fallbacks))
	}
	if fallbacks[0].Provider != "openai" || fallbacks[0].Model != "gpt-4o-mini" {
		t.Fatalf("custom fallback was not preserved first: %+v", fallbacks[0])
	}
}

func TestNormalizeLoops(t *testing.T) {
	cfg := &KarmaxConfig{
		Agents: []AgentDefConfig{{ID: "nexus"}},
		Loops: []LoopConfig{
			{Name: "sync", Every: "30m", Prompt: "do it"},
			{Name: "news", Cron: "0 0 9 * * *", Prompt: "news", Agent: "nexus"},
		},
	}

	applyDefaults(cfg)

	if cfg.Loops[0].Cron != "@every 30m" {
		t.Fatalf("every not translated to cron: %q", cfg.Loops[0].Cron)
	}
	if cfg.Loops[0].Agent != "nexus" {
		t.Fatalf("default agent not applied: %q", cfg.Loops[0].Agent)
	}
	if cfg.Loops[0].Enabled == nil || !*cfg.Loops[0].Enabled {
		t.Fatal("enabled should default to true")
	}
	if err := validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestValidateLoopRejectsMissingPrompt(t *testing.T) {
	cfg := &KarmaxConfig{
		Agents: []AgentDefConfig{{ID: "nexus"}},
		Loops:  []LoopConfig{{Name: "bad", Every: "1h"}},
	}
	applyDefaults(cfg)
	if err := validate(cfg); err == nil {
		t.Fatal("expected validation error for loop missing prompt")
	}
}

func TestChannelRoutedAgentIsStartedAndUnknownRouteRejected(t *testing.T) {
	cfg := &KarmaxConfig{
		Agents: []AgentDefConfig{{ID: "chat"}, {ID: "idle"}, {ID: "up", Triggers: AgentTriggersConfig{RunOnStart: true}}},
		Comms:  CommsConfig{Channels: []ChannelConfig{{ID: "c", Type: "http", AgentID: "chat"}, {ID: "d", Type: "http", AgentID: "up"}}},
	}
	if err := validate(cfg); err != nil {
		t.Fatal(err)
	}
	routeAgents(cfg)
	if !cfg.Agents[0].Triggers.RunOnStart || cfg.Agents[1].Triggers.RunOnStart {
		t.Fatalf("run_on_start = %v/%v, want routed true, idle false", cfg.Agents[0].Triggers.RunOnStart, cfg.Agents[1].Triggers.RunOnStart)
	}
	if len(cfg.AutoStarted) != 1 || cfg.AutoStarted[0] != "chat" {
		t.Fatalf("AutoStarted = %v", cfg.AutoStarted)
	}
	cfg.Comms.Channels[0].AgentID = "ghost"
	if err := validate(cfg); err == nil {
		t.Fatal("a channel routed to an unknown agent was accepted")
	}
}

func TestHarnessMCPServersBecomeOneMCPConfig(t *testing.T) {
	var h HarnessConfig
	if got, err := h.MCPConfigJSON(); got != "" || err != nil {
		t.Fatalf("unset: got %q, %v; want the CLI's own servers", got, err)
	}
	h.MCPServers = map[string]map[string]any{
		"fleet": {"command": "fleetctl", "args": []any{"mcp"}},
	}
	got, err := h.MCPConfigJSON()
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"mcpServers":{"fleet":{"args":["mcp"],"command":"fleetctl"}}}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestValidateResources(t *testing.T) {
	ok := ResourcesConfig{Hosts: []ResourceHostConfig{
		{Name: "home-box", Role: "self"},
		{Name: "builder", SSH: "ops@builder.example.com", Role: "build"},
		{Name: "fleet-1", SSH: "ssh://ops@192.0.2.20:2222", Role: "fleet"},
		{Name: "old-laptop", SSH: "spare-laptop", Role: "spare"},
	}}
	if err := validateResources(ok); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, h := range map[string]ResourceHostConfig{
		"no name":       {SSH: "ops@builder.example.com", Role: "build"},
		"bad role":      {Name: "x", SSH: "ops@builder.example.com", Role: "gpu"},
		"no ssh":        {Name: "x", Role: "build"},
		"password":      {Name: "x", SSH: "ops:hunter2@builder.example.com", Role: "build"},
		"url password":  {Name: "x", SSH: "ssh://ops:hunter2@builder.example.com", Role: "build"},
		"option":        {Name: "x", SSH: "-oProxyCommand=sh", Role: "build"},
		"spaces":        {Name: "x", SSH: "ops@builder.example.com sh", Role: "build"},
		"duplicate":     {Name: "builder", SSH: "ops@192.0.2.9", Role: "spare"},
		"a second self": {Name: "other", Role: "self"},
	} {
		rc := ResourcesConfig{Hosts: append(append([]ResourceHostConfig(nil), ok.Hosts...), h)}
		if err := validateResources(rc); err == nil {
			t.Errorf("%s: accepted %+v", name, h)
		}
	}
	if err := validateResources(ResourcesConfig{HostWatch: HostWatchConfig{MinFreePercent: 120}}); err == nil {
		t.Error("a percentage over 100 is refused")
	}
}

// The example file documents the resources section and must load.
func TestExampleConfigLoadsResources(t *testing.T) {
	cfg, err := Load("../../karmax.yaml.example")
	if err != nil {
		t.Fatalf("example config: %v", err)
	}
	rc := cfg.Resources
	if len(rc.Hosts) != 4 || rc.Hosts[0].Role != "self" || rc.Hosts[1].Role != "build" {
		t.Fatalf("hosts: %+v", rc.Hosts)
	}
	if rc.SecretsDir == "" || rc.DigestLoop != "tech-news" || rc.HostWatch.MinFreeGB != 20 {
		t.Fatalf("resources: %+v", rc)
	}
}

// session_guard takes YAML booleans as well as on/off.
func TestSessionGuardSwitch(t *testing.T) {
	for _, v := range []string{"", "on", "off", "false", "no", "true", "yes", "OFF"} {
		if err := validateResources(ResourcesConfig{SessionGuard: v}); err != nil {
			t.Errorf("%q refused: %v", v, err)
		}
	}
	if validateResources(ResourcesConfig{SessionGuard: "maybe"}) == nil {
		t.Error("maybe accepted")
	}
	for v, off := range map[string]bool{"off": true, "false": true, "no": true, "": false, "on": false, "true": false} {
		if SwitchOff(v) != off {
			t.Errorf("SwitchOff(%q) = %v", v, !off)
		}
	}
	dir := t.TempDir()
	path := dir + "/k.yaml"
	if err := os.WriteFile(path, []byte("resources:\n  session_guard: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || !SwitchOff(cfg.Resources.SessionGuard) {
		t.Fatalf("session_guard: false: %v %+v", err, cfg)
	}
}

func TestOpsAskAllowedCallbackHosts(t *testing.T) {
	c := OpsAskConfig{FleetdURL: "http://build-1.example.com:8787/api", CallbackHosts: []string{"runner-1.example.com"}}
	got := c.AllowedCallbackHosts()
	if len(got) != 2 || got[0] != "runner-1.example.com" || got[1] != "build-1.example.com:8787" {
		t.Errorf("AllowedCallbackHosts = %v", got)
	}
	if (OpsAskConfig{}).Enabled {
		t.Error("asks are on by default")
	}
}
