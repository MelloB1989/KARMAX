package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/withheld"
)

// StoredProposal is a human-in-the-loop action KARMAX wants approval for.
type StoredProposal struct {
	ID             string
	AgentID        string
	Kind           string
	Title          string
	Summary        string
	Context        string
	ProposedAction string
	Status         string // pending | approved | rejected | withdrawn | executed | failed
	DecisionNote   string
	Result         string
	DecidedBy      string
	// Floor is the hard-floor rule the raiser named for this approval
	// (payments, deletions, sharing secrets …), "" when none was named.
	Floor     string
	CreatedAt time.Time
	DecidedAt *time.Time

	// See approvalMigrations.
	RaisedHash string
	RaisedBy   string
	RaisedIn   string // RaisedOwn, RaisedChat, or "" when it is not known
	AgreedHash string
	RunAction  string
	RunState   string // one of the Run constants, "" when nothing was to be run
}

const proposalCols = `id, agent_id, COALESCE(kind,''), title, COALESCE(summary,''), ` +
	`COALESCE(context,''), COALESCE(proposed_action,''), status, COALESCE(decision_note,''), ` +
	`COALESCE(result,''), COALESCE(decided_by,''), COALESCE(floor,''), created_at, decided_at, ` +
	`raised_hash, raised_by, agreed_hash, COALESCE(run_action,''), run_state, raised_in`

// Proposal floor values. "" means unknown — no one has classified it — and a
// paired phone may approve only a proposal recorded as FloorOff. A rule a
// raiser named is always stored as "rule: <text>" (CreateProposal), so no
// raiser can write a verdict.
const (
	FloorOff        = "verdict:off"
	FloorClassified = "verdict:on"
	floorRulePrefix = "rule: "
)

// SetProposalFloor records the classifier's verdict. It only ever tightens:
// unknown may become off or on, off may become on, and nothing becomes off
// once it is on or a named rule.
func (s *Store) SetProposalFloor(id, verdict string) error {
	if verdict != FloorOff && verdict != FloorClassified {
		return fmt.Errorf("not a floor verdict: %q", verdict)
	}
	if verdict == FloorOff {
		_, err := s.exec(`UPDATE proposals SET floor = ? WHERE id = ? AND (floor = '' OR floor IS NULL)`, verdict, id)
		return err
	}
	_, err := s.exec(`UPDATE proposals SET floor = ? WHERE id = ? AND (floor = '' OR floor IS NULL OR floor = ?)`, verdict, id, FloorOff)
	return err
}

// floorRule is how a raiser's named rule is stored: never a verdict.
func floorRule(named string) string {
	named = SanitizeName(named, 200)
	if named == "" {
		return ""
	}
	if strings.HasPrefix(named, floorRulePrefix) {
		return named
	}
	return floorRulePrefix + named
}

// HasSimilarProposal reports whether a near-identical proposal already exists:
// still pending with the same title, OR any with the same title created within
// `within`. This stops the proxy/scan loops from flooding the inbox with
// duplicate "Decision — <same person>" approvals on every re-scan.
func (s *Store) HasSimilarProposal(title string, within time.Duration) (bool, error) {
	var n int
	err := s.queryRow(
		`SELECT COUNT(*) FROM proposals
		 WHERE title = ? AND (status = 'pending' OR created_at >= datetime('now', ?))`,
		title, fmt.Sprintf("-%d seconds", int(within.Seconds())),
	).Scan(&n)
	return n > 0, err
}

const (
	// ProposalTextMost is how many characters the title, the summary and the
	// action of a proposal have together.
	ProposalTextMost = 20000
	// ProposalCut ends a text that was longer.
	ProposalCut = "[cut here: an approval has at most 20,000 characters]"

	proposalTitleMost    = 1000
	proposalSummaryLeast = 2000 // left to a summary beside a long action
)

// CutProposal is p with its text within ProposalTextMost. What is stored, told
// and agreed to is this text, so whoever tells of p tells of this one.
func CutProposal(p StoredProposal) StoredProposal {
	size := utf8.RuneCountInString
	if size(p.Title)+size(p.Summary)+size(p.ProposedAction) <= ProposalTextMost {
		return p
	}
	p.Title = cutText(p.Title, proposalTitleMost)
	room := ProposalTextMost - size(p.Title)
	p.ProposedAction = cutText(p.ProposedAction, room-min(size(p.Summary), proposalSummaryLeast))
	p.Summary = cutText(p.Summary, room-size(p.ProposedAction))
	return p
}

// cutText is text in at most most characters. It is cut at a gap, or beside a
// letter that is in no secret: half of a secret would not be known for one.
func cutText(text string, most int) string {
	r := []rune(text)
	if len(r) <= most {
		return text
	}
	n := most - len(ProposalCut) - 1
	for n > 0 && r[n-1] > ' ' && r[n-1] < utf8.RuneSelf {
		n--
	}
	return strings.TrimSpace(string(r[:n]) + " " + ProposalCut)
}

// ListedTexts are the words of every proposal that waits or was decided in the
// last days: all that a list of approvals shows of them now or once they are
// decided.
func (s *Store) ListedTexts() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT title, COALESCE(summary,''), COALESCE(proposed_action,''), COALESCE(floor,''), COALESCE(decision_note,''), COALESCE(decided_by,'')
FROM proposals WHERE status = 'pending' OR decided_at >= datetime('now', ?)`, fmt.Sprintf("-%d seconds", int((8*24*time.Hour).Seconds())))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t [6]string
		if err := rows.Scan(&t[0], &t[1], &t[2], &t[3], &t[4], &t[5]); err != nil {
			return nil, err
		}
		out = append(out, t[:]...)
	}
	return out, rows.Err()
}

// CreateProposal stores p, cut to its limit. A code in its text is void then.
func (s *Store) CreateProposal(p StoredProposal) error {
	if p.Status == "" {
		p.Status = "pending"
	}
	p = CutProposal(p)
	p.Floor = floorRule(p.Floor)
	_, err := s.exec(
		`INSERT INTO proposals (id, agent_id, kind, title, summary, context, proposed_action, status, floor, raised_hash, raised_by, raised_in)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.AgentID, p.Kind, p.Title, p.Summary, p.Context, p.ProposedAction, p.Status, p.Floor, p.Hash(), p.RaisedBy, p.RaisedIn,
	)
	if err == nil {
		withheld.Listed(p.Title, p.Summary, p.ProposedAction, p.Floor)
	}
	return err
}

func (s *Store) ListProposals(status string, limit int) ([]StoredProposal, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if status != "" {
		rows, err = s.query(`SELECT `+proposalCols+` FROM proposals WHERE status = ? ORDER BY created_at DESC LIMIT ?`, status, limit)
	} else {
		rows, err = s.query(`SELECT `+proposalCols+` FROM proposals ORDER BY created_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	return scanProposals(rows)
}

func (s *Store) GetProposal(id string) (*StoredProposal, error) {
	rows, err := s.query(`SELECT `+proposalCols+` FROM proposals WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	ps, err := scanProposals(rows)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	return &ps[0], nil
}

// DecideProposal records the user's approve/reject decision.
func (s *Store) DecideProposal(id, status, note string) error {
	_, err := s.exec(
		`UPDATE proposals SET status = ?, decision_note = ?, decided_at = datetime('now') WHERE id = ?`,
		status, note, id,
	)
	return err
}

// SetProposalResult records the outcome after execution.
func (s *Store) SetProposalResult(id, status, result string) error {
	_, err := s.exec(`UPDATE proposals SET status = ?, result = ?, run_state = CASE WHEN run_state = '' THEN '' WHEN ? = 'executed' THEN 'done' ELSE 'failed' END
WHERE id = ?`, status, result, status, id)
	return err
}

func scanProposals(rows *sql.Rows) ([]StoredProposal, error) {
	defer rows.Close()
	var out []StoredProposal
	for rows.Next() {
		var p StoredProposal
		var decided sql.NullTime
		if err := rows.Scan(&p.ID, &p.AgentID, &p.Kind, &p.Title, &p.Summary, &p.Context,
			&p.ProposedAction, &p.Status, &p.DecisionNote, &p.Result, &p.DecidedBy, &p.Floor, &p.CreatedAt, &decided,
			&p.RaisedHash, &p.RaisedBy, &p.AgreedHash, &p.RunAction, &p.RunState, &p.RaisedIn); err != nil {
			return nil, err
		}
		if decided.Valid {
			t := decided.Time
			p.DecidedAt = &t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DecideProposalIfPending records a decision only while the proposal is still
// pending, and reports whether this call made it. The app, the operator on
// WhatsApp and the operating policy can all decide the same proposal at once;
// the first wins, so an approved action is carried out once. by may be empty
// (the app has no name to record).
func (s *Store) DecideProposalIfPending(id, status, note, by string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`
UPDATE proposals SET status = ?, decision_note = ?, decided_by = ?, decided_at = datetime('now')
WHERE id = ? AND status = 'pending'`, status, note, by, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DecideProposalBy records a decision along with the operator who made it.
//
// DecideProposal stays as it is for the phone app, which authenticates with a
// single shared token and genuinely has no name to record. Attributing those
// to a person would be an invention.
func (s *Store) DecideProposalBy(id, status, note, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`
UPDATE proposals SET status = ?, decision_note = ?, decided_by = ?, decided_at = datetime('now')
WHERE id = ?`, status, note, by, id)
	return err
}
