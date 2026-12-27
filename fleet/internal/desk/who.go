package desk

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Who typed a prompt: no line can be put before what is typed or pasted at a
// session's terminal, so a hook adds it as context. fleetd writes whose Enter
// goes to a session into a file, before the Enter itself, and Claude Code runs
// the hook as it takes the Enter, also while a turn runs. The hook reads the
// file and asks nobody: with fleetd away it is as quick.

// whoTyped is the hook's part of a shell script: $p is its payload, $w the
// session's file, $h the host's. Words that name their writer themselves (Say's,
// another session's) get no second line; a "From:" that somebody typed does.
const whoTyped = `
who_typed() {
	l=$(printf '%s\n' "$p" | sed -n 's/.*"prompt" *: *"\([^"\\]*\).*/\1/p' | head -n 1)
	case "$l" in
	"<cross-session-message"*|"Another Claude session sent"*|"<task-notification"*) return ;;
	"From: "*) grep -qxF -- "$l" "$w.said" 2>/dev/null && return ;;
	esac
	now=$(date +%s); at=0; by=
	if [ -r "$w" ]; then { IFS= read -r at; IFS= read -r by; } <"$w"; fi
	case "$at" in ""|*[!0-9]*) at=0 ;; esac
	if [ $((now - at)) -gt 2 ]; then # not by way of fleetd: a client of the host's own tmux?
		by=
		if [ -n "${TMUX:-}" ] && [ -n "$h" ] && command -v tmux >/dev/null; then
			lim=; command -v timeout >/dev/null && lim="timeout 0.1"
			own=$($lim tmux list-clients -t "=$s" -F '#{client_activity} #{client_pid}' 2>/dev/null | while read -r a c; do
				[ $((now - a)) -le 2 ] || continue
				$lim ps eww -o command= -p "$c" 2>/dev/null | grep -q FLEET_TERM= || { echo y; break; }
			done)
			if [ -n "$own" ] && [ -r "$h" ]; then IFS= read -r by <"$h"; fi
		fi
	fi
	[ -z "$by" ] || printf 'This message was typed at the terminal of this session, by the person fleetd names here:\n%s\n' "$by"
}
`

// whoScript is the hook of a session of another OS user, who cannot read the desk's notes.
const whoScript = `#!/bin/sh
# fleetd's desk: who typed a prompt (fleet/internal/desk/who.go). Written by fleetd.
s=$FLEET_DESK_SESSION; w=${FLEET_DESK_WHO:-}; h=
p=$(cat)
[ -n "$w" ] || exit 0
` + whoTyped + `who_typed
exit 0
`

// atHost is who works at the host itself.
func (m *Manager) atHost() who.Person {
	if m.AtHost != nil {
		return m.AtHost()
	}
	return who.Of(nil, who.Host, "", who.Admin, who.Terminal)
}

// whoFile is where a session's hook reads who typed. One of another OS user
// reads it in a folder that lists nothing, under a name only the session has.
func (m *Manager) whoFile(name, user string) string {
	if user == "" {
		return filepath.Join(m.notesDir(), ".who", name)
	}
	key := m.whoKey()
	if key == nil {
		return ""
	}
	sum := sha256.Sum256(append(key, name...))
	return filepath.Join(os.TempDir(), "fleet-desk-"+strconv.Itoa(os.Getuid()), hex.EncodeToString(sum[:16]))
}

// whoKey is the desk's secret for those names, made once; nil when it cannot be kept.
func (m *Manager) whoKey() []byte {
	if m.State == "" {
		return nil
	}
	m.whoMu.Lock()
	defer m.whoMu.Unlock()
	p := filepath.Join(filepath.Dir(m.State), "desk-who.key")
	if b, err := os.ReadFile(p); err == nil && len(b) == 32 {
		return b
	}
	b := make([]byte, 32)
	rand.Read(b)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		m.logf("who types: %v", err)
		return nil
	}
	return b
}

// whoFileOf is whoFile of a session by name, "" for none.
func (m *Manager) whoFileOf(name string) string {
	m.mu.Lock()
	m.loadAll()
	i := m.find(name)
	user := ""
	if i >= 0 {
		user = m.st.Sessions[i].User
	}
	m.mu.Unlock()
	if i < 0 {
		return ""
	}
	return m.whoFile(name, user)
}

// putWho writes one of these files, whole. Another user's hook may read it, and not list its folder.
func (m *Manager) putWho(path, text string) {
	dir, dirMode, mode := filepath.Dir(path), os.FileMode(0o700), os.FileMode(0o600)
	if !strings.HasPrefix(path, m.notesDir()+string(filepath.Separator)) {
		dirMode, mode = 0o711, 0o644
	}
	err := os.MkdirAll(dir, dirMode)
	if fi, e := os.Lstat(dir); err == nil && (e != nil || !fi.IsDir()) {
		err = os.ErrInvalid
	}
	if err == nil {
		err = os.Chmod(dir, dirMode) // somebody else's folder of that name refuses it
	}
	var tmp string
	if err == nil {
		tmp = path + "." + randHex(4)
		if err = os.WriteFile(tmp, []byte(text), mode); err == nil {
			_ = os.Chmod(tmp, mode) // whatever the umask
			err = os.Rename(tmp, path)
		}
	}
	if err != nil {
		os.Remove(tmp)
		m.logf("who types: %v", err)
	}
}

// Typist is called with what by types into a session, before the session has
// it: an Enter leaves by's line for the session's hook.
func (m *Manager) Typist(name string, by who.Person) func(keys []byte) {
	path := m.whoFileOf(name)
	if path == "" {
		return func([]byte) {}
	}
	by.Way = who.Terminal
	m.putHost()
	return func(keys []byte) {
		if bytes.ContainsAny(keys, "\r\n") || bytes.Contains(keys, []byte("\x1b[13")) { // and as the kitty protocol has it
			m.putWho(path, strconv.FormatInt(time.Now().Unix(), 10)+"\n"+by.Line()+"\n")
		}
	}
}

// putHost leaves the line of whoever works at the host itself.
func (m *Manager) putHost() {
	m.putWho(filepath.Join(m.notesDir(), ".who", ".host"), m.atHost().Line()+"\n")
}

// saidKept is how many lines of Say's a session's hook knows again.
const saidKept = 50

// saidBy has a session's hook know the line of a message that fleetd pastes.
func (m *Manager) saidBy(ctx context.Context, name, text string) {
	line, _, _ := strings.Cut(text, "\n")
	if i := strings.IndexAny(line, `"\`); i >= 0 { // as far as the hook reads it out of JSON
		line = line[:i]
	}
	path := m.whoFileOf(name)
	if path == "" || !strings.HasPrefix(line, "From: ") || ctx.Err() != nil {
		return
	}
	m.saidMu.Lock()
	defer m.saidMu.Unlock()
	b, _ := os.ReadFile(path + ".said")
	var lines []string
	for l := range strings.Lines(string(b)) {
		if l = strings.TrimSuffix(l, "\n"); l != line {
			lines = append(lines, l)
		}
	}
	lines = append(lines, line)
	m.putWho(path+".said", strings.Join(lines[max(0, len(lines)-saidKept):], "\n")+"\n")
}

// forgetWho removes a session's files: it ended, or its Claude Code did.
func (m *Manager) forgetWho(name string) {
	for _, user := range []string{"", "another"} {
		if p := m.whoFile(name, user); p != "" {
			os.Remove(p)
			os.Remove(p + ".said")
		}
	}
}
