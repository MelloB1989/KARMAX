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
		fmt.Fprintf(w, "\n%-40s %8s %8s %8s %8s\n", "TASK", "QUEUED", "WORKED", "WAITED", "REWORKS")
		for _, k := range t.Tasks {
			fmt.Fprintf(w, "%-40s %8s %8s %8s %8d\n", cut(cmp.Or(k.Item, k.Task, "(outside the plan)"), 40), shortTime(k.Queued), shortTime(k.Worked), shortTime(k.Waited), k.Reworks)
		}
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
