package ledger

import "time"

// peopleSchema: when each person last came, with which client, and the last file they fetched of customize.yaml's files:.
const peopleSchema = `
CREATE TABLE IF NOT EXISTS people_seen (
  login TEXT PRIMARY KEY, seen INTEGER NOT NULL, client TEXT NOT NULL, file TEXT NOT NULL, fetched INTEGER NOT NULL,
  shared INTEGER NOT NULL DEFAULT 1);
`

// PersonSeen is what a person left behind. In SeePerson an empty Client or File leaves the one before.
type PersonSeen struct {
	Login   string
	Seen    time.Time
	Client  string // name/version, as the client said it
	File    string // folder/file
	Fetched time.Time
	// Shared is that no visit is known to have come from the own tailnet: each came from a device shared from
	// another one, or an older fleetd wrote the row. Such a person is of no domain.
	Shared bool
}

// SeePerson files that a person came.
func (db *DB) SeePerson(p PersonSeen) error { return db.SeePeople([]PersonSeen{p}) }

// SeePeople files that people came, all or none, in one transaction: a locked ledger is waited for once.
func (db *DB) SeePeople(ps []PersonSeen) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, p := range ps {
		shared := 0
		if p.Shared {
			shared = 1
		}
		if _, err := tx.Exec(`INSERT INTO people_seen(login, seen, client, file, fetched, shared) VALUES(?,?,?,?,?,?)
		ON CONFLICT(login) DO UPDATE SET seen=max(seen, excluded.seen),
			client=CASE WHEN excluded.client='' THEN client ELSE excluded.client END,
			fetched=CASE WHEN excluded.file='' THEN fetched ELSE excluded.fetched END,
			file=CASE WHEN excluded.file='' THEN file ELSE excluded.file END,
			shared=shared AND excluded.shared`,
			loginKey(p.Login), nanos(p.Seen), p.Client, p.File, nanos(p.Fetched), shared); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PeopleSeen is everybody who ever came, by login.
func (db *DB) PeopleSeen() ([]PersonSeen, error) {
	rows, err := db.sql.Query(`SELECT login, seen, client, file, fetched, shared FROM people_seen ORDER BY login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonSeen
	for rows.Next() {
		var p PersonSeen
		var seen, fetched int64
		if err := rows.Scan(&p.Login, &seen, &p.Client, &p.File, &fetched, &p.Shared); err != nil {
			return nil, err
		}
		p.Seen, p.Fetched = fromNanos(seen), fromNanos(fetched)
		out = append(out, p)
	}
	return out, rows.Err()
}
