package desk

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
)

// The hook that asks fleetd for what memory has on a message
// (internal/server/deskmemory.go). Its key is in a file of the OS user's own.

// MemoryKeyHeader carries the key of a hook.
const MemoryKeyHeader = "X-Fleet-Desk-Key"

// MemoryKeyFile is the headers a hook sends, under the user's home.
const MemoryKeyFile = ".claude/fleet/desk-memory-key"

// MemoryKey is the key of one OS user's sessions, "" being fleetd's own.
func MemoryKey(secret []byte, user string) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte("desk memory\x00" + user))
	return hex.EncodeToString(h.Sum(nil))
}

// Plain is a text as Say types it.
func Plain(text string) string { return plainMessage(text) }

// memoryHook never fails Claude Code and never keeps it waiting long. The
// message goes over standard input, and the key by its file.
const memoryHook = `k="$HOME/` + MemoryKeyFile + `"; s=$FLEET_DESK_SESSION; [ -n "$s" ] && [ -r "$k" ] || { cat >/dev/null; exit 0; }
u=$(sed -n 's/^X-Fleet-Url: //p' "$k"); curl -sf -m 2 --noproxy '*' -H @"$k" -H "X-Fleet-Desk-Session: $s" -H 'Content-Type: application/json' --data-binary @- "$u/v1/desk/memory" 2>/dev/null || :`

// memoryHeaders is the key file's text.
func (m *Manager) memoryHeaders(user string) []byte {
	return fmt.Appendf(nil, "%s: %s\nX-Fleet-Url: %s\n", MemoryKeyHeader, MemoryKey(m.MemorySecret, user), m.MemoryURL)
}

// memoryKey writes a user's key into their home, as them, and says whether
// their sessions can have the hook.
func (m *Manager) memoryKey(user string) bool {
	if m.MemoryURL == "" || len(m.MemorySecret) == 0 {
		return false
	}
	want := m.memoryHeaders(user)
	if user != "" {
		if _, err := m.runAs(context.Background(), user, bytes.NewReader(want), putHookScript, filepath.Base(MemoryKeyFile)); err != nil {
			m.logf("%s: no memory in their sessions: %v", user, err)
			return false
		}
		return true
	}
	file := filepath.Join(m.Home, MemoryKeyFile)
	if b, err := os.ReadFile(file); err == nil && bytes.Equal(b, want) {
		return true
	}
	err := os.MkdirAll(filepath.Dir(file), 0o700)
	if err == nil {
		err = os.WriteFile(file+".new", want, 0o600)
	}
	if err == nil {
		err = os.Rename(file+".new", file)
	}
	if err != nil {
		m.logf("no memory in sessions: %v", err)
	}
	return err == nil
}
