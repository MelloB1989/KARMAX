package store

// memory_copies are the notes that were put somewhere on purpose: in a
// boundary's shared section, in a member's own memory, or in the global one by
// the same way. A row is what takes the note back again.
var copyMigrations = []string{
	`CREATE TABLE IF NOT EXISTS memory_copies (
		id        TEXT PRIMARY KEY,
		trail     TEXT NOT NULL,
		namespace TEXT NOT NULL,
		handle    TEXT NOT NULL,
		origin    TEXT NOT NULL,
		said      TEXT NOT NULL,
		list      TEXT NOT NULL,
		by_whom   TEXT NOT NULL,
		state     TEXT NOT NULL,
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_copies_trail ON memory_copies(trail)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_copies_list ON memory_copies(list)`,
}

func init() { migrations = append(migrations, copyMigrations...) }

// The states of a copy. One that is being put may be there or not.
const (
	CopyPutting = "putting"
	CopyThere   = "there"
	CopyTaken   = "taken"
)

// MemoryCopy is one note put in one namespace. Said is a hash of what its
// origin said then, List the list it came by, and At Unix milliseconds.
type MemoryCopy struct {
	ID, Trail, Namespace, Handle, Origin, Said, List, By, State string
	At                                                          int64
}

// SaveMemoryCopy writes a copy's row, in the place of an older one.
func (s *Store) SaveMemoryCopy(c MemoryCopy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO memory_copies (id, trail, namespace, handle, origin, said, list, by_whom, state, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  handle = excluded.handle, origin = excluded.origin, said = excluded.said, list = excluded.list,
  by_whom = excluded.by_whom, state = excluded.state, at = excluded.at`,
		c.ID, c.Trail, c.Namespace, c.Handle, c.Origin, c.Said, c.List, c.By, c.State, c.At)
	return err
}

// MemoryCopies are the rows of one trail, or with an empty one every row.
func (s *Store) MemoryCopies(trail string) ([]MemoryCopy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT id, trail, namespace, handle, origin, said, list, by_whom, state, at FROM memory_copies
WHERE trail = ? OR ? = '' ORDER BY at, id`, trail, trail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MemoryCopy
	for rows.Next() {
		var c MemoryCopy
		if err := rows.Scan(&c.ID, &c.Trail, &c.Namespace, &c.Handle, &c.Origin, &c.Said, &c.List, &c.By, &c.State, &c.At); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
