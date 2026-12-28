package memory

import (
	"context"
	"errors"
	"strings"
)

// lineOf is a note as a list has it.
func lineOf(e MemoryEntry, from string) OpenLine {
	folder, title := "", e.ID
	if i := strings.LastIndexByte(e.ID, '/'); i >= 0 {
		folder, title = e.ID[:i], e.ID[i+1:]
	}
	at := e.OccurredAt
	if at.IsZero() {
		at = e.CreatedAt
	}
	return OpenLine{ID: e.ID, Sum: lineSum(e.Content, from), Folder: folder, Title: title, Date: at, From: from, Warning: warnings[from], Text: onOneLine(e.Content)}
}

// LineOf is the line of one note as Propose would list it now; why says why no
// list may hold it. A note that is gone has an empty ID and a why. It asks no
// model, and Older is not set, for it is of one boundary.
func (s *Scopes) LineOf(ctx context.Context, id string) (line OpenLine, why string, err error) {
	g := s.Global()
	e, err := g.toOpen(ctx, id)
	switch {
	case isAbsent(err), errors.Is(err, ErrNotStored), err == nil && (e == nil || e.over()):
		return OpenLine{}, "it is not there", nil
	case err != nil:
		return OpenLine{}, "", err
	}
	not, from, err := g.closedToAll(ctx, *e, nil, false)
	if err != nil {
		return OpenLine{}, "", err
	}
	line = lineOf(*e, from)
	line.Group, _, err = g.groupsOf(ctx, e.ID, factsIn(e.Content), nil)
	return line, string(not), err
}
