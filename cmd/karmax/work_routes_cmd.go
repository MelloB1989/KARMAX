package main

import (
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/spf13/cobra"
)

func workRoutesCmd(asJSON *bool) *cobra.Command {
	var unmarked, joins, words, count bool
	var limit, days int
	cmd := &cobra.Command{
		Use:   "routes",
		Short: "Which piece of work each event was put on, for a person to check",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			q := url.Values{"limit": {strconv.Itoa(limit)}, "days": {strconv.Itoa(days)}}
			if unmarked {
				q.Set("unmarked", "1")
			}
			if joins {
				q.Set("joins", "1")
			}
			if words {
				q.Set("words", "1")
			}
			var out struct {
				Routes []workroute.Reviewed `json:"routes"`
				Counts []workroute.Count    `json:"counts"`
			}
			on, err := workCall(c.OutOrStdout(), "routes?"+q.Encode(), nil, &out)
			if err != nil || !on {
				return err
			}
			if count {
				if *asJSON {
					return printJSON(out.Counts)
				}
				printCounts(c.OutOrStdout(), out.Counts)
				return nil
			}
			if *asJSON {
				return printJSON(out.Routes)
			}
			for _, r := range out.Routes {
				printRoute(c.OutOrStdout(), r)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&unmarked, "unmarked", false, "only those nobody has marked")
	cmd.Flags().BoolVar(&joins, "joins", false, "only events put on an item that was there, by a fact or by the model")
	cmd.Flags().BoolVar(&words, "words", false, "also what was said, by the event and on its item before it")
	cmd.Flags().IntVar(&limit, "limit", 50, "how many, at most 500")
	cmd.Flags().BoolVar(&count, "count", false, "only how many events went which way, and why")
	cmd.Flags().IntVar(&days, "days", 7, "how far back --count looks, at most 90")
	return cmd
}

func printCounts(w io.Writer, counts []workroute.Count) {
	if len(counts) == 0 {
		fmt.Fprintln(w, "nothing")
	}
	for _, c := range counts {
		fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("%6d  %-10s  %s", c.N, c.How, c.Reason), " "))
	}
}

func printRoute(w io.Writer, r workroute.Reviewed) {
	verdict := ""
	if r.Verdict != "" {
		verdict = "  [" + r.Verdict + "]"
	}
	fmt.Fprintf(w, "%s  %s  %s  P=%.2f%s\n  event  %s  %s\n", r.ID, workWhen(r.At), r.How, r.P, verdict, r.EventID, r.EventTitle)
	if r.Chosen != "" {
		fmt.Fprintf(w, "  item   %s  %s\n", r.Chosen, r.ItemTitle)
	}
	for _, l := range r.Links {
		fmt.Fprintf(w, "  link   %s  P=%.2f  %s\n", l.Item, l.P, l.Title)
	}
	if r.Reason != "" {
		fmt.Fprintf(w, "  why    %s\n", r.Reason)
	}
	if r.Words != nil {
		for _, s := range r.Words.Item {
			printSaid(w, "before", s)
		}
		printSaid(w, "said", r.Words.Event)
	}
}

func workMarkCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "mark <route> right|wrong",
		Short:     "Say whether an event was put on the right piece of work",
		Args:      cobra.MatchAll(cobra.ExactArgs(2), func(_ *cobra.Command, a []string) error { return checkVerdict(a[1]) }),
		ValidArgs: []string{"right", "wrong"},
		RunE: func(c *cobra.Command, a []string) error {
			var out map[string]any
			on, err := workCall(c.OutOrStdout(), "routes/mark", map[string]any{"id": a[0], "verdict": a[1]}, &out)
			if err == nil && on {
				fmt.Fprintf(c.OutOrStdout(), "%s is marked %s\n", a[0], a[1])
			}
			return err
		},
	}
}

func checkVerdict(v string) error {
	if v != "right" && v != "wrong" {
		return fmt.Errorf("say right or wrong, not %q", v)
	}
	return nil
}

func printSaid(w io.Writer, what string, s workroute.Said) {
	fmt.Fprintf(w, "  %-6s %s  %s: %s\n", what, workWhen(s.At), s.From, strings.Join(strings.Fields(s.Text), " "))
}
