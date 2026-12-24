package safety

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
)

// What everything else KARMAX starts for a session, a task, a loop or a tool
// inherits. Such a process runs what a model wrote after reading strangers'
// text, so it must not hold what proves to KARMAX who is speaking: with a
// webhook's secret it can sign a message of the operator's.
//
// It is made of what is on the lists here, so a secret nobody thought of stays
// behind. It is no wall: a process of the same user can still read the file the
// variables came from.

// childAllowed is what the tools of a session need by name, on top of
// harnessAllowed: gh, aws, git over ssh, gog, wacli, karmax and fleetctl keep
// their logins in files, so they need the way there and no key.
var childAllowed = map[string]bool{
	"CLAUDE_CONFIG_DIR": true, "MAX_THINKING_TOKENS": true, "ALL_PROXY": true, "all_proxy": true,
	"GIT_SSL_CAINFO": true, "REQUESTS_CA_BUNDLE": true, "AWS_CA_BUNDLE": true,
	"GH_CONFIG_DIR": true, "AWS_PROFILE": true, "AWS_DEFAULT_PROFILE": true, "AWS_REGION": true, "AWS_DEFAULT_REGION": true,
	"AWS_CONFIG_FILE": true, "AWS_SHARED_CREDENTIALS_FILE": true, "KUBECONFIG": true, "DOCKER_HOST": true, "DOCKER_CONFIG": true,
	"SSH_AUTH_SOCK": true, "SSH_AGENT_PID": true, "GIT_CONFIG_GLOBAL": true, "GNUPGHOME": true, "GPG_TTY": true,
	// systemd-run --user, which holds a session to its limits, and the desktop.
	"DBUS_SESSION_BUS_ADDRESS": true, "DISPLAY": true, "WAYLAND_DISPLAY": true, "XAUTHORITY": true,
	"GOPATH": true, "GOROOT": true, "GOBIN": true, "GOCACHE": true, "GOMODCACHE": true, "GOPROXY": true, "GOTOOLCHAIN": true, "CARGO_HOME": true,
	"RUSTUP_HOME": true, "NVM_DIR": true, "NVM_BIN": true, "PNPM_HOME": true, "BUN_INSTALL": true, "JAVA_HOME": true,
	"ANDROID_HOME": true, "ANDROID_SDK_ROOT": true, "VIRTUAL_ENV": true, "PYTHONPATH": true, "LD_LIBRARY_PATH": true,
	"EDITOR": true, "PAGER": true, "COLORTERM": true, "HOSTNAME": true, "SYSTEMROOT": true, "APPDATA": true, "LOCALAPPDATA": true,
	"KARMAX_BIN": true, "KARMAX_DATA_DIR": true, "KARMAX_WORKDIR": true, "KARMAX_SRC": true, "KARMAX_API_URL": true, "KARMAX_API_PORT": true,
	"KARMAX_WACLI_PATH": true, "KARMAX_WACLI_API_URL": true, "KARMAX_GWS_PATH": true, "KARMAX_GOG_PATH": true, "KARMAX_WORK": true,
	// Without it `karmax work` takes a session for the operator at a terminal.
	"KARMAX_WORK_ACTOR":               true,
	"WACLI_API":                       true,
	"GOOGLE_WORKSPACE_CLI_CONFIG_DIR": true, "GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND": true,
	// Which model Claude Code means by its short names.
	"ANTHROPIC_MODEL": true, "ANTHROPIC_SMALL_FAST_MODEL": true, "ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION": true,
	"ANTHROPIC_DEFAULT_OPUS_MODEL": true, "ANTHROPIC_DEFAULT_SONNET_MODEL": true, "ANTHROPIC_DEFAULT_HAIKU_MODEL": true,
	"WACLI_HOME": true, "WACLI_PATH": true, "GOG_HOME": true, "GOG_PATH": true, "GWS_CONFIG_DIRS": true, "FLEET_NAME": true,
}

// cloudLogins is how Claude Code signs in when it is told to use a cloud
// instead of an account of its own: the switch, and what that login reads.
// Without the switch none of it is a session's.
var cloudLogins = map[string][]string{
	"CLAUDE_CODE_USE_BEDROCK": {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK",
		"ANTHROPIC_BEDROCK_BASE_URL", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"},
	"CLAUDE_CODE_USE_VERTEX": {"ANTHROPIC_VERTEX_PROJECT_ID", "ANTHROPIC_VERTEX_BASE_URL", "CLOUD_ML_REGION",
		"GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT", "CLAUDE_CODE_SKIP_VERTEX_AUTH"},
}

// cloudLogin: Claude Code signs in with this variable.
func cloudLogin(name string) bool {
	for on, needs := range cloudLogins {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(on))) {
		case "", "0", "false", "no", "off":
			continue
		}
		if name == on || slices.Contains(needs, name) {
			return true
		}
	}
	return false
}

var withheld struct {
	sync.RWMutex
	values map[string]bool
}

// Withhold keeps every variable with one of these values from what KARMAX
// starts: a secret of its own may stand under any name.
func Withhold(secrets ...string) {
	withheld.Lock()
	defer withheld.Unlock()
	if withheld.values == nil {
		withheld.values = map[string]bool{}
	}
	for _, s := range secrets {
		if s != "" {
			withheld.values[s] = true
		}
	}
}

// ownSecrets are KARMAX's own keys whose names ownSecret cannot tell by.
var ownSecrets = map[string]bool{
	"TYPESAFE_API_KEY": true, "GITLOOM_API_KEY": true, "SARVAM_API_KEY": true, "GOOGLE_API_KEY": true,
	"ANTHROPIC_API_KEY": true, "ANTHROPIC_AUTH_TOKEN": true, "OPENAI_API_KEY": true, "AZURE_OPENAI_API_KEY": true, "KARMA_ANTHROPIC_BEDROCK": true,
	"SLACK_APP_TOKEN": true, "SLACK_BOT_TOKEN": true, "SLACK_USER_TOKEN": true, "SMTP_PASS": true, "KARMAX_DB_URL": true,
}

// ownSecret: the variable is KARMAX's own credential, or vouches to it for a
// message.
func ownSecret(name string) bool {
	up := strings.ToUpper(name)
	return ownSecrets[up] || (strings.HasPrefix(up, "KARMAX_") || strings.Contains(up, "WEBHOOK")) &&
		slices.ContainsFunc([]string{"SECRET", "TOKEN", "KEY", "PASSWORD"}, func(s string) bool { return strings.Contains(up, s) })
}

// mayInherit is false for what no child is given, whatever the operator lets
// through by name: KARMAX's own secrets, under that name or another.
func mayInherit(name, value string) bool {
	if ownSecret(name) {
		return false
	}
	// Shorter is a switch or a number, not a secret. And Claude Code's Bedrock
	// login may well be the key KARMAX uses for Bedrock itself.
	if len(value) >= 8 && !cloudLogin(name) {
		for _, kv := range os.Environ() {
			if n, v, _ := strings.Cut(kv, "="); v == value && ownSecret(n) {
				return false
			}
		}
	}
	withheld.RLock()
	defer withheld.RUnlock()
	return !withheld.values[value]
}

// listed: a child needs it by name.
func listed(name string) bool {
	return harnessAllowed[name] || childAllowed[name] || strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "XDG_") || cloudLogin(name) || slices.Contains(passed(), name)
}

// passed are the names the operator lets through.
func passed() (out []string) {
	for _, name := range strings.Split(os.Getenv("KARMAX_HARNESS_ENV_PASSTHROUGH"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ChildEnv is the environment for a process of a session, a task, a loop or a
// tool.
func ChildEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, value, _ := strings.Cut(kv, "=")
		return !mayInherit(name, value) || !listed(name)
	})
}

// NoToken is for a session that is given no token of its own. The karmax
// command reads the operator's from a file when the variable is not set, and
// leaves one alone that is set to nothing.
func NoToken() []string { return []string{"KARMAX_API_TOKEN="} }

// Command is exec.CommandContext with ChildEnv.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = ChildEnv()
	return cmd
}

// WithheldEnv names what KARMAX has and ChildEnv leaves out. Never the values.
func WithheldEnv() (names []string) {
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); name != "" && (!listed(name) || !mayInherit(name, value)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
