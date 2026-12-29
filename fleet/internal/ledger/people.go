package ledger

import "time"

// peopleSchema: when each person last came, with which client, and the last file they fetched of customize.yaml's files:.
const peopleSchema = `
CREATE TABLE IF NOT EXISTS people_seen (
  login TEXT PRIMARY KEY, seen INTEGER NOT NULL, client TEXT NOT NULL, file TEXT NOT NULL, fetched INTEGER NOT NULL);
`

// PersonSeen is what a person left behind. In SeePerson an empty Client or File leaves the one before.
type PersonSeen struct {
	Login   string
	Seen    time.Time
	Client  string // name/version, as the client said it
	File    string // folder/file
	Fetched time.Time
}

// SeePerson files that a person came.
func (db *DB) SeePerson(p PersonSeen) error {
	_, err := db.sql.Exec(`INSERT INTO people_seen(login, seen, client, file, fetched) VALUES(?,?,?,?,?)
		ON CONFLICT(login) DO UPDATE SET seen=max(seen, excluded.seen),
			client=CASE WHEN excluded.client='' THEN client ELSE excluded.client END,
			fetched=CASE WHEN excluded.file='' THEN fetched ELSE excluded.fetched END,
			file=CASE WHEN excluded.file='' THEN file ELSE excluded.file END`,
		loginKey(p.Login), nanos(p.Seen), p.Client, p.File, nanos(p.Fetched))
	return err
}

// PeopleSeen is everybody who ever came, by login.
func (db *DB) PeopleSeen() ([]PersonSeen, error) {
	rows, err := db.sql.Query(`SELECT login, seen, client, file, fetched FROM people_seen ORDER BY login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonSeen
	for rows.Next() {
		var p PersonSeen
		var seen, fetched int64
		if err := rows.Scan(&p.Login, &seen, &p.Client, &p.File, &fetched); err != nil {
			return nil, err
		}
		p.Seen, p.Fetched = fromNanos(seen), fromNanos(fetched)
		out = append(out, p)
	}
	return out, rows.Err()
}
