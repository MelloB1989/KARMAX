package harness

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// envCLI is fakeCLI that also writes down its whole environment, NUL-separated.
func envCLI(t *testing.T) (bin, logFile, envFile string) {
	t.Helper()
	dir := t.TempDir()
	logFile, envFile = filepath.Join(dir, "spawns"), filepath.Join(dir, "env")
	body := "#!/bin/bash\n" +
		"echo \"$(pwd)|$*\" >> " + logFile + "\n" +
		"for a in \"$@\"; do printf '%s\\0' \"$a\"; done > " + logFile + ".argv\n" +
		"env -0 > " + envFile + "\n" +
		"while IFS= read -r line; do\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"total_cost_usd\":0.001,\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
		"done\n"
	bin = filepath.Join(dir, "fakeclaude.sh")
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, logFile, envFile
}

func nulList(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
}

// flagValue is the argument after flag, and whether the flag is there.
func flagValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", i >= 0
	}
	return args[i+1], true
}

// A session of another circle runs with no built-in tool, no shell, none of the
// operator's config, home or tokens, and only its circle's tools pre-approved.
func TestAConfinedSessionGetsNoShellNoFilesAndNothingOfTheOperators(t *testing.T) {
	bin, log, envFile := envCLI(t)
	opHome := t.TempDir()
	sup := homelessSupervisor(t, bin, newMemStore(), opHome, func(c *Config) {
		c.Env = append(c.Env, "KARMAX_API_TOKEN=operator-token-x", "ANTHROPIC_API_KEY=sk-x", "GITHUB_TOKEN=gh-x")
		c.OnlyMCPConfig = `{"mcpServers":{"operators":{}}}`
		c.SessionEnv = func(_, _, _ string) []string { return []string{"KARMAX_API_TOKEN=session-token-x"} }
		c.Settings = map[string]any{"theme": "dark"}
		c.Plugins = []string{"/opt/plugins/one"}
	})
	home := filepath.Join(t.TempDir(), "circles", "p1")
	conf := &Confine{
		Home:      home,
		MCPConfig: `{"mcpServers":{"karmax":{"command":"karmax","args":["tool","mcp"]}}}`,
		Tools:     []string{"mcp__karmax__memory_retrieve", "mcp__karmax__comms_send"},
		Env:       []string{"CLAUDE_CODE_OAUTH_TOKEN=oauth-x"},
	}
	if _, err := sup.SendWith(context.Background(), "agent:a#circle:person/p1", "chat", "hello", Options{Confine: conf, Workdir: opHome}); err != nil {
		t.Fatal(err)
	}
	rec := spawns(t, log)[0]
	if rec.cwd != conf.Workdir() {
		t.Errorf("ran in %s, not its own %s", rec.cwd, conf.Workdir())
	}
	args := nulList(t, log+".argv")
	for flag, want := range map[string]string{
		"--tools":           "",
		"--permission-mode": "dontAsk",
		"--allowedTools":    "mcp__karmax__memory_retrieve,mcp__karmax__comms_send",
		"--mcp-config":      conf.MCPConfig,
	} {
		if got, ok := flagValue(args, flag); !ok || got != want {
			t.Errorf("%s = %q (there: %v), want %q", flag, got, ok, want)
		}
	}
	for _, flag := range []string{"--restricted", "--strict-mcp-config"} {
		if !slices.Contains(args, flag) {
			t.Errorf("no %s in %q", flag, args)
		}
	}
	for _, flag := range []string{"--dangerously-skip-permissions", "--add-dir", "--settings", "--plugin-dir", "--setting-sources"} {
		if slices.Contains(args, flag) {
			t.Errorf("%s is given to a confined session: %q", flag, args)
		}
	}
	if n := strings.Count(strings.Join(args, " "), "--mcp-config"); n != 1 {
		t.Errorf("%d MCP configs: %q", n, args)
	}

	env := map[string]string{}
	for _, kv := range nulList(t, envFile) {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	for k, want := range map[string]string{
		"HOME": home, "CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"),
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1", "CLAUDE_CODE_OAUTH_TOKEN": "oauth-x",
	} {
		if env[k] != want {
			t.Errorf("%s=%q, want %q", k, env[k], want)
		}
	}
	for _, k := range []string{"KARMAX_API_TOKEN", "ANTHROPIC_API_KEY", "GITHUB_TOKEN"} {
		if v, ok := env[k]; ok {
			t.Errorf("the confined process has %s=%s", k, v)
		}
	}
	for k, v := range env {
		if strings.Contains(v, opHome) {
			t.Errorf("%s names the operator's home: %s", k, v)
		}
	}
}

// One key is one circle's session: the operator's own sessions are as before.
func TestAnUnconfinedSessionIsAsBefore(t *testing.T) {
	bin, log, _ := envCLI(t)
	sup := homelessSupervisor(t, bin, newMemStore(), t.TempDir(), nil)
	if _, err := sup.SendWith(context.Background(), "agent:a", "chat", "hello", Options{}); err != nil {
		t.Fatal(err)
	}
	args := nulList(t, log+".argv")
	if !slices.Contains(args, "--dangerously-skip-permissions") || slices.Contains(args, "--restricted") {
		t.Fatalf("args %q", args)
	}
}

// A confinement without a home of its own is refused, not run in another's.
func TestAConfinedSessionNeedsAHomeOfItsOwn(t *testing.T) {
	bin, _, _ := envCLI(t)
	sup := homelessSupervisor(t, bin, newMemStore(), t.TempDir(), nil)
	op, _ := os.UserHomeDir()
	for _, home := range []string{"", "relative/dir", op} {
		if _, err := sup.SendWith(context.Background(), "agent:a#circle:person/p2", "chat", "hello", Options{Confine: &Confine{Home: home}}); err == nil {
			t.Errorf("home %q was taken", home)
		}
	}
}

// A confined key opens only confined, an operator's key never is, and a
// confined session that died is not revived without its confinement.
func TestAConfinedKeyIsConfinedForLife(t *testing.T) {
	bin, log, _ := envCLI(t)
	st := newMemStore()
	sup := homelessSupervisor(t, bin, st, t.TempDir(), func(c *Config) {
		c.Policies["resident"] = Policy{Resident: true, TurnTimeout: 5e9}
	})
	ctx := context.Background()
	key := "agent:a#circle:group/g1"
	if _, err := sup.SendWith(ctx, key, "resident", "hello", Options{}); err == nil {
		t.Fatal("a confined key opened unconfined")
	}
	conf := &Confine{Home: filepath.Join(t.TempDir(), "g1"), MCPConfig: "{}", Tools: []string{"mcp__karmax__comms_send"}}
	if _, err := sup.SendWith(ctx, "agent:a", "resident", "hello", Options{Confine: conf}); err == nil {
		t.Fatal("the operator's key opened confined")
	}
	if _, err := sup.SendWith(ctx, key, "resident", "hello", Options{Confine: conf}); err != nil {
		t.Fatal(err)
	}
	sup.Close(key)
	before := len(spawns(t, log))
	sup.ReviveResident(ctx)
	if n := len(spawns(t, log)); n != before {
		t.Fatalf("a confined session was revived without its confinement: %d spawns", n-before)
	}
	// Its next turn resumes it, confined, by its id.
	if _, err := sup.SendWith(ctx, key, "resident", "again", Options{Confine: conf}); err != nil {
		t.Fatal(err)
	}
	args := nulList(t, log+".argv")
	if !slices.Contains(args, "--resume") || !slices.Contains(args, "--restricted") {
		t.Fatalf("args %q", args)
	}
}

// What a confined session is started with never names the operator's own
// config, even if a Session carried it.
func TestConfinedArgsIgnoreTheOperatorsConfig(t *testing.T) {
	s := &Session{ID: "x", Confine: &Confine{Home: "/h", MCPConfig: `{"mcpServers":{"karmax":{}}}`, Tools: []string{"mcp__karmax__comms_send"}},
		MCPConfig: "OPERATORS-MCP", OnlyMCPConfig: "OPERATORS-ONLY", Settings: "OPERATORS-SETTINGS",
		PluginDirs: []string{"OPERATORS-PLUGIN"}, SkillsDir: "OPERATORS-SKILLS"}
	args := strings.Join(spawnArgs(s, false, ""), " ")
	if strings.Contains(args, "OPERATORS-") {
		t.Fatalf("args %s", args)
	}
}

// A confined session is not even tried by the revival of resident sessions.
func TestReviveDoesNotTryAConfinedSession(t *testing.T) {
	bin, _, _ := envCLI(t)
	st := newMemStore()
	var logged []string
	sup := homelessSupervisor(t, bin, st, t.TempDir(), func(c *Config) {
		c.Policies["resident"] = Policy{Resident: true, TurnTimeout: 5e9}
	})
	sup.log = logFunc(func(msg string, kv ...any) { logged = append(logged, msg) })
	conf := &Confine{Home: filepath.Join(t.TempDir(), "g"), MCPConfig: "{}", Tools: []string{"mcp__karmax__comms_send"}}
	if _, err := sup.SendWith(context.Background(), "agent:a#circle:group/g", "resident", "hello", Options{Confine: conf}); err != nil {
		t.Fatal(err)
	}
	sup.Close("agent:a#circle:group/g")
	logged = nil
	sup.ReviveResident(context.Background())
	if len(logged) != 0 {
		t.Fatalf("tried: %q", logged)
	}
}

type logFunc func(msg string, kv ...any)

func (f logFunc) Info(msg string, kv ...any) { f(msg, kv...) }
func (f logFunc) Warn(msg string, kv ...any) { f(msg, kv...) }
