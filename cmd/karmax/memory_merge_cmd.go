package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memmerge"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// memoryMergeCmd is `karmax memory merge`: what the merge of near-duplicates
// would look at, and the undo of what it did.
func memoryMergeCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "merge", Short: "Near-duplicates in memory: what a merge would look at, and undoing one", SilenceUsage: true}
	cmd.AddCommand(memoryMergePlanCmd(), memoryMergeUndoCmd())
	return cmd
}

func memoryMergePlanCmd() *cobra.Command {
	return &cobra.Command{Use: "plan", Short: "Count the groups of near-duplicates; changes nothing and asks no model", Args: cobra.NoArgs,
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
			m, done, err := mergeMemory(cfg, s)
			if err != nil {
				return err
			}
			defer done()
			p, err := memmerge.New(memmerge.Config{Namespace: howtoNamespace(cfg)}, s, m, zap.NewNop()).Plan(cmd.Context())
			if err != nil {
				return err
			}
			printMergePlan(cmd.OutOrStdout(), p)
			return nil
		}}
}

func printMergePlan(w io.Writer, p memmerge.Plan) {
	fmt.Fprintf(w, "%d entries, %d of them comparable\n", p.Entries, p.Comparable)
	fmt.Fprintf(w, "%d groups of near-duplicates; at most %d entries would go\n", len(p.Groups), p.WouldGo)
	fmt.Fprintf(w, "The notes were read in full; by the listing, which cuts long texts short, there were %d groups.\n", p.Listed)
	fmt.Fprintln(w, "A run also asks the model, and merges fewer.")
	for i, g := range p.Groups[:min(10, len(p.Groups))] {
		fmt.Fprintf(w, "\n%d. %d entries\n", i+1, len(g.Paths))
		for _, path := range g.Paths {
			fmt.Fprintln(w, "   "+path)
		}
	}
	fmt.Fprintln(w, "\ndry run: nothing was changed")
}

// mergeMemory is a memory of the command's own over s, and not the factory's,
// which would start sending what waits in the outbox.
func mergeMemory(cfg *config.KarmaxConfig, s *store.Store) (*memory.Manager, func(), error) {
	dir, err := os.MkdirTemp("", "karmax-merge-") // for the folder a manager makes
	if err != nil {
		return nil, nil, err
	}
	ns := howtoNamespace(cfg)
	m := memory.NewManager("memory-merge", ns, dir, s, zap.NewNop())
	if gl, ok := memory.GitLoomConfigFromEnv(ns); ok {
		m.UseGitLoom(gl)
	}
	return m, func() { m.Stop(); os.RemoveAll(dir) }, nil
}

func memoryMergeUndoCmd() *cobra.Command {
	return &cobra.Command{Use: "undo <run>", Short: "Put back the notes a merge run replaced (kept for 60 days)", Args: cobra.ExactArgs(1),
		Long: "Puts back every note a run of the memory merge replaced and removes the merged ones. The run's name is in the log (memory-merge: merged).\n" +
			"With GitLoom the running KARMAX sends the changes, so they take a few minutes. The merge does not propose the same notes again.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			s, err := openStore()
			if err != nil {
				return err
			}
			defer s.Close()
			m, done, err := mergeMemory(cfg, s)
			if err != nil {
				return err
			}
			defer done()
			if m.HasRemote() {
				if !switches.On("KARMAX_MEMORY_OUTBOX") {
					return errors.New("an undo in GitLoom needs KARMAX_MEMORY_OUTBOX=1: nothing was changed")
				}
				if err := m.QueueOnly(); err != nil {
					return err
				}
			}
			ns := howtoNamespace(cfg)
			merges, notes, left, err := memmerge.New(memmerge.Config{Namespace: ns}, s, m, zap.NewNop()).Undo(cmd.Context(), args[0])
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "undid %d merges of %d notes\n", merges, notes)
			for _, l := range left {
				fmt.Fprintln(w, "  left as it is: "+l)
			}
			if errors.Is(err, memmerge.ErrNoRun) {
				if runs := mergeRuns(s, ns); len(runs) > 0 {
					fmt.Fprintln(w, "known runs, the last first:\n  "+strings.Join(runs, "\n  "))
				}
			}
			return err
		}}
}

func mergeRuns(s *store.Store, namespace string) (out []string) {
	rows, err := s.MergeUndos(namespace, "")
	if err != nil {
		return nil
	}
	for _, r := range rows {
		if !slices.Contains(out, r.Run) {
			out = append(out, r.Run)
		}
	}
	return out[:min(20, len(out))]
}

// mergeDoctor lists the merges that failed too often to be tried again. It is
// silent while the sweep is off.
func mergeDoctor(w io.Writer, s *store.Store, namespace string) {
	mode := switches.Level("KARMAX_MEMORY_MERGE_SWEEP")
	if mode == "" {
		return
	}
	rows, err := s.MergePairs(namespace, store.MergeAside)
	if err != nil {
		fmt.Fprintf(w, "Memory merge: FAIL (%v)\n", err)
		return
	}
	fmt.Fprintf(w, "Memory merge: OK (%s)\n", mode)
	if len(rows) == 0 {
		return
	}
	fmt.Fprintf(w, "  - note: %d pairs of notes could not be merged and are set aside until one of them changes\n", len(rows))
	for _, r := range rows[:min(5, len(rows))] {
		fmt.Fprintf(w, "    %s (%s, %d tries): %s\n", r.Label, time.UnixMilli(r.At).Format(time.DateOnly), r.Tries, r.Reason)
	}
}
