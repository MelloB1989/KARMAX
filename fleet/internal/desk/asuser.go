package desk

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// asUserTimeout bounds one call made as a session's own user.
const asUserTimeout = 15 * time.Second

// sudo is the sudo command the desk runs another user's work through.
func (m *Manager) sudo() string { return cmp.Or(m.Sudo, "sudo") }

// runAs runs a shell script as user, with that user's HOME, never asking for a password; args are $1….
func (m *Manager) runAs(ctx context.Context, user string, stdin io.Reader, script string, args ...string) ([]byte, error) {
	return m.runAsUpTo(ctx, asUserOut, user, stdin, script, args...)
}

// runAsUpTo is runAs for an answer of at most most bytes.
func (m *Manager) runAsUpTo(ctx context.Context, most int, user string, stdin io.Reader, script string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, asUserTimeout)
	defer cancel()
	leave, err := m.gates.enter(ctx, user)
	if err != nil {
		return nil, err
	}
	out, err := bounded(ctx, m.sudoArgv(user, append([]string{"/bin/sh", "-c", script, "sh"}, args...)...), stdin, most)
	leave(err)
	if err != nil {
		return out, fmt.Errorf("as %s: %w", user, err)
	}
	return out, nil
}

// userSessionsScript prints every session file in the user's ~/.claude/sessions.
const userSessionsScript = `for f in "$HOME"/.claude/sessions/*.json; do [ -f "$f" ] && head -c 65536 "$f" && echo; done; true`

// userSessions are the Claude Code sessions of user's own ~/.claude, by pid: one sudo for them all.
func (m *Manager) userSessions(ctx context.Context, user string) (map[int]claudeSession, error) {
	out, err := m.runAs(ctx, user, nil, userSessionsScript)
	if err != nil {
		m.logf("sessions of %s: %v", user, err)
		return nil, err
	}
	got := map[int]claudeSession{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var s claudeSession
		if err := dec.Decode(&s); err != nil {
			if !errors.Is(err, io.EOF) {
				m.logf("sessions of %s: %v", user, err)
			}
			return got, nil
		}
		if s.PID > 0 && sessionID.MatchString(s.ID) {
			got[s.PID] = s
		}
	}
}

// sessionIn is sessionOf for a session file another user's Claude Code wrote, read through runAs.
func sessionIn(files map[int]claudeSession, pid int) (claudeSession, bool) {
	s, ok := files[pid]
	if !ok {
		return claudeSession{}, false
	}
	if s.ProcStart != "" {
		if st, ok := procStart(pid); !ok || !sameStart(s.ProcStart, st) {
			return claudeSession{}, false
		}
	}
	return s, true
}

// resumableAs is resumable for a session of user's, whose transcripts are in their own ~/.claude.
func (m *Manager) resumableAs(user, id string) bool {
	ok, _ := m.lookResumableAs(user, id)
	return ok
}

// lookResumableAs is resumableAs that tells no transcript from one it could not look for.
func (m *Manager) lookResumableAs(user, id string) (bool, error) {
	if !sessionID.MatchString(id) {
		return false, nil
	}
	_, err := m.runAs(context.Background(), user, nil, `set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] || exit 3`, id)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 3 {
		return false, nil
	}
	return err == nil, err
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// installSkillScript writes stdin to the user's ~/.claude/skills/$1/SKILL.md, whole or not at all.
const installSkillScript = `d="$HOME/.claude/skills/$1" && mkdir -p "$d" && cat > "$d/SKILL.md.new" && mv -f "$d/SKILL.md.new" "$d/SKILL.md"`

// InstallSkill writes a Claude Code skill for the desk's sessions: into the desk's own ~/.claude, or with user into
// that user's, as them. Unchanged, it is left alone.
func (m *Manager) InstallSkill(ctx context.Context, user, name string, body []byte) error {
	if !skillName.MatchString(name) {
		return fmt.Errorf("skill name %q", name)
	}
	if user != "" {
		_, err := m.runAs(ctx, user, bytes.NewReader(body), installSkillScript, name)
		return err
	}
	if m.ClaudeDir == "" {
		return nil
	}
	dir := filepath.Join(m.ClaudeDir, "skills", name)
	file := filepath.Join(dir, "SKILL.md")
	if b, err := os.ReadFile(file); err == nil && bytes.Equal(b, body) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := file + ".new"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}
