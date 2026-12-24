package main

import (
	"errors"
	"os"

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
		Short: "Show which memories are procedures, and the how-to each would become",
		Args:  cobra.NoArgs,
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
			db, err := store.OpenReadOnly(cfg.DatabaseDSN(), zap.NewNop())
			if err != nil {
				return err
			}
			defer db.Close()
			ns := "nexus"
			if len(cfg.Agents) > 0 {
				if ns = cfg.Agents[0].Memory.Namespace; ns == "" {
					ns = cfg.Agents[0].ID
				}
			}
			dir, err := os.MkdirTemp("", "karmax-howtos-") // for the folder a manager makes
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			// A manager of its own and not the factory's, which would start
			// sending what waits in the outbox.
			m := memory.NewManager("howtos", ns, dir, db, zap.NewNop())
			defer m.Stop()
			if gl, ok := memory.GitLoomConfigFromEnv(ns); ok {
				m.UseGitLoom(gl)
			}
			return howto.DryRun(cmd.Context(), m.As(memory.TheOperator), model, limit, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "list them and write nothing (required)")
	cmd.Flags().IntVar(&limit, "limit", 0, "read only the newest N memories (0: all); each 20 are one decision, each procedure one model call")
	cmd.Flags().StringVar(&recorded, "recorded", "", "JSON file of recorded answers, instead of asking the models")
	return cmd
}
