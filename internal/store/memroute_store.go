package store

// MemoryRouteRow is one decision of internal/memroute about one fact. Source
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

// MemoryRoutesOf are the decisions with this id or about this memory.
func (s *Store) MemoryRoutesOf(id string) ([]MemoryRouteRow, error) {
	return s.memoryRoutes(`id = ? OR handle = ?`, id, id)
}

func (s *Store) memoryRoutes(where string, args ...any) ([]MemoryRouteRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+memoryRouteCols+` FROM memory_routes WHERE `+where+` ORDER BY at, id`, args...)
	return workRows(rows, err, func(r *MemoryRouteRow) []any {
		return []any{&r.ID, &r.At, &r.Mode, &r.Namespace, &r.Handle, &r.Fact, &r.Audience, &r.Layer, &r.Was, &r.Source, &r.Decision}
	})
}
