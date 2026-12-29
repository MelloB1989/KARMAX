package tools

import (
	"encoding/json"
	"fmt"
	"slices"
)

const maxLogged = 100 // letters of a field that LogsOnly names

// InputForLog is the input of a call as the event log keeps it: whole, or what
// the tool's LogsOnly leaves of it.
func InputForLog(m ToolManifest, input map[string]any) map[string]any {
	if m.LogsOnly == nil || input == nil {
		return input
	}
	out := make(map[string]any, len(input))
	for name, v := range input {
		s, isText := v.(string)
		if isText && slices.Contains(m.LogsOnly, name) {
			// The call may be one the tool refuses, so this can be long too.
			if r := []rune(s); len(r) > maxLogged {
				s = string(r[:maxLogged]) + "…"
			}
			out[name] = s
			continue
		}
		size := len(s)
		if !isText {
			raw, _ := json.Marshal(v)
			size = len(raw)
		}
		out[name] = fmt.Sprintf("%d bytes", size)
	}
	return out
}
