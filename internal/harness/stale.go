package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// conversationGone reports a resumed process that died because the CLI has no
// such conversation: nothing of the turn was taken, so it can go to a fresh one.
func conversationGone(sess *Session, err error) bool {
	if err == nil || !sess.resumed || errors.Is(err, ErrSessionBusy) || errors.Is(err, ErrTurnNotSent) ||
		errors.Is(err, ErrTurnTimedOut) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if !sess.diedWithin(2 * time.Second) {
		return false
	}
	return strings.Contains(sess.stderr.String(), "No conversation found")
}

// clipWords is the end of what a process said, on one line, for a log or an error.
func clipWords(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = "…" + s[len(s)-300:]
	}
	return s
}

// isHome reports whether dir is the operator's home, by the session env's HOME or the process's own.
func isHome(dir string, env []string) bool {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return false
	}
	for _, home := range []string{envValue(env, "HOME"), userHome()} {
		if home != "" && filepath.Clean(home) == dir {
			return true
		}
	}
	return false
}

// envValue is key's value in env, the last one winning as it does for exec.
func envValue(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// TranscriptGoneIn is a Config.TranscriptGone that looks for the transcript in
// the CLI's config dir for env: $CLAUDE_CONFIG_DIR, or $HOME/.claude.
func TranscriptGoneIn(env []string) func(string) bool {
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	if dir == "" {
		home := envValue(env, "HOME")
		if home == "" {
			home = userHome()
		}
		if home == "" {
			return nil
		}
		dir = filepath.Join(home, ".claude")
	}
	return func(id string) bool {
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, `/\*?[`) {
			return false
		}
		m, err := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl"))
		return err == nil && len(m) == 0
	}
}
