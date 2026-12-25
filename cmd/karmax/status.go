package main

import (
	"fmt"
	"strings"
)

// maxStatusRows bounds each list of trouble; the total is always given.
const maxStatusRows = 8

// renderStatus prints what GET /api/loops/health said. The table and the two
// summary lines ("N loops, all healthy", "X of N loops need attention") are
// read by scripts, so their format stays.
func renderStatus(res map[string]any) string {
	var b strings.Builder
	loops := asList(res["loops"])
	problems := 0
	if len(loops) == 0 {
		b.WriteString("no loops registered\n")
	} else {
		// Worst first — the server already sorts dark and failing to the
		// top, and a status page whose first line is fine is a status page
		// nobody finishes reading.
		fmt.Fprintf(&b, "%-20s %-9s %-16s %-8s %s\n", "LOOP", "STATE", "LAST SUCCESS", "FAILS", "NOTE")
		b.WriteString(strings.Repeat("─", 88) + "\n")
		for _, l := range loops {
			state := "ok"
			switch {
			case boolOf(l["broken"]):
				state = "broken"
				problems++
			case boolOf(l["dark"]):
				state = "DARK"
				problems++
			case numOf(l["consecutive_failures"]) > 0:
				state = "failing"
				problems++
			case boolOf(l["running"]):
				state = "running"
			}
			note := ""
			if r := asStr(l["retry_at"]); r != "" {
				note = "retry " + humanTime(r)
			}
			if e := asStr(l["last_error"]); e != "" && note == "" {
				note = truncQ(oneLineStr(e), 40)
			}
			fmt.Fprintf(&b, "%-20s %-9s %-16s %-8d %s\n",
				truncQ(asStr(l["name"]), 20), state, humanTime(asStr(l["last_success"])),
				numOf(l["consecutive_failures"]), note)
		}
	}

	if w := asStr(res["memory_writes"]); w != "" {
		fmt.Fprintf(&b, "\nmemory writes: %s\n", oneLineStr(w))
	}
	if w := asStr(res["memory_marks"]); w != "" {
		fmt.Fprintf(&b, "\nmemory marks: %s\n", oneLineStr(w))
	}
	if c := asStr(res["memory_capture"]); c != "" {
		fmt.Fprintf(&b, "\nmemory capture: %s\n", oneLineStr(c))
	}
	trouble, known := renderSystem(&b, res)
	b.WriteString("\n")
	switch {
	case len(loops) == 0:
	case problems == 0 && trouble == 0 && known:
		fmt.Fprintf(&b, "%d loops, all healthy\n", len(loops))
	default:
		fmt.Fprintf(&b, "%d of %d loops need attention\n", problems, len(loops))
	}
	return b.String()
}

// renderSystem prints the last day's trouble and returns how much there was,
// and whether it could be read at all.
func renderSystem(b *strings.Builder, res map[string]any) (trouble int, known bool) {
	sys, ok := res["system"].(map[string]any)
	if !ok {
		why := asStr(res["system_error"])
		if why == "" {
			why = "this daemon does not report them; restart it on this version"
		}
		fmt.Fprintf(b, "\nrecent failures could not be read: %s\n", oneLineStr(why))
		return 0, false
	}
	section := func(title, nameKey, errKey string, rows []map[string]any) {
		total := 0
		for _, r := range rows {
			total += numOf(r["count"])
		}
		trouble += total
		if total == 0 {
			return
		}
		fmt.Fprintf(b, "\n%s: %d\n", title, total)
		for i, r := range rows {
			if i == maxStatusRows {
				fmt.Fprintf(b, "  … and %d more\n", len(rows)-i)
				break
			}
			fmt.Fprintf(b, "  %5d  %-32s %-10s %s\n", numOf(r["count"]), asStr(r[nameKey]),
				humanTime(asStr(r["last_at"])), truncQ(oneLineStr(asStr(r[errKey])), 60))
		}
	}
	section("failed runs, last 24 h", "name", "last_error", asList(sys["failed_runs"]))
	section("failed turns, last 24 h", "name", "last_error", asList(sys["failed_turns"]))
	section("dead letters, last 24 h", "name", "last_error", asList(sys["dead_letters"]))
	section("error log lines since "+humanTime(asStr(sys["log_errors_since"])), "file", "last", asList(sys["log_errors"]))

	if warns, _ := sys["channel_warnings"].([]any); len(warns) > 0 {
		trouble += len(warns)
		fmt.Fprintf(b, "\nchannels set up unsafely: %d\n", len(warns))
		for _, w := range warns {
			fmt.Fprintf(b, "  %s\n", asStr(w))
		}
	}
	if jobs := asList(sys["finished_one_shots"]); len(jobs) > 0 {
		fmt.Fprintf(b, "\njobs that already ran but repeat every year: %d (end one with karmax scheduler retire <id>, keep one with karmax scheduler yearly <id>)\n", len(jobs))
		for _, j := range jobs {
			fmt.Fprintf(b, "  %s  %q  cron %s\n", asStr(j["id"]), asStr(j["name"]), asStr(j["cron"]))
		}
	}
	return trouble, true
}
