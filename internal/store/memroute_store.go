package store

import "slices"

// MemoryRouteRow is one decision about one fact. Source
// and Decision are JSON.
type MemoryRouteRow struct {
	ID                                     string
	At                                     int64
	Mode, Namespace, Handle, Fact          string
	Audience, Layer, Was, Source, Decision string
}

const memoryRouteCols = `id, at, mode, namespace, handle, fact, audience, layer, was, source, decision`

// AddMemoryRoute records a decision. Repeating it is no change.
func (s *Store) AddMemoryRoute(r MemoryRouteRow) error {
	return s.inTx(func(q workQuerier) error {
		_, err := q.Exec(`INSERT OR IGNORE INTO memory_routes (`+memoryRouteCols+`) VALUES (`+marks(11)+`)`,
			r.ID, r.At, r.Mode, r.Namespace, r.Handle, r.Fact, r.Audience, r.Layer, r.Was, r.Source, r.Decision)
		return err
	})
}

// MemoryRoutesSince are the decisions from a time on, oldest first.
func (s *Store) MemoryRoutesSince(at int64) ([]MemoryRouteRow, error) {
	return s.memoryRoutes(`at >= ?`, at)
}

// MemoryRoutesIn are a mode's decisions about the notes of a namespace, oldest
// first.
func (s *Store) MemoryRoutesIn(mode, namespace string) ([]MemoryRouteRow, error) {
	return s.memoryRoutes(`mode = ? AND namespace = ?`, mode, namespace)
}

// MemoryDocsOfFacts are the documents of a namespace, as memory_sources names
// them, that were recorded with one of these facts.
func (s *Store) MemoryDocsOfFacts(namespace string, facts []string) ([]string, error) {
	const most = 500 // variables in one statement
	var out []string
	for part := range slices.Chunk(facts, most) {
		args := []any{namespace}
		for _, f := range part {
			args = append(args, f)
		}
		rows, err := s.sourceRows(`namespace = ? AND fact IN (`+marks(len(part))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !slices.Contains(out, r.Doc) {
				out = append(out, r.Doc)
			}
		}
	}
	return out, nil
}

// MemoryRoutesOf are the decisions with this id or about this memory. A
// memory's handle is often given only after the decision was recorded, so its
// facts are found by their hashes in memory_sources too. docOf names a
// memory there, by its namespace and handle.
func (s *Store) MemoryRoutesOf(id string, docOf func(namespace, handle string) string) ([]MemoryRouteRow, error) {
	all, err := s.memoryRoutes(`id = ? OR (handle <> '' AND handle = ?)`, id, id)
	if err != nil || docOf == nil {
		return all, err
	}
	spaces, err := s.memoryRouteSpaces()
	if err != nil {
		return nil, err
	}
	for _, ns := range spaces {
		more, err := s.memoryRoutes(`namespace = ? AND fact IN (SELECT fact FROM memory_sources WHERE doc = ?)`, ns, docOf(ns, id))
		if err != nil {
			return nil, err
		}
		for _, r := range more {
			if !slices.ContainsFunc(all, func(had MemoryRouteRow) bool { return had.ID == r.ID }) {
				all = append(all, r)
			}
		}
	}
	return all, nil
}

func (s *Store) memoryRouteSpaces() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT DISTINCT namespace FROM memory_routes ORDER BY namespace`)
	return workRows(rows, err, func(ns *string) []any { return []any{ns} })
}

func (s *Store) memoryRoutes(where string, args ...any) ([]MemoryRouteRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+memoryRouteCols+` FROM memory_routes WHERE `+where+` ORDER BY at, id`, args...)
	return workRows(rows, err, func(r *MemoryRouteRow) []any {
		return []any{&r.ID, &r.At, &r.Mode, &r.Namespace, &r.Handle, &r.Fact, &r.Audience, &r.Layer, &r.Was, &r.Source, &r.Decision}
	})
}
