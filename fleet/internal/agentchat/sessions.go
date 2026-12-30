package agentchat

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Claude Code's own session of a chat, with the tools' results that the
// messages do not have, as fleetd keeps it between two turns: one file for a
// chat, <chat>.<session>.jsonl, there as long as the chat is.

// maxSession is the largest that is kept; a chat beyond it goes on from what was said.
const maxSession = 32 << 20

// maxSessions is the most that is kept of one login: beyond it the chats
// longest without a word go on from what was said.
const maxSessions = 512 << 20

// PoolHost is a Host whose chats can move, and whose turns have commands.
type PoolHost interface {
	Host
	// Session is a session of Claude Code's as the chat's user has it, at most maxSession of it and one byte.
	Session(ctx context.Context, chat, session string) ([]byte, error)
	// Restore puts one back; ErrUnready when the chat has no files there.
	Restore(ctx context.Context, chat, session string, size int64, from io.Reader) error
	// Call waits a while for what a turn asks of its commands; one with no ID is none.
	Call(ctx context.Context, chat string) (Call, error)
	// Command runs a program for a chat's turn, apart from the chat's user, with env in its environment alone.
	Command(ctx context.Context, chat, turn string, env map[string][]byte, argv []string) (Output, error)
	// Answer gives a call its result.
	Answer(ctx context.Context, chat, id, text string) error
}

func (m *Manager) sessionPath(chat, session string) string {
	return filepath.Join(m.Sessions, chat+"."+session+".jsonl")
}

func (m *Manager) stored(chat, session string) bool {
	if m.Sessions == "" || session == "" {
		return false
	}
	fi, err := os.Lstat(m.sessionPath(chat, session))
	return err == nil && fi.Mode().IsRegular()
}

// keepSession takes a chat's session from its agent. Without it the chat goes
// on all the same: from the agent's own while that has it, else from what was said.
//
// It says whether the chat may go on from the session at all. What a turn was
// lent is forgotten with the turn, so a session of one that was lent something
// is looked through now or never used again.
func (m *Manager) keepSession(ctx context.Context, c Chat, agent, session string) (use bool) {
	h, ok := m.Host(agent).(PoolHost)
	m.mu.Lock()
	x := m.chats[c.ID]
	clear := x == nil || x.Turn == nil || len(x.Turn.Lent) == 0
	m.mu.Unlock()
	if !ok || m.Sessions == "" {
		return clear
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	b, err := h.Session(ctx, c.ID, session)
	switch {
	case err != nil:
	case len(b) == 0 || len(b) > maxSession:
		err = fmt.Errorf("it has %d bytes, of at most %d", len(b), maxSession)
	case m.keysOf(c.ID).in(string(b)):
		err = errors.New("it has a lent secret in it")
	default:
		clear = true
		err = m.store(c.ID, session, b)
	}
	if err != nil {
		m.Log("chat %s: its session on %s is not kept: %v", c.ID, agent, err)
	}
	return clear
}

// store writes a session's file whole or not at all, unless the chat ended meanwhile.
func (m *Manager) store(chat, session string, b []byte) error {
	if err := os.MkdirAll(m.Sessions, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(m.Sessions, chat+".part-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if x := m.chats[chat]; x == nil || !x.Ended.IsZero() {
		return nil
	}
	m.makeRoom(chat, int64(len(b)))
	return os.Rename(f.Name(), m.sessionPath(chat, session))
}

// makeRoom removes sessions of a chat's owner, those of the chats longest
// without a word first, until one of so many bytes fits. m.mu is held.
func (m *Manager) makeRoom(chat string, size int64) {
	type file struct {
		of   *Chat
		size int64
	}
	var have []file
	most := cmp.Or(m.mostKept, maxSessions)
	for _, c := range m.chats {
		if c.ID == chat || !strings.EqualFold(c.Owner, m.chats[chat].Owner) || c.Session == "" {
			continue
		}
		if fi, err := os.Lstat(m.sessionPath(c.ID, c.Session)); err == nil {
			have, size = append(have, file{c, fi.Size()}), size+fi.Size()
		}
	}
	slices.SortFunc(have, func(a, b file) int { return a.of.Last.Compare(b.of.Last) })
	for _, f := range have {
		if size <= most {
			return
		}
		m.Log("chat %s: its session is let go: %s has more than %d MB of them", f.of.ID, f.of.Owner, most>>20)
		m.dropSessions(f.of.ID, "")
		size -= f.size
	}
}

// dropSessions removes what is kept of a chat but one session, "" for all.
func (m *Manager) dropSessions(chat, but string) {
	if m.Sessions == "" {
		return
	}
	old, _ := filepath.Glob(filepath.Join(m.Sessions, chat+".*"))
	for _, f := range old {
		if but == "" || f != m.sessionPath(chat, but) {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				m.Log("chat %s: its session is not removed: %v", chat, err)
			}
		}
	}
}

// sweepSessions removes the files of no chat, or of one that ended. m.mu is held.
func (m *Manager) sweepSessions() {
	if m.Sessions == "" {
		return
	}
	all, _ := filepath.Glob(filepath.Join(m.Sessions, "agent-*"))
	for _, f := range all {
		id, rest, _ := strings.Cut(filepath.Base(f), ".")
		if c := m.chats[id]; c == nil || !c.Ended.IsZero() || rest != c.Session+".jsonl" {
			os.Remove(f)
		}
	}
}

// bring gives a turn's agent the session it goes on from. One that is gone or
// refused leaves the turn to go on from what was said.
func (m *Manager) bring(ctx context.Context, h Host, t *Turn, c Chat) error {
	if t.Prev == "" || c.Turn.Agent == PodAgent { // a devpod has its session, or gets it with its backup
		return nil
	}
	f, err := os.Open(m.sessionPath(c.ID, t.Prev))
	if err == nil {
		defer f.Close()
		var fi os.FileInfo
		if fi, err = f.Stat(); err == nil {
			err = errors.New("this agent takes none")
			if ph, ok := h.(PoolHost); ok {
				err = ph.Restore(ctx, c.ID, t.Prev, fi.Size(), f)
			}
		}
	}
	if err == nil || errors.Is(err, ErrUnready) {
		return err
	}
	m.Log("chat %s: it goes on from what was said, its session did not get to %s: %v", c.ID, c.Turn.Agent, err)
	t.Prev = ""
	return m.prompt(t, c)
}

// asChat begins a script that does its work as the chat's own user, so that a
// link or a pipe planted in its folders leads nowhere that user cannot go.
const asChat = `set -eu; umask 077
d="$1/$2"
uid=$(stat -c %u "$d/home" 2>/dev/null) || exit 43
[ -e "$d/turns/ready" ] || exit 43
[ "$uid" -gt 0 ] || { echo "the chat's folder is root's" >&2; exit 1; }
as() {
  s=$1; shift
  timeout -k 1 "$s" setpriv --reuid "$uid" --regid "$uid" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
    env -i PATH="$PATH" HOME="$d/home" LANG=C.UTF-8 sh -c "$@"
}
`

// A session with one of the container's own keys in it stays there.
const sessionScript = asChat + `f="$d/turns/session.$$"; trap 'rm -f "$f"' EXIT
as 50 'for f in "$HOME"/.claude/projects/*/"$1".jsonl; do
  if [ -f "$f" ] && [ ! -L "$f" ]; then exec head -c "$2" "$f"; fi
done; echo "there is no such session" >&2; exit 1' sh "$3" "$4" < /dev/null > "$f"
for k in "${CLAUDE_CODE_OAUTH_TOKEN:-}" "${FLEET_TOKEN:-}" "${FLEET_AGENT_KEY:-}" "${FLEET_SANDBOX_KEY:-}" "${GH_TOKEN:-}" "${GITHUB_TOKEN:-}" "${ANTHROPIC_API_KEY:-}"; do
  [ "${#k}" -lt 8 ] && continue
  if printf '%s\n' "$k" | grep -qF -f - "$f"; then echo "it has a key of the agent's own in it" >&2; exit 1; fi
done
cat "$f"
`

// Claude Code looks for a session in a folder named after the one it runs in.
const restoreScript = asChat + `at=$(cd "$d/cwd" && pwd -P | tr -c 'A-Za-z0-9\n' -)
as 50 'p="$HOME/.claude/projects/$1"; mkdir -p "$p"; f="$p/$2.part"
  rm -f "$f"; cat > "$f"
  [ "$(wc -c < "$f")" -eq "$3" ] || { rm -f "$f"; echo "the session came in part" >&2; exit 1; }
  mv -f "$f" "$p/$2.jsonl"' sh "$at" "$3" "$4"
`

func (h Container) Session(ctx context.Context, chat, session string) ([]byte, error) {
	return h.ready(h.sh(ctx, nil, sessionScript, chat, session, strconv.Itoa(maxSession+1)))
}

func (h Container) Restore(ctx context.Context, chat, session string, size int64, from io.Reader) error {
	_, err := h.ready(h.sh(ctx, from, restoreScript, chat, session, strconv.FormatInt(size, 10)))
	return err
}

func (h Container) ready(out []byte, err error) ([]byte, error) {
	if e := (interface{ ExitCode() int })(nil); errors.As(err, &e) && e.ExitCode() == 43 {
		return nil, ErrUnready
	}
	return out, err
}

func trimmed(b []byte) string { return string(bytes.TrimSpace(b)) }
