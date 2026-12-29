package fleetctl

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// cleanupHelp is fleetctl cleanup --help.
const cleanupHelp = `usage: fleetctl cleanup [--dry-run] [--json]
       fleetctl cleanup release <task|path> [--drop] [--json]

cleanup deletes what finished work left unused for cleanup.stale (7d): agents'
checkouts, scratch and caches, the shared code's .worktrees/<agent>, old
archives. Work found nowhere else (changes not committed, hidden ones too,
commits no remote has, a stash) is never deleted. A done task's worktrees go
when its session is archived: what they hold is rescued first to a ref
refs/fleet/rescue/<task>/… on the repository's origin.

A rescue takes neither ignored files (build output, .env and the like) nor
untracked secrets or files over cleanup.rescue_max_file: ignored files go
with the worktree. A secret or big file, a .env or other deny-listed ignored
file written since the worktree was made, or a stash on its branch keeps it,
for review.

release closes a task's recorded worktrees (or one, by its path): they stay
where they are, no task's. With --drop each is rescued a last time, what
review held back too (but secrets and big files, never pushed), then removed.
`

// cleanupCmd is `fleetctl cleanup [--dry-run] [--json]`: a cleanup pass now
// (POST /v1/cleanup), the one fleetd runs every cleanup.every on its own.
func cleanupCmd(args []string) error {
	if len(args) > 0 && args[0] == "release" {
		return cleanupReleaseCmd(args[1:])
	}
	var dry, asJSON bool
	_, pos, err := flags("cleanup", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&dry, "dry-run", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
		fs.Usage = func() { fmt.Fprint(fs.Output(), cleanupHelp) }
	})
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errors.New("usage: fleetctl cleanup [--dry-run] [--json]")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	c.Timeout = 75 * time.Minute // a pass walks every agent's work and caches; fleetd bounds it at an hour
	var rep fleetapi.CleanupReport
	if err := c.Do("POST", fleetapi.PathCleanup, fleetapi.CleanupRequest{DryRun: dry}, &rep); err != nil {
		return err
	}
	if asJSON {
		return printJSON(rep)
	}
	printCleanup(os.Stdout, rep)
	return nil
}

// cleanupReleaseCmd is `fleetctl cleanup release <task|path> [--drop]`
// (POST /v1/cleanup/release).
func cleanupReleaseCmd(args []string) error {
	var drop, asJSON bool
	_, pos, err := flags("cleanup release", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&drop, "drop", false, "")
		fs.BoolVar(&asJSON, "json", false, "")
		fs.Usage = func() { fmt.Fprint(fs.Output(), cleanupHelp) }
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleetctl cleanup release <task|path> [--drop] [--json]")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	c.Timeout = 25 * time.Minute // fleetd bounds a release at 20m
	var out []fleetapi.WorktreeRelease
	if err := c.Do("POST", fleetapi.PathCleanupRelease, fleetapi.CleanupRelease{Target: pos[0], Drop: drop}, &out); err != nil {
		return err
	}
	if asJSON {
		return printJSON(out)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tPATH\tRESULT\tREF\tWHY")
	for _, r := range out {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Task, r.Path, r.Result, r.Ref, r.Why)
	}
	return tw.Flush()
}

// printCleanup writes what a pass deleted or kept, where it did not look,
// and what it freed.
func printCleanup(w io.Writer, rep fleetapi.CleanupReport) {
	if len(rep.Items) > 0 {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "WHERE\tACTION\tSIZE\tPATH\tWHY")
		for _, it := range rep.Items {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Where, strings.ReplaceAll(it.Action, "_", " "), sizeOf(it.Bytes), it.Path, it.Why)
		}
		_ = tw.Flush()
	}
	if len(rep.Skipped) > 0 {
		if len(rep.Items) > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "Not looked at:")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		for _, s := range rep.Skipped {
			fmt.Fprintf(tw, "  %s\t%s\n", s.Where, s.Why)
		}
		_ = tw.Flush()
	}
	if len(rep.Items) > 0 || len(rep.Skipped) > 0 {
		fmt.Fprintln(w)
	}
	if rep.DryRun {
		fmt.Fprintf(w, "Would free %s (dry run: nothing deleted). Unused for %s, an item goes.\n", sizeOf(rep.Freed), rep.Stale)
		return
	}
	fmt.Fprintf(w, "Freed %s. Unused for %s, an item goes.\n", sizeOf(rep.Freed), rep.Stale)
}

// sizeOf is a byte count for people: 512 B, 3.4 MiB, 2.0 GiB.
func sizeOf(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	v, i := float64(n), -1
	for v >= unit && i < 4 {
		v /= unit
		i++
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGTP"[i])
}
