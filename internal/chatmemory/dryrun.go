package chatmemory

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
)

// DryRun reads every transcript (*.jsonl) under dir as capture would, with
// no cursor and no memory, and prints the counts per outcome and each fact
// with its reason. A session the model fails on is printed and skipped.
func DryRun(ctx context.Context, dir string, model CaptureModel, boundary func(ctx context.Context, dir string) (string, error), w io.Writer) (CaptureResult, error) {
	if model == nil {
		return CaptureResult{}, ErrNoModel
	}
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return CaptureResult{}, err
	}
	sort.Strings(files)
	if files == nil {
		files = []string{}
	}
	c := NewCapturer(CaptureConfig{Boundary: boundary}, &SessionSource{Files: files}, model, nil, nil, nil)
	res, runErr := c.Run(ctx)

	n := res.Counts
	fmt.Fprintf(w, "transcripts %d, sessions with new turns %d\n", len(files), res.Sessions)
	fmt.Fprintf(w, "keep %d, until %d, drop %d, refused %d\n\n", n.Keep, n.Until, n.Drop, n.Refused)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "OUTCOME\tSESSION\tBOUNDARY\tFACT\tREASON")
	for _, f := range res.Facts {
		b := f.Boundary
		if b == "" {
			b = "unknown"
		}
		reason := f.Reason
		if f.Ends != "" {
			reason += " (ends " + f.Ends + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", f.Outcome, f.Session, b, oneLine(f.Fact, 160), oneLine(reason, 120))
	}
	tw.Flush()
	if runErr != nil {
		if ctx.Err() != nil {
			return res, runErr
		}
		fmt.Fprintf(w, "\nnot read:\n")
		for _, e := range splitJoined(runErr) {
			fmt.Fprintf(w, "  %s\n", oneLine(e.Error(), 200))
		}
	}
	return res, nil
}

func splitJoined(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}
	return []error{err}
}
