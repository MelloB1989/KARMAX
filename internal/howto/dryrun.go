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

const (
	page  = 200 // memories in one listing
	asked = 5   // passages in one decision

	// maxPassage is well inside what one decision is shown of a text.
	maxPassage = 3000
)

// Passages are the parts of a memory that are judged each by itself: its
// sections, and a long section in pieces of whole paragraphs. A subject's
// document holds many facts, and judged as one it is none of them. A piece
// begins with the last paragraph of the one before, so that what introduces a
// procedure is not cut from it.
func Passages(text string) (out []string) {
	var sections []string
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if len(sections) == 0 || strings.HasPrefix(l, "## ") {
			sections = append(sections, l)
		} else {
			sections[len(sections)-1] += "\n" + l
		}
	}
	for _, s := range sections {
		head := ""
		if first, _, ok := strings.Cut(s, "\n"); ok && strings.HasPrefix(first, "#") {
			head = first + "\n\n"
		}
		now, last, fresh := "", "", false
		add := func(p string) {
			if now != "" && len(now)+len(p) > maxPassage {
				out = append(out, now)
				now, fresh = head, false
				if len(head)+len(last)+len(p) <= maxPassage {
					now += last + "\n\n"
				}
			}
			now, last, fresh = now+p+"\n\n", p, true
		}
		for _, p := range strings.Split(s, "\n\n") {
			for len(p) > maxPassage { // no paragraph is this long but a list or a log
				cut := maxPassage
				if i := strings.LastIndexAny(p[:cut], "\n "); i > 0 {
					cut = i
				}
				add(strings.ToValidUTF8(p[:cut], ""))
				p = p[cut:]
			}
			if strings.TrimSpace(p) != "" {
				add(p)
			}
		}
		if fresh {
			out = append(out, now)
		}
	}
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	return out
}

// DryRun prints which of the newest limit memories (0: all) hold procedures
// and the how-to each would become. It writes nothing: a Reader has nothing to
// write with.
func DryRun(ctx context.Context, mem memory.Reader, model Model, limit int, w io.Writer) error {
	all, err := list(ctx, mem, limit)
	if err != nil {
		return err
	}
	type part struct{ id, text string }
	var parts []part
	for _, e := range all {
		// A listing has only the first few hundred characters of a memory.
		full, err := mem.Load(memory.AsWritten(ctx), e.ID)
		if err != nil {
			return err
		}
		if full != nil {
			e.Content = full.Content
		}
		for _, p := range Passages(safety.Mask(e.Content)) {
			parts = append(parts, part{e.ID, p})
		}
	}
	found, incomplete := 0, 0
	var open []part
	for batch := range slices.Chunk(parts, asked) {
		texts := make([]string, len(batch))
		for i, p := range batch {
			texts[i] = p.text
		}
		is, err := model.Kinds(ctx, texts)
		if err != nil {
			return err
		}
		for i, p := range batch {
			if is[i] == Unfinished {
				open = append(open, p)
			}
			if is[i] != Procedure {
				continue
			}
			found++
			h, err := model.Form(ctx, p.text)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			fmt.Fprintf(w, "%s\n  from: %s\n", p.id, firstLine(p.text))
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
	if len(open) > 0 {
		fmt.Fprintln(w, "Half-finished: about a procedure, but a step is missing")
		for _, p := range open {
			fmt.Fprintf(w, "  %s: %s\n", p.id, firstLine(p.text))
		}
		fmt.Fprintln(w)
	}
	_, err = fmt.Fprintf(w, "%d memories read in %d passages, %d are procedures, %d of them not ready, %d half-finished; nothing was written\n",
		len(all), len(parts), found, incomplete, len(open))
	return err
}

// list is the newest memories, without the how-tos and the loops' logs.
func list(ctx context.Context, mem memory.Reader, limit int) ([]memory.MemoryEntry, error) {
	var out []memory.MemoryEntry
	seen := map[string]bool{}
	cutoff, barren := time.Now().Add(time.Minute), 0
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
		if barren++; news {
			barren = 0
		}
		if len(got) == 0 || barren == 2 {
			return out, nil
		}
		// Inclusive, for the others of the same second; seen drops repeats. A
		// page of nothing but repeats is a second with more than a page: go on
		// below it.
		if news {
			cutoff = cutoff.Add(time.Second)
		} else {
			cutoff = cutoff.Add(-time.Second)
		}
	}
}
