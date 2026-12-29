package fleetctl

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

const diffUsage = "usage: fleetctl diff <task> [--snapshot N | --commit H] [--stat] [--path P] [--color]"

// diffCmd prints a task's diff: its branch against its base, a snapshot of its uncommitted work, or one commit.
func diffCmd(args []string) error {
	var q fleetapi.DiffQuery
	var color bool
	_, pos, err := flags("diff", args, func(fs *flag.FlagSet) {
		fs.IntVar(&q.Snapshot, "snapshot", 0, "")
		fs.StringVar(&q.Commit, "commit", "", "")
		fs.BoolVar(&q.Stat, "stat", false, "")
		fs.StringVar(&q.Path, "path", "", "")
		fs.BoolVar(&color, "color", isTerminal() && os.Getenv("NO_COLOR") == "", "")
	})
	if err != nil {
		return err
	}
	if len(pos) != 1 || q.Snapshot < 0 || q.Snapshot > 0 && q.Commit != "" {
		return errors.New(diffUsage)
	}
	q.Task = pos[0]
	c, err := newClient()
	if err != nil {
		return err
	}
	var d fleetapi.TaskDiff
	if err := c.Do("GET", hosts.DiffPath(q), nil, &d); err != nil {
		return err
	}
	if q.Stat {
		printDiffStat(os.Stdout, &d, q)
	} else {
		printDiff(os.Stdout, &d.Diff, color)
	}
	return nil
}

// SGR colours of the printed diff.
const (
	sgrBold  = "\x1b[1m"
	sgrCyan  = "\x1b[36m"
	sgrDim   = "\x1b[2m"
	sgrGreen = "\x1b[32m"
	sgrRed   = "\x1b[31m"
	sgrReset = "\x1b[0m"
)

// printDiff prints d as a unified diff, as git would.
func printDiff(w io.Writer, d *fleetapi.Diff, color bool) {
	paint := func(sgr, s string) string {
		if !color {
			return s
		}
		return sgr + s + sgrReset
	}
	for _, f := range d.Files {
		old := f.Path
		if f.OldPath != "" {
			old = f.OldPath
		}
		fmt.Fprintln(w, paint(sgrBold, "diff --git a/"+old+" b/"+f.Path))
		switch f.Status {
		case fleetapi.DiffAdded:
			fmt.Fprintln(w, paint(sgrBold, "new file"))
		case fleetapi.DiffDeleted:
			fmt.Fprintln(w, paint(sgrBold, "deleted file"))
		case fleetapi.DiffRenamed:
			fmt.Fprintln(w, paint(sgrBold, "rename from "+old+"\nrename to "+f.Path))
		case fleetapi.DiffBinary:
			fmt.Fprintln(w, "Binary files differ")
			continue
		}
		if len(f.Hunks) == 0 {
			continue
		}
		from, to := "a/"+old, "b/"+f.Path
		if f.Status == fleetapi.DiffAdded {
			from = "/dev/null"
		}
		if f.Status == fleetapi.DiffDeleted {
			to = "/dev/null"
		}
		fmt.Fprintln(w, paint(sgrBold, "--- "+from+"\n+++ "+to))
		for _, h := range f.Hunks {
			hdr := fmt.Sprintf("@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
			if h.Header != "" {
				hdr += " " + h.Header
			}
			fmt.Fprintln(w, paint(sgrCyan, hdr))
			for _, l := range h.Lines {
				s := string(rune(l.Kind)) + l.Text
				switch l.Kind {
				case '+':
					s = paint(sgrGreen, s)
				case '-':
					s = paint(sgrRed, s)
				case '\\':
					s = paint(sgrDim, "\\ "+l.Text)
				}
				fmt.Fprintln(w, s)
			}
		}
	}
	if d.Truncated {
		fmt.Fprintln(w, "(truncated: the diff is bigger than fleetd sends; narrow it with --path)")
	}
}

// printDiffStat prints each file's added and deleted lines, then the task's commits and snapshots.
func printDiffStat(w io.Writer, d *fleetapi.TaskDiff, q fleetapi.DiffQuery) {
	width := 0
	for _, f := range d.Files {
		width = max(width, len(f.Path))
	}
	for _, f := range d.Files {
		fmt.Fprintf(w, " %-*s  +%d -%d  %s\n", width, f.Path, f.Added, f.Deleted, f.Status)
	}
	a, del := d.Totals()
	fmt.Fprintf(w, " %d files, +%d -%d", len(d.Files), a, del)
	if d.Truncated {
		fmt.Fprint(w, " (truncated)")
	}
	fmt.Fprintln(w)
	if q.Snapshot != 0 || q.Commit != "" {
		return
	}
	if len(d.Commits) > 0 {
		fmt.Fprintln(w, "\ncommits:")
		for _, c := range d.Commits {
			fmt.Fprintf(w, "  %s  %s  %s  +%d -%d  %s\n", c.Short, c.At.Local().Format("Jan 02 15:04"), c.Author, c.Added, c.Deleted, c.Subject)
		}
	}
	if len(d.Snapshots) > 0 {
		fmt.Fprintln(w, "\nsnapshots:")
		for _, s := range d.Snapshots {
			fmt.Fprintf(w, "  %d  %s  %d files  +%d -%d\n", s.N, s.At.Local().Format("Jan 02 15:04"), s.Files, s.Added, s.Deleted)
		}
	}
	if len(d.Files) == 0 && len(d.Commits) == 0 {
		fmt.Fprintln(w, "no commits on the branch yet")
	}
}
