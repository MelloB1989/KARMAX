package desk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// MaxTranscript bounds a Claude Code transcript read for keeping.
const MaxTranscript = 64 << 20

// Screen is a session's last lines, ANSI kept, at most maxLines.
func (m *Manager) Screen(ctx context.Context, name string, lines int) (string, error) {
	m.mu.Lock()
	m.loadAll()
	i := m.find(name)
	m.mu.Unlock()
	if i < 0 {
		return "", fmt.Errorf("%w %q", ErrNoSession, name)
	}
	lines = max(1, min(lines, maxLines))
	return m.capture(ctx, name, lines)
}

// Transcript is a Claude Code session's transcript: in the desk's own ClaudeDir, or with user in that user's ~/.claude.
func (m *Manager) Transcript(ctx context.Context, user, id string) ([]byte, error) {
	if !sessionID.MatchString(id) {
		return nil, fmt.Errorf("%w: session id %q", ErrInvalid, id)
	}
	if user != "" {
		out, err := m.runAsUpTo(ctx, MaxTranscript+1, user, nil, `set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] && head -c `+strconv.Itoa(MaxTranscript+1)+` "$1"`, id)
		if err != nil {
			return nil, fmt.Errorf("transcript %s: %w (%w)", id, os.ErrNotExist, err)
		}
		if len(out) > MaxTranscript {
			return nil, fmt.Errorf("transcript %s is over %d bytes", id, MaxTranscript)
		}
		return out, nil
	}
	path := m.transcriptPath(id)
	if path == "" {
		return nil, fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() > MaxTranscript {
		return nil, fmt.Errorf("transcript %s is over %d bytes", id, MaxTranscript)
	}
	return os.ReadFile(path)
}

// transcriptPath is the newest transcript of session id in the desk's own ClaudeDir, "" for none.
func (m *Manager) transcriptPath(id string) string {
	hits, _ := filepath.Glob(filepath.Join(m.ClaudeDir, "projects", "*", id+".jsonl"))
	var path string
	var newest int64
	for _, h := range hits {
		if fi, err := os.Stat(h); err == nil && fi.Mode().IsRegular() && (path == "" || fi.ModTime().UnixNano() > newest) {
			path, newest = h, fi.ModTime().UnixNano()
		}
	}
	return path
}

// Resumable is whether a Claude Code session has a transcript to resume: the desk's own, or with user that user's.
func (m *Manager) Resumable(user, id string) bool {
	if user == "" {
		return m.resumable(id)
	}
	return m.resumableAs(user, id)
}

// Running says tmux runs a session by this name, whether or not desk.json still has its record.
func (m *Manager) Running(ctx context.Context, name string) bool {
	_, err := m.tmux(ctx, "has-session", "-t", "="+name)
	return err == nil
}
