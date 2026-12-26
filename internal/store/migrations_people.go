package store

import (
	"strings"
	"sync"
)

// peopleDDL is the directory of people. It is applied on first use, so an
// install that never uses it gets no tables.
//
// person_handles holds who has a handle now, one owner each;
// person_handle_history holds who had it when, so that a number given to
// somebody else leaves what was said before with the person who said it.
var peopleDDL = []string{
	`CREATE TABLE IF NOT EXISTS people (
		id         TEXT PRIMARY KEY,
		name       TEXT NOT NULL DEFAULT '',
		role       TEXT NOT NULL DEFAULT 'outsider',
		member     TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_people_member ON people(member)`,
	`CREATE TABLE IF NOT EXISTS person_companies (
		person_id TEXT NOT NULL,
		company   TEXT NOT NULL,
		PRIMARY KEY (person_id, company)
	)`,
	`CREATE TABLE IF NOT EXISTS person_handles (
		channel    TEXT NOT NULL,
		account    TEXT NOT NULL,
		handle     TEXT NOT NULL,
		person_id  TEXT NOT NULL,
		verified   TEXT NOT NULL DEFAULT '',
		since      DATETIME NOT NULL,
		PRIMARY KEY (channel, account, handle)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_person_handles_person ON person_handles(person_id)`,
	`CREATE TABLE IF NOT EXISTS person_handle_history (
		id         TEXT PRIMARY KEY,
		channel    TEXT NOT NULL,
		account    TEXT NOT NULL,
		handle     TEXT NOT NULL,
		person_id  TEXT NOT NULL,
		verified   TEXT NOT NULL DEFAULT '',
		since      DATETIME NOT NULL,
		ended_at   DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_person_history_handle ON person_handle_history(channel, account, handle)`,
	`CREATE TABLE IF NOT EXISTS person_proposals (
		id         TEXT PRIMARY KEY,
		channel    TEXT NOT NULL,
		account    TEXT NOT NULL,
		handle     TEXT NOT NULL,
		person_id  TEXT NOT NULL,
		name       TEXT NOT NULL DEFAULT '',
		reason     TEXT NOT NULL DEFAULT '',
		state      TEXT NOT NULL DEFAULT 'open',
		created_at DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_person_proposals_state ON person_proposals(state, created_at)`,
	// When they left; NULL while they are here.
	`ALTER TABLE people ADD COLUMN left_at DATETIME`,
	// The folder of memory a person's notes live in (KARMAX_MEMORY_PEOPLE_DIRS):
	// given once, never changed, so that a new display name moves nothing.
	`CREATE TABLE IF NOT EXISTS person_slugs (
		person_id TEXT PRIMARY KEY,
		slug      TEXT NOT NULL UNIQUE
	)`,
	// Other names a person goes by: nicknames, short names, a name in another
	// script. alias_key is the name as AliasKey folds it; one alias may belong
	// to two people, and then it names neither.
	`CREATE TABLE IF NOT EXISTS person_aliases (
		person_id TEXT NOT NULL,
		alias_key TEXT NOT NULL,
		alias     TEXT NOT NULL,
		PRIMARY KEY (alias_key, person_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_person_aliases_person ON person_aliases(person_id)`,
	// Names memory was told about that are nobody's folder, for the operator
	// to decide whose they are: one row a name, as AliasKey folds it.
	// Where a memory document went when it was moved: links, queued writes
	// and handles that name the old path read the new one.
	`CREATE TABLE IF NOT EXISTS memory_path_aliases (
		old_path TEXT PRIMARY KEY,
		new_path TEXT NOT NULL,
		moved_at DATETIME NOT NULL
	)`,
	// How far a plan of moves has gone, one row a line, so that a run that
	// stopped goes on where it stopped.
	`CREATE TABLE IF NOT EXISTS memory_moves (
		plan     TEXT NOT NULL,
		line     INTEGER NOT NULL,
		state    TEXT NOT NULL,
		moved_at DATETIME NOT NULL,
		PRIMARY KEY (plan, line)
	)`,
	`CREATE TABLE IF NOT EXISTS person_unresolved (
		name_key  TEXT PRIMARY KEY,
		name      TEXT NOT NULL,
		seen      INTEGER NOT NULL DEFAULT 0,
		last_path TEXT NOT NULL DEFAULT '',
		last_at   DATETIME NOT NULL
	)`,
}

var peopleReady sync.Map // *Store -> struct{}

// ensurePeople creates the people tables if they are not there yet.
func (s *Store) ensurePeople() error {
	if _, ok := peopleReady.Load(s); ok {
		return nil
	}
	sch := buildSchema(peopleDDL)
	for _, stmt := range peopleDDL {
		out := s.d.DDL(stmt, sch)
		if strings.TrimSpace(out) == "" {
			continue
		}
		if _, err := s.db.Exec(out); err != nil && !s.d.Redundant(err) {
			return err
		}
	}
	peopleReady.Store(s, struct{}{})
	return nil
}
