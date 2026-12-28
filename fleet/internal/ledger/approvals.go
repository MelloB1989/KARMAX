package ledger

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// An approval's states. A request is pending until the orchestrator approves
// or denies it, or it expires; an approved one is ran once its agent has run
// it (Note says how that went).
const (
	Pending  = "pending"
	Approved = "approved"
	Denied   = "denied"
	Expired  = "expired"
	Ran      = "ran"
)

// Approval is one write an agent asked to make through the KARMAX gateway.
type Approval struct {
	ID     int64           `json:"id"`
	Agent  string          `json:"agent"`
	Task   string          `json:"task,omitempty"`
	Tool   string          `json:"tool"`
	Args   json.RawMessage `json:"args"`
	Reason string          `json:"reason"`
	State  string          `json:"state"`
	// DecidedBy is who approved or denied it; Note is the reason given for a
	// deny, or how the run went.
	DecidedBy string `json:"decided_by,omitempty"`
	// DecidedName is their name, where the request that decided it told it.
	DecidedName string    `json:"decided_name,omitempty"`
	Note        string    `json:"note,omitempty"`
	At          time.Time `json:"at"`
	Decided     time.Time `json:"decided,omitzero"`
	Expires     time.Time `json:"expires"`
	// Kind is what is asked (ApprovalKarmax when empty); Project and Ref say which project and what in it.
	Kind    string `json:"kind"`
	Project string `json:"project,omitempty"`
	Ref     string `json:"ref,omitempty"`
	// AskID is the KARMAX ask that carries it to the operator's chats, if any.
	AskID string `json:"ask_id,omitempty"`
	// Head is the commit a merge's approval is for: a newer head needs its own.
	Head string `json:"head,omitempty"`
}

// Approval kinds: a KARMAX tool write, and the gates of a project.
const (
	ApprovalKarmax    = "karmax"
	ApprovalMerge     = "merge"     // a merge that touches a risky path
	ApprovalSpec      = "spec"      // a change to a project's specs
	ApprovalPlan      = "plan"      // a plan breakdown, or a change to it
	ApprovalMilestone = "milestone" // a milestone's sign-off
	ApprovalView      = "view"      // a view's command, run by fleetd (Ref: its hash)
	// ApprovalMemory is a fact that a lead proposes for the memory all share. It waits in the list: nobody is written to.
	ApprovalMemory    = "memory"
	ApprovalAssistant = "assistant" // what KARMAX itself asks for: kept there, and never a row here (assistant.go)
)

// AddApproval files a pending request and returns its id.
func (db *DB) AddApproval(a Approval) (int64, error) {
	args := string(a.Args)
	if args == "" {
		args = "{}"
	}
	if a.Kind == "" {
		a.Kind = ApprovalKarmax
	}
	res, err := db.sql.Exec(`INSERT INTO approvals(agent, task, tool, args, reason, state, at, expires, kind, project, ref, head) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.Agent, nullStr(a.Task), a.Tool, args, a.Reason, Pending, a.At.Unix(), a.Expires.Unix(), a.Kind, nullStr(a.Project), nullStr(a.Ref), nullStr(a.Head))
	if err != nil {
		return 0, err
	}
	db.approvals.fire()
	return res.LastInsertId()
}

const approvalCols = `id, agent, COALESCE(task,''), tool, COALESCE(args,'{}'), COALESCE(reason,''), state,
	COALESCE(decided_by,''), COALESCE(note,''), at, decided, expires, COALESCE(kind,'karmax'), COALESCE(project,''), COALESCE(ref,''), COALESCE(ask_id,''), COALESCE(head,''), COALESCE(decided_name,'')`

func scanApproval(row interface{ Scan(...any) error }) (Approval, error) {
	var a Approval
	var args string
	var at, expires int64
	var decided sql.NullInt64
	err := row.Scan(&a.ID, &a.Agent, &a.Task, &a.Tool, &args, &a.Reason, &a.State, &a.DecidedBy, &a.Note, &at, &decided, &expires, &a.Kind, &a.Project, &a.Ref, &a.AskID, &a.Head, &a.DecidedName)
	a.Args = json.RawMessage(args)
	a.At, a.Decided, a.Expires = time.Unix(at, 0).UTC(), fromUnix(decided), time.Unix(expires, 0).UTC()
	return a, err
}

// GetApproval reads one request; sql.ErrNoRows when there is none.
func (db *DB) GetApproval(id int64) (Approval, error) {
	return scanApproval(db.sql.QueryRow(`SELECT `+approvalCols+` FROM approvals WHERE id=?`, id))
}

// Approvals lists requests in one state (every state when empty), oldest
// first; limit <= 0 means all.
func (db *DB) Approvals(state string, limit int) ([]Approval, error) {
	q := `SELECT ` + approvalCols + ` FROM approvals WHERE (?='' OR state=?) ORDER BY id`
	args := []any{state, state}
	if limit > 0 {
		q = `SELECT * FROM (SELECT ` + approvalCols + ` FROM approvals WHERE (?='' OR state=?) ORDER BY id DESC LIMIT ?) ORDER BY id`
		args = append(args, limit)
	}
	rows, err := db.sql.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// LastRelayOf is the last message of from to to since then whose text starts with head, 0 for none, and whether it was
// delivered.
func (db *DB) LastRelayOf(from, to, head string, since time.Time) (id int64, delivered bool, err error) {
	err = db.sql.QueryRow(`SELECT id, COALESCE(delivered,0) FROM relays WHERE sender=? AND recipient=? AND at>=? AND substr(text,1,length(?))=?
		ORDER BY id DESC LIMIT 1`, from, to, since.Unix(), head, head).Scan(&id, &delivered)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, delivered, err
}

// ApprovalsOf is every request of a kind in a state, oldest first.
func (db *DB) ApprovalsOf(kind, state string) ([]Approval, error) {
	rows, err := db.sql.Query(`SELECT `+approvalCols+` FROM approvals WHERE kind=? AND state=? ORDER BY id`, kind, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ApprovalsFor is every request of kind about ref, newest first.
func (db *DB) ApprovalsFor(kind, ref string) ([]Approval, error) {
	rows, err := db.sql.Query(`SELECT `+approvalCols+` FROM approvals WHERE kind=? AND ref=? ORDER BY id DESC`, kind, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MoveApproval moves a request from one state to another, and reports
// whether it did: only one of two callers racing (an approve and an expiry,
// two waiters) wins. by and note are kept when empty.
func (db *DB) MoveApproval(id int64, from, to, by, note string, at time.Time) (bool, error) {
	res, err := db.sql.Exec(`UPDATE approvals SET state=?, decided_by=COALESCE(?, decided_by), note=COALESCE(?, note),
		decided=COALESCE(decided, ?) WHERE id=? AND state=?`, to, nullStr(by), nullStr(note), at.Unix(), id, from)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if n > 0 {
		db.approvals.fire()
	}
	return n == 1, err
}

// DecideApproval moves a pending request that has not expired by now to to; one of two racing decisions wins.
func (db *DB) DecideApproval(id int64, to, by, note string, now time.Time) (bool, error) {
	return db.DecideApprovalAs(id, to, by, "", note, now)
}

// DecideApprovalAs is DecideApproval by somebody whose name is known.
func (db *DB) DecideApprovalAs(id int64, to, by, name, note string, now time.Time) (bool, error) {
	res, err := db.sql.Exec(`UPDATE approvals SET state=?, decided_by=COALESCE(?, decided_by), note=COALESCE(?, note),
		decided=COALESCE(decided, ?), decided_name=? WHERE id=? AND state=? AND expires > ?`, to, nullStr(by), nullStr(note), now.Unix(), nullStr(name), id, Pending, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if n > 0 {
		db.approvals.fire()
	}
	return n == 1, err
}

// ExpireApprovals moves every pending request past its expiry to expired,
// and returns them.
func (db *DB) ExpireApprovals(now time.Time) ([]Approval, error) {
	rows, err := db.sql.Query(`SELECT `+approvalCols+` FROM approvals WHERE state=? AND expires <= ?`, Pending, now.Unix())
	if err != nil {
		return nil, err
	}
	var due []Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		due = append(due, a)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var out []Approval
	for _, a := range due {
		ok, err := db.MoveApproval(a.ID, Pending, Expired, "", "", now)
		if err != nil {
			return out, err
		}
		if ok {
			a.State = Expired
			out = append(out, a)
		}
	}
	return out, nil
}

// SetApprovalAsk records the KARMAX ask that carries a request and the hash of its callback token.
func (db *DB) SetApprovalAsk(id int64, askID, tokenHash string) error {
	_, err := db.sql.Exec(`UPDATE approvals SET ask_id=?, ask_token=? WHERE id=?`, nullStr(askID), nullStr(tokenHash), id)
	return err
}

// ApprovalAskToken is the hash of a request's callback token, "" when it has none.
func (db *DB) ApprovalAskToken(id int64) (string, error) {
	var h string
	err := db.sql.QueryRow(`SELECT COALESCE(ask_token,'') FROM approvals WHERE id=?`, id).Scan(&h)
	return h, err
}

// ApprovalsSince is every pending request, and each one decided since then, oldest first.
func (db *DB) ApprovalsSince(since time.Time) ([]Approval, error) {
	rows, err := db.sql.Query(`SELECT `+approvalCols+` FROM approvals WHERE state=? OR decided >= ? ORDER BY id`, Pending, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Approval{}
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ApprovalsChanged is closed at the next change of any request.
func (db *DB) ApprovalsChanged() <-chan struct{} { return db.approvals.next() }

// signal tells everybody who waits that something changed.
type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *signal) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *signal) fire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}
