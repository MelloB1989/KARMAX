package main

import (
	"fmt"
	"io"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

// marksNotApplied is said by the commands that read memory past the daemon.
const marksNotApplied = "memories are read word for word here: the marks (karmax memory marks) are not applied, so an outdated one looks current"

// memoryMarksCmd shows and takes back what KARMAX_MEMORY_FACTS=mark noted
// beside the notes.
func memoryMarksCmd() *cobra.Command {
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "marks",
		Short: "What the model thinks is outdated, or was said again and not kept: the last first",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			res, err := apiGET("/api/memory/marks?" + url.Values{"limit": {fmt.Sprint(limit)}}.Encode())
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(res["marks"])
			}
			renderMarks(c.OutOrStdout(), res)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 50, "how many")
	cmd.Flags().BoolVar(&asJSON, "json", false, "as JSON")
	var since string
	undo := &cobra.Command{
		Use:   "undo [id]",
		Short: "Take back one mark, or with --since all that were made since a time",
		Long:  "Take back a mark. A note that was not kept is kept after all, and the same two sentences are not marked again.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, a []string) error {
			if (len(a) == 1) == (since != "") {
				return fmt.Errorf("give an id or --since, and not both")
			}
			req := map[string]any{}
			if len(a) == 1 {
				req["id"] = a[0]
			} else {
				at, err := marksSince(since, time.Now())
				if err != nil {
					return err
				}
				req["since"] = at
			}
			res, err := apiPOSTJSON("/api/memory/marks/undo", req, 2*time.Minute)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(c.OutOrStdout(), "%d undone\n", numOf(res["undone"]))
			return nil
		},
	}
	undo.Flags().StringVar(&since, "since", "", "a time (2026-12-24, 2026-12-24T09:30:00Z) or how long ago (3h)")
	cmd.AddCommand(undo)
	return cmd
}

func marksSince(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation(time.DateOnly, s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is no time: use 2026-12-24, 2026-12-24T09:30:00Z or 3h", s)
}

func renderMarks(w io.Writer, res map[string]any) {
	rows, _ := res["marks"].([]any)
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(w, "no marks")
	}
	for _, x := range rows {
		r, _ := x.(map[string]any)
		state := asStr(r["kind"])
		if undone, _ := r["undone"].(bool); undone {
			state += ", undone"
		}
		older, newer := "older", "newer"
		if asStr(r["kind"]) == "same" {
			older, newer = "kept", "not kept"
		}
		p, _ := r["p"].(float64)
		_, _ = fmt.Fprintf(w, "%s  %s  %s (%.2f)\n  %-8s %s  %s\n  %-8s %s  %s\n", asStr(r["id"]), humanTime(asStr(r["at"])), state, p,
			older, dayOf(asStr(r["older_at"])), oneLineStr(asStr(r["older"])), newer, dayOf(asStr(r["newer_at"])), oneLineStr(asStr(r["newer"])))
	}
}

func dayOf(at string) string { return at[:min(len(at), len(time.DateOnly))] }
