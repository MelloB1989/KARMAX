package memory

import (
	"context"
	"strings"
)

// LineOf is the line of one note as Propose would list it now. why says why no
// list may hold it, with the line; a note that is gone has an empty ID and a
// why.
func (s *Scopes) LineOf(ctx context.Context, id string) (line OpenLine, why string, err error) {
	g := s.Global()
	e, err := g.As(TheOperator).Load(ctx, id)
	if err != nil {
		return OpenLine{}, "", err
	}
	if e == nil {
		return OpenLine{}, "it is not there", nil
	}
	closed, from, err := g.closedToAll(*e)
	if err != nil {
		return OpenLine{}, "", err
	}
	if closed {
		why = "it is private: a person's page, a direct chat's, or it has a secret"
	}
	folder, title := "", e.ID
	if i := strings.LastIndexByte(e.ID, '/'); i >= 0 {
		folder, title = e.ID[:i], e.ID[i+1:]
	}
	at := e.OccurredAt
	if at.IsZero() {
		at = e.CreatedAt
	}
	return OpenLine{ID: e.ID, Sum: textSum(e.Content), Folder: folder, Title: title, Date: at, From: from,
		Text: strings.Join(strings.Fields(WithoutFactMeta(e.Content)), " ")}, why, nil
}
