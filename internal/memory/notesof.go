package memory

import (
	"context"
	"slices"
)

// NotesOf are the handles of the operator's notes that hold one of these
// facts, each with all the facts it holds. Facts are hashes (FactHash).
func (s *Scopes) NotesOf(ctx context.Context, facts []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(facts) == 0 {
		return out, nil
	}
	g := s.Global()
	docs, err := s.store.MemoryDocsOfFacts(g.namespace, facts)
	if err != nil || len(docs) == 0 {
		return out, err
	}
	all, err := g.As(TheOperator).Survey(ctx, surveyMost)
	if err != nil {
		return nil, err
	}
	for _, listed := range all { // which may be a path and a summary
		if !slices.Contains(docs, docKey(g.namespace, listed.ID)) {
			continue
		}
		e, err := g.As(TheOperator).Load(ctx, listed.ID)
		if err != nil {
			return nil, err
		}
		if e == nil {
			continue
		}
		in := factHashes(textsOf(withoutLive(e.Content)))
		if slices.ContainsFunc(in, func(h string) bool { return slices.Contains(facts, h) }) {
			out[e.ID] = in
		}
	}
	return out, nil
}
