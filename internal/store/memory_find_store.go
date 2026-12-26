package store

import (
	"fmt"
	"strings"
)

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
	// Links are the ids the events of the messages it was said in may have;
	// none for a note with no message behind it.
	Links     []string
	linksText string // as it is kept, while it is read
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
	rows, err := s.query(`SELECT doc, fact, seq, header, body, links FROM memory_find_notes WHERE namespace = ? ORDER BY doc, seq`, namespace)
	out, err := workRows(rows, err, func(r *FindNote) []any { return []any{&r.Doc, &r.Fact, &r.Seq, &r.Header, &r.Body, &r.linksText} })
	for i := range out {
		out[i].Links, out[i].linksText = strings.Fields(out[i].linksText), ""
	}
	return out, err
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
			if _, err := q.Exec(`INSERT OR IGNORE INTO memory_find_notes (namespace, doc, fact, seq, header, body, links) VALUES (`+marks(7)+`)`,
				namespace, d.Doc, n.Fact, n.Seq, n.Header, n.Body, linksText(n.Links)); err != nil {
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

// linksText is how a note's links are kept: each between two spaces, so that
// one is found whole.
func linksText(links []string) string {
	if len(links) == 0 {
		return ""
	}
	return " " + strings.Join(links, " ") + " "
}

// dropFoundWords takes a deleted message out of the find index by its link:
// a note said in that message is dropped, and its document is marked as never
// indexed, so that the next fill builds it again from the note as memory has
// it now. A note with no link to it is left as it is, though it repeat the
// same words: only memory's corrected note changes it, when the index reads
// it again.
func dropFoundWords(q workQuerier, x *Scrub) error {
	type key struct{ ns, doc, fact string }
	var hit []key
	for _, id := range x.EventIDs {
		if strings.TrimSpace(id) == "" || strings.ContainsAny(id, " ") {
			continue
		}
		rows, err := q.Query(`SELECT namespace, doc, fact FROM memory_find_notes WHERE instr(links, ?) > 0`, " "+id+" ")
		if err != nil {
			return fmt.Errorf("take a deleted message out of the find index: %w", err)
		}
		for rows.Next() {
			var k key
			if err := rows.Scan(&k.ns, &k.doc, &k.fact); err != nil {
				rows.Close()
				return err
			}
			hit = append(hit, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// What a merge replaced is kept whole: it goes, and with it the undo.
		if _, err := q.Exec(`DELETE FROM memory_merge_undo WHERE instr(links, ?) > 0`, " "+id+" "); err != nil {
			return fmt.Errorf("take a deleted message out of the merge's undo: %w", err)
		}
	}
	for _, k := range hit {
		if _, err := q.Exec(`DELETE FROM memory_find_notes WHERE namespace = ? AND doc = ? AND fact = ?`, k.ns, k.doc, k.fact); err != nil {
			return fmt.Errorf("take a deleted message out of the find index: %w", err)
		}
		if _, err := q.Exec(`UPDATE memory_find_docs SET updated = 0 WHERE namespace = ? AND doc = ?`, k.ns, k.doc); err != nil {
			return fmt.Errorf("take a deleted message out of the find index: %w", err)
		}
	}
	return nil
}
