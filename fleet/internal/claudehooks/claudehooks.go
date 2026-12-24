// Package claudehooks is the Claude Code hooks that keep a session from waiting for a person: desk sessions, leads,
// agents (their image copies continue.sh) and the sessions the operator starts by hand all run these.
package claudehooks

import (
	_ "embed"
	"strings"
)

// Continue is the StopFailure hook's script.
//
//go:embed continue.sh
var Continue []byte

// ContinueTimeout is the hook's timeout in seconds, past its longest wait.
const ContinueTimeout = 600

// DenyMark is how DenyMessage starts.
const DenyMark = "This needed the operator's approval, so it was not run."

// DenyMarks are in the hook's command, one of them in every version of it.
var DenyMarks = []string{"operator'\\''s approval, so it was not run.", "The removal guard could not be sure"}

// DenyMessage is what the model reads where Claude Code would have asked a person: the removal guard, or an "ask" rule.
const DenyMessage = DenyMark + " Do it another way (a removal: name the exact path). If it must be this command, ask the operator: with AskUserQuestion, or fleetctl ask if you are a fleet agent."

// denyJSON is the PermissionRequest hook's answer.
const denyJSON = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"` + DenyMessage + `"}}}`

// DenyCommand answers a Bash permission prompt with DenyMessage, but for a session whose person chose to be asked. It
// names no file, so Claude Code runs it once however many settings carry it.
var DenyCommand = `grep -Eq '"permission_mode" *: *"(default|acceptEdits|plan)"' || echo ` + Quote(denyJSON)

// Quote is s as one word of a shell line.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Hook is one command of a hook entry, Entry a hook entry.
type (
	Hook struct {
		Type        string `json:"type"`
		Command     string `json:"command"`
		AsyncRewake bool   `json:"asyncRewake,omitempty"`
		Timeout     int    `json:"timeout,omitempty"`
	}
	Entry struct {
		Matcher string `json:"matcher,omitempty"`
		Hooks   []Hook `json:"hooks"`
	}
)

// StopFailure runs the script at path when a turn ends on an API error.
func StopFailure(path string) Entry {
	return Entry{Hooks: []Hook{{Type: "command", Command: Quote(path), AsyncRewake: true, Timeout: ContinueTimeout}}}
}

// PermissionRequest denies what the removal guard asks about.
func PermissionRequest() Entry {
	return Entry{Matcher: "Bash", Hooks: []Hook{{Type: "command", Command: DenyCommand, Timeout: 10}}}
}
