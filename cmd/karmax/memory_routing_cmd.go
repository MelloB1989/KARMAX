package main

import (
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memroute"
	"github.com/spf13/cobra"
)

// memoryRoutingCmd is `karmax memory routing`: who memories are for.
func memoryRoutingCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "routing", Short: "Who each memory is for, and what decided it", SilenceUsage: true}
	cmd.AddCommand(memoryRoutingReportCmd())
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
