package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Person is somebody KARMAX knows. Two people may share a name; only the id
// tells them apart. Member is their key in org_members, when they have one.
type Person struct {
	ID, Name, Role, Member string
	Companies              []string
	CreatedAt              time.Time
	Left                   *time.Time // when they left; nil while they are here
}

// Gone reports whether they had left by a time.
func (p Person) Gone(at time.Time) bool { return p.Left != nil && !at.Before(*p.Left) }

// PersonHandle is an id somebody has on a channel. An empty Account means the
// id stands for them on every account of the channel. Verified says how it is
// known to be theirs.
type PersonHandle struct {
	Channel, Account, ID string
	PersonID, Verified   string
	Since                time.Time
	Until                *time.Time // set in history once the handle was taken away
}

// PersonProposal is a handle that may be somebody's, for a person to confirm.
type PersonProposal struct {
	Key                  string
	Channel, Account, ID string
	PersonID             string
	Name, Reason         string
	CreatedAt            time.Time
}

var (
	// ErrHandleTaken: the handle is another person's; unlink it first.
	ErrHandleTaken = errors.New("that handle belongs to somebody else")
	ErrNoPerson    = errors.New("no such person")
	ErrNoProposal  = errors.New("no such open proposal")
)

// CreatePerson adds a person under a new id.
func (s *Store) CreatePerson(p Person) (Person, error) {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return p, err
	}
	s.mu.Lock()
	p, err := insertPerson(storeQuerier{s}, p)
	s.mu.Unlock()
	if err != nil {
		return p, err
	}
	for _, c := range p.Companies {
		if err := s.AddPersonCompany(p.ID, c); err != nil {
			return p, err
		}
	}
	return p, nil
}

func insertPerson(q workQuerier, p Person) (Person, error) {
	p.ID = "p-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	p.CreatedAt = time.Now().UTC()
	_, err := q.Exec(`INSERT INTO people (id, name, role, member, created_at) VALUES (?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Role, p.Member, p.CreatedAt)
	return p, err
}

// GetPerson returns one person with their companies.
func (s *Store) GetPerson(id string) (Person, bool, error) {
	ps, err := s.people(`WHERE id = ?`, id)
	if err != nil || len(ps) == 0 {
		return Person{}, false, err
	}
	return ps[0], true, nil
}

// PersonByMember returns the person with an org member key.
func (s *Store) PersonByMember(member string) (Person, bool, error) {
	if member == "" {
		return Person{}, false, nil
	}
	ps, err := s.people(`WHERE member = ?`, member)
	if err != nil || len(ps) == 0 {
		return Person{}, false, err
	}
	return ps[0], true, nil
}

// ListPeople returns everybody, by name.
func (s *Store) ListPeople() ([]Person, error) { return s.people("") }

func (s *Store) people(where string, args ...any) ([]Person, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT id, name, role, member, created_at, left_at FROM people `+where+` ORDER BY name, created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Person
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Role, &p.Member, &p.CreatedAt, &p.Left); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range out {
		if out[i].Companies, err = s.companiesOf(out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) companiesOf(person string) ([]string, error) {
	rows, err := s.query(`SELECT company FROM person_companies WHERE person_id = ? ORDER BY company`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetPersonRole changes what a person is to the operator.
func (s *Store) SetPersonRole(id, role string) error {
	defer s.subjectsChanged()
	if _, ok, err := s.GetPerson(id); err != nil {
		return err
	} else if !ok {
		return ErrNoPerson
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE people SET role = ? WHERE id = ?`, role, id)
	return err
}

// SetPersonLeft records when a person left; nil says they are here. Their
// handles stay theirs, so that they are still recognised.
func (s *Store) SetPersonLeft(id string, at *time.Time) error {
	defer s.subjectsChanged()
	if _, ok, err := s.GetPerson(id); err != nil {
		return err
	} else if !ok {
		return ErrNoPerson
	}
	var left any
	if at != nil {
		left = at.UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`UPDATE people SET left_at = ? WHERE id = ?`, left, id)
	return err
}

// AddPersonCompany records a company a person belongs to.
func (s *Store) AddPersonCompany(id, company string) error {
	defer s.subjectsChanged()
	if company = strings.TrimSpace(company); company == "" {
		return nil
	}
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(insertCompany, id, company)
	return err
}

const insertCompany = `INSERT INTO person_companies (person_id, company) VALUES (?, ?)
ON CONFLICT(person_id, company) DO NOTHING`

// LinkHandle gives a handle to a person. It never takes one from somebody
// else: that is ErrHandleTaken until the handle is unlinked.
func (s *Store) LinkHandle(h PersonHandle) error {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := linkHandle(tx, h); err != nil {
		return err
	}
	return tx.Commit()
}

func linkHandle(tx workQuerier, h PersonHandle) error {
	if h.Since.IsZero() {
		h.Since = time.Now()
	}
	h.Since = h.Since.UTC()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM people WHERE id = ?`, h.PersonID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNoPerson
	}
	var owner string
	err := tx.QueryRow(`SELECT person_id FROM person_handles WHERE channel = ? AND account = ? AND handle = ?`,
		h.Channel, h.Account, h.ID).Scan(&owner)
	switch {
	case err == nil && owner == h.PersonID:
		return nil
	case err == nil:
		return ErrHandleTaken
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if _, err := tx.Exec(`INSERT INTO person_handles (channel, account, handle, person_id, verified, since)
VALUES (?, ?, ?, ?, ?, ?)`, h.Channel, h.Account, h.ID, h.PersonID, h.Verified, h.Since); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO person_handle_history (id, channel, account, handle, person_id, verified, since)
VALUES (?, ?, ?, ?, ?, ?, ?)`, uuid.NewString(), h.Channel, h.Account, h.ID, h.PersonID, h.Verified, h.Since)
	return err
}

// UnlinkHandle takes a handle away from whoever has it, from at on. What came
// before stays theirs. Reports whether anybody had it.
func (s *Store) UnlinkHandle(channel, account, id string, at time.Time) (bool, error) {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`DELETE FROM person_handles WHERE channel = ? AND account = ? AND handle = ?`, channel, account, id)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE person_handle_history SET ended_at = ?
WHERE channel = ? AND account = ? AND handle = ? AND ended_at IS NULL`, at.UTC(), channel, account, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// HandleOwner returns who has a handle now, on exactly that account.
func (s *Store) HandleOwner(channel, account, id string) (PersonHandle, bool, error) {
	hs, err := s.handles(`WHERE channel = ? AND account = ? AND handle = ?`, channel, account, id)
	if err != nil || len(hs) == 0 {
		return PersonHandle{}, false, err
	}
	return hs[0], true, nil
}

// PersonHandles returns the handles a person has now.
func (s *Store) PersonHandles(person string) ([]PersonHandle, error) {
	return s.handles(`WHERE person_id = ?`, person)
}

func (s *Store) handles(where string, args ...any) ([]PersonHandle, error) {
	return s.handleRows(`SELECT channel, account, handle, person_id, verified, since, NULL FROM person_handles `+
		where+` ORDER BY channel, account, handle`, args...)
}

// HandleHistory returns everybody who has had a handle, oldest first.
func (s *Store) HandleHistory(channel, account, id string) ([]PersonHandle, error) {
	return s.handleRows(`SELECT channel, account, handle, person_id, verified, since, ended_at FROM person_handle_history
WHERE channel = ? AND account = ? AND handle = ? ORDER BY since`, channel, account, id)
}

// PersonHandleHistory returns every handle a person has or had, oldest first.
func (s *Store) PersonHandleHistory(person string) ([]PersonHandle, error) {
	return s.handleRows(`SELECT channel, account, handle, person_id, verified, since, ended_at FROM person_handle_history
WHERE person_id = ? ORDER BY since`, person)
}

func (s *Store) handleRows(q string, args ...any) ([]PersonHandle, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonHandle
	for rows.Next() {
		var h PersonHandle
		var until sql.NullTime
		if err := rows.Scan(&h.Channel, &h.Account, &h.ID, &h.PersonID, &h.Verified, &h.Since, &until); err != nil {
			return nil, err
		}
		if until.Valid {
			h.Until = &until.Time
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// HandleOwnerAt returns the id of the person who had a handle at a moment, ""
// when nobody did.
func (s *Store) HandleOwnerAt(channel, account, id string, at time.Time) (string, error) {
	hist, err := s.HandleHistory(channel, account, id)
	if err != nil {
		return "", err
	}
	for _, h := range hist {
		if !at.Before(h.Since) && (h.Until == nil || at.Before(*h.Until)) {
			return h.PersonID, nil
		}
	}
	return "", nil
}

// ProposeHandle asks whether a handle is a person's. The same question is
// asked once, whatever the answer was.
func (s *Store) ProposeHandle(p PersonProposal) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{p.Channel, p.Account, p.ID, p.PersonID}, "\x00")))
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO person_proposals (id, channel, account, handle, person_id, name, reason, state, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'open', ?) ON CONFLICT(id) DO NOTHING`,
		hex.EncodeToString(sum[:6]), p.Channel, p.Account, p.ID, p.PersonID, p.Name, p.Reason, time.Now().UTC())
	return err
}

const proposalColumns = `id, channel, account, handle, person_id, name, reason, created_at`

func scanPersonProposal(row rowScanner) (p PersonProposal, err error) {
	err = row.Scan(&p.Key, &p.Channel, &p.Account, &p.ID, &p.PersonID, &p.Name, &p.Reason, &p.CreatedAt)
	return p, err
}

// ListPeopleProposals returns the open proposals, oldest first.
func (s *Store) ListPeopleProposals() ([]PersonProposal, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT ` + proposalColumns + ` FROM person_proposals WHERE state = 'open' ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonProposal
	for rows.Next() {
		p, err := scanPersonProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ConfirmPeopleProposal joins the handle, recording how it was verified, and
// closes the proposal. When the join fails the proposal stays open.
func (s *Store) ConfirmPeopleProposal(key, verified string) (PersonProposal, error) {
	return s.closeProposal(key, "confirmed", func(tx *Tx, p PersonProposal) error {
		return linkHandle(tx, PersonHandle{Channel: p.Channel, Account: p.Account, ID: p.ID,
			PersonID: p.PersonID, Verified: verified})
	})
}

// RejectPeopleProposal closes a proposal without joining anything.
func (s *Store) RejectPeopleProposal(key string) error {
	_, err := s.closeProposal(key, "rejected", func(*Tx, PersonProposal) error { return nil })
	return err
}

func (s *Store) closeProposal(key, state string, do func(*Tx, PersonProposal) error) (PersonProposal, error) {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return PersonProposal{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return PersonProposal{}, err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := scanPersonProposal(tx.QueryRow(`SELECT `+proposalColumns+` FROM person_proposals WHERE id = ? AND state = 'open'`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNoProposal
	} else if err != nil {
		return p, err
	}
	if err := do(tx, p); err != nil {
		return p, err
	}
	if _, err := tx.Exec(`UPDATE person_proposals SET state = ? WHERE id = ?`, state, key); err != nil {
		return p, err
	}
	return p, tx.Commit()
}

// ExternalForMember is MemberByExternal the other way round: the id a member
// has with an external service. A mapping that names their organisation wins
// over one that names none; another organisation's never counts.
func (s *Store) ExternalForMember(kind, org, member string) (string, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var id string
	err := s.queryRow(`SELECT external_id FROM directory
WHERE external_kind = ? AND member = ? AND (org = ? OR org = '')
ORDER BY CASE WHEN org = '' THEN 1 ELSE 0 END, external_id LIMIT 1`, kind, member, org).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}
