package howto

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
)

// Source is the reading half of memory (memory.Reader), and all a dry run is
// given: it has nothing to write with.
type Source interface {
	Older(ctx context.Context, cutoff time.Time, limit int) ([]memory.MemoryEntry, error)
	Load(ctx context.Context, handle string) (*memory.MemoryEntry, error)
}

const (
	page  = 200 // memories in one listing
	asked = 20  // memories in one decision
)

// DryRun prints which of the newest limit memories (0: all) are procedures and
// the how-to each would become. It writes nothing.
func DryRun(ctx context.Context, mem Source, model Model, limit int, w io.Writer) error {
	all, err := list(ctx, mem, limit)
	if err != nil {
		return err
	}
	found, incomplete := 0, 0
	for batch := range slices.Chunk(all, asked) {
		texts := make([]string, len(batch))
		for i, e := range batch {
			texts[i] = safety.Mask(e.Content)
		}
		is, err := model.Procedures(ctx, texts)
		if err != nil {
			return err
		}
		for i, e := range batch {
			if !is[i] {
				continue
			}
			found++
			// A listing cuts a long memory short.
			if full, err := mem.Load(ctx, e.ID); err != nil {
				return err
			} else if full != nil {
				texts[i] = safety.Mask(full.Content)
			}
			h, err := model.Form(ctx, texts[i])
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			fmt.Fprintf(w, "%s\n", e.ID)
			if err != nil {
				incomplete++
				fmt.Fprintf(w, "  not worked out: %v\n\n", err)
				continue
			}
			if err := h.Check(); err != nil {
				incomplete++
				fmt.Fprintf(w, "  not ready: %v\n", err)
			}
			if h.Name != "" {
				fmt.Fprintf(w, "  would become %s\n", h.Path())
			}
			for _, l := range strings.Split(safety.Mask(h.Text()), "\n") {
				if l != "" {
					fmt.Fprintf(w, "    %s\n", l)
				}
			}
			for _, x := range h.Examples {
				fmt.Fprintf(w, "    asked as: %s\n", safety.Mask(x))
			}
			fmt.Fprintln(w)
		}
	}
	_, err = fmt.Fprintf(w, "%d memories read, %d are procedures, %d of them not ready; nothing was written\n", len(all), found, incomplete)
	return err
}

// list is the newest memories, without the how-tos and the loops' logs.
func list(ctx context.Context, mem Source, limit int) ([]memory.MemoryEntry, error) {
	var out []memory.MemoryEntry
	seen := map[string]bool{}
	cutoff := time.Now().Add(time.Minute)
	for {
		got, err := mem.Older(ctx, cutoff, page)
		if err != nil {
			return nil, err
		}
		news := false
		for _, e := range got {
			if e.CreatedAt.Before(cutoff) && !e.CreatedAt.IsZero() {
				cutoff = e.CreatedAt
			}
			if seen[e.ID] {
				continue
			}
			seen[e.ID], news = true, true
			if memory.IsHowtoPath(e.ID) || memory.IsLoopLogPath(e.ID) || strings.TrimSpace(e.Content) == "" {
				continue
			}
			if out = append(out, e); len(out) == limit {
				return out, nil
			}
		}
		if !news {
			return out, nil
		}
		// Inclusive, for the others of the same second; seen drops repeats.
		cutoff = cutoff.Add(time.Second)
	}
}
