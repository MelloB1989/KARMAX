package store

import (
	"errors"
	"slices"

	"github.com/google/uuid"
)

// Rows for internal/memory's marks (KARMAX_MEMORY_FACTS=mark), which owns the
// rules. They stand beside the notes and are read by document, never as a whole.

// ErrMarksMoved is a change that was worked out from notes another writer has
// added to since. Nothing of it is stored.
var ErrMarksMoved = errors.New("store: another note was kept meanwhile")

// The kinds of MarkRow.
const (
	MarkOutdated = "outdated" // the two sentences cannot both be so
	MarkSame     = "same"     // the newer note says nothing new and was not kept
	MarkAlike    = "alike"    // both are kept and say the same: what ends one is asked of the other
	MarkEdited   = "edited"   // Old is outdated by New; one was edited since, and is to be compared again
)

// SaidRow is a note there is, and when it was said. Until is when it ends, 0
// for never and negative for a day not known. Open is set while it is still to
// be compared, and is negative while the note itself is on its way to a store
// that has no transaction to share: until it is known to be there it says
// nothing of others. See ArrivedSaid.
type SaidRow struct {
	ID, Namespace, Doc, Path, Fact string
	At, Until, Open                int64
}

// MarkSide is one of a mark's two sentences, in the note it stands in.
type MarkSide struct {
	Doc, Path, Fact, Text string
	At                    int64
}

// MarkRow is an opinion on two sentences. Entry is the note that was not kept.
type MarkRow struct {
	ID, Namespace, Kind string
	Old, New            MarkSide
	P, Sure             float64
	Question, Entry     string
	At, Undone          int64
}

// NoteChange is what a note does beside being stored, all or nothing with it.
type NoteChange struct {
	Namespace string
	Seen      int64     // the version it was worked out from; negative is any
	Said      []SaidRow // the later date stays
	Marks     []MarkRow // one that is there is written again, unless undone
	Drop      []string  // marks
	Settled   []string  // said rows that are compared now
	Undo      []string  // marks
	Free      []string  // names of facts.go that say the note is over: it is told again
	At        int64
	// Of a move, which takes along what is kept of a fact by its document.
	Names   []NameRow          // rows on plain memories; one that is there stays
	History []MemoryHistoryRow // the same
	Redate  []SaidRow          // rows that are there, given these dates
}

const (
	saidCols = `id, namespace, doc, path, fact, at, ends, waiting`
	markCols = `id, namespace, kind, old_doc, old_path, old_fact, old_text, old_at, new_doc, new_path, new_fact, new_text, new_at, p, sure, question, entry, at, undone`
)

func versionRow(namespace string) string { return "version:" + namespace }

func saveNoteChange(q workQuerier, c *NoteChange) error {
	if c == nil {
		return nil
	}
	// First, for the lock it takes: whoever comes second finds it moved.
	if _, err := q.Exec(`INSERT OR IGNORE INTO memory_said (`+saidCols+`) VALUES (`+marks(8)+`)`,
		versionRow(c.Namespace), "", "", "", "", 0, 0, 0); err != nil {
		return err
	}
	where, args := `id = ?`, []any{versionRow(c.Namespace)}
	if c.Seen >= 0 {
		where, args = where+` AND at = ?`, append(args, c.Seen)
	}
	res, err := q.Exec(`UPDATE memory_said SET at = at + 1 WHERE `+where, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrMarksMoved
	}
	for _, r := range c.Said {
		if _, err := q.Exec(`INSERT OR IGNORE INTO memory_said (`+saidCols+`) VALUES (`+marks(8)+`)`,
			r.ID, r.Namespace, r.Doc, r.Path, r.Fact, r.At, r.Until, r.Open); err != nil {
			return err
		}
		if _, err := q.Exec(`UPDATE memory_said SET at = ?, ends = ? WHERE id = ? AND at < ?`, r.At, r.Until, r.ID, r.At); err != nil {
			return err
		}
	}
	for _, r := range c.Marks {
		if _, err := q.Exec(`INSERT OR IGNORE INTO memory_marks (`+markCols+`) VALUES (`+marks(19)+`)`,
			r.ID, r.Namespace, r.Kind, r.Old.Doc, r.Old.Path, r.Old.Fact, r.Old.Text, r.Old.At,
			r.New.Doc, r.New.Path, r.New.Fact, r.New.Text, r.New.At, r.P, r.Sure, r.Question, r.Entry, r.At, r.Undone); err != nil {
			return err
		}
		// Its notes may have changed. One that was not kept is told again, and
		// again not kept.
		if _, err := q.Exec(`UPDATE memory_marks SET old_doc = ?, old_path = ?, old_fact = ?, old_text = ?, old_at = ?,
			new_doc = ?, new_path = ?, new_fact = ?, new_text = ?, new_at = ?, entry = ?, at = ?, undone = 0 WHERE id = ? AND (undone = 0 OR kind = ?)`,
			r.Old.Doc, r.Old.Path, r.Old.Fact, r.Old.Text, r.Old.At, r.New.Doc, r.New.Path, r.New.Fact, r.New.Text, r.New.At, r.Entry, r.At, r.ID, MarkSame); err != nil {
			return err
		}
	}
	for _, id := range c.Drop {
		if _, err := q.Exec(`DELETE FROM memory_marks WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, id := range c.Settled {
		if _, err := q.Exec(`UPDATE memory_said SET waiting = 0 WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, r := range c.Redate {
		if _, err := q.Exec(`UPDATE memory_said SET at = ?, ends = ? WHERE id = ?`, r.At, r.Until, r.ID); err != nil {
			return err
		}
	}
	for _, r := range c.History {
		if _, err := q.Exec(`INSERT OR IGNORE INTO memory_history (id, doc, was, became, why, source, at) VALUES (`+marks(7)+`)`,
			r.ID, r.Doc, r.Old, r.New, r.Why, r.Source, r.At); err != nil {
			return err
		}
	}
	for _, r := range c.Names {
		if _, err := q.Exec(`INSERT OR IGNORE INTO memory_names (id, namespace, kind, name, means, boundary, at) VALUES (`+marks(7)+`)`,
			r.ID, r.Namespace, r.Kind, r.Name, r.Means, r.Boundary, r.At); err != nil {
			return err
		}
	}
	if len(c.Free)+len(c.Names) > 0 {
		for _, id := range c.Free {
			if _, err := q.Exec(`DELETE FROM memory_names WHERE id = ?`, id); err != nil {
				return err
			}
		}
		if err := saveFactsVersion(q, c.Namespace, uuid.New().String(), c.At); err != nil {
			return err
		}
	}
	for _, id := range c.Undo {
		if _, err := q.Exec(`UPDATE memory_marks SET undone = ? WHERE id = ? AND undone = 0`, c.At, id); err != nil {
			return err
		}
	}
	return nil
}

// SaveNoteChange stores a change that comes without a note.
func (s *Store) SaveNoteChange(c NoteChange) error {
	return s.inTx(func(q workQuerier) error { return saveNoteChange(q, &c) })
}

// NotesVersion moves with every NoteChange of a namespace.
func (s *Store) NotesVersion(namespace string) (v int64, err error) {
	rows, err := s.said(`id = ?`, versionRow(namespace))
	if len(rows) > 0 {
		v = rows[0].At
	}
	return v, err
}

func (s *Store) said(where string, args ...any) ([]SaidRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+saidCols+` FROM memory_said WHERE `+where, args...)
	return workRows(rows, err, func(r *SaidRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Doc, &r.Path, &r.Fact, &r.At, &r.Until, &r.Open}
	})
}

func (s *Store) marked(where string, args ...any) ([]MarkRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT `+markCols+` FROM memory_marks WHERE `+where, args...)
	return workRows(rows, err, func(r *MarkRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Kind, &r.Old.Doc, &r.Old.Path, &r.Old.Fact, &r.Old.Text, &r.Old.At,
			&r.New.Doc, &r.New.Path, &r.New.Fact, &r.New.Text, &r.New.At, &r.P, &r.Sure, &r.Question, &r.Entry, &r.At, &r.Undone}
	})
}

func anyOf(vals []string) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return `(` + marks(len(vals)) + `)`, args
}

// SaidIn are the notes known in these documents.
func (s *Store) SaidIn(docs []string) ([]SaidRow, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	in, args := anyOf(docs)
	return s.said(`doc IN `+in, args...)
}

// OpenSaid is the note that waits longest to be compared, if one does.
func (s *Store) OpenSaid(namespace string) ([]SaidRow, error) {
	return s.said(`namespace = ? AND waiting > 0 ORDER BY waiting, id LIMIT 1`, namespace)
}

// SaidOnTheirWay are the notes of which it is not known that they arrived.
func (s *Store) SaidOnTheirWay(namespace string) ([]SaidRow, error) {
	return s.said(`namespace = ? AND waiting < 0 ORDER BY waiting DESC, id`, namespace)
}

// ArrivedSaid notes that notes are where they were sent. waiting is when they
// began to wait to be compared, 0 when they are.
func (s *Store) ArrivedSaid(ids []string, waiting int64) error {
	if len(ids) == 0 {
		return nil
	}
	in, args := anyOf(ids)
	return s.inTx(func(q workQuerier) error {
		_, err := q.Exec(`UPDATE memory_said SET waiting = ? WHERE waiting < 0 AND id IN `+in, append([]any{waiting}, args...)...)
		return err
	})
}

// MarksOn are the marks that touch these documents, one query for each side so
// that each goes by its index.
func (s *Store) MarksOn(docs []string) ([]MarkRow, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	in, args := anyOf(docs)
	out, err := s.marked(`old_doc IN `+in, args...)
	if err != nil {
		return nil, err
	}
	more, err := s.marked(`new_doc IN `+in, args...)
	seen := map[string]bool{}
	for _, r := range out {
		seen[r.ID] = true
	}
	for _, r := range more {
		if !seen[r.ID] {
			out = append(out, r)
		}
	}
	return out, err
}

// MarksByID are the marks with these ids.
func (s *Store) MarksByID(ids []string) ([]MarkRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	in, args := anyOf(ids)
	return s.marked(`id IN `+in, args...)
}

// MarksSince are a namespace's marks from a time on, the last first, without
// what only the comparing uses.
func (s *Store) MarksSince(namespace string, since int64, limit int) ([]MarkRow, error) {
	return s.marked(`namespace = ? AND at >= ? AND kind NOT IN (?, ?) ORDER BY at DESC, id LIMIT ?`, namespace, since, MarkEdited, MarkAlike, limit)
}

// CountMarks counts a namespace's marks that are not undone, by kind, those that
// are, and the notes still to be compared.
func (s *Store) CountMarks(namespace string) (outdated, same, undone, open int, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, c := range []struct {
		to    *int
		query string
		args  []any
	}{
		{&outdated, countMarks + ` AND kind = ? AND undone = 0`, []any{namespace, MarkOutdated}},
		{&same, countMarks + ` AND kind = ? AND undone = 0`, []any{namespace, MarkSame}},
		{&undone, countMarks + ` AND undone > 0`, []any{namespace}},
		{&open, `SELECT COUNT(*) FROM memory_said WHERE namespace = ? AND waiting > 0`, []any{namespace}},
	} {
		if err := s.queryRow(c.query, c.args...).Scan(c.to); err != nil {
			return 0, 0, 0, 0, err
		}
	}
	return
}

const (
	countMarks  = `SELECT COUNT(*) FROM memory_marks WHERE namespace = ?`
	anyOutdated = `SELECT COUNT(*) FROM (SELECT 1 FROM memory_marks WHERE namespace = ? AND kind = ? AND undone = 0 LIMIT 1)`
)

// AnyOutdated reports a mark in a namespace that says a sentence is outdated.
func (s *Store) AnyOutdated(namespace string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, kind := range []string{MarkOutdated, MarkEdited} {
		n := 0
		if err := s.queryRow(anyOutdated, namespace, kind).Scan(&n); err != nil || n > 0 {
			return n > 0, err
		}
	}
	return false, nil
}

// DropSaid forgets notes that are gone; what they marked holds no more.
func (s *Store) DropSaid(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	in, args := anyOf(ids)
	return s.inTx(func(q workQuerier) error {
		// The marks of an edit that did not happen, or was done over.
		for _, side := range []string{"old", "new"} {
			if _, err := q.Exec(`DELETE FROM memory_marks WHERE kind = '`+MarkEdited+`' AND `+side+`_doc IN (SELECT doc FROM memory_said WHERE id IN `+in+`)
				AND EXISTS (SELECT 1 FROM memory_said s WHERE s.id IN `+in+` AND s.doc = `+side+`_doc AND s.fact = `+side+`_fact)`, slices.Concat(args, args)...); err != nil {
				return err
			}
		}
		_, err := q.Exec(`DELETE FROM memory_said WHERE id IN `+in, args...)
		return err
	})
}

// AddMemoryEntry stores a memory in the local table with where it came from
// and what it makes of the others, all or nothing.
func (s *Store) AddMemoryEntry(e StoredMemoryEntry, src []MemorySourceRow, with *NoteChange) error {
	return s.inTx(func(q workQuerier) error {
		if err := saveNoteChange(q, with); err != nil {
			return err
		}
		if err := insertMemoryEntry(q, e); err != nil {
			return err
		}
		return addMemorySources(q, src)
	})
}

// MoveSaid follows a note to another document, with the marks on it and by it.
func (s *Store) MoveSaid(id, newID, from, to, path, fact string) error {
	return s.inTx(func(q workQuerier) error {
		for _, c := range []struct {
			query string
			args  []any
		}{
			{`UPDATE memory_said SET id = ?, doc = ?, path = ? WHERE id = ?`, []any{newID, to, path, id}},
			{`UPDATE memory_marks SET old_doc = ?, old_path = ? WHERE old_doc = ? AND old_fact = ?`, []any{to, path, from, fact}},
			{`UPDATE memory_marks SET new_doc = ?, new_path = ? WHERE new_doc = ? AND new_fact = ?`, []any{to, path, from, fact}},
		} {
			if _, err := q.Exec(c.query, c.args...); err != nil {
				return err
			}
		}
		return nil
	})
}
