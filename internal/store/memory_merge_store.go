package store

import "fmt"

// Rows of the memory merge (KARMAX_MEMORY_MERGE_SWEEP), whose rules are in
// internal/memmerge and internal/memory/mergesweep.go. Times are Unix
// milliseconds.
var mergeMigrations = []string{
	// What became of comparing two notes. a and b name a note and its words,
	// so a note that changes is asked about again. label is the notes' paths.
	`CREATE TABLE IF NOT EXISTS memory_merge_pairs (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		a         TEXT NOT NULL,
		b         TEXT NOT NULL,
		state     TEXT NOT NULL,
		tries     INTEGER NOT NULL DEFAULT 0,
		reason    TEXT NOT NULL,
		label     TEXT NOT NULL,
		until     INT8 NOT NULL DEFAULT 0,
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_merge_pairs_ns ON memory_merge_pairs(namespace, state)`,
	// One merge: the notes it replaced, whole, and what replaced them. It is
	// written before anything changes. links are the events of the messages the
	// notes came from: a deleted message takes the row with it.
	`CREATE TABLE IF NOT EXISTS memory_merge_undo (
		id        TEXT PRIMARY KEY,
		namespace TEXT NOT NULL,
		run       TEXT NOT NULL,
		state     TEXT NOT NULL,
		merged    TEXT NOT NULL,
		notes     TEXT NOT NULL,
		links     TEXT NOT NULL,
		at        INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_memory_merge_undo_run ON memory_merge_undo(namespace, run)`,
}

func init() { migrations = append(migrations, mergeMigrations...) }

// The states of a MergePair.
const (
	MergeDifferent = "different" // not duplicates: not asked again
	MergeHeld      = "held"      // may not be merged; looked at again after Until
	MergeFailed    = "failed"    // a plan could not be applied, Tries times
	MergeAside     = "aside"     // it failed too often: not tried again
)

// The states of a MergeUndo.
const (
	MergeBegun   = "begun"   // cut off here, it is taken back
	MergeDone    = "done"    // it can be undone
	MergeUndoing = "undoing" // cut off here, the undo goes on
	MergeUndone  = "undone"
)

// MergePair is what is known of two notes as candidates for a merge.
type MergePair struct {
	ID, Namespace, A, B, State string
	Tries                      int
	Reason, Label              string
	Until, At                  int64
}

// MergeUndo is one merge, with what it takes to undo it.
type MergeUndo struct {
	ID, Namespace, Run, State, Merged, Notes string
	Links                                    []string // only written
	At                                       int64
}

// PutMergePairs writes pairs over what was known of them.
func (s *Store) PutMergePairs(rows []MergePair) error {
	if len(rows) == 0 {
		return nil
	}
	return s.inTx(func(q workQuerier) error {
		for _, r := range rows {
			if _, err := q.Exec(`DELETE FROM memory_merge_pairs WHERE id = ?`, r.ID); err != nil {
				return err
			}
			if _, err := q.Exec(`INSERT INTO memory_merge_pairs (id, namespace, a, b, state, tries, reason, label, until, at) VALUES (`+marks(10)+`)`,
				r.ID, r.Namespace, r.A, r.B, r.State, r.Tries, r.Reason, r.Label, r.Until, r.At); err != nil {
				return err
			}
		}
		return nil
	})
}

// MergePairs are a namespace's pairs, those in a state when one is given.
func (s *Store) MergePairs(namespace, state string) ([]MergePair, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	where, args := `namespace = ?`, []any{namespace}
	if state != "" {
		where, args = where+` AND state = ?`, append(args, state)
	}
	rows, err := s.query(`SELECT id, namespace, a, b, state, tries, reason, label, until, at FROM memory_merge_pairs WHERE `+where+` ORDER BY at DESC, id`, args...)
	return workRows(rows, err, func(r *MergePair) []any {
		return []any{&r.ID, &r.Namespace, &r.A, &r.B, &r.State, &r.Tries, &r.Reason, &r.Label, &r.Until, &r.At}
	})
}

// DropMergePairs forgets pairs.
func (s *Store) DropMergePairs(ids []string) error {
	return s.inTx(func(q workQuerier) error {
		for _, id := range ids {
			if _, err := q.Exec(`DELETE FROM memory_merge_pairs WHERE id = ?`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// AddMergeUndo writes a merge down before it is made.
func (s *Store) AddMergeUndo(r MergeUndo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO memory_merge_undo (id, namespace, run, state, merged, notes, links, at) VALUES (`+marks(8)+`)`,
		r.ID, r.Namespace, r.Run, r.State, r.Merged, r.Notes, linksText(r.Links), r.At)
	return err
}

// SetMergeUndo notes how far a merge, or its undo, has come.
func (s *Store) SetMergeUndo(id, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE memory_merge_undo SET state = ? WHERE id = ?`, state, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("store: no merge %s", id)
	}
	return nil
}

// MergeUndos are the merges of a run, or of every run when it is empty, the
// last first.
func (s *Store) MergeUndos(namespace, run string) ([]MergeUndo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	where, args := `namespace = ?`, []any{namespace}
	if run != "" {
		where, args = where+` AND run = ?`, append(args, run)
	}
	rows, err := s.query(`SELECT id, namespace, run, state, merged, notes, at FROM memory_merge_undo WHERE `+where+` ORDER BY at DESC, id DESC`, args...)
	return workRows(rows, err, func(r *MergeUndo) []any {
		return []any{&r.ID, &r.Namespace, &r.Run, &r.State, &r.Merged, &r.Notes, &r.At}
	})
}

// PruneMergeUndos drops the finished merges made before a time.
func (s *Store) PruneMergeUndos(before int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM memory_merge_undo WHERE at < ? AND state IN (?, ?)`, before, MergeDone, MergeUndone)
	return err
}

// RestoreMemoryEntry puts a local row back as it was, with its dates. One that
// is there stays.
func (s *Store) RestoreMemoryEntry(e StoredMemoryEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT OR IGNORE INTO memory_entries (`+memColumns+`) VALUES (`+marks(13)+`)`,
		e.ID, e.AgentID, e.Namespace, e.Role, e.Content, e.Tags, e.Category, e.Importance, boolToInt(e.Pinned),
		e.AccessCount, nullTime(e.LastAccessedAt), nullTime(e.ExpiresAt), e.CreatedAt)
	return err
}
