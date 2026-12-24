package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/spf13/cobra"
)

func jevStatus(days int) (st jevgate.Status, err error) {
	got, err := apiGET("/api/jev?days=" + strconv.Itoa(days))
	if err != nil {
		return st, err
	}
	b, err := json.Marshal(got)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func jevCmd() *cobra.Command {
	var days int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "jev",
		Short: "What the paid calls to the decision model came to, by day and use",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			st, err := jevStatus(days)
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(st)
			}
			w := c.OutOrStdout()
			fmt.Fprintln(w, jevLimits(st.Limits))
			if o := jevOutage(st); o != "" {
				fmt.Fprintln(w, o)
			}
			for _, s := range st.Spend {
				fmt.Fprintf(w, "%s  %-10s %7d calls  %5d failed  %10d tokens\n", s.Day, s.Use, s.Calls, s.Failed, s.Tokens)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&days, "days", 7, "how many days, at most 90")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the answer as JSON")
	return cmd
}

func jevLimits(l jevgate.Limits) string {
	if l.None {
		return "no calls are allowed (KARMAX_JEV_DAILY)"
	}
	var parts []string
	if l.Calls > 0 {
		parts = append(parts, fmt.Sprintf("%d calls", l.Calls))
	}
	if l.Tokens > 0 {
		parts = append(parts, fmt.Sprintf("%d tokens", l.Tokens))
	}
	if len(parts) == 0 {
		return "no daily limit (KARMAX_JEV_DAILY is not set)"
	}
	return "limit " + strings.Join(parts, " and ") + " a day"
}

func jevOutage(st jevgate.Status) string {
	if st.Outage == nil {
		return ""
	}
	return fmt.Sprintf("down since %s: %s", workWhen(st.Outage.Since.Unix()), st.Outage.Reason)
}

// jevDoctor says what today's calls came to, and what is wrong. The daemon
// knows, so it is asked.
func jevDoctor(w io.Writer) {
	if l, err := jevgate.LimitsFromEnv(); err != nil {
		fmt.Fprintf(w, "Jev calls:   FAIL (%v; the limit is %d calls a day until then)\n", err, l.Calls)
	}
	st, err := jevStatus(1)
	if err != nil {
		fmt.Fprintf(w, "Jev calls:   not known (%v)\n", err)
		return
	}
	var today store.JevSpend
	var uses []string
	for _, s := range st.Spend {
		today.Calls, today.Failed, today.Tokens = today.Calls+s.Calls, today.Failed+s.Failed, today.Tokens+s.Tokens
		uses = append(uses, fmt.Sprintf("%s %d", s.Use, s.Calls))
	}
	slices.Sort(uses)
	line := fmt.Sprintf("%d today, %d failed, %d tokens", today.Calls, today.Failed, today.Tokens)
	if len(uses) > 0 {
		line += " (" + strings.Join(uses, ", ") + ")"
	}
	state := "OK"
	if o := jevOutage(st); o != "" {
		state, line = "FAIL", o+"; "+line
	}
	fmt.Fprintf(w, "Jev calls:   %s, %s; %s\n", state, line, jevLimits(st.Limits))
}
