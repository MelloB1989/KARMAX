package resources

import (
	"os"
	"sort"
	"strings"
)

// HeavyWorkRule is the standing rule for where heavy work runs. Stated in
// every turn's context and in every session KARMAX starts.
const HeavyWorkRule = "Heavy work (builds, test suites, renders, training, bulk data processing) runs on a `build` host that is up; " +
	"when none is, ask for a temporary cloud instance. Never run it on this host (`self`): it is small, and when it is starved " +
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

// SessionBrief is what a session KARMAX starts is told about the machines:
// the rule, and each host by name, role, how to reach it and whether it was
// up at the last look. Load and free space are left out so the text changes
// only when a host comes or goes.
func SessionBrief(statuses []Status) string {
	var sb strings.Builder
	sb.WriteString("## Machines\n\n")
	sb.WriteString(HeavyWorkRule + "\n\n")
	for _, s := range statuses {
		state := "not checked yet"
		switch {
		case s.Checked.IsZero():
		case s.Up:
			state = "up"
		default:
			state = "down"
		}
		line := "- " + s.Host.Name + " (" + string(s.Host.Role) + ", " + state + ")"
		switch {
		case s.Host.Role == RoleSelf:
			line += ": this machine"
		case s.Host.SSH != "":
			line += ": `ssh " + s.Host.SSH + "`"
		}
		if n := strings.TrimSpace(s.Host.Notes); n != "" {
			line += " — " + n
		}
		sb.WriteString(line + "\n")
	}
	return sb.String()
}

// GuardPrompt is the rule for the system prompt of a session KARMAX starts,
// with the hosts as configured. It names no live state, so it changes only
// when the configuration does and never forces a running session to restart.
func GuardPrompt(hosts []Host) string {
	var sb strings.Builder
	sb.WriteString("You run on KARMAX's own host, which is small. " + HeavyWorkRule)
	var others []string
	for _, h := range hosts {
		if h.Role == RoleSelf || h.SSH == "" {
			continue
		}
		others = append(others, h.Name+" ("+string(h.Role)+", ssh "+h.SSH+")")
	}
	if len(others) > 0 {
		sb.WriteString(" Hosts: " + strings.Join(others, "; ") + ". Any of them may be offline; check before relying on one.")
	}
	return sb.String()
}
