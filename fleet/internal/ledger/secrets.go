package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// Secrets are stored sealed (internal/vault): the ledger never holds a value
// in the clear. A grant names a task, an agent or a project, one of them; a
// task's grants go when it closes (CloseTask, SupersedeOpen), and one with an
// expiry goes when that passes. Every release of a value is a row of
// secret_releases: names, never values.
//
// secret_grants_v2 is secret_grants with a project. The migration after
// the tables runs once (secrets_migrations has its name after that): it
// copies an older ledger's grants over, and seeds the release log and the readers from fleet.secret.read events.
// An older fleetd let hooks write those, so a reader found only there is
// not trusted: it waits as not alerted, for one summary alert at boot. Each
// secret's last reader (secrets.read_agent, fleetd's own) is alerted.
// secret_grants is emptied in the same transaction, at every open: an
// older fleetd run on this ledger after must not find grants revoked since.
const secretsSchema = `
CREATE TABLE IF NOT EXISTS secrets (
  name TEXT PRIMARY KEY, sealed BLOB NOT NULL, created INTEGER NOT NULL, updated INTEGER NOT NULL,
  read_at INTEGER, read_agent TEXT, read_task TEXT);
CREATE TABLE IF NOT EXISTS secret_grants (
  secret TEXT NOT NULL, task TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '',
  granted INTEGER NOT NULL, expires INTEGER, by TEXT,
  PRIMARY KEY (secret, task, agent));
CREATE TABLE IF NOT EXISTS secret_grants_v2 (
  secret TEXT NOT NULL, task TEXT NOT NULL DEFAULT '', agent TEXT NOT NULL DEFAULT '',
  project TEXT, granted INTEGER NOT NULL, expires INTEGER, by TEXT);
CREATE UNIQUE INDEX IF NOT EXISTS secret_grants_v2_key ON secret_grants_v2(secret, task, agent, COALESCE(project,''));
CREATE TABLE IF NOT EXISTS secret_releases (
  id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, secret TEXT NOT NULL, agent TEXT NOT NULL,
  task TEXT, project TEXT, job TEXT, via TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS secret_releases_at ON secret_releases(at);
CREATE TABLE IF NOT EXISTS secret_readers (
  secret TEXT NOT NULL, agent TEXT NOT NULL, release_id INTEGER, first_at INTEGER NOT NULL,
  alerted INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (secret, agent));
CREATE TABLE IF NOT EXISTS secret_alert_state (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS secrets_migrations (name TEXT PRIMARY KEY, at INTEGER NOT NULL);
BEGIN IMMEDIATE;
CREATE TEMP TABLE secrets_todo AS SELECT 1 AS x WHERE NOT EXISTS (SELECT 1 FROM secrets_migrations WHERE name='secrets-v2');
INSERT OR IGNORE INTO secret_grants_v2(secret, task, agent, granted, expires, by)
  SELECT secret, task, agent, granted, expires, by FROM secret_grants WHERE EXISTS (SELECT 1 FROM secrets_todo);
DELETE FROM secret_grants;
INSERT INTO secret_releases(at, secret, agent, task, via)
  SELECT at, json_extract(detail, '$.secret'), agent, NULLIF(json_extract(detail, '$.task'), ''), 'log' FROM events
  WHERE kind='fleet.secret.read' AND json_valid(detail) AND json_extract(detail, '$.secret') IS NOT NULL
    AND EXISTS (SELECT 1 FROM secrets_todo) ORDER BY id;
INSERT OR IGNORE INTO secret_readers(secret, agent, release_id, first_at, alerted)
  SELECT secret, agent, MIN(id), MIN(at), 0 FROM secret_releases WHERE EXISTS (SELECT 1 FROM secrets_todo) GROUP BY secret, agent;
INSERT INTO secret_readers(secret, agent, first_at, alerted)
  SELECT name, read_agent, read_at, 1 FROM secrets
  WHERE COALESCE(read_agent, '')<>'' AND read_at IS NOT NULL AND EXISTS (SELECT 1 FROM secrets_todo)
  ON CONFLICT(secret, agent) DO UPDATE SET alerted=1;
INSERT OR REPLACE INTO secret_alert_state(key, value)
  SELECT 'cursor', (SELECT COALESCE(MAX(id), 0) FROM secret_releases) FROM secrets_todo; -- MAX in the outer SELECT makes a row even with none to do
INSERT OR IGNORE INTO secrets_migrations(name, at)
  SELECT 'secrets-v2', CAST(strftime('%s','now') AS INTEGER) WHERE EXISTS (SELECT 1 FROM secrets_todo);
DROP TABLE secrets_todo;
DELETE FROM secret_alert_state WHERE key IN ('first_read_grace', 'burst_until');
COMMIT;
`

// ErrNoSecret is a secret the ledger does not have.
var ErrNoSecret = errors.New("no such secret")

// Grant lets an agent, whoever works a task, or whoever works a task of a
// project, read a secret. Expires is zero for a grant with no TTL.
type Grant struct {
	Secret  string    `json:"-"`
	Task    string    `json:"task,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Project string    `json:"project,omitempty"`
	By      string    `json:"by,omitempty"`
	Granted time.Time `json:"granted"`
	Expires time.Time `json:"expires,omitzero"`
	// Ahead is a grant to a task id that no task had yet: whether it opens
	// depends on who then takes the id (daemon.checkGrant).
	Ahead bool `json:"ahead,omitempty"`
}

// SecretInfo is what may be said of a secret: never its value.
type SecretInfo struct {
	Name      string    `json:"name"`
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
	Grants    []Grant   `json:"grants"`
	ReadAt    time.Time `json:"read_at,omitzero"`
	ReadAgent string    `json:"read_agent,omitempty"`
	ReadTask  string    `json:"read_task,omitempty"`
}

// PutSecret stores a sealed value under a name, replacing any before it.
// Its grants stay.
func (db *DB) PutSecret(name string, sealed []byte, at time.Time) error {
	_, err := db.sql.Exec(`INSERT INTO secrets(name, sealed, created, updated) VALUES(?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET sealed=excluded.sealed, updated=excluded.updated`,
		name, sealed, at.Unix(), at.Unix())
	return err
}

// SealedSecret is a secret's sealed value.
func (db *DB) SealedSecret(name string) ([]byte, error) {
	var b []byte
	err := db.sql.QueryRow(`SELECT sealed FROM secrets WHERE name=?`, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSecret
	}
	return b, err
}

// SealedSecrets is every secret's sealed value, by name.
func (db *DB) SealedSecrets() (map[string][]byte, error) {
	rows, err := db.sql.Query(`SELECT name, sealed FROM secrets`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var name string
		var b []byte
		if err := rows.Scan(&name, &b); err != nil {
			return nil, err
		}
		out[name] = b
	}
	return out, rows.Err()
}

// RemoveSecret drops a secret, its grants and its alerted readers, so a
// secret put again under the name has its first reads alerted afresh. A
// reader not yet alerted stays until it is (ReadersAlerted). Its releases
// stay in the log. false: there was none.
func (db *DB) RemoveSecret(name string) (bool, error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM secret_grants_v2 WHERE secret=?`, `DELETE FROM secret_readers WHERE secret=? AND alerted=1`} {
		if _, err := tx.Exec(q, name); err != nil {
			return false, err
		}
	}
	res, err := tx.Exec(`DELETE FROM secrets WHERE name=?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, tx.Commit()
}

// AddGrant records a grant, replacing one to the same task, agent or
// project (a new TTL starts from now).
func (db *DB) AddGrant(g Grant) error {
	if _, err := db.SealedSecret(g.Secret); err != nil {
		return err
	}
	_, err := db.sql.Exec(`INSERT INTO secret_grants_v2(secret, task, agent, project, granted, expires, by, ahead) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(secret, task, agent, COALESCE(project,'')) DO UPDATE SET granted=excluded.granted, expires=excluded.expires, by=excluded.by, ahead=excluded.ahead`,
		g.Secret, g.Task, g.Agent, nullStr(g.Project), g.Granted.Unix(), unix(g.Expires), nullStr(g.By), g.Ahead)
	return err
}

// GrantsAhead is the grants made to a task's id before the task was there.
// A row an older fleetd wrote does not say: it was, unless the task had been
// assigned by the time of the grant.
func (db *DB) GrantsAhead(task string) ([]Grant, error) {
	rows, err := db.sql.Query(`SELECT secret, COALESCE(by,'') FROM secret_grants_v2 g WHERE task<>'' AND task=?
		AND COALESCE(ahead, NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id=g.task AND t.assigned<=g.granted)) ORDER BY secret`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Grant
	for rows.Next() {
		g := Grant{Task: task, Ahead: true}
		if err := rows.Scan(&g.Secret, &g.By); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Revoke drops the grant of a secret to a task, an agent or a project.
// false: there was none.
func (db *DB) Revoke(secret, task, agent, project string) (bool, error) {
	res, err := db.sql.Exec(`DELETE FROM secret_grants_v2 WHERE secret=? AND task=? AND agent=? AND COALESCE(project,'')=?`,
		secret, task, agent, project)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// dropExpired forgets the grants whose TTL has passed.
func (db *DB) dropExpired(now time.Time) error {
	_, err := db.sql.Exec(`DELETE FROM secret_grants_v2 WHERE expires IS NOT NULL AND expires <= ?`, now.Unix())
	return err
}

// Granted reports whether a secret is granted, now, to the agent, to the
// task it works or to that task's project ("" for none). The caller checks
// that the task is the agent's and open.
func (db *DB) Granted(secret, agent, task, project string, now time.Time) (bool, error) {
	if err := db.dropExpired(now); err != nil {
		return false, err
	}
	var n int
	err := db.sql.QueryRow(`SELECT count(*) FROM secret_grants_v2 WHERE secret=?
		AND ((task<>'' AND task=?) OR (agent<>'' AND agent=?) OR (COALESCE(project,'')<>'' AND project=?))`,
		secret, task, agent, project).Scan(&n)
	return n > 0, err
}

// SecretRead records who last read a secret.
func (db *DB) SecretRead(secret, agent, task string, at time.Time) error {
	_, err := db.sql.Exec(`UPDATE secrets SET read_at=?, read_agent=?, read_task=? WHERE name=?`,
		at.Unix(), agent, nullStr(task), secret)
	return err
}

// Secrets is every secret's name, live grants and last read, by name.
func (db *DB) Secrets(now time.Time) ([]SecretInfo, error) {
	if err := db.dropExpired(now); err != nil {
		return nil, err
	}
	rows, err := db.sql.Query(`SELECT name, created, updated, read_at, COALESCE(read_agent,''), COALESCE(read_task,'')
		FROM secrets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	out := []SecretInfo{}
	at := map[string]int{}
	for rows.Next() {
		s := SecretInfo{Grants: []Grant{}}
		var created, updated int64
		var read sql.NullInt64
		if err := rows.Scan(&s.Name, &created, &updated, &read, &s.ReadAgent, &s.ReadTask); err != nil {
			rows.Close()
			return nil, err
		}
		s.Created, s.Updated, s.ReadAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC(), fromUnix(read)
		at[s.Name] = len(out)
		out = append(out, s)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = db.sql.Query(`SELECT secret, task, agent, COALESCE(project,''), granted, expires, COALESCE(by,''), COALESCE(ahead,0)
		FROM secret_grants_v2 ORDER BY granted, task, agent, project`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g Grant
		var granted int64
		var expires sql.NullInt64
		if err := rows.Scan(&g.Secret, &g.Task, &g.Agent, &g.Project, &granted, &expires, &g.By, &g.Ahead); err != nil {
			return nil, err
		}
		g.Granted, g.Expires = time.Unix(granted, 0).UTC(), fromUnix(expires)
		if i, ok := at[g.Secret]; ok {
			out[i].Grants = append(out[i].Grants, g)
		}
	}
	return out, rows.Err()
}

// HasTaskProjects reports whether tasks have a project column, which the
// projects core adds.
func (db *DB) HasTaskProjects() bool {
	has, err := db.hasTaskProjects()
	return err == nil && has
}

func (db *DB) hasTaskProjects() (bool, error) {
	var has int
	err := db.sql.QueryRow(`SELECT count(*) FROM pragma_table_info('tasks') WHERE name='project'`).Scan(&has)
	return has > 0, err
}

// TaskProject is the project a task is filed under (tasks.project, which the
// projects core sets), for project grants; false when it has none, or the
// ledger has no such column.
func (db *DB) TaskProject(task string) (string, bool) {
	p, err := db.TaskFiled(task)
	return p, err == nil && p != ""
}

// TaskFiled is TaskProject with the ledger's error: "" is a task filed under
// no project, or no task.
func (db *DB) TaskFiled(task string) (string, error) {
	if has, err := db.hasTaskProjects(); err != nil || !has {
		return "", err
	}
	var p sql.NullString
	err := db.sql.QueryRow(`SELECT project FROM tasks WHERE id=?`, task).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p.String, err
}

// endTaskGrants drops the grants to tasks that have closed.
func (db *DB) endTaskGrants(ids ...string) error {
	for _, id := range ids {
		if _, err := db.sql.Exec(`DELETE FROM secret_grants_v2 WHERE task=? AND task<>''`, id); err != nil {
			return err
		}
	}
	return nil
}

// Release is one secret's value handed out: to an agent's exec, or into a
// job's environment. It names the secret, never the value. An exec release
// is the value given to the agent's fleetctl, which puts it in a command's
// environment; what that command does with it fleetd cannot see.
type Release struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Secret  string    `json:"secret"`
	Agent   string    `json:"agent"`
	Task    string    `json:"task,omitempty"`
	Project string    `json:"project,omitempty"`
	Job     string    `json:"job,omitempty"`
	Via     string    `json:"via"` // exec, job, chat, or log (an older fleetd's read, from its event log)
}

// AddReleases records releases, all or none, and reports for each whether
// it is its agent's first of that secret: of reads at once, one is.
func (db *DB) AddReleases(rs []Release) (first []bool, err error) {
	tx, err := db.sql.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, r := range rs {
		res, err := tx.Exec(`INSERT INTO secret_releases(at, secret, agent, task, project, job, via) VALUES(?,?,?,?,?,?,?)`,
			r.At.Unix(), r.Secret, r.Agent, nullStr(r.Task), nullStr(r.Project), nullStr(r.Job), r.Via)
		if err != nil {
			return nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		res, err = tx.Exec(`INSERT OR IGNORE INTO secret_readers(secret, agent, release_id, first_at) VALUES(?,?,?,?)`,
			r.Secret, r.Agent, id, r.At.Unix())
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		first = append(first, n == 1)
	}
	return first, tx.Commit()
}

// NewReader is an agent's first release of a secret, not yet alerted.
type NewReader struct {
	Release
	FirstAt time.Time
}

// NewReaders is the first releases not yet alerted, oldest first.
func (db *DB) NewReaders() ([]NewReader, error) {
	rows, err := db.sql.Query(`SELECT r.secret, r.agent, r.first_at, COALESCE(s.id,0), COALESCE(s.task,''), COALESCE(s.project,''),
		COALESCE(s.job,''), COALESCE(s.via,'')
		FROM secret_readers r LEFT JOIN secret_releases s ON s.id=r.release_id WHERE r.alerted=0 ORDER BY r.first_at, r.release_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NewReader
	for rows.Next() {
		var n NewReader
		var at int64
		if err := rows.Scan(&n.Secret, &n.Agent, &at, &n.ID, &n.Task, &n.Project, &n.Job, &n.Via); err != nil {
			return nil, err
		}
		n.FirstAt = time.Unix(at, 0).UTC()
		n.At = n.FirstAt
		out = append(out, n)
	}
	return out, rows.Err()
}

// ReadersAlerted marks first releases as alerted, and forgets those of a
// secret removed meanwhile.
func (db *DB) ReadersAlerted(rs []NewReader) error {
	for _, r := range rs {
		if _, err := db.sql.Exec(`UPDATE secret_readers SET alerted=1 WHERE secret=? AND agent=?`, r.Secret, r.Agent); err != nil {
			return err
		}
		if _, err := db.sql.Exec(`DELETE FROM secret_readers WHERE secret=? AND agent=? AND NOT EXISTS (SELECT 1 FROM secrets WHERE name=?)`,
			r.Secret, r.Agent, r.Secret); err != nil {
			return err
		}
	}
	return nil
}

// SecretAlertState is a value the secret alerts keep (0 when unset).
func (db *DB) SecretAlertState(key string) (int64, error) {
	var v int64
	err := db.sql.QueryRow(`SELECT value FROM secret_alert_state WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

// SetSecretAlertState keeps a value for the secret alerts.
func (db *DB) SetSecretAlertState(key string, v int64) error {
	_, err := db.sql.Exec(`INSERT INTO secret_alert_state(key, value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, v)
	return err
}

// ReleasesAfter is up to limit releases with an id after id, by id.
func (db *DB) ReleasesAfter(id int64, limit int) ([]Release, error) {
	return db.releases(`id > ? ORDER BY id LIMIT ?`, id, limit)
}

// Releases is the log, oldest first: of one secret when name is set, from
// since when it is not zero.
func (db *DB) Releases(name string, since time.Time) ([]Release, error) {
	return db.releases(`(?='' OR secret=?) AND at >= ? ORDER BY at, id`, name, name, since.Unix())
}

func (db *DB) releases(where string, args ...any) ([]Release, error) {
	rows, err := db.sql.Query(`SELECT id, at, secret, agent, COALESCE(task,''), COALESCE(project,''), COALESCE(job,''), via
		FROM secret_releases WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Release{}
	for rows.Next() {
		var r Release
		var at int64
		if err := rows.Scan(&r.ID, &at, &r.Secret, &r.Agent, &r.Task, &r.Project, &r.Job, &r.Via); err != nil {
			return nil, err
		}
		r.At = time.Unix(at, 0).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}
