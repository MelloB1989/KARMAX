package store

import (
	"cmp"
	"database/sql"
	"errors"
	"strings"
)

// Rows for the memory rules in internal/memory, which owns what they mean.

// TellingRow is one claim of one message, as JSON.
type TellingRow struct {
	ID, Namespace, Question, Message string
	SaidAt                           int64
	Telling                          string
}

// ValueRow is the document that holds one value of a question, as it was last
// sent to the store of memories.
type ValueRow struct {
	ID, Namespace, Path, Question, Entry string
	At                                   int64
}

// NameRow is another name: of a question or of a subject. Kind "version" is a
// namespace's count of changes.
type NameRow struct {
	ID, Namespace, Kind, Name, Means, Boundary string
	At                                         int64
}

// RoomRow is who was in a chat, seen first and last at two times.
type RoomRow struct {
	ID, Room, Members   string
	FirstSeen, LastSeen int64
}

// OutboxChange is one queued change to a document, with the unsaved rows it
// makes moot.
type OutboxChange struct {
	Row    MemoryOutboxRow
	Settle []string
}

// FactsChange is everything one message changes.
type FactsChange struct {
	Namespace, Version string
	At                 int64
	Tellings           []TellingRow
	DropTellings       []string
	Values             []ValueRow
	DropValues         []string
	Names              []NameRow
	DropNames          []string
	Outbox             []OutboxChange
	Unless             string  // the change is refused when there is a name row with this id
	Was                *string // and when this is no longer the facts' version
}

// factsVersion is the row by which a process sees that another changed facts.
func factsVersion(namespace, version string, at int64) NameRow {
	return NameRow{ID: "version:" + namespace, Namespace: namespace, Kind: "version", Means: version, At: at}
}

func saveFactsVersion(q workQuerier, namespace, version string, at int64) error {
	r := factsVersion(namespace, version, at)
	if _, err := q.Exec(`DELETE FROM memory_names WHERE id = ?`, r.ID); err != nil {
		return err
	}
	_, err := q.Exec(`INSERT INTO memory_names (id, namespace, kind, name, means, boundary, at) VALUES (`+marks(7)+`)`,
		r.ID, r.Namespace, r.Kind, r.Name, r.Means, r.Boundary, r.At)
	return err
}

// ErrFactsGone is a change to what a message says whose deletion was taken
// meanwhile, by another process, and ErrFactsRace one made of facts that
// changed since. Nothing is written.
var (
	ErrFactsGone = errors.New("the message was deleted meanwhile")
	ErrFactsRace = errors.New("the facts changed meanwhile")
)

// SaveFacts applies a change, all or nothing: a value never ends in one place
// and lives on in another.
func (s *Store) SaveFacts(c FactsChange) error {
	return s.inTx(func(q workQuerier) error {
		if c.Unless != "" {
			if ids, err := column(q, `SELECT id FROM memory_names WHERE id = ?`, c.Unless); err != nil || len(ids) > 0 {
				return cmp.Or(err, ErrFactsGone)
			}
		}
		if c.Was != nil {
			vs, err := column(q, `SELECT means FROM memory_names WHERE id = ?`, "version:"+c.Namespace)
			if err != nil {
				return err
			}
			if strings.Join(vs, "") != *c.Was {
				return ErrFactsRace
			}
		}
		exec := func(stmt string, args ...any) (err error) { _, err = q.Exec(stmt, args...); return }
		for _, id := range c.DropTellings {
			if err := exec(`DELETE FROM memory_tellings WHERE id = ?`, id); err != nil {
				return err
			}
		}
		for _, r := range c.Tellings {
			if err := exec(`DELETE FROM memory_tellings WHERE id = ?`, r.ID); err != nil {
				return err
			}
			if err := exec(`INSERT INTO memory_tellings (id, namespace, question, message, said_at, telling) VALUES (`+marks(6)+`)`,
				r.ID, r.Namespace, r.Question, r.Message, r.SaidAt, r.Telling); err != nil {
				return err
			}
		}
		for _, id := range c.DropValues {
			if err := exec(`DELETE FROM memory_values WHERE id = ?`, id); err != nil {
				return err
			}
		}
		for _, r := range c.Values {
			if err := exec(`DELETE FROM memory_values WHERE id = ?`, r.ID); err != nil {
				return err
			}
			if err := exec(`INSERT INTO memory_values (id, namespace, path, question, entry, at) VALUES (`+marks(6)+`)`,
				r.ID, r.Namespace, r.Path, r.Question, r.Entry, r.At); err != nil {
				return err
			}
		}
		for _, id := range c.DropNames {
			if err := exec(`DELETE FROM memory_names WHERE id = ?`, id); err != nil {
				return err
			}
		}
		names := append(c.Names, factsVersion(c.Namespace, c.Version, c.At))
		for _, r := range names {
			if err := exec(`DELETE FROM memory_names WHERE id = ?`, r.ID); err != nil {
				return err
			}
			if err := exec(`INSERT INTO memory_names (id, namespace, kind, name, means, boundary, at) VALUES (`+marks(7)+`)`,
				r.ID, r.Namespace, r.Kind, r.Name, r.Means, r.Boundary, r.At); err != nil {
				return err
			}
		}
		for _, o := range c.Outbox {
			if err := settleOutbox(q, o.Settle, c.At); err != nil {
				return err
			}
			if err := addOutbox(q, o.Row); err != nil {
				return err
			}
		}
		return nil
	})
}

// FactsVersion changes with every change of a namespace's facts; empty for none.
func (s *Store) FactsVersion(namespace string) (string, error) {
	rows, err := s.nameRows(`id = ?`, "version:"+namespace)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].Means, nil
}

// FactNames are the other names a namespace knows.
func (s *Store) FactNames(namespace string) ([]NameRow, error) {
	return s.nameRows(`namespace = ? AND kind <> 'version'`, namespace)
}

func (s *Store) nameRows(where string, args ...any) ([]NameRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, namespace, kind, name, means, boundary, at FROM memory_names WHERE `+where+` ORDER BY at, id`, args...)
	return workRows(rows, err, func(r *NameRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Kind, &r.Name, &r.Means, &r.Boundary, &r.At}
	})
}

// Tellings are all that was said in a namespace.
func (s *Store) Tellings(namespace string) ([]TellingRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, namespace, question, message, said_at, telling FROM memory_tellings WHERE namespace = ? ORDER BY said_at, id`, namespace)
	return workRows(rows, err, func(r *TellingRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Question, &r.Message, &r.SaidAt, &r.Telling}
	})
}

// FactValues are the documents of a namespace's facts.
func (s *Store) FactValues(namespace string) ([]ValueRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, namespace, path, question, entry, at FROM memory_values WHERE namespace = ? ORDER BY id`, namespace)
	return workRows(rows, err, func(r *ValueRow) []any {
		return []any{&r.ID, &r.Namespace, &r.Path, &r.Question, &r.Entry, &r.At}
	})
}

// SawRoom notes who is in a chat now.
func (s *Store) SawRoom(id, room, members string, at int64) error {
	return s.inTx(func(q workQuerier) error {
		var last, was string
		err := q.QueryRow(`SELECT id, members FROM memory_rooms WHERE room = ? ORDER BY last_seen DESC, id DESC LIMIT 1`, room).Scan(&last, &was)
		if err == nil && was == members {
			_, err = q.Exec(`UPDATE memory_rooms SET last_seen = ? WHERE id = ? AND last_seen < ?`, at, last, at)
			return err
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = q.Exec(`INSERT INTO memory_rooms (id, room, members, first_seen, last_seen) VALUES (`+marks(5)+`)`, id, room, members, at, at)
		return err
	})
}

// Rooms are the looks at one chat, oldest first.
func (s *Store) Rooms(room string) ([]RoomRow, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, room, members, first_seen, last_seen FROM memory_rooms WHERE room = ? ORDER BY first_seen, id`, room)
	return workRows(rows, err, func(r *RoomRow) []any {
		return []any{&r.ID, &r.Room, &r.Members, &r.FirstSeen, &r.LastSeen}
	})
}
