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
	// from_ns is the namespace of the origin, and facts the hashes of what was
	// copied: the copy is taken back when the origin says one of them no more.
	`ALTER TABLE memory_copies ADD COLUMN from_ns TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE memory_copies ADD COLUMN facts TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_memory_copies_origin ON memory_copies(from_ns, origin)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_copies_handle ON memory_copies(namespace, handle)`,
	`ALTER TABLE memory_copies ADD COLUMN basis TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, copyMigrations...) }

// The states of a copy. One that is being put may be there or not.
const (
	CopyPutting = "putting"
	CopyThere   = "there"
	CopyTaken   = "taken"
)

// CopyByReading is the Basis of a copy whose original has no recorded source for
// some of it: a person who read it opened it all the same.
const CopyByReading = "read"

// CopyOfGroup before a conversation's key, in a Basis, says that whoever opened
// the copy knew the chat for a group, which the original's record does not say.
// The parts of a Basis have a space between them.
const CopyOfGroup = "group="

// MemoryCopy is one note put in one namespace. Said is a hash of what its
// origin said then, and Facts are those of its facts. From is the namespace of
// the origin, List the list it came by, and At Unix milliseconds. Basis is why
// it could be opened, when that was not by the rule.
type MemoryCopy struct {
	ID, Trail, Namespace, Handle, Origin, Said, List, By, State string
	From, Facts, Basis                                          string
	At                                                          int64
}

// SaveMemoryCopy writes a copy's row, in the place of an older one.
func (s *Store) SaveMemoryCopy(c MemoryCopy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO memory_copies (id, trail, namespace, handle, origin, said, list, by_whom, state, at, from_ns, facts, basis)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  handle = excluded.handle, origin = excluded.origin, said = excluded.said, list = excluded.list,
  by_whom = excluded.by_whom, state = excluded.state, at = excluded.at,
  from_ns = excluded.from_ns, facts = excluded.facts, basis = excluded.basis`,
		c.ID, c.Trail, c.Namespace, c.Handle, c.Origin, c.Said, c.List, c.By, c.State, c.At, c.From, c.Facts, c.Basis)
	return err
}

// MemoryCopies are the rows of one trail, or with an empty one every row.
func (s *Store) MemoryCopies(trail string) ([]MemoryCopy, error) {
	return s.memoryCopies(`trail = ? OR ? = ''`, trail, trail)
}

// MemoryCopiesOf are the copies of one note that were not taken back.
func (s *Store) MemoryCopiesOf(namespace, origin string) ([]MemoryCopy, error) {
	return s.memoryCopies(`from_ns = ? AND origin = ? AND state <> ?`, namespace, origin, CopyTaken)
}

// MemoryCopiesAt are the copies that are or were at one place.
func (s *Store) MemoryCopiesAt(namespace, handle string) ([]MemoryCopy, error) {
	return s.memoryCopies(`namespace = ? AND handle = ?`, namespace, handle)
}

func (s *Store) memoryCopies(where string, args ...any) ([]MemoryCopy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`
SELECT id, trail, namespace, handle, origin, said, list, by_whom, state, at, from_ns, facts, basis FROM memory_copies
WHERE `+where+` ORDER BY at, id`, args...)
	return workRows(rows, err, func(c *MemoryCopy) []any {
		return []any{&c.ID, &c.Trail, &c.Namespace, &c.Handle, &c.Origin, &c.Said, &c.List, &c.By, &c.State, &c.At, &c.From, &c.Facts, &c.Basis}
	})
}
