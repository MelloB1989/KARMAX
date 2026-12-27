package desk

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"
)

// The hook that asks fleetd for what memory has on a message
// (internal/server/deskmemory.go). Each session has a key of its own, in its
// environment. A command line is read by every OS user of the host, so the key
// comes by a file that is read once and gone before Claude Code starts.

// MemoryKeyHeader carries the key of a hook.
const MemoryKeyHeader = "X-Fleet-Desk-Key"

// MemoryEnv is a session's key and fleetd's address, with a space between.
const MemoryEnv = "FLEET_DESK_MEMORY"

// MemoryKey is the key of one session: of its OS user ("" is fleetd's own), its
// name, and when it was made, so that a later one of that name has another.
func MemoryKey(secret []byte, user, session string, made time.Time) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte("desk memory\x00" + user + "\x00" + session + "\x00" + made.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(h.Sum(nil))
}

// Plain is a text as Say types it.
func Plain(text string) string { return plainMessage(text) }

// memoryHook never fails Claude Code and never keeps it waiting long. The
// message goes over standard input, and the key over a pipe.
const memoryHook = `s=$FLEET_DESK_SESSION; set -- $` + MemoryEnv + `; [ -n "$s" ] && [ $# = 2 ] || { cat >/dev/null; exit 0; }
exec 4<&0; printf '` + MemoryKeyHeader + `: %s\n' "$1" | curl -sf -m 2 --noproxy '*' -H @/dev/fd/3 -H "X-Fleet-Desk-Session: $s" -H 'Content-Type: application/json' --data-binary @- "$2/v1/desk/memory" 3<&0 0<&4 2>/dev/null || :`

// remembers says whether sessions have memory.
func (m *Manager) remembers() bool {
	return m.MemoryURL != "" && len(m.MemorySecret) > 0 && m.HookSettings != ""
}

// memoryLine lays out r's key and is the shell's line that takes it into the
// environment, "" for a session without memory.
func (m *Manager) memoryLine(r record) string {
	if !m.remembers() || !isClaude(r.Command) {
		return ""
	}
	file := filepath.Join(filepath.Dir(m.HookSettings), "desk-memory", r.Name)
	err := os.MkdirAll(filepath.Dir(file), 0o700)
	if err == nil {
		os.Remove(file) // one that is left may have another mode
		err = os.WriteFile(file, []byte(MemoryKey(m.MemorySecret, r.User, r.Name, r.Created)+" "+m.MemoryURL), 0o600)
	}
	if err != nil {
		m.logf("%s: no memory in it: %v", r.Name, err)
		return ""
	}
	return takeMemory(shq(file))
}

// takeMemory is a shell's line that takes the key out of a file, a word of the shell's.
func takeMemory(file string) string {
	return MemoryEnv + `=$(cat ` + file + ` 2>/dev/null); rm -f ` + file + `; export ` + MemoryEnv + "; "
}

// handMemory is what a pane's own shell runs to hand its key to the session's
// OS user, and what that user's shell runs to take it.
func (m *Manager) handMemory(r record) (hand, take string) {
	line := m.memoryLine(r)
	if line == "" {
		return "", ""
	}
	file := `"$HOME/.claude/fleet/memory-` + r.Name + `"`
	put := `umask 077; mkdir -p "$HOME/.claude/fleet"; rm -f ` + file + `; cat >` + file
	return line + `printf %s "$` + MemoryEnv + `" | ` + shq(m.sudo()) + " -n -u " + shq(r.User) + " -H -- /bin/sh -c " + shq(put) + "; unset " + MemoryEnv + "; ", takeMemory(file)
}
