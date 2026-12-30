package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Claude Code says what it needs through its hooks: every Claude Code the
// desk starts runs with --settings HookSettings, whose hooks run
// HookScript at a notification (it needs a permission, asks something, or
// waits for the operator), at the end of each turn, and when the operator
// sends a prompt. The script leaves a note for the session (tmux gives it
// FLEET_DESK_SESSION), which the list reads: a prompt's note says nothing,
// and the prompt itself is never kept.

// hookScript is HookScript: it never fails Claude Code, and keeps only a
// notification's payload (Claude Code's message), never a prompt.
var hookScript = `#!/bin/sh
# fleetd's desk: Claude Code's hooks leave a note of what it needs
# (fleet/internal/desk/notes.go). Written by fleetd.
s=$FLEET_DESK_SESSION
case "$s" in ""|*/*|.*) cat >/dev/null; exit 0 ;; esac
d=${FLEET_DESK_NOTES:-$HOME/.karmax/fleet/desk-notes}
if [ "$1" = tool ]; then
	# a subagent's tool is not its session's turn; a note saying a turn runs is not written again
	grep -c '"agent_id" *: *"[^"]' >/dev/null 2>&1 && exit 0
	e=
	[ -r "$d/$s" ] && read -r e _ 2>/dev/null <"$d/$s"
	case "$e" in prompt|tool) exit 0 ;; esac
fi
mkdir -p "$d" 2>/dev/null || { cat >/dev/null; exit 0; }
case "$s:$1" in lead-*:prompt|lead-*:tool|lead-*:stop) # when a lead worked (LeadTurns)
	mkdir -p "$d/.turns" 2>/dev/null && printf '%s %s\n' "$1" "$(date +%s)" >>"$d/.turns/$s" 2>/dev/null ;;
esac
t="$d/.$s.$$"
if [ "$1" = notification ]; then
	{ printf '%s %s\n' "$1" "$(date +%s)"; cat; } >"$t" 2>/dev/null
else
	p=$(cat)
	printf '%s %s\n' "$1" "$(date +%s)" >"$t" 2>/dev/null
fi
mv -f "$t" "$d/$s" 2>/dev/null
[ "$1" = prompt ] || exit 0
w="$d/.who/$s"; h="$d/.who/.host"; u="$w.used"
mkdir -p "$d/.who" 2>/dev/null
` + whoTyped + `who_typed
exit 0
`

// neverFails ends a hook's command with 0 whatever its script does: Claude Code
// takes exit 2 for "block this prompt", and a shell ends with 2 on a script it cannot parse.
const neverFails = " || :"

// hookSettings is HookSettings for the note script and the continue script at their paths; without a note script (a
// session of another OS user, who cannot write the desk's notes) it has only the hooks that keep a session going.
func hookSettings(script, cont, typed string, memory bool) []byte {
	cmd := func(ev string) []map[string]any {
		return []map[string]any{{"hooks": []map[string]any{{"type": "command", "command": shq(script) + " " + ev + neverFails, "timeout": 10}}}}
	}
	tool := cmd("tool") // a turn begun without a prompt; sessions started before it never get it
	tool[0]["matcher"] = "*"
	hooks := map[string]any{
		"StopFailure":       []claudehooks.Entry{claudehooks.StopFailure(cont)},
		"PermissionRequest": []claudehooks.Entry{claudehooks.PermissionRequest()},
		// What the line before each message means: at the start, and again when the context was emptied.
		"SessionStart": []map[string]any{{"hooks": []map[string]any{{"type": "command", "command": "printf %s " + shq(who.Rules), "timeout": 10}}}},
	}
	if script != "" {
		hooks["Notification"], hooks["Stop"], hooks["UserPromptSubmit"] = cmd("notification"), cmd("stop"), cmd("prompt")
		hooks["PreToolUse"] = tool
	} else if typed != "" {
		hooks["UserPromptSubmit"] = []map[string]any{{"hooks": []map[string]any{{"type": "command", "command": shq(typed) + neverFails, "timeout": 1}}}}
	}
	if memory { // an entry of its own: Claude Code runs each, and adds what it prints
		had, _ := hooks["UserPromptSubmit"].([]map[string]any)
		hooks["UserPromptSubmit"] = append(had, map[string]any{"hooks": []map[string]any{{"type": "command", "command": memoryHook, "timeout": 5}}})
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// The model opens no plan mode by itself; ExitPlanMode stays for a person who turned it on.
	enc.Encode(map[string]any{"permissions": map[string]any{"deny": []string{"EnterPlanMode"}}, "hooks": hooks})
	return b.Bytes()
}

// continueScript is where the StopFailure hook's script is written, beside the note script.
func (m *Manager) continueScript() string {
	return filepath.Join(filepath.Dir(m.HookScript), "desk-continue.sh")
}

// putHookScript writes stdin to $HOME/.claude/fleet/$1, whole, and prints its path.
const putHookScript = `d="$HOME/.claude/fleet" && mkdir -p "$d" && cat >"$d/$1.new" && chmod 700 "$d/$1.new" && mv -f "$d/$1.new" "$d/$1" && printf %s "$d/$1"`

// keepHooks remembers user's hooks' settings file for their sessions' lines. m.mu is held.
func (m *Manager) keepHooks(user, file string) {
	if m.hookFile == nil {
		m.hookFile = map[string]string{}
	}
	m.hookFile[user] = file
}

// userHooks writes the hooks into user's own ~/.claude, as them, and returns the settings file; "" without.
func (m *Manager) userHooks(user string) string {
	m.userPersona(user)
	if m.HookSettings == "" || m.HookScript == "" {
		return ""
	}
	cont, err := m.runAs(context.Background(), user, bytes.NewReader(claudehooks.Continue), putHookScript, "desk-continue.sh")
	var typed []byte
	if err == nil {
		typed, err = m.runAs(context.Background(), user, strings.NewReader(whoScript), putHookScript, "desk-who.sh")
	}
	if err == nil {
		var file []byte
		if file, err = m.runAs(context.Background(), user, bytes.NewReader(hookSettings("", string(cont), string(typed), m.remembers())), putHookScript, hookSettingsFile); err == nil {
			return string(file)
		}
	}
	m.logf("hooks of %s: %v", user, err)
	return ""
}

// hooks writes HookScript and HookSettings when they are not as they
// should be, and says whether Claude Code may be given them.
func (m *Manager) hooks() bool {
	if m.HookSettings == "" || m.HookScript == "" {
		return false
	}
	ok := func(path string, want []byte, mode os.FileMode) bool {
		if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, want) {
			return true
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			m.logf("hooks: %v", err)
			return false
		}
		tmp := path + ".new"
		if err := os.WriteFile(tmp, want, mode); err != nil {
			m.logf("hooks: %v", err)
			return false
		}
		if err := os.Rename(tmp, path); err != nil {
			m.logf("hooks: %v", err)
			return false
		}
		return true
	}
	return ok(m.HookScript, []byte(hookScript), 0o700) && ok(m.continueScript(), claudehooks.Continue, 0o700) &&
		ok(m.HookSettings, hookSettings(m.HookScript, m.continueScript(), "", m.remembers()), 0o600)
}

func (m *Manager) notesDir() string {
	if m.Notes != "" {
		return m.Notes
	}
	return filepath.Join(filepath.Dir(m.State), "desk-notes")
}

// noteCache is each session's note as last read, by its file's time and
// size: the list reads a file again only when the hook wrote it again.
type noteCache struct {
	mu sync.Mutex
	m  map[string]noteSeen
}

type noteSeen struct {
	mod  time.Time
	size int64
	note *fleetapi.DeskNote
	over bool // turnOver
}

// note is what session name's Claude Code last said it needs, nil for
// nothing (it was answered, or no hook ran), when its file was written, and turnOver.
func (m *Manager) note(name string) (*fleetapi.DeskNote, time.Time, bool) {
	p := filepath.Join(m.notesDir(), name)
	fi, err := os.Stat(p)
	m.notes.mu.Lock()
	defer m.notes.mu.Unlock()
	if m.notes.m == nil {
		m.notes.m = map[string]noteSeen{}
	}
	if err != nil {
		delete(m.notes.m, name)
		return nil, time.Time{}, false
	}
	old, seen := m.notes.m[name]
	if seen && old.mod.Equal(fi.ModTime()) && old.size == fi.Size() {
		return old.note, old.mod, old.over
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return old.note, old.mod, old.over
	}
	n := parseNote(b, old.note)
	over := n != nil && turnOver(b)
	m.notes.m[name] = noteSeen{mod: fi.ModTime(), size: fi.Size(), note: n, over: over}
	return n, fi.ModTime(), over
}

// turnOver says a note's event ended the turn (Stop, or the idle reminder), from the file alone so a restart agrees.
func turnOver(b []byte) bool {
	head, rest, _ := bytes.Cut(b, []byte("\n"))
	ev, _, _ := strings.Cut(string(head), " ")
	switch ev {
	case "stop":
		return true
	case "notification":
		var p struct {
			Type string `json:"notification_type"`
		}
		json.Unmarshal(rest, &p)
		return p.Type == "idle_prompt"
	}
	return false
}

// settleFor is how long a turn's end stands before a busy file reads background: a turn's own idle stamp may come just after its Stop.
const settleFor = time.Second

// turnStatus is background while the file still says busy from before the turn's end, else the file's status.
func turnStatus(p pane, over bool, at, now time.Time) string {
	if p.status == fleetapi.StatusWorking && over && !p.statusAt.After(at) && !now.Before(at.Add(settleFor)) {
		return fleetapi.StatusBackground
	}
	return p.status
}

// answeredAfter is how much later than a need Claude Code's status must be to have moved past it.
const answeredAfter = time.Second

// standing is a note unless it is a need Claude Code has since moved past: it went back to work, or idle.
func standing(n *fleetapi.DeskNote, at time.Time, p pane) *fleetapi.DeskNote {
	if n != nil && n.Kind == fleetapi.NoteNeeds && p.status != "" && p.status != fleetapi.StatusWaiting &&
		!p.statusAt.IsZero() && !p.statusAt.Before(at.Add(answeredAfter)) {
		return nil
	}
	return n
}

// parseNote is a hook's note ("<event> <unix seconds>", then a
// notification's payload). Claude Code's reminder that it still waits
// (idle_prompt), after a turn that ended, is not news: the earlier note
// stands.
func parseNote(b []byte, prev *fleetapi.DeskNote) *fleetapi.DeskNote {
	head, rest, _ := bytes.Cut(b, []byte("\n"))
	f := strings.Fields(string(head))
	if len(f) != 2 {
		return nil
	}
	sec, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil {
		return nil
	}
	at := time.Unix(sec, 0).UTC()
	switch f[0] {
	case "stop":
		return &fleetapi.DeskNote{Kind: fleetapi.NoteDone, Text: "finished its turn", At: at}
	case "notification":
		var p struct {
			Message string `json:"message"`
			Type    string `json:"notification_type"`
		}
		json.Unmarshal(rest, &p)
		if p.Type == "idle_prompt" && prev != nil && prev.Kind == fleetapi.NoteDone {
			return prev
		}
		text := strings.TrimSpace(p.Message)
		text = strings.TrimPrefix(text, "Claude ")
		if text == "" {
			text = "needs you"
		}
		return &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: oneLine(text), At: at}
	}
	return nil // prompt: the operator answered; tool: a turn runs
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	return s
}

// forgetNote removes a session's note: the session ended.
func (m *Manager) forgetNote(name string) { m.forgetNoteAt(name, time.Now()) }

// lastAlive is when a session that went down with its machine or its tmux server was last seen at work: when its
// transcript was last written, or now when it has none; and after its last hook, whose turn it ends.
func (m *Manager) lastAlive(r *record) time.Time {
	at := time.Now()
	if fi, err := os.Stat(m.transcriptPath(r.Claude)); err == nil && fi.ModTime().Before(at) {
		at = fi.ModTime()
	}
	if fi, err := os.Stat(m.turnsFile(r.Name)); err == nil && !at.After(fi.ModTime().Add(time.Second)) {
		at = fi.ModTime().Add(time.Second) // a stop in the second of a turn's start counts as before it
	}
	return at
}

// forgetNoteAt is forgetNote for a session that ended at a time of its own.
func (m *Manager) forgetNoteAt(name string, at time.Time) {
	m.forgetWho(name)
	os.Remove(filepath.Join(m.notesDir(), name))
	if f, err := os.OpenFile(m.turnsFile(name), os.O_WRONLY|os.O_APPEND, 0); err == nil { // only a lead has one: its turn is over
		fmt.Fprintf(f, "stop %d\n", at.Unix())
		f.Close()
	}
	m.notes.mu.Lock()
	delete(m.notes.m, name)
	m.notes.mu.Unlock()
}

func (m *Manager) turnsFile(name string) string { return filepath.Join(m.notesDir(), ".turns", name) }

// LeadTurns is when the turns of a project's lead began and ended, as its hooks noted it, from a place in their file on;
// next is the place to go on from. There are none for a lead that runs as another OS user, who cannot write the desk's
// notes.
func (m *Manager) LeadTurns(name string, from int64) (turns []fleetapi.DeskTurn, next int64, _ error) {
	f, err := os.Open(m.turnsFile(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, from, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, from, err
	} else if fi.Size() < from { // another file than the last time
		from = 0
	}
	b, err := io.ReadAll(io.NewSectionReader(f, from, 1<<62))
	if err != nil {
		return nil, from, err
	}
	b = b[:bytes.LastIndexByte(b, '\n')+1] // a line half written is read the next time
	for l := range strings.Lines(string(b)) {
		ev, at, _ := strings.Cut(strings.TrimSpace(l), " ")
		if sec, err := strconv.ParseInt(at, 10, 64); err == nil {
			turns = append(turns, fleetapi.DeskTurn{At: time.Unix(sec, 0), Event: ev})
		}
	}
	return turns, from + int64(len(b)), nil
}
