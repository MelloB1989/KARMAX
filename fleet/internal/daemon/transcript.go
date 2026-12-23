package daemon

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const (
	maxTurns     = 2000 // turns a kept conversation shows, the newest
	maxTurnText  = 8000 // runes of one turn, then "…"
	screenLines  = 500  // lines of the lead's last screen kept
	lastLineRune = 200
)

// transcriptLine is one line of a Claude Code session's JSONL, as far as the archive reads it.
type transcriptLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Message   *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// parseTranscript is a session's words and tool names, oldest first, at most maxTurns of the newest; true when cut.
func parseTranscript(b []byte, maxTurns int) ([]fleetapi.ConversationTurn, bool) {
	var turns []fleetapi.ConversationTurn
	add := func(role, text string, at time.Time) {
		if text = strings.TrimSpace(text); text != "" {
			turns = append(turns, fleetapi.ConversationTurn{Role: role, Text: clipRunes(text, maxTurnText), At: at})
		}
	}
	for _, line := range bytes.Split(b, []byte("\n")) {
		var l transcriptLine
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &l) != nil || l.Message == nil {
			continue
		}
		if l.Type != fleetapi.TurnUser && l.Type != fleetapi.TurnAssistant {
			continue
		}
		role := l.Message.Role
		if role != fleetapi.TurnUser && role != fleetapi.TurnAssistant {
			role = l.Type
		}
		var s string
		if json.Unmarshal(l.Message.Content, &s) == nil {
			add(role, s, l.Timestamp)
			continue
		}
		var blocks []struct{ Type, Text, Name string }
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			continue
		}
		for _, bl := range blocks {
			switch bl.Type {
			case "text":
				add(role, bl.Text, l.Timestamp)
			case "tool_use":
				add(fleetapi.TurnTool, bl.Name, l.Timestamp)
			}
		}
	}
	if maxTurns > 0 && len(turns) > maxTurns {
		return turns[len(turns)-maxTurns:], true
	}
	return turns, false
}

// lastLine is the lead's last words: its last assistant turn's last line, else its screen's, at most 200 runes.
func lastLine(turns []fleetapi.ConversationTurn, screen string) string {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == fleetapi.TurnAssistant {
			if l := lastNonBlank(turns[i].Text); l != "" {
				return clipRunesExact(l, lastLineRune)
			}
		}
	}
	return clipRunesExact(lastNonBlank(ansi.Strip(screen)), lastLineRune)
}

func lastNonBlank(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// clipRunes is s cut to n runes, then "…".
func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func clipRunesExact(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
