package desk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// MaxTranscript bounds a Claude Code transcript copied for keeping, and transcriptTimeout a copy as another user.
const (
	MaxTranscript     = 4 << 30
	transcriptTimeout = 5 * time.Minute
)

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

// CopyTranscript writes a Claude Code session's transcript to w as it reads it: the desk's own ClaudeDir's, or with
// user that user's ~/.claude's. No transcript is os.ErrNotExist; with any error w holds only a part.
func (m *Manager) CopyTranscript(ctx context.Context, user, id string, w io.Writer) error {
	if !sessionID.MatchString(id) {
		return fmt.Errorf("%w: session id %q", ErrInvalid, id)
	}
	if user != "" {
		return m.copyTranscriptAs(ctx, user, id, w)
	}
	path := m.transcriptPath(id)
	if path == "" {
		return fmt.Errorf("transcript %s: %w", id, os.ErrNotExist)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(&atMost{w: w, left: MaxTranscript}, f)
	return err
}

// copyTranscriptAs is CopyTranscript from a user's own ~/.claude, read as that user.
func (m *Manager) copyTranscriptAs(ctx context.Context, user, id string, w io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, transcriptTimeout)
	defer cancel()
	leave, err := m.gates.enter(ctx, user)
	if err != nil {
		return err
	}
	argv := m.sudoArgvFor(transcriptTimeout, user, "/bin/sh", "-c",
		`n=; for f in "$HOME"/.claude/projects/*/"$1".jsonl; do [ -f "$f" ] && { [ -z "$n" ] || [ "$f" -nt "$n" ]; } && n=$f; done; [ -n "$n" ] || exit 3; exec cat "$n"`, "sh", id)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	errb := &capped{max: 64 << 10}
	cmd.Dir, cmd.WaitDelay, cmd.Stdout, cmd.Stderr = "/", time.Second, &atMost{w: w, left: MaxTranscript}, errb
	err = cmd.Run()
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	leave(err)
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		return fmt.Errorf("transcript %s of %s: %w", id, user, os.ErrNotExist)
	case err != nil:
		return fmt.Errorf("transcript %s as %s: %w (%s)", id, user, err, strings.TrimSpace(errb.b.String()))
	}
	return nil
}

// atMost passes on no more than left bytes: what is longer fails the copy.
type atMost struct {
	w    io.Writer
	left int64
}

func (a *atMost) Write(p []byte) (int, error) {
	if int64(len(p)) > a.left {
		return 0, fmt.Errorf("it is over %d bytes", int64(MaxTranscript))
	}
	n, err := a.w.Write(p)
	a.left -= int64(n)
	return n, err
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
// An error is not a no: the desk could not look.
func (m *Manager) Resumable(user, id string) (bool, error) {
	if user == "" {
		return m.resumable(id), nil
	}
	return m.lookResumableAs(user, id)
}

// Running says tmux runs a session by this name, whether or not desk.json still has its record. A tmux that does not
// say is a yes: nothing is taken for ended on a guess.
func (m *Manager) Running(ctx context.Context, name string) bool {
	_, err := m.tmux(ctx, "has-session", "-t", "="+name)
	return err == nil || !gone(err)
}

// EndedByHand says a session by this name was ended through the desk (End, or with its workspace) and none was made
// since: it is not one that was lost.
func (m *Manager) EndedByHand(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadAll()
	return slices.Contains(m.st.Ended, name)
}
