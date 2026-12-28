package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// buildHostsSchema: the build hosts added while fleetd runs (fleetctl host add); fleet.yaml's are not here.
const buildHostsSchema = `
CREATE TABLE IF NOT EXISTS build_hosts (
  name TEXT PRIMARY KEY, spec TEXT NOT NULL, until INTEGER NOT NULL, added INTEGER NOT NULL, draining INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS fleet_id (one INTEGER PRIMARY KEY CHECK(one=1), id TEXT NOT NULL);
`

// FleetID is this ledger's fleetd, made up the first time it is asked for: what marks the containers it starts.
func (db *DB) FleetID() (string, error) {
	if _, err := db.sql.Exec(`INSERT INTO fleet_id(one, id) VALUES(1, lower(hex(randomblob(16)))) ON CONFLICT(one) DO NOTHING`); err != nil {
		return "", err
	}
	var id string
	err := db.sql.QueryRow(`SELECT id FROM fleet_id WHERE one=1`).Scan(&id)
	return id, err
}

// ErrHostTaken is an AddBuildHost of a name already there.
var ErrHostTaken = errors.New("a build host has this name already")

// BuildHost is a temporary build host.
type BuildHost struct {
	Name     string
	Spec     string // JSON, the keys of a build_hosts entry
	Until    time.Time
	Added    time.Time
	Draining bool // takes no new job
}

// AddBuildHost records a temporary build host.
func (db *DB) AddBuildHost(h BuildHost) error {
	res, err := db.sql.Exec(`INSERT INTO build_hosts(name, spec, until, added) VALUES(?,?,?,?) ON CONFLICT(name) DO NOTHING`,
		h.Name, h.Spec, h.Until.Unix(), h.Added.Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrHostTaken
	}
	return nil
}

// DrainBuildHost keeps a temporary build host from new jobs for good.
func (db *DB) DrainBuildHost(name string) error {
	_, err := db.sql.Exec(`UPDATE build_hosts SET draining=1 WHERE name=?`, name)
	return err
}

// DropBuildHost forgets a temporary build host and the dependency caches that went with it.
func (db *DB) DropBuildHost(name string) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM build_hosts WHERE name=?`, `DELETE FROM dep_cache WHERE host=?`} {
		if _, err := tx.Exec(q, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BuildHosts lists the temporary build hosts.
func (db *DB) BuildHosts() ([]BuildHost, error) {
	rows, err := db.sql.Query(`SELECT name, spec, until, added, draining FROM build_hosts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BuildHost
	for rows.Next() {
		var h BuildHost
		var until, added int64
		if err := rows.Scan(&h.Name, &h.Spec, &until, &added, &h.Draining); err != nil {
			return nil, err
		}
		h.Until, h.Added = time.Unix(until, 0).UTC(), time.Unix(added, 0).UTC()
		out = append(out, h)
	}
	return out, rows.Err()
}

// LastJobEnd is when the last job that ran on a build host ended; zero when none did.
func (db *DB) LastJobEnd(host string) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRow(`SELECT max(ended) FROM jobs WHERE host=?`, host).Scan(&at)
	return fromUnix(at), err
}
