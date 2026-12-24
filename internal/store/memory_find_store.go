package store

import "fmt"

// FindDoc is one document of the local find index.
type FindDoc struct {
	Doc       string
	Updated   int64 // unix seconds; when the store last said it changed
	IndexedAt int64
}

// FindNote is one note (a section) of a document in the local find index.
type FindNote struct {
	Doc, Fact, Header, Body string
	Seq                     int // its place in the document
}

// FindDocs are the documents indexed for a namespace.
func (s *Store) FindDocs(namespace string) ([]FindDoc, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT doc, updated, indexed_at FROM memory_find_docs WHERE namespace = ?`, namespace)
	return workRows(rows, err, func(r *FindDoc) []any { return []any{&r.Doc, &r.Updated, &r.IndexedAt} })
}

// FindNotes are the notes indexed for a namespace.
func (s *Store) FindNotes(namespace string) ([]FindNote, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT doc, fact, seq, header, body FROM memory_find_notes WHERE namespace = ? ORDER BY doc, seq`, namespace)
	return workRows(rows, err, func(r *FindNote) []any { return []any{&r.Doc, &r.Fact, &r.Seq, &r.Header, &r.Body} })
}

// PutFindDoc replaces what the index holds of one document with notes.
func (s *Store) PutFindDoc(namespace string, d FindDoc, notes []FindNote) error {
	return s.inTx(func(q workQuerier) error {
		if err := dropFindDoc(q, namespace, d.Doc); err != nil {
			return err
		}
		if _, err := q.Exec(`INSERT INTO memory_find_docs (namespace, doc, updated, indexed_at) VALUES (`+marks(4)+`)`,
			namespace, d.Doc, d.Updated, d.IndexedAt); err != nil {
			return err
		}
		for _, n := range notes {
			if _, err := q.Exec(`INSERT OR IGNORE INTO memory_find_notes (namespace, doc, fact, seq, header, body) VALUES (`+marks(6)+`)`,
				namespace, d.Doc, n.Fact, n.Seq, n.Header, n.Body); err != nil {
				return err
			}
		}
		return nil
	})
}

// DropFindDoc removes one document from the index.
func (s *Store) DropFindDoc(namespace, doc string) error {
	return s.inTx(func(q workQuerier) error { return dropFindDoc(q, namespace, doc) })
}

func dropFindDoc(q workQuerier, namespace, doc string) error {
	if _, err := q.Exec(`DELETE FROM memory_find_notes WHERE namespace = ? AND doc = ?`, namespace, doc); err != nil {
		return err
	}
	_, err := q.Exec(`DELETE FROM memory_find_docs WHERE namespace = ? AND doc = ?`, namespace, doc)
	return err
}

// FindNotesHeld reports which of these notes of one document the index still
// holds, by fact: a scrub may have dropped one since it was read.
func (s *Store) FindNotesHeld(namespace, doc string, facts []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(facts) == 0 {
		return out, nil
	}
	args := []any{namespace, doc}
	for _, f := range facts {
		args = append(args, f)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT fact FROM memory_find_notes WHERE namespace = ? AND doc = ? AND fact IN (`+marks(len(facts))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out[f] = true
	}
	return out, rows.Err()
}

// dropFoundWords takes a deleted message's words out of the find index: a
// note that quotes them is dropped, and its document is marked as never
// indexed, so that the next fill builds it again from the note as memory has
// it now, without them. Memory itself is told of the deletion, and takes them
// out of the note.
func dropFoundWords(q workQuerier, x *Scrub) error {
	if len(x.Words) == 0 {
		return nil
	}
	rows, err := q.Query(`SELECT namespace, doc, fact, header, body FROM memory_find_notes`)
	if err != nil {
		return fmt.Errorf("take deleted words out of the find index: %w", err)
	}
	type key struct{ ns, doc, fact string }
	var hit []key
	for rows.Next() {
		var k key
		var header, body string
		if err := rows.Scan(&k.ns, &k.doc, &k.fact, &header, &body); err != nil {
			rows.Close()
			return err
		}
		if x.clean(body) != body || x.clean(header) != header {
			hit = append(hit, k)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range hit {
		if _, err := q.Exec(`DELETE FROM memory_find_notes WHERE namespace = ? AND doc = ? AND fact = ?`, k.ns, k.doc, k.fact); err != nil {
			return fmt.Errorf("take deleted words out of the find index: %w", err)
		}
		if _, err := q.Exec(`UPDATE memory_find_docs SET updated = 0 WHERE namespace = ? AND doc = ?`, k.ns, k.doc); err != nil {
			return fmt.Errorf("take deleted words out of the find index: %w", err)
		}
	}
	return nil
}
