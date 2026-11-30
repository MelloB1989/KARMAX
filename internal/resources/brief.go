package resources

import (
	"os"
	"sort"
	"strings"
)

// HeavyWorkRule is the standing rule for where heavy work runs. Stated in
// every turn's context and in every session KARMAX starts.
const HeavyWorkRule = "Heavy work (builds, test suites, renders, training, bulk data processing) runs on a `build` host that is up; " +
	"when none is, ask for a temporary cloud instance. Never run it on KARMAX's own host (`self`): it is small, and when it is starved " +
	"or its disk fills, KARMAX stops answering."

// SecretGroups names the secret groups under dir: its subdirectories, by name
// only. No file is opened, so no secret's content can reach the caller.
func SecretGroups(dir string) []string {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// SessionBrief is what a session KARMAX starts is told about the machines,
// in a file beside it: the rule, and each host by name, role and whether it
// was up at the last look. Nothing that says how to reach a host — no ssh
// destination, no notes — goes in a file a session could commit; the status
// tool has those, and the current state.
//
// withRule false leaves the heavy-work rule out (resources.session_guard
// off): the machines are still listed.
func SessionBrief(statuses []Status, withRule bool) string {
	var sb strings.Builder
	sb.WriteString("## Machines\n\n")
	if withRule {
		sb.WriteString(HeavyWorkRule + "\n\n")
	}
	for _, s := range statuses {
		state := "not checked yet"
		switch {
		case s.Checked.IsZero():
		case s.Up:
			state = "up"
		default:
			state = "down"
		}
		line := "- " + s.Host.Name + " (" + string(s.Host.Role) + ", " + state
		if !s.Checked.IsZero() {
			line += " at " + s.Checked.Format("2 Jan 15:04")
		}
		line += ")"
		if s.Host.Role == RoleSelf {
			line += ": KARMAX's own host"
		}
		sb.WriteString(line + "\n")
	}
	sb.WriteString("\n" + StatusHint + "\n")
	return sb.String()
}

// StatusHint says where the machines' current state, and how to reach each,
// is found.
const StatusHint = "For each machine's current state and how to reach it: `karmax tool call resources.status`."

// GuardPrompt is the rule for the system prompt of a session KARMAX starts,
// with the hosts as configured, by name and role only. A command line is
// visible to every local user in ps, so how to reach a host stays with the
// resources.status tool. It names no live state, so it changes only when the
// configuration does and never forces a running session to restart. Worded
// for a session wherever it runs — on KARMAX's host, or launched elsewhere.
func GuardPrompt(hosts []Host) string {
	var sb strings.Builder
	sb.WriteString(HeavyWorkRule)
	var others []string
	for _, h := range hosts {
		if h.Role == RoleSelf {
			continue
		}
		others = append(others, h.Name+" ("+string(h.Role)+")")
	}
	if len(others) > 0 {
		sb.WriteString(" Hosts: " + strings.Join(others, ", ") + ". Any of them may be offline. " + StatusHint)
	}
	return sb.String()
}
