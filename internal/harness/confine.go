package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Confine is a session that answers somebody other than the operator: it gets
// no shell, no file access, none of the operator's Claude Code config, memory or
// home, and only the tools of one MCP server, those its circle may use. Every
// flag here is the installed CLI's own (claude --help):
//
//	--tools ""                 no built-in tool at all; MCP tools still load
//	--restricted               no code-running tools nor WebFetch, user, project
//	                           and local settings ignored, bypassPermissions refused
//	--permission-mode dontAsk  whatever is not pre-approved is denied, not asked
//	--allowedTools a,b         the pre-approved: each of the circle's tools by name
//	--strict-mcp-config        only the servers of --mcp-config
//
// Its process sees a home of its own, empty but for what Claude Code writes
// there, and none of KARMAX's environment but the path and the locale.
type Confine struct {
	// Home is the session's own: HOME and CLAUDE_CONFIG_DIR under it, and its
	// working directory Home/work. It is made if missing.
	Home string
	// MCPConfig is the circle's one server (a file or JSON).
	MCPConfig string
	// Tools are the MCP tool names the session may call: mcp__<server>__<tool>.
	Tools []string
	// Env is what the CLI needs beyond that: its login, CLAUDE_CODE_OAUTH_TOKEN.
	// It goes to the claude process only; the MCP server's command drops it.
	Env []string
}

// ConfinedMark is in the key of every confined session, and in no other.
const ConfinedMark = "#circle:"

// IsConfinedKey reports whether key is a confined session's.
func IsConfinedKey(key string) bool { return strings.Contains(key, ConfinedMark) }

// confinedKept are the variables of KARMAX's environment a confined session
// keeps. Nothing that names the operator's home, config, tokens or keys.
var confinedKept = []string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "TZ"}

// Workdir is where the session runs.
func (c *Confine) Workdir() string { return filepath.Join(c.Home, "work") }

// environ is the confined process's whole environment, from KARMAX's.
func (c *Confine) environ(from []string) []string {
	var out []string
	for _, kv := range from {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(confinedKept, k) {
			out = append(out, kv)
		}
	}
	return append(out,
		"HOME="+c.Home,
		"CLAUDE_CONFIG_DIR="+filepath.Join(c.Home, ".claude"),
		"TMPDIR="+filepath.Join(c.Home, "tmp"),
		"XDG_CONFIG_HOME="+filepath.Join(c.Home, ".config"),
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1",
		// No telemetry, error reports or update checks: the only connection
		// it makes is to the model.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"KARMAX_SESSION=1",
	)
}

// prepare makes the session's home, and refuses one that is not its own: a
// home that is the operator's, or inside a directory the session would see.
func (c *Confine) prepare() error {
	if c.Home == "" || !filepath.IsAbs(c.Home) {
		return fmt.Errorf("harness: a confined session needs a home of its own, by an absolute path, not %q", c.Home)
	}
	if h, err := os.UserHomeDir(); err == nil && filepath.Clean(h) == filepath.Clean(c.Home) {
		return fmt.Errorf("harness: a confined session's home may not be the operator's")
	}
	for _, d := range []string{c.Workdir(), filepath.Join(c.Home, ".claude"), filepath.Join(c.Home, "tmp"), filepath.Join(c.Home, ".config")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("harness: confined home: %w", err)
		}
	}
	return nil
}

// confinedArgs is the argument list of a confined session: the stream flags
// every session has, and the confinement in place of everything else.
func confinedArgs(s *Session, resume bool, fallbackModel string) []string {
	c := s.Confine
	args := []string{
		"--print",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--restricted",
		"--tools", "",
		"--permission-mode", "dontAsk",
		"--allowedTools", strings.Join(c.Tools, ","),
		"--strict-mcp-config",
		"--mcp-config", c.MCPConfig,
	}
	if resume {
		args = append(args, "--resume", s.ID)
	} else {
		args = append(args, "--session-id", s.ID)
	}
	if s.Model != "" {
		args = append(args, "--model", s.Model)
	}
	if s.Effort != "" {
		args = append(args, "--effort", s.Effort)
	}
	if fallbackModel != "" && fallbackModel != s.Model {
		args = append(args, "--fallback-model", fallbackModel)
	}
	if s.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", s.SystemPrompt)
	}
	return args
}

// sameTools reports that two confinements show the same tools. What a circle
// may use is read at each turn, and a live session that was started with another
// list is closed, when it is idle, and resumed with the new one.
func (c *Confine) sameTools(o *Confine) bool {
	if c == nil || o == nil {
		return c == o
	}
	return slices.Equal(c.Tools, o.Tools)
}
