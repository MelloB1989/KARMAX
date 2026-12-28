package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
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
	cmd.AddCommand(memoryRoutingReportCmd(), memoryRoutingMeasureCmd(configuredRoutingModels))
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

// routingModels are the models to measure and the thresholds in use. The judge
// is nil unless it is asked for.
type routingModels func(judge bool) (memroute.Asker, memroute.Judge, memroute.Thresholds, error)

func configuredRoutingModels(judge bool) (memroute.Asker, memroute.Judge, memroute.Thresholds, error) {
	var th memroute.Thresholds
	cfg, err := config.Load(findConfig())
	if err != nil {
		return nil, nil, th, err
	}
	ask, err := runtime.MemoryRoutingAsker(cfg, zap.NewNop())
	if err != nil || !judge {
		return ask, nil, cfg.MemoryRouting.Thresholds, err
	}
	second, err := runtime.MemoryRoutingJudge(cfg, os.Getenv)
	return ask, second, cfg.MemoryRouting.Thresholds, err
}

func memoryRoutingMeasureCmd(models routingModels) *cobra.Command {
	var live, judge bool
	var most, mostJudge int
	var seed uint64
	var file, from string
	var th memroute.Thresholds
	tried := map[string]*float64{"shared": &th.Shared, "private": &th.Private, "member": &th.Member, "nobody": &th.Nobody}
	cmd := &cobra.Command{Use: "measure", Short: "Route the facts of a made-up company with the real models and count the mistakes", Args: cobra.NoArgs,
		Long: "With --live, asks the decision model about each fact and, with --judge, the extraction model about each fact it\n" +
			"leaves unsure. A call that fails may be tried again, and such a retry is not counted against the limits.\n" +
			"With --from, scores a run that --json saved, with other thresholds if given, and asks no model.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			if from != "" {
				run, err := routebench.Load(from)
				if err != nil {
					return err
				}
				use := run.Thresholds.WithDefaults()
				for name, to := range map[string]*float64{"shared": &use.Shared, "private": &use.Private, "member": &use.Member, "nobody": &use.Nobody} {
					if !cmd.Flags().Changed(name) {
						continue
					}
					if *to = *tried[name]; !(*to > 0 && *to <= 1) {
						return fmt.Errorf("--%s must be more than 0 and at most 1", name)
					}
				}
				run.With(use).Print(w)
				return nil
			}
			for name := range tried {
				if cmd.Flags().Changed(name) {
					return fmt.Errorf("--%s is for a saved run (--from); a live one uses the configuration", name)
				}
			}
			if !live || most < 1 {
				return errors.New("this makes paid calls to the decision model: say --live and --max-calls N")
			}
			if judge != (mostJudge > 0) {
				return errors.New("the judge makes paid calls to the extraction model: say --judge and --max-judge-calls N together")
			}
			ask, second, inUse, err := models(judge)
			if err != nil {
				return err
			}
			run := routebench.Saved{Seed: seed, Thresholds: inUse}
			save := func() error { return nil }
			if file != "" { // before anything is paid for, and never over an earlier run
				f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				if err := f.Close(); err != nil {
					return err
				}
				save = func() error { return run.Write(file) }
			}
			cases, names := routebench.Cases(seed)
			run.All = len(cases)
			if most < run.All { // a sample over all kinds, the same for one seed
				rand.New(rand.NewPCG(seed, 1)).Shuffle(run.All, func(i, j int) { cases[i], cases[j] = cases[j], cases[i] })
				cases = cases[:most]
			}
			run.Rows = routebench.Ask(cmd.Context(), ask, cases, names, inUse)
			err = save()
			if judge && err == nil {
				err = run.Judge(cmd.Context(), second, names, mostJudge, save)
			}
			run.Print(w)
			if err != nil {
				return err
			}
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			if run.Count(routebench.Row.Unanswered) > 0 {
				return errors.New("some facts got no answer, so the counts say too little about the model")
			}
			if run.Count(routebench.Row.Unusable) > 0 {
				return errors.New("the judge gave no usable reply for some facts, so the counts after it say too little about it")
			}
			return nil
		}}
	cmd.Flags().BoolVar(&live, "live", false, "really ask the decision model; each fact is one paid call")
	cmd.Flags().IntVar(&most, "max-calls", 0, "the most calls to make to the decision model")
	cmd.Flags().BoolVar(&judge, "judge", false, "really ask the extraction model about each fact left unsure; each is one paid call")
	cmd.Flags().IntVar(&mostJudge, "max-judge-calls", 0, "the most calls to make to the extraction model")
	cmd.Flags().Uint64Var(&seed, "seed", 7, "which made-up company")
	cmd.Flags().StringVar(&file, "json", "", "write every decision to this new file, for --from")
	cmd.Flags().StringVar(&from, "from", "", "score the run saved in this file; asks no model")
	cmd.Flags().Float64Var(&th.Shared, "shared", 0, "with --from: at least this for the organisation")
	cmd.Flags().Float64Var(&th.Private, "private", 0, "with --from: at most this for a private or confided matter")
	cmd.Flags().Float64Var(&th.Member, "member", 0, "with --from: at least this for each person")
	cmd.Flags().Float64Var(&th.Nobody, "nobody", 0, "with --from: at least this to keep nothing")
	for _, paid := range []string{"live", "max-calls", "judge", "max-judge-calls", "seed", "json"} {
		cmd.MarkFlagsMutuallyExclusive("from", paid)
	}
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
