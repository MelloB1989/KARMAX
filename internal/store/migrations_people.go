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
