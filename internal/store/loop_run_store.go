package store

import (
	"database/sql"
	"time"

	"github.com/google/uuid"
)

// Durable state for loop runs.
//
// A loop run used to be a goroutine and a log line: if it failed, the work was
// gone and the only trace was a WARN nobody reads. That is how three days of
// memory-merge and profile-refresh runs went missing while the daemon looked
// healthy — 141 failures, all the same dead model gateway, none of them
// retried and none of them visible.
//
// So a run is now a row. It is recorded before the work starts, updated when it
// ends, retried on a schedule if it failed, and dead-lettered if it keeps
// failing. `karmax status` reads these tables, which is what turns "the loop
// silently stopped" into something the operator can see.

// LoopRun is one execution of one loop.
type LoopRun struct {
	ID         string
	Loop       string
	Trigger    string
	Status     string // running | ok | failed | dead
	Attempt    int
	StartedAt  time.Time
	FinishedAt *time.Time
	DurationMS int64
	Error      string
	Sent       string // what it put in front of people, as the runtime wrote it
}

// LoopState is the current standing of a loop, independent of any one run.
type LoopState struct {
	Loop string
	// LeaseUntil is how single-flight is enforced: a run holds the lease, and
	// a second attempt to start the same loop sees it and stands down. It has
	// an expiry rather than being a boolean so a crashed process cannot wedge
	// a loop closed forever.
	LeaseUntil    *time.Time
	LeaseOwner    string
	LastSuccessAt *time.Time
	LastFailureAt *time.Time
	ConsecFails   int
	NextRetryAt   *time.Time
	RetryAttempt  int
	LastError     string
}

// AcquireLoopLease takes the run lease for a loop, returning false when another
// run already holds it.
//
// The whole operation is one conditional UPDATE/INSERT so two runners racing
// cannot both win: checking and then writing would let both read "free".
func (s *Store) AcquireLoopLease(loop, owner string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	until := now.Add(ttl)

	// INSERT ... ON CONFLICT DO UPDATE ... WHERE is one atomic statement: the
	// WHERE on the upsert branch is what makes this a compare-and-set rather
	// than a blind overwrite. Rows affected is therefore the answer — zero
	// means the condition was false and somebody else holds the lease.
	// The MySQL form spends the guard twice, once per assignment.
	res, err := s.exec(leaseSQL(s.Kind()), leaseArgs(s.Kind(), loop, owner, until, now)...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func leaseArgs(k Kind, loop, owner string, until, now time.Time) []any {
	args := []any{loop, until, owner, now}
	if k == MySQL {
		args = append(args, now)
	}
	return args
}

// BegunRun is what BeginLoopRun found. Without Leased the loop is busy; Over
// says the run's trigger is done or this attempt of it has begun, so there is
// nothing to run.
type BegunRun struct {
	Leased, Over bool
	Execution    string
}

// BeginLoopRun takes the loop's lease for a run, records the run, claims its
// trigger and settles its execution, all or nothing: a stop between two of
// them would leave a lease no run accounts for, or a trigger nobody comes for.
// key is "" for a run no event triggered; execution is "" unless pinned.
func (s *Store) BeginLoopRun(r LoopRun, ttl time.Duration, key, execution string) (BegunRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return BegunRun{}, err
	}
	defer tx.Rollback()
	now := time.Now()
	res, err := tx.Exec(leaseSQL(s.Kind()), leaseArgs(s.Kind(), r.Loop, r.ID, now.Add(ttl), now)...)
	if err != nil {
		return BegunRun{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return BegunRun{}, err
	}
	if _, err := tx.Exec(`
INSERT INTO loop_runs (id, loop, trigger_kind, status, attempt, started_at)
VALUES (?, ?, ?, 'running', ?, ?)`, r.ID, r.Loop, r.Trigger, r.Attempt, r.StartedAt); err != nil {
		return BegunRun{}, err
	}
	shared := ""
	if key != "" {
		var begun bool
		if shared, begun, err = beginTriggerTx(tx, key, r.Attempt, execution); err != nil {
			return BegunRun{}, err
		} else if !begun {
			return BegunRun{Leased: true, Over: true}, nil // rolled back, the lease too
		}
	}
	if shared != "" {
		execution = shared
	} else if execution == "" {
		// No row keeps it, so the loop does.
		if r.Attempt > 1 {
			id, free, err := loopExecutionTx(tx, r.Loop)
			if err != nil {
				return BegunRun{}, err
			}
			if free {
				execution = id
			}
		}
		if execution == "" {
			execution = uuid.New().String()
		}
		if err := setExecutionTx(tx, r.Loop, execution); err != nil {
			return BegunRun{}, err
		}
	}
	return BegunRun{Leased: true, Execution: execution}, tx.Commit()
}

// ReleaseLeasesFrom frees every lease taken or renewed before a time, for
// leases of the given length: those of a process that is gone, whether or not
// it had recorded a run for them.
func (s *Store) ReleaseLeasesFrom(before time.Time, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_state SET lease_until = NULL, lease_owner = '' WHERE lease_until < ?`, before.Add(ttl))
	return err
}

// leaseSQL is the compare-and-set behind AcquireLoopLease.
//
// MySQL has no WHERE on ON DUPLICATE KEY UPDATE, so the guard moves into the
// assignments — and lease_owner is written first, because MySQL evaluates them
// left to right and updating lease_until would falsify its own condition.
func leaseSQL(k Kind) string {
	if k == MySQL {
		return `
INSERT INTO loop_state (loop, lease_until, lease_owner)
VALUES (?, ?, ?)
ON CONFLICT(loop) DO UPDATE SET
  lease_owner = CASE WHEN loop_state.lease_until IS NULL OR loop_state.lease_until < ?
                     THEN excluded.lease_owner ELSE loop_state.lease_owner END,
  lease_until = CASE WHEN loop_state.lease_until IS NULL OR loop_state.lease_until < ?
                     THEN excluded.lease_until ELSE loop_state.lease_until END`
	}
	return `
INSERT INTO loop_state (loop, lease_until, lease_owner)
VALUES (?, ?, ?)
ON CONFLICT(loop) DO UPDATE SET lease_until = excluded.lease_until, lease_owner = excluded.lease_owner
WHERE loop_state.lease_until IS NULL OR loop_state.lease_until < ?`
}

// RenewLoopLease extends a lease its owner still holds, so a run that is
// still in flight keeps its loop for as long as it actually runs. False means
// the owner no longer holds it.
func (s *Store) RenewLoopLease(loop, owner string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`UPDATE loop_state SET lease_until = ? WHERE loop = ? AND lease_owner = ?`,
		time.Now().Add(ttl), loop, owner)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ReleaseLoopLease frees the lease so the next scheduled tick can run.
func (s *Store) ReleaseLoopLease(loop, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Scoped to the owner: a run that overran its lease must not release the
	// lease a different run has since taken.
	_, err := s.exec(
		`UPDATE loop_state SET lease_until = NULL, lease_owner = '' WHERE loop = ? AND lease_owner = ?`,
		loop, owner)
	return err
}

// StartLoopRun records that a run has begun.
func (s *Store) StartLoopRun(r LoopRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
INSERT INTO loop_runs (id, loop, trigger_kind, status, attempt, started_at)
VALUES (?, ?, ?, 'running', ?, ?)`,
		r.ID, r.Loop, r.Trigger, r.Attempt, r.StartedAt)
	return err
}

// SetLoopRunSent records what a run has put in front of people.
func (s *Store) SetLoopRunSent(id, sent string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_runs SET sent = ? WHERE id = ?`, sent, id)
	return err
}

// LoopRunsThatSent returns a loop's runs whose sends are still on record,
// oldest first.
func (s *Store) LoopRunsThatSent(loop string) ([]LoopRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.query(`
SELECT id, loop, status, attempt, started_at, sent FROM loop_runs
WHERE loop = ? AND sent IS NOT NULL ORDER BY started_at`, loop)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LoopRun
	for rows.Next() {
		var r LoopRun
		if err := rows.Scan(&r.ID, &r.Loop, &r.Status, &r.Attempt, &r.StartedAt, &r.Sent); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinishLoopRun records the outcome and updates the loop's standing.
//
// nextRetry nil means no retry is scheduled — either the run succeeded or it
// has exhausted its attempts and been dead-lettered.
func (s *Store) FinishLoopRun(id, loop, status, errMsg string, attempt int, nextRetry *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	tx, err := s.begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`
UPDATE loop_runs
SET status = ?, finished_at = ?, error = ?,
    duration_ms = `+millisBetween(s.Kind(), "started_at", "?")+`
WHERE id = ?`, status, now, errMsg, now, id); err != nil {
		return err
	}

	// The lease goes with the record. Left behind by a stop, a lease whose run
	// is over keeps the release before this one waiting until it runs out.
	if _, err := tx.Exec(`UPDATE loop_state SET lease_until = NULL, lease_owner = '' WHERE loop = ? AND lease_owner = ?`,
		loop, id); err != nil {
		return err
	}

	// A loop has one retry time for all its messages: a run that sets none
	// leaves the time another message's retry still waits for.
	if nextRetry == nil {
		var waiting int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM loop_triggers WHERE loop_name = ? AND status = ?`,
			loop, LoopTriggerRetry).Scan(&waiting); err != nil {
			return err
		}
		if waiting > 0 {
			var at sql.NullTime
			if err := tx.QueryRow(`SELECT next_retry_at FROM loop_state WHERE loop = ?`, loop).Scan(&at); err != nil && err != sql.ErrNoRows {
				return err
			}
			if at.Valid {
				nextRetry = &at.Time
			}
		}
	}

	if status == "ok" {
		// Clearing the failure counters on success is what stops a loop that
		// recovered from being reported as broken forever.
		_, err = tx.Exec(`
INSERT INTO loop_state (loop, last_success_at, consec_fails, next_retry_at, retry_attempt, last_error)
VALUES (?, ?, 0, ?, 0, '')
ON CONFLICT(loop) DO UPDATE SET
  last_success_at = excluded.last_success_at, consec_fails = 0,
  next_retry_at = excluded.next_retry_at, retry_attempt = 0, last_error = ''`, loop, now, nextRetry)
	} else {
		_, err = tx.Exec(`
INSERT INTO loop_state (loop, last_failure_at, consec_fails, next_retry_at, retry_attempt, last_error)
VALUES (?, ?, 1, ?, ?, ?)
ON CONFLICT(loop) DO UPDATE SET
  last_failure_at = excluded.last_failure_at,
  consec_fails = loop_state.consec_fails + 1,
  next_retry_at = excluded.next_retry_at,
  retry_attempt = excluded.retry_attempt,
  last_error = excluded.last_error`, loop, now, nextRetry, attempt, errMsg)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// DueLoopRetries returns loops whose retry time has arrived.
func (s *Store) DueLoopRetries(now time.Time) ([]LoopState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.query(`
SELECT loop, retry_attempt, COALESCE(last_error, '')
FROM loop_state
WHERE next_retry_at IS NOT NULL AND next_retry_at <= ?`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LoopState
	for rows.Next() {
		var st LoopState
		if err := rows.Scan(&st.Loop, &st.RetryAttempt, &st.LastError); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ClearLoopRetry cancels a pending retry without recording an outcome. Used
// when a retry is being dispatched, so it is not dispatched twice.
func (s *Store) ClearLoopRetry(loop string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE loop_state SET next_retry_at = NULL WHERE loop = ?`, loop)
	return err
}

// LoopStates returns the standing of every loop that has ever run.
func (s *Store) LoopStates() ([]LoopState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.query(`
SELECT loop, lease_until, COALESCE(lease_owner,''), last_success_at, last_failure_at,
       consec_fails, next_retry_at, retry_attempt, COALESCE(last_error,'')
FROM loop_state ORDER BY loop`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LoopState
	for rows.Next() {
		var st LoopState
		if err := rows.Scan(&st.Loop, &st.LeaseUntil, &st.LeaseOwner, &st.LastSuccessAt,
			&st.LastFailureAt, &st.ConsecFails, &st.NextRetryAt, &st.RetryAttempt, &st.LastError); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// DeadLoopRuns returns runs that exhausted their retries — the work that was
// genuinely lost, which is the list an operator actually needs.
func (s *Store) DeadLoopRuns(limit int) ([]LoopRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.query(`
SELECT id, loop, trigger_kind, status, attempt, started_at, finished_at, COALESCE(error,'')
FROM loop_runs WHERE status = 'dead' ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LoopRun
	for rows.Next() {
		var r LoopRun
		if err := rows.Scan(&r.ID, &r.Loop, &r.Trigger, &r.Status, &r.Attempt,
			&r.StartedAt, &r.FinishedAt, &r.Error); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecentLoopRuns returns the most recent runs for one loop, or all loops when
// loop is empty.
func (s *Store) RecentLoopRuns(loop string, limit int) ([]LoopRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 20
	}
	q := `SELECT id, loop, trigger_kind, status, attempt, started_at, finished_at,
	             COALESCE(duration_ms,0), COALESCE(error,'')
	      FROM loop_runs`
	args := []any{}
	if loop != "" {
		q += ` WHERE loop = ?`
		args = append(args, loop)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LoopRun
	for rows.Next() {
		var r LoopRun
		if err := rows.Scan(&r.ID, &r.Loop, &r.Trigger, &r.Status, &r.Attempt,
			&r.StartedAt, &r.FinishedAt, &r.DurationMS, &r.Error); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneLoopRuns drops run history older than the cutoff, keeping dead runs:
// those are the record of work that never happened, and deleting them by age
// would quietly erase the evidence.
func (s *Store) PruneLoopRuns(before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(
		`DELETE FROM loop_runs WHERE started_at < ? AND status != 'dead'`, before)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReapStaleLoopRuns closes out runs left "running" by a crash and returns them,
// so the caller can decide whether to resume the work rather than only record
// that it stopped. Without this a killed daemon leaves rows that look like work
// still in progress forever.
//
// A run that sent something is returned and left "running": its caller closes
// it once the operator is told, and a stop before that finds it here again.
func (s *Store) ReapStaleLoopRuns(olderThan time.Time) ([]LoopRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.query(`
SELECT id, loop, trigger_kind, attempt, started_at, COALESCE(sent,'') FROM loop_runs
WHERE status = 'running' AND started_at < ?`, olderThan)
	if err != nil {
		return nil, err
	}
	var out []LoopRun
	for rows.Next() {
		var r LoopRun
		var trigger sql.NullString
		if err := rows.Scan(&r.ID, &r.Loop, &trigger, &r.Attempt, &r.StartedAt, &r.Sent); err != nil {
			rows.Close()
			return nil, err
		}
		r.Trigger, r.Status = trigger.String, "interrupted"
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}

	_, err = s.exec(`
UPDATE loop_runs SET status = 'interrupted', finished_at = ?,
  error = 'interrupted: the daemon stopped while this run was in progress'
WHERE status = 'running' AND started_at < ? AND sent IS NULL`, time.Now(), olderThan)
	return out, err
}
