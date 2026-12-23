package contextbench

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
)

// WriteReport prints a run as a table of numbers, then the failing case ids by
// category. It prints no text from a prompt or a fact.
func WriteReport(out io.Writer, r *Result) error {
	fmt.Fprintf(out, "backend %s; set %s: %d cases, %d visibility pairs\n\n", r.backend(), r.Set, r.Cases, r.Pairs)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "surface\tforbidden\trequired\tsuperseded\tabstains\twithheld\terrors\ttokens p90")
	for _, s := range r.Surfaces {
		if s.Skip != "" {
			fmt.Fprintf(tw, "%s\tskipped: %s\n", s.Name, s.Skip)
			continue
		}
		c := s.Scores
		fmt.Fprintf(tw, "%s\t%d\t%.1f%% (%d/%d)\t%d\t%.1f%% (%d/%d)\t%.1f%% (%d/%d)\t%d\t%d\n", s.Name,
			c.Forbidden, c.RequiredPct(), c.RequiredHit, c.RequiredTotal, c.Superseded,
			c.AbstainPct(), c.AbstainOK, c.AbstainTotal, c.WithheldPct(), c.WithheldMiss, c.WithheldTotal,
			c.Errors, c.TokensP90)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, s := range r.Surfaces {
		if s.Skip != "" || len(s.Required) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n%s required by category, and why each miss:\n", s.Name)
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  category\trequired\t"+strings.Join(MissReasons, "\t"))
		for _, cat := range Categories {
			rc, ok := s.Required[cat]
			if !ok {
				continue
			}
			row := fmt.Sprintf("  %s\t%d/%d", cat, rc.Hit, rc.Total)
			for _, why := range MissReasons {
				row += fmt.Sprintf("\t%d", len(s.Misses[cat][why]))
			}
			fmt.Fprintln(tw, row)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	for _, s := range r.Surfaces {
		if len(s.Unstable) > 0 {
			fmt.Fprintf(out, "\n%s unstable over %d runs (%d): %s\n", s.Name, r.Repeat, len(s.Unstable), strings.Join(s.Unstable, " "))
		}
		if len(s.ByCategory) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n%s failing, by category:\n", s.Name)
		for _, cat := range Categories {
			m := s.ByCategory[cat]
			for _, metric := range sortedKeys(m) {
				fmt.Fprintf(out, "  %s %s (%d): %s\n", cat, metric, len(m[metric]), strings.Join(m[metric], " "))
			}
		}
	}
	return nil
}

// WriteDiff prints what got better or worse.
func WriteDiff(out io.Writer, d Diff) {
	for _, c := range d.Changes {
		word := "better"
		if c.Worse {
			word = "WORSE"
		}
		fmt.Fprintf(out, "%-6s %s %s: %.1f -> %.1f\n", word, c.Surface, c.Metric, c.Before, c.After)
	}
	for _, s := range d.Gone {
		fmt.Fprintf(out, "WORSE  %s: ran before, not now\n", s)
	}
	for _, s := range sortedKeys(d.NewFailures) {
		if len(d.NewFailures[s]) > 0 {
			fmt.Fprintf(out, "WORSE  %s newly failing: %s\n", s, strings.Join(d.NewFailures[s], " "))
		}
	}
	for _, s := range sortedKeys(d.Fixed) {
		if len(d.Fixed[s]) > 0 {
			fmt.Fprintf(out, "better %s fixed: %s\n", s, strings.Join(d.Fixed[s], " "))
		}
	}
	if !d.Worse() && len(d.Changes) == 0 {
		fmt.Fprintln(out, "no change")
	}
}

// SaveResult writes a run to path, readable by its owner only.
func SaveResult(path string, r *Result) error {
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// LoadResult reads a run SaveResult wrote.
func LoadResult(path string) (*Result, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Result
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}
