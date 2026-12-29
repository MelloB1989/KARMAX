package fleetctl

import (
	"cmp"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// timeParts names a project's time parts.
var timeParts = map[string]string{
	fleetapi.TimeAgents:      "agents at work",
	fleetapi.TimeReady:       "tasks waiting for an agent",
	fleetapi.TimeNotGiven:    "tasks that could not be handed out",
	fleetapi.TimeQueued:      "jobs queued",
	fleetapi.TimeRunning:     "jobs running",
	fleetapi.TimeLeadAnswer:  "agents waiting for the lead's answer",
	fleetapi.TimePerson:      "waiting for a person",
	fleetapi.TimeLead:        "lead at work",
	fleetapi.TimeClosed:      "project closed",
	fleetapi.TimeNobody:      "nobody was working",
	fleetapi.TimeNotRecorded: "not recorded",
}

// cut is s in n columns at most.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func shortTime(secs int64) string {
	d := time.Duration(secs) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", secs)
	case d < time.Hour:
		return fmt.Sprintf("%dm", d/time.Minute)
	default:
		return fmt.Sprintf("%dh%02dm", d/time.Hour, d%time.Hour/time.Minute)
	}
}

// shownSkill is a skill's name for a terminal: it is from an agent's transcript.
func shownSkill(name string) string { return cut(printable(name), 80) }

func shownSkills(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = shownSkill(n)
	}
	return strings.Join(out, ", ")
}

func openedNames(us []fleetapi.SkillUse) string {
	var out []string
	for _, u := range us {
		out = append(out, shownSkill(u.Skill))
	}
	return strings.Join(out, ", ")
}

// printProjectTime writes a project's time in at most 80 columns, its times in zone.
func printProjectTime(w io.Writer, t fleetapi.ProjectTime, zone *time.Location) {
	const day = "2 Jan 15:04"
	till := "now"
	if t.Closed {
		till = t.To.In(zone).Format(day)
	}
	name := t.From.In(zone).Format("MST")
	if to := t.To.In(zone).Format("MST"); to != name { // the clocks changed meanwhile
		name += "/" + to
	}
	fmt.Fprintf(w, "%s: %s, %s to %s (%s)\n", cut(t.Project, 32), shortTime(t.Seconds), t.From.In(zone).Format(day), till, name)
	fmt.Fprint(w, "\nWhere the time went. These overlap: they do not add up to the whole.\n")
	for _, p := range t.Parts {
		secs := shortTime(p.Seconds)
		if p.Unknown {
			secs = "not recorded"
			if p.Kind == fleetapi.TimeNobody {
				secs = "unknown"
			}
		}
		fmt.Fprintf(w, "  %-38s %12s\n", cut(cmp.Or(timeParts[p.Kind], p.Kind), 38), secs)
	}
	if t.RecordedFrom != nil {
		fmt.Fprintf(w, "  Times before %s are partial: fleetd did not keep them yet.\n", t.RecordedFrom.In(zone).Format(day))
	}
	if t.AnswersFrom != nil {
		fmt.Fprintf(w, "  Waits for an answer before %s are partial, and count as\n  work: the messages from before it are deleted.\n", t.AnswersFrom.In(zone).Format(day))
	}
	if len(t.Missing) > 0 {
		fmt.Fprintf(w, "  No times came from: %s\n", cut(strings.Join(t.Missing, ", "), 57))
	}
	if len(t.Tasks) > 0 {
		fmt.Fprintf(w, "\n%-27s %7s %7s %7s %7s  %s\n", "TASK", "QUEUED", "WORKED", "WAITED", "REWORKS", "SKILLS OPENED")
		var not []string
		for _, k := range t.Tasks {
			name, opened := cmp.Or(k.Item, k.Task, "(outside the plan)"), "not known"
			if k.Skills != nil && k.Skills.ReadAt != nil {
				opened = cmp.Or(openedNames(k.Skills.Opened), "none")
				if len(k.Skills.NotOpened) > 0 {
					not = append(not, cut(fmt.Sprintf("  %s: %s", cut(name, 27), shownSkills(k.Skills.NotOpened)), 80))
				}
			}
			fmt.Fprintf(w, "%-27s %7s %7s %7s %7d  %s\n", cut(name, 27), shortTime(k.Queued), shortTime(k.Worked), shortTime(k.Waited), k.Reworks, cut(opened, 19))
		}
		if len(not) > 0 {
			fmt.Fprintf(w, "\nSkills given but not opened\n%s\n", strings.Join(not, "\n"))
		}
	}
	if len(t.LeadSkills) > 0 {
		fmt.Fprintf(w, "\n%s\n", cut("Skills the lead opened: "+openedNames(t.LeadSkills), 80))
	}
	if len(t.Waits) > 0 {
		fmt.Fprint(w, "\nThe longest waits\n")
		for _, x := range t.Waits {
			to := x.To.In(zone).Format(day)
			if x.Open {
				to = "now"
			}
			fmt.Fprintf(w, "  %7s  %-12s to %-12s  %s\n", shortTime(x.Seconds), x.From.In(zone).Format(day), to, cut(cmp.Or(timeParts[x.Kind], x.Kind), 38))
			if what := strings.TrimSpace(cmp.Or(x.Item, x.Task) + " " + x.What); what != "" {
				fmt.Fprintf(w, "           %s\n", cut(what, 69))
			}
		}
	}
}
