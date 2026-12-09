package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/MelloB1989/karmax/internal/callarchive"
	"github.com/MelloB1989/karmax/internal/config"
)

// archiveConfig reads the call archive block, refusing when it is not configured.
func archiveConfig() (callarchive.Config, error) {
	cfg, err := config.Load(findConfig())
	if err != nil {
		return callarchive.Config{}, err
	}
	ac := callarchive.FromConfig(cfg)
	if !ac.Enabled() {
		return ac, errors.New("the call archive is off: set call_archive.dir in karmax.yaml")
	}
	return ac, nil
}

func callsCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "calls",
		Short: "List archived calls: audio, transcript and logs of every call KARMAX made or took",
		Example: "  karmax calls --limit 10\n" +
			"  karmax calls show 3A0B\n" +
			"  karmax calls archive --dry-run",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ac, err := archiveConfig()
			if err != nil {
				return err
			}
			entries, err := callarchive.ReadIndex(ac.Dir)
			if err != nil {
				return err
			}
			printCalls(c.OutOrStdout(), entries, limit)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "how many calls to list, newest first (0 = all)")
	cmd.AddCommand(callsShowCmd(), callsArchiveCmd())
	return cmd
}

func printCalls(out io.Writer, entries []callarchive.IndexEntry, limit int) {
	if len(entries) == 0 {
		fmt.Fprintln(out, "No calls archived yet.")
		return
	}
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "DATE\tTIME\tROUTE\tDIRECTION\tPEER\tDURATION\tOUTCOME\tID")
	for _, e := range entries {
		peer := e.Peer
		if e.PeerName != "" {
			peer = e.PeerName
		}
		if peer == "" {
			peer = "-"
		}
		duration := callarchive.FormatDuration(e.DurationS)
		if e.Missed {
			duration = "-"
		}
		id := e.CallID
		if len(id) > 14 {
			id = id[:14] + "…"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Date, e.Time, e.Route, e.Direction, peer, duration, e.Outcome, id)
	}
	_ = w.Flush()
}

func callsShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <call-id-prefix>",
		Short: "Print an archived call's transcript and where its folder is",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			ac, err := archiveConfig()
			if err != nil {
				return err
			}
			return showCall(c.OutOrStdout(), ac.Dir, strings.TrimSpace(args[0]))
		},
	}
}

func showCall(out io.Writer, dir, prefix string) error {
	if prefix == "" {
		return errors.New("give the start of a call id")
	}
	matches, err := callarchive.Find(dir, prefix)
	if err != nil {
		return err
	}
	switch len(matches) {
	case 0:
		return fmt.Errorf("no archived call id starts with %q", prefix)
	case 1:
	default:
		var ids []string
		for _, m := range matches {
			ids = append(ids, m.Date+" "+m.Time+"  "+m.CallID)
		}
		return fmt.Errorf("%d calls match %q; give more of the id:\n  %s", len(matches), prefix, strings.Join(ids, "\n  "))
	}
	e := matches[0]
	folder := filepath.Join(dir, e.Dir)
	if raw, err := os.ReadFile(filepath.Join(folder, "transcript.md")); err == nil {
		_, _ = out.Write(raw)
	} else if raw, err := os.ReadFile(filepath.Join(folder, "call.json")); err == nil {
		var rec map[string]any
		_ = json.Unmarshal(raw, &rec)
		fmt.Fprintf(out, "%s %s  %s %s call, %s; no transcript.\n", e.Date, e.Time, e.Route, e.Direction, e.Outcome)
		if note, _ := rec["note"].(string); note != "" {
			fmt.Fprintln(out, note)
		}
	} else {
		return fmt.Errorf("the call's folder is missing: %s", folder)
	}
	fmt.Fprintf(out, "\nFolder: %s\n", folder)
	return nil
}

func callsArchiveCmd() *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "archive",
		Short: "Archive every finished call now (the daemon also does this on its own)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			ac, err := archiveConfig()
			if err != nil {
				return err
			}
			a := callarchive.New(ac, nil)
			res, err := a.Sweep(context.Background(), callarchive.SweepOptions{DryRun: dryRun, LockWait: 10 * time.Minute})
			if err != nil {
				return err
			}
			return reportSweep(c.OutOrStdout(), c.ErrOrStderr(), res, dryRun)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "count what would be archived without writing anything")
	return cmd
}

func reportSweep(out, errOut io.Writer, res callarchive.Result, dryRun bool) error {
	verb := "archived"
	missed := "missed entries"
	if dryRun {
		verb = "would archive"
		missed = "missed entries to write"
	}
	fmt.Fprintf(out, "%s: %d\nalready archived: %d\n%s: %d\nfailed: %d\n", verb, res.Archived, res.Already, missed, res.Missed, res.Failed)
	if res.Pending > 0 {
		fmt.Fprintf(out, "still closing (left for the next sweep): %d\n", res.Pending)
	}
	for _, e := range res.Errors {
		fmt.Fprintln(errOut, "  "+e.Error())
	}
	if res.Failed > 0 {
		return fmt.Errorf("%d call(s) could not be archived", res.Failed)
	}
	return nil
}
