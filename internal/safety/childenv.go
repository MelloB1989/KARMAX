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
// This keeps the variables away. It is no wall: a process of the same user can
// still read the file they came from.

// KARMAX_SESSION_ENV=strict hands on only what is on the lists.
const (
	SessionEnvVar = "KARMAX_SESSION_ENV"
	strictEnv     = "strict"
)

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
	"KARMAX_WORK_ACTOR": true,
	"WACLI_API":         true, "WACLI_HOME": true, "WACLI_PATH": true, "GOG_HOME": true, "GOG_PATH": true, "GWS_CONFIG_DIRS": true, "FLEET_NAME": true,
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

// mayInherit is false for what no child is given, whatever the setting: the
// secrets that vouch for a message, and the key of the decision model, whose
// calls have to pass KARMAX's own count.
func mayInherit(name, value string) bool {
	up := strings.ToUpper(name)
	if up == "TYPESAFE_API_KEY" {
		return false
	}
	if strings.Contains(up, "WEBHOOK") && slices.ContainsFunc([]string{"SECRET", "TOKEN", "KEY"}, func(s string) bool { return strings.Contains(up, s) }) {
		return false
	}
	withheld.RLock()
	defer withheld.RUnlock()
	return !withheld.values[value]
}

// listed: a child needs it by name.
func listed(name string) bool {
	return harnessAllowed[name] || childAllowed[name] || strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "XDG_") || slices.Contains(passed(), name)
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

func strict() bool { return strings.EqualFold(strings.TrimSpace(os.Getenv(SessionEnvVar)), strictEnv) }

// ChildEnv is the environment for a process of a session, a task, a loop or a
// tool.
func ChildEnv() []string {
	only := strict()
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, value, _ := strings.Cut(kv, "=")
		return !mayInherit(name, value) || only && !listed(name)
	})
}

// NoToken is for a session that is given no token of its own. The karmax
// command reads the operator's from a file when the variable is not set, and
// leaves one alone that is set to nothing. Strict only, and not when the
// operator lets the variable through by name.
func NoToken() []string {
	const name = "KARMAX_API_TOKEN"
	if !strict() || slices.Contains(passed(), name) {
		return nil
	}
	return []string{name + "="}
}

// Command is exec.CommandContext with ChildEnv.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = ChildEnv()
	return cmd
}

// UnlistedEnv names what ChildEnv still hands on although no child is known to
// need it: what the strict setting would take away. Never the values.
func UnlistedEnv() (names []string) {
	for _, kv := range ChildEnv() {
		if name, _, _ := strings.Cut(kv, "="); name != "" && !listed(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
