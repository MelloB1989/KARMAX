package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/MelloB1989/karmax/internal/contextbench"
	"github.com/spf13/cobra"
)

// newContextbenchCmd is `karmax contextbench`: does the context an agent is
// given hold the right facts for the asker, and none they may not see.
func newContextbenchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "contextbench",
		Short: "Check that the context an agent is given holds the right facts, and no forbidden ones",
	}
	cmd.AddCommand(newContextbenchRunCmd(), newContextbenchReportCmd(), newContextbenchCompareCmd(),
		newContextbenchProposeCmd())
	return cmd
}

func newContextbenchRunCmd() *cobra.Command {
	var dir, out, only, gitloomURL string
	var repeat int
	var corrections bool
	c := &cobra.Command{
		Use:   "run",
		Short: "Run the bench and print a table of ids and numbers",
		Long: "Runs the real context builders over a set of cases, in a throwaway store, offline.\n" +
			"With no --cases, the made-up organisation built into the binary. --cases is a private\n" +
			"folder holding set.json; one that others can read is refused. With --gitloom-url the\n" +
			"facts are written to a fresh namespace of that GitLoom, which must be on a loopback address.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			set, err := contextbenchSet(dir)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
			defer stop()
			o := contextbench.Options{Repeat: repeat, Corrections: corrections}
			if gitloomURL == "" {
				gitloomURL = os.Getenv(contextbench.GitLoomURLEnv)
			}
			if gitloomURL != "" {
				if err := contextbench.CheckLoopback(gitloomURL); err != nil {
					return err
				}
				o.GitLoom = &contextbench.GitLoom{URL: gitloomURL, Token: os.Getenv(contextbench.GitLoomTokenEnv)}
			}
			if only != "" {
				o.Only = strings.Split(only, ",")
			}
			r, err := contextbench.Run(ctx, set, o)
			if err != nil {
				return err
			}
			if out != "" {
				if err := contextbench.SaveResult(out, r); err != nil {
					return err
				}
			}
			return contextbench.WriteReport(cmd.OutOrStdout(), r)
		},
	}
	c.Flags().StringVar(&dir, "cases", "", "private folder holding set.json (default: the made-up organisation)")
	c.Flags().StringVarP(&out, "out", "o", "", "save the run (ids and numbers only) to this file, mode 600")
	c.Flags().StringVar(&only, "only", "", "comma-separated surfaces to run (orchestrator,loop,chat,task,fleet,packs)")
	c.Flags().StringVar(&gitloomURL, "gitloom-url", "", "run against this throwaway GitLoom, loopback only (default $"+
		contextbench.GitLoomURLEnv+"; token from $"+contextbench.GitLoomTokenEnv+")")
	c.Flags().IntVar(&repeat, "repeat", 1, "run every case this many times and judge it by its worst run")
	c.Flags().BoolVar(&corrections, "corrections", false, "a fact that replaces another reaches the store as a correction of it, not beside it")
	return c
}

func contextbenchSet(dir string) (*contextbench.Set, error) {
	if dir == "" {
		return contextbench.FakeOrg()
	}
	return contextbench.LoadDir(dir)
}

func newContextbenchReportCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "report <run.json>",
		Short: "Print a saved run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := contextbench.LoadResult(args[0])
			if err != nil {
				return err
			}
			return contextbench.WriteReport(cmd.OutOrStdout(), r)
		},
	}
}

func newContextbenchCompareCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "compare <before.json> <after.json>",
		Short: "Show what got better or worse between two runs; exits 1 when anything got worse",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := contextbench.LoadResult(args[0])
			if err != nil {
				return err
			}
			b, err := contextbench.LoadResult(args[1])
			if err != nil {
				return err
			}
			d, err := contextbench.Compare(a, b)
			if err != nil {
				return err
			}
			contextbench.WriteDiff(cmd.OutOrStdout(), d)
			if d.Worse() {
				return fmt.Errorf("worse than %s", args[0])
			}
			return nil
		},
	}
}

func newContextbenchProposeCmd() *cobra.Command {
	var db, out string
	c := &cobra.Command{
		Use:   "propose",
		Short: "Draft private cases from a database's memory, for a person to check",
		Long: "Reads the database read only and writes set.json (mode 600) into --out, a private\n" +
			"folder made mode 700 if missing. Prints counts only.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if db == "" || out == "" {
				return fmt.Errorf("--db and --out are both required")
			}
			n, err := contextbench.Propose(db, out)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "facts %d, cases %d (org %d, visibility pairs %d), skipped %d\n",
				n.Facts, n.Cases, n.Org, n.Pairs, n.Skipped)
			return nil
		},
	}
	c.Flags().StringVar(&db, "db", "", "SQLite database to read (read only)")
	c.Flags().StringVar(&out, "out", "", "private folder to write set.json into")
	return c
}
