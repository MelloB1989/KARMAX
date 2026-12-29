package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// jobsSchema: compute jobs fleetd runs on build hosts, what they made, and the dependency cache.
const jobsSchema = `
CREATE TABLE IF NOT EXISTS jobs (
  id TEXT PRIMARY KEY, task TEXT, project TEXT, agent TEXT NOT NULL, kind TEXT NOT NULL, cmd TEXT NOT NULL,
  repo TEXT, cpu REAL NOT NULL, mem_gb REAL NOT NULL, disk_gb REAL NOT NULL, timeout INTEGER NOT NULL,
  secrets TEXT, host TEXT, container TEXT, state TEXT NOT NULL, exit_code INTEGER,
  queued INTEGER NOT NULL, started INTEGER, ended INTEGER, cache_key TEXT, cache_hit INTEGER,
  log_path TEXT, error TEXT);
CREATE INDEX IF NOT EXISTS jobs_state ON jobs(state, queued);
CREATE INDEX IF NOT EXISTS jobs_task ON jobs(task);
CREATE INDEX IF NOT EXISTS jobs_project ON jobs(project, started);
CREATE TABLE IF NOT EXISTS job_keeps (job TEXT PRIMARY KEY, host TEXT NOT NULL, since INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS job_specs (id TEXT PRIMARY KEY, dir TEXT, artifacts TEXT);
CREATE TABLE IF NOT EXISTS artifacts (
  id INTEGER PRIMARY KEY AUTOINCREMENT, task TEXT, project TEXT, job TEXT, agent TEXT,
  name TEXT NOT NULL, kind TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL, mime TEXT,
  sha256 TEXT, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS artifacts_task ON artifacts(task);
CREATE TABLE IF NOT EXISTS dep_cache (
  host TEXT NOT NULL, key TEXT NOT NULL, lockfile TEXT NOT NULL, image TEXT NOT NULL,
  size INTEGER NOT NULL, made INTEGER NOT NULL, used INTEGER NOT NULL, hits INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (host, key));
`

// Job states. A queued job waits for capacity; lost is one whose container vanished.
const (
	JobQueued    = "queued"
	JobStarting  = "starting"
	JobRunning   = "running"
	JobDone      = "done"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobTimeout   = "timeout"
	JobLost      = "lost"
)

// Job kinds.
const (
	JobBuild  = "build"
	JobTest   = "test"
	JobCheck  = "check" // a merge gate's check (merge pipeline)
	JobCustom = "custom"
)

// ErrNoJob is a job the ledger does not have.
var ErrNoJob = errors.New("no such job")

// Job is one run of a command in a container on a build host.
type Job struct {
	ID        string        `json:"id"`
	Task      string        `json:"task,omitempty"`
	Project   string        `json:"project,omitempty"`
	Agent     string        `json:"agent"`
	Kind      string        `json:"kind"`
	Cmd       string        `json:"cmd"`
	Repo      string        `json:"repo,omitempty"`
	CPU       float64       `json:"cpu"`
	MemGB     float64       `json:"mem_gb"`
	DiskGB    float64       `json:"disk_gb"`
	Timeout   time.Duration `json:"timeout"`
	Secrets   []string      `json:"secrets,omitempty"` // names only
	Host      string        `json:"host,omitempty"`
	Container string        `json:"container,omitempty"`
	State     string        `json:"state"`
	ExitCode  *int          `json:"exit_code,omitempty"`
	Queued    time.Time     `json:"queued"`
	Started   time.Time     `json:"started,omitzero"`
	Ended     time.Time     `json:"ended,omitzero"`
	CacheKey  string        `json:"cache_key,omitempty"`
	CacheHit  bool          `json:"cache_hit,omitempty"`
	LogPath   string        `json:"log_path,omitempty"`
	Error     string        `json:"error,omitempty"`
	Dir       string        `json:"dir,omitempty"`       // the worktree shipped, in the agent's container
	Artifacts []string      `json:"artifacts,omitempty"` // globs under Dir brought back
	Commit    string        `json:"commit,omitempty"`    // what fleetd shipped was on this commit of Repo
	Clean     *bool         `json:"clean,omitempty"`     // and whether it was exactly its files, Held aside; nil is not known
	Held      []string      `json:"held,omitempty"`      // the commit's files kept back by name, the first MaxHeld
	HeldCount int           `json:"held_count,omitempty"`
	// NotCompared is why Clean is not known: a file that could not be compared, or a transfer that was not whole.
	NotCompared string `json:"not_compared,omitempty"`
	Public      bool   `json:"public,omitempty"` // may run on a host not marked private
	// Handed is whether the job's command was given to docker on Host: false from its placement, true from just before
	// docker is called. Nil is not known: a fleetd that did not write this placed the job.
	Handed *bool `json:"handed,omitempty"`
}

// Done reports whether a job has ended, however.
func (j Job) Done() bool {
	switch j.State {
	case JobDone, JobFailed, JobCancelled, JobTimeout, JobLost:
		return true
	}
	return false
}

// AddJob records a new job, queued.
func (db *DB) AddJob(j Job) error {
	if j.State == "" {
		j.State = JobQueued
	}
	tx, err := db.sql.Begin() // a tick that reads in between would start the job without its directory
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO jobs(id, task, project, agent, kind, cmd, repo, cpu, mem_gb, disk_gb, timeout, secrets, state, queued, cache_key, public)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.ID, nullStr(j.Task), nullStr(j.Project), j.Agent, j.Kind, j.Cmd, nullStr(j.Repo), j.CPU, j.MemGB, j.DiskGB,
		int64(j.Timeout/time.Second), nullStr(strings.Join(j.Secrets, ",")), j.State, j.Queued.Unix(), nullStr(j.CacheKey), j.Public)
	if err != nil {
		return err
	}
	if j.Dir != "" || len(j.Artifacts) > 0 {
		if _, err = tx.Exec(`INSERT INTO job_specs(id, dir, artifacts) VALUES(?,?,?)`, j.ID, nullStr(j.Dir), nullStr(strings.Join(j.Artifacts, "\n"))); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// JobUpdate changes a job as it moves; a nil field is left as it is.
type JobUpdate struct {
	State, Host, Container, LogPath, Error *string
	ExitCode                               *int
	CacheHit, Clean, Handed                *bool
	Held                                   []string // all of them; the row keeps MaxHeld and the count
	Repo, Commit, NotCompared              *string  // as fleetd shipped them
	Started, Ended                         *time.Time
	// If, when set, applies u only while the job is in one of these states;
	// otherwise UpdateJob changes nothing and returns ErrJobMoved.
	If []string
}

// MaxHeld is how many names of files kept back a job's row has.
const MaxHeld = 20

// ErrJobMoved is an UpdateJob whose If no longer holds: someone else moved the job first.
var ErrJobMoved = errors.New("the job moved on meanwhile")

// UpdateJob applies u to a job.
func (db *DB) UpdateJob(id string, u JobUpdate) error {
	var sets []string
	var args []any
	add := func(col string, v any) { sets = append(sets, col+"=?"); args = append(args, v) }
	for _, f := range []struct {
		col string
		v   *string
	}{{"state", u.State}, {"host", u.Host}, {"container", u.Container}, {"log_path", u.LogPath}, {"error", u.Error}} {
		if f.v != nil {
			add(f.col, nullStr(*f.v))
		}
	}
	if u.ExitCode != nil {
		add("exit_code", *u.ExitCode)
	}
	if u.Repo != nil {
		add("repo", nullStr(*u.Repo))
	}
	if u.Commit != nil {
		add("shipped_commit", nullStr(*u.Commit))
	}
	if u.NotCompared != nil {
		add("not_compared", nullStr(*u.NotCompared))
	}
	if len(u.Held) > 0 {
		b, err := json.Marshal(u.Held[:min(len(u.Held), MaxHeld)])
		if err != nil {
			return err
		}
		add("held", string(b))
		add("held_count", len(u.Held))
	}
	if u.Clean != nil {
		add("clean", *u.Clean)
	}
	if u.Handed != nil {
		add("handed", *u.Handed)
		if u.Started != nil { // of this placement alone: an older fleetd places a job again and leaves handed as it was
			add("handed_at", unix(*u.Started))
		}
	}
	if u.CacheHit != nil {
		add("cache_hit", *u.CacheHit)
	}
	if u.Started != nil {
		add("started", unix(*u.Started))
	}
	if u.Ended != nil {
		add("ended", unix(*u.Ended))
	}
	if len(sets) == 0 {
		return nil
	}
	where := ` WHERE id=?`
	args = append(args, id)
	if len(u.If) > 0 {
		where += ` AND state IN (` + placeholders(len(u.If)) + `)`
		for _, st := range u.If {
			args = append(args, st)
		}
	}
	res, err := db.sql.Exec(`UPDATE jobs SET `+strings.Join(sets, ", ")+where, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := db.GetJob(id); err != nil {
			return err
		}
		return ErrJobMoved
	}
	return nil
}

// KeepPrivate puts a job about to start on host back in the queue as one for private hosts only; false when it is no
// longer starting there. It has not run, so this is not its one rerun, and its wait goes on.
func (db *DB) KeepPrivate(id, host string) (bool, error) {
	res, err := db.sql.Exec(`UPDATE jobs SET state=?, host=NULL, container=NULL, started=NULL, handed=NULL, public=0
		WHERE id=? AND host=? AND state=?`, JobQueued, id, host, JobStarting)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RerunJob puts a job placed on host back in the queue, once in its life: false when it is no longer placed there or
// was put back before. Its wait starts again, so the queue timeout counts from now.
func (db *DB) RerunJob(id, host string, now time.Time) (bool, error) {
	res, err := db.sql.Exec(`UPDATE jobs SET state=?, host=NULL, container=NULL, started=NULL, handed=NULL, queued=?, reruns=1, shipped_commit=NULL, clean=NULL, held=NULL, held_count=NULL, not_compared=NULL, log_path=NULL
		WHERE id=? AND host=? AND state IN (?,?) AND COALESCE(reruns,0)=0`, JobQueued, now.Unix(), id, host, JobStarting, JobRunning)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

const jobCols = `id, COALESCE(task,''), COALESCE(project,''), agent, kind, cmd, COALESCE(repo,''), cpu, mem_gb, disk_gb, timeout,
	COALESCE(secrets,''), COALESCE(host,''), COALESCE(container,''), state, exit_code, queued, started, ended,
	COALESCE(cache_key,''), COALESCE(cache_hit,0), COALESCE(log_path,''), COALESCE(error,''),
	COALESCE(dir,''), COALESCE(artifacts,''), COALESCE(public,0),
	COALESCE(shipped_commit,''), clean, COALESCE(held,''), COALESCE(held_count,0), COALESCE(not_compared,''), CASE WHEN handed_at=started THEN handed END`

const jobFrom = ` FROM jobs LEFT JOIN job_specs USING(id)`

func scanJob(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var timeout, queued int64
	var secrets, globs, held string
	var exit, started, ended sql.NullInt64
	err := row.Scan(&j.ID, &j.Task, &j.Project, &j.Agent, &j.Kind, &j.Cmd, &j.Repo, &j.CPU, &j.MemGB, &j.DiskGB, &timeout,
		&secrets, &j.Host, &j.Container, &j.State, &exit, &queued, &started, &ended, &j.CacheKey, &j.CacheHit, &j.LogPath, &j.Error, &j.Dir, &globs, &j.Public, &j.Commit, &j.Clean, &held, &j.HeldCount, &j.NotCompared, &j.Handed)
	j.Timeout = time.Duration(timeout) * time.Second
	if secrets != "" {
		j.Secrets = strings.Split(secrets, ",")
	}
	if held != "" {
		if err := json.Unmarshal([]byte(held), &j.Held); err != nil {
			return j, err
		}
	}
	if globs != "" {
		j.Artifacts = strings.Split(globs, "\n")
	}
	if exit.Valid {
		c := int(exit.Int64)
		j.ExitCode = &c
	}
	j.Queued, j.Started, j.Ended = time.Unix(queued, 0).UTC(), fromUnix(started), fromUnix(ended)
	return j, err
}

// GetJob reads one job.
func (db *DB) GetJob(id string) (*Job, error) {
	j, err := scanJob(db.sql.QueryRow(`SELECT `+jobCols+jobFrom+` WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoJob
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// JobKeep is a build host kept for a queued job that has waited too long.
type JobKeep struct {
	Job, Host string
	Since     time.Time
}

// JobKeeps lists the kept build hosts.
func (db *DB) JobKeeps() ([]JobKeep, error) {
	rows, err := db.sql.Query(`SELECT job, host, since FROM job_keeps ORDER BY since, job`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobKeep
	for rows.Next() {
		var k JobKeep
		var since int64
		if err := rows.Scan(&k.Job, &k.Host, &since); err != nil {
			return nil, err
		}
		k.Since = time.Unix(since, 0)
		out = append(out, k)
	}
	return out, rows.Err()
}

// SetJobKeeps replaces the kept build hosts.
func (db *DB) SetJobKeeps(ks []JobKeep) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM job_keeps`); err != nil {
		return err
	}
	for _, k := range ks {
		if _, err := tx.Exec(`INSERT INTO job_keeps(job, host, since) VALUES(?,?,?)`, k.Job, k.Host, k.Since.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LastJobStart is when a job of the project last started; zero when none has.
func (db *DB) LastJobStart(project string) (time.Time, error) {
	var at sql.NullInt64
	err := db.sql.QueryRow(`SELECT MAX(started) FROM jobs WHERE project=?`, project).Scan(&at)
	if err != nil || !at.Valid {
		return time.Time{}, err
	}
	return time.Unix(at.Int64, 0), nil
}

// usualOf is how many of a job's last runs its usual time is taken from.
const usualOf = 9

// UsualJobTime is how long a job usually holds its host: the median of the last runs of the same command in its project
// that succeeded; 0 when there is none. A job without a project is compared within its repo, and has no usual time
// while that is not known: the same command says nothing of another repo.
func (db *DB) UsualJobTime(j Job) (time.Duration, error) {
	if j.Project == "" && j.Repo == "" {
		return 0, nil
	}
	where, args := `project=?`, []any{j.Project}
	if j.Project == "" {
		where, args = `project IS NULL AND repo=?`, []any{j.Repo}
	}
	rows, err := db.sql.Query(`SELECT ended-started FROM jobs WHERE `+where+` AND kind=? AND cmd=? AND state=? AND started IS NOT NULL AND ended IS NOT NULL
		ORDER BY started DESC LIMIT ?`, append(args, j.Kind, j.Cmd, JobDone, usualOf)...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var took []int64
	for rows.Next() {
		var s int64
		if err := rows.Scan(&s); err != nil {
			return 0, err
		}
		took = append(took, max(s, 1))
	}
	if err := rows.Err(); err != nil || len(took) == 0 {
		return 0, err
	}
	slices.Sort(took)
	return time.Duration(took[len(took)/2]) * time.Second, nil
}

// JobQuery picks jobs; an empty field matches all.
type JobQuery struct {
	Task, Project, Agent, Host string
	States                     []string
	Limit                      int  // <= 0 is 200
	Newest                     bool // newest queued first, and the limit keeps the newest
}

// Jobs lists jobs, oldest queued first (newest first with Newest).
func (db *DB) Jobs(q JobQuery) ([]Job, error) {
	if q.Limit <= 0 {
		q.Limit = 200
	}
	where := `(?='' OR task=?) AND (?='' OR project=?) AND (?='' OR agent=?) AND (?='' OR host=?)`
	args := []any{q.Task, q.Task, q.Project, q.Project, q.Agent, q.Agent, q.Host, q.Host}
	if len(q.States) > 0 {
		where += ` AND state IN (` + placeholders(len(q.States)) + `)`
		for _, s := range q.States {
			args = append(args, s)
		}
	}
	order := ` ORDER BY queued, id`
	if q.Newest {
		order = ` ORDER BY queued DESC, id DESC`
	}
	rows, err := db.sql.Query(`SELECT `+jobCols+jobFrom+` WHERE `+where+order+` LIMIT ?`, append(args, q.Limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Artifact kinds.
const (
	ArtifactScreenshot = "screenshot"
	ArtifactReport     = "report"
	ArtifactBuild      = "build"
	ArtifactLog        = "log"
	ArtifactOther      = "other"
)

// Artifact is a file a task or job produced, kept on fleetd's machine.
type Artifact struct {
	ID      int64     `json:"id"`
	Task    string    `json:"task,omitempty"`
	Project string    `json:"project,omitempty"`
	Job     string    `json:"job,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Name    string    `json:"name"`
	Kind    string    `json:"kind"`
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	Mime    string    `json:"mime,omitempty"`
	SHA256  string    `json:"sha256,omitempty"`
	At      time.Time `json:"at"`
}

// AddArtifact records an artifact and returns its id.
func (db *DB) AddArtifact(a Artifact) (int64, error) {
	if a.Kind == "" {
		a.Kind = ArtifactOther
	}
	res, err := db.sql.Exec(`INSERT INTO artifacts(task, project, job, agent, name, kind, path, size, mime, sha256, at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		nullStr(a.Task), nullStr(a.Project), nullStr(a.Job), nullStr(a.Agent), a.Name, a.Kind, a.Path, a.Size,
		nullStr(a.Mime), nullStr(a.SHA256), a.At.Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

const artifactCols = `id, COALESCE(task,''), COALESCE(project,''), COALESCE(job,''), COALESCE(agent,''),
	name, kind, path, size, COALESCE(mime,''), COALESCE(sha256,''), at`

// Artifacts lists a task's artifacts (a project's when task is empty), newest first.
func (db *DB) Artifacts(project, task string) ([]Artifact, error) {
	return db.artifacts(`(?='' OR project=?) AND (?='' OR task=?)`, project, project, task, task)
}

// JobArtifacts lists what one job brought back, newest first.
func (db *DB) JobArtifacts(job string) ([]Artifact, error) {
	return db.artifacts(`job=?`, job)
}

// DropArtifactsBefore forgets artifacts recorded before t and returns them, so their files can go.
func (db *DB) DropArtifactsBefore(t time.Time) ([]Artifact, error) {
	old, err := db.artifacts(`at < ?`, t.Unix())
	if err != nil || len(old) == 0 {
		return old, err
	}
	_, err = db.sql.Exec(`DELETE FROM artifacts WHERE at < ?`, t.Unix())
	return old, err
}

func (db *DB) artifacts(where string, args ...any) ([]Artifact, error) {
	rows, err := db.sql.Query(`SELECT `+artifactCols+` FROM artifacts WHERE `+where+` ORDER BY at DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		var a Artifact
		var at int64
		if err := rows.Scan(&a.ID, &a.Task, &a.Project, &a.Job, &a.Agent, &a.Name, &a.Kind, &a.Path, &a.Size, &a.Mime, &a.SHA256, &at); err != nil {
			return nil, err
		}
		a.At = time.Unix(at, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// CacheEntry is one dependency install kept on a build host, keyed by lockfile hash and image.
type CacheEntry struct {
	Host     string    `json:"host"`
	Key      string    `json:"key"`
	Lockfile string    `json:"lockfile"`
	Image    string    `json:"image"`
	Size     int64     `json:"size"`
	Made     time.Time `json:"made"`
	Used     time.Time `json:"used"`
	Hits     int       `json:"hits"`
}

// PutCache records a cache entry made, or used again (a hit).
func (db *DB) PutCache(e CacheEntry, hit bool) error {
	h := 0
	if hit {
		h = 1
	}
	_, err := db.sql.Exec(`INSERT INTO dep_cache(host, key, lockfile, image, size, made, used, hits) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(host, key) DO UPDATE SET size=excluded.size, used=excluded.used, hits=dep_cache.hits+?`,
		e.Host, e.Key, e.Lockfile, e.Image, e.Size, e.Made.Unix(), e.Used.Unix(), h, h)
	return err
}

// CacheEntries lists a host's entries (every host's when empty), least recently used first.
func (db *DB) CacheEntries(host string) ([]CacheEntry, error) {
	rows, err := db.sql.Query(`SELECT host, key, lockfile, image, size, made, used, hits FROM dep_cache
		WHERE (?='' OR host=?) ORDER BY used, key`, host, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CacheEntry
	for rows.Next() {
		var e CacheEntry
		var made, used int64
		if err := rows.Scan(&e.Host, &e.Key, &e.Lockfile, &e.Image, &e.Size, &made, &used, &e.Hits); err != nil {
			return nil, err
		}
		e.Made, e.Used = time.Unix(made, 0).UTC(), time.Unix(used, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// DropCache forgets a cache entry, after its files are gone.
func (db *DB) DropCache(host, key string) error {
	_, err := db.sql.Exec(`DELETE FROM dep_cache WHERE host=? AND key=?`, host, key)
	return err
}
