package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// repoTrustSchema is the repos whose git config the operator trusted: each
// config file's sha256 and its keys (secrets hashed), as safegit records them; and the
// refusals the operator was told of.
const repoTrustSchema = `
CREATE TABLE IF NOT EXISTS repo_trust (
  repo TEXT PRIMARY KEY, files TEXT NOT NULL, keys TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS repo_refusals (
  repo TEXT NOT NULL, reason TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY(repo, reason));
`

// RepoTrust is one repo's trusted config.
type RepoTrust struct {
	Repo  string            `json:"repo"` // its common git dir
	Files map[string]string `json:"files"`
	Keys  []string          `json:"keys"`
	By    string            `json:"by"`
	At    time.Time         `json:"at"`
}

// TrustRepo records (or replaces) a repo's trusted config.
func (db *DB) TrustRepo(t RepoTrust) error {
	files, _ := json.Marshal(t.Files)
	keys, _ := json.Marshal(t.Keys)
	_, err := db.sql.Exec(`INSERT INTO repo_trust(repo, files, keys, by, at) VALUES(?,?,?,?,?)
		ON CONFLICT(repo) DO UPDATE SET files=excluded.files, keys=excluded.keys, by=excluded.by, at=excluded.at`,
		t.Repo, string(files), string(keys), t.By, t.At.Unix())
	return err
}

// RepoTrusted is a repo's trusted config; false when it has none.
func (db *DB) RepoTrusted(repo string) (RepoTrust, bool, error) {
	ts, err := db.repoTrusts(`WHERE repo=?`, repo)
	if err != nil || len(ts) == 0 {
		return RepoTrust{}, false, err
	}
	return ts[0], true, nil
}

// RefusalTold records that the operator was told a repo was refused for a reason.
func (db *DB) RefusalTold(repo, reason string, at time.Time) error {
	_, err := db.sql.Exec(`INSERT OR IGNORE INTO repo_refusals(repo, reason, at) VALUES(?,?,?)`, repo, reason, at.Unix())
	return err
}

// WasRefusalTold is whether the operator was ever told of it.
func (db *DB) WasRefusalTold(repo, reason string) (bool, error) {
	var n int
	err := db.sql.QueryRow(`SELECT COUNT(*) FROM repo_refusals WHERE repo=? AND reason=?`, repo, reason).Scan(&n)
	return n > 0, err
}

// RepoTrusts is every trusted repo, by repo.
func (db *DB) RepoTrusts() ([]RepoTrust, error) { return db.repoTrusts(`ORDER BY repo`) }

func (db *DB) repoTrusts(where string, args ...any) ([]RepoTrust, error) {
	rows, err := db.sql.Query(`SELECT repo, files, keys, by, at FROM repo_trust `+where, args...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ts []RepoTrust
	for rows.Next() {
		var t RepoTrust
		var files, keys string
		var at int64
		if err := rows.Scan(&t.Repo, &files, &keys, &t.By, &at); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(files), &t.Files); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(keys), &t.Keys); err != nil {
			return nil, err
		}
		t.At = time.Unix(at, 0).UTC()
		ts = append(ts, t)
	}
	return ts, rows.Err()
}
