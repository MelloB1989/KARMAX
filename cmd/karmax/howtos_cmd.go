package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/runtime"
	"github.com/MelloB1989/karmax/internal/store"
)

// memoryHowtosCmd is `karmax memory howtos --dry-run`: the memories that are
// procedures, and the how-to each would become. It opens the
// database read only and writes nothing.
func memoryHowtosCmd() *cobra.Command {
	var dry bool
	var limit int
	var recorded string
	cmd := &cobra.Command{
		Use:   "howtos",
		Short: "Show which memories are procedures, and answer for the how-tos that wait",
		Long: "With --dry-run, shows which memories are procedures and the how-to each would become. It writes nothing.\n\n" +
			"How-tos are kept and used only while KARMAX runs with KARMAX_MEMORY_SKILLS=1. While that is off nothing is\n" +
			"saved, and a yes or a restore given here waits until it is on.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !dry {
				return errors.New("howtos runs only as --dry-run: it shows, and changes nothing")
			}
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			var model howto.Model
			if recorded != "" {
				model, err = howto.LoadRecorded(recorded)
			} else {
				model, err = runtime.HowtoModel(cfg, os.Getenv, zap.NewNop())
			}
			if err != nil {
				return err
			}
			m, done, err := readingMemory(cfg)
			if err != nil {
				return err
			}
			defer done()
			return howto.DryRun(cmd.Context(), m.As(memory.TheOperator), model, limit, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "list them and write nothing (required)")
	cmd.Flags().IntVar(&limit, "limit", 0, "read only the newest N memories (0: all); each 20 are one decision, each procedure one model call")
	cmd.Flags().StringVar(&recorded, "recorded", "", "JSON file of recorded answers, instead of asking the models")
	cmd.AddCommand(howtoShowCmd(), howtoWaitingCmd(), howtoAnswerCmd("yes", "Let a how-to that waits be used", true),
		howtoAnswerCmd("no", "Drop a how-to that waits", false), howtoVersionsCmd(), howtoRestoreCmd())
	return cmd
}

// howtoNamespace is the memory of the first agent.
func howtoNamespace(cfg *config.KarmaxConfig) string {
	if len(cfg.Agents) == 0 {
		return "nexus"
	}
	if ns := cfg.Agents[0].Memory.Namespace; ns != "" {
		return ns
	}
	return cfg.Agents[0].ID
}

// readingMemory is a memory that cannot write to the database.
func readingMemory(cfg *config.KarmaxConfig) (*memory.Manager, func(), error) {
	db, err := store.OpenReadOnly(cfg.DatabaseDSN(), zap.NewNop())
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "karmax-howtos-") // for the folder a manager makes
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	// A manager of its own and not the factory's, which would start sending
	// what waits in the outbox.
	ns := howtoNamespace(cfg)
	m := memory.NewManager("howtos", ns, dir, db, zap.NewNop())
	if gl, ok := memory.GitLoomConfigFromEnv(ns); ok {
		m.UseGitLoom(gl)
	}
	return m, func() { m.Stop(); db.Close(); os.RemoveAll(dir) }, nil
}

func howtoShowCmd() *cobra.Command {
	return &cobra.Command{Use: "show <id>", Short: "Print a how-to in full", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			m, done, err := readingMemory(cfg)
			if err != nil {
				return err
			}
			defer done()
			text, err := m.ShowHowto(cmd.Context(), args[0], memory.TheOperator)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), text)
			return err
		}}
}

// withHowtos runs do on the database: read only unless write.
func withHowtos(write bool, do func(db *store.Store, ns string) error) error {
	cfg, err := config.Load(findConfig())
	if err != nil {
		return err
	}
	db, err := store.OpenReadOnly(cfg.DatabaseDSN(), zap.NewNop())
	if err != nil {
		return err
	}
	if write { // the schema is today's, so opening it changes nothing
		db.Close()
		if db, err = store.New(cfg.DatabaseDSN(), zap.NewNop()); err != nil {
			return err
		}
	}
	defer db.Close()
	return do(db, howtoNamespace(cfg))
}

func indented(text string) string { return "    " + strings.ReplaceAll(text, "\n", "\n    ") }

func howtoWaitingCmd() *cobra.Command {
	return &cobra.Command{Use: "waiting", Short: "List the how-tos that wait for a yes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withHowtos(false, func(db *store.Store, ns string) error {
				held, err := memory.HeldHowtos(db, ns)
				if err != nil {
					return err
				}
				for _, h := range held {
					note := ""
					if h.Yes {
						note = " (you said yes; KARMAX has not got to it yet)"
					}
					fmt.Fprintf(cmd.OutOrStdout(), "%s%s\n  told by: %s\n  waits because %s\n%s\n\n", h.ID, note,
						map[bool]string{true: "you", false: "somebody else, or nobody known"}[h.Source.Operator], h.Why, indented(h.Howto.Text()))
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d waiting\n", len(held))
				return err
			})
		}}
}

func howtoAnswerCmd(use, short string, yes bool) *cobra.Command {
	return &cobra.Command{Use: use + " <id>", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := withHowtos(true, func(db *store.Store, ns string) error { return memory.AnswerHowto(db, ns, args[0], yes) })
			if err == nil && yes {
				fmt.Fprintln(cmd.OutOrStdout(), "KARMAX files it within a minute, if it runs with KARMAX_MEMORY_SKILLS=1.")
			}
			return err
		}}
}

func howtoVersionsCmd() *cobra.Command {
	return &cobra.Command{Use: "versions <id>", Short: "List what a how-to said before each change", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withHowtos(false, func(db *store.Store, ns string) error {
				all, err := memory.HowtoVersions(db, ns, args[0])
				if err != nil {
					return err
				}
				for _, v := range all {
					fmt.Fprintf(cmd.OutOrStdout(), "%s  until %s (%s)\n%s\n\n", v.ID, v.Until.Format("2006-01-02 15:04"), v.Why, indented(v.Text))
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d earlier versions\n", len(all))
				return err
			})
		}}
}

func howtoRestoreCmd() *cobra.Command {
	return &cobra.Command{Use: "restore <id> <version>", Short: "Bring back what a how-to said before", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := withHowtos(true, func(db *store.Store, ns string) error { return memory.RestoreHowto(db, ns, args[0], args[1]) })
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "KARMAX brings it back within a minute, if it runs with KARMAX_MEMORY_SKILLS=1. What it says now stays among its versions.")
			}
			return err
		}}
}
