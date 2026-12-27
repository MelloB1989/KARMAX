package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memroute"
	"github.com/MelloB1989/karmax/internal/memroute/routebench"
	"github.com/MelloB1989/karmax/internal/runtime"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// memoryRoutingCmd is `karmax memory routing`: who memories are for.
func memoryRoutingCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "routing", Short: "Who each memory is for, and what decided it", SilenceUsage: true}
	cmd.AddCommand(memoryRoutingReportCmd(), memoryRoutingMeasureCmd())
	return cmd
}

func memoryRoutingReportCmd() *cobra.Command {
	var days, closest int
	cmd := &cobra.Command{Use: "report", Short: "Count the decisions by audience, layer and disagreement; asks no model", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			s, err := openStoreToRead()
			if err != nil {
				return err
			}
			defer s.Close()
			rows, err := s.MemoryRoutesSince(time.Now().AddDate(0, 0, -max(days, 1)).UnixMilli())
			if err != nil {
				return err
			}
			memroute.Count(rows, cfg.MemoryRouting.Thresholds, closest).Print(cmd.OutOrStdout())
			return nil
		}}
	cmd.Flags().IntVar(&days, "days", 7, "how many days back")
	cmd.Flags().IntVar(&closest, "closest", 10, "how many cases near the threshold to show")
	return cmd
}

func memoryRoutingMeasureCmd() *cobra.Command {
	var live bool
	var most int
	var seed uint64
	cmd := &cobra.Command{Use: "measure", Short: "Route the facts of a made-up company with the real decision model and count the mistakes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !live || most < 1 {
				return errors.New("this makes paid calls to the decision model: say --live and --max-calls N")
			}
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			ask, err := runtime.MemoryRoutingAsker(cfg, zap.NewNop())
			if err != nil {
				return err
			}
			cases, names := routebench.Cases(seed)
			all := len(cases)
			if most < all { // a sample over all kinds, the same for one seed
				rand.New(rand.NewPCG(seed, 1)).Shuffle(all, func(i, j int) { cases[i], cases[j] = cases[j], cases[i] })
				cases = cases[:most]
			}
			failed := 0
			score := routebench.Run(cmd.Context(), cases, func(ctx context.Context, c routebench.Case) (memroute.Decision, int) {
				d := memroute.AskFact(ctx, ask, c.Fact, names, cfg.MemoryRouting.Thresholds)
				if len(d.Probabilities) == 0 {
					failed++
				}
				return d, 1
			})
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "asked about %d of the company's %d facts; %d got no answer\n", score.Facts, all, failed)
			score.Print(w)
			if failed > 0 {
				return errors.New("some facts got no answer, so the counts say too little about the model")
			}
			return nil
		}}
	cmd.Flags().BoolVar(&live, "live", false, "really ask the decision model; each fact is one paid call")
	cmd.Flags().IntVar(&most, "max-calls", 0, "the most calls to make")
	cmd.Flags().Uint64Var(&seed, "seed", 7, "which made-up company")
	return cmd
}

// memoryWhyCmd is `karmax memory why <id>`: how it was decided who a memory is for.
func memoryWhyCmd() *cobra.Command {
	return &cobra.Command{Use: "why <memory or decision id>", Short: "Show who a memory is for, which layer decided it and on what", Args: cobra.ExactArgs(1), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := openStoreToRead()
			if err != nil {
				return err
			}
			defer s.Close()
			rows, err := s.MemoryRoutesOf(args[0], memory.DocOf)
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				return fmt.Errorf("no decision is recorded for %q", args[0])
			}
			for _, r := range rows {
				if err := memroute.Explain(cmd.OutOrStdout(), r); err != nil {
					return err
				}
			}
			return nil
		}}
}
