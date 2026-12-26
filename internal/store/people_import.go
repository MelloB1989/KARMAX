package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// KnownPerson is a person with all the directory has of them.
type KnownPerson struct {
	Person
	Slug    string // as stored, also one PersonSlug does not count
	Aliases []string
	Handles []PersonHandle
	Past    []PersonHandle // handles taken away from them

	history   map[string]PersonHandle // every handle they have or had, by the id of its row
	proposals int
}

// PersonImport is what an import adds to one person: somebody new when
// Person.ID is empty, else only the companies, folder, aliases and handles.
type PersonImport struct {
	Person  Person
	Slug    string // empty gives none
	Aliases []string
	Handles []PersonHandle
}

// ImportedHandle is a handle an import linked, with the id of its history row,
// which tells it from the same handle linked again later.
type ImportedHandle struct {
	Channel string `json:"channel"`
	Account string `json:"account"`
	ID      string `json:"id"`
	Row     string `json:"row"`
}

// ImportedPerson is what an import added to one person, enough to take exactly
// that away again.
type ImportedPerson struct {
	ID        string           `json:"id"`
	New       bool             `json:"new"` // the person themselves was added
	Name      string           `json:"name"`
	Role      string           `json:"role"`
	Slug      string           `json:"slug,omitempty"`
	Aliases   []string         `json:"aliases,omitempty"`
	Companies []string         `json:"companies,omitempty"`
	Handles   []ImportedHandle `json:"handles,omitempty"`
}

// UndonePerson is what an undo does about one person of an import.
type UndonePerson struct {
	ID, Name                    string
	Removed                     bool     // the person goes
	Stays                       []string // why somebody the import made stays, or keeps their folder
	Aliases, Companies, Handles int      // taken away
}

// SlugFits reports whether a slug can be the folder of a person with handles:
// plain, and no phone number, chat id or handle of theirs.
func SlugFits(slug string, handles []PersonHandle) bool {
	return slug != "" && slug != OperatorSlug && folderName(slug, handles) == slug
}

// KnownPeople is the whole directory of people. A database opened to read that
// never had one has nobody.
func (s *Store) KnownPeople() ([]KnownPerson, error) {
	if err := s.ensurePeople(); errors.Is(err, ErrOldSchema) {
		have, cerr := columnsOf(s.db)
		if cerr != nil {
			return nil, cerr
		}
		if !have["people.id"] {
			return nil, nil
		}
		return nil, err
	} else if err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return knownPeople(storeQuerier{s})
}

func knownPeople(q workQuerier) ([]KnownPerson, error) {
	var all []KnownPerson
	each := func(query string, scan func(*sql.Rows) error, args ...any) error {
		rows, err := q.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err := each(`SELECT id, name, role, member, created_at, left_at FROM people ORDER BY name, created_at, id`, func(r *sql.Rows) error {
		p := KnownPerson{history: map[string]PersonHandle{}}
		err := r.Scan(&p.ID, &p.Name, &p.Role, &p.Member, &p.CreatedAt, &p.Left)
		all = append(all, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	at := make(map[string]*KnownPerson, len(all))
	for i := range all {
		at[all[i].ID] = &all[i]
	}
	text := func(add func(p *KnownPerson, v string)) func(*sql.Rows) error {
		return func(r *sql.Rows) error {
			var id, v string
			err := r.Scan(&id, &v)
			if p := at[id]; p != nil && err == nil {
				add(p, v)
			}
			return err
		}
	}
	if err := each(`SELECT person_id, company FROM person_companies ORDER BY person_id, company`,
		text(func(p *KnownPerson, v string) { p.Companies = append(p.Companies, v) })); err != nil {
		return nil, err
	}
	if err := each(`SELECT id, slug FROM subject_slugs WHERE type = ?`,
		text(func(p *KnownPerson, v string) { p.Slug = v }), SubjectPerson); err != nil {
		return nil, err
	}
	if err := each(`SELECT id, alias FROM subject_aliases WHERE type = ? ORDER BY id, alias_key`,
		text(func(p *KnownPerson, v string) { p.Aliases = append(p.Aliases, v) }), SubjectPerson); err != nil {
		return nil, err
	}
	if err := each(`SELECT person_id, id FROM person_proposals`,
		text(func(p *KnownPerson, _ string) { p.proposals++ })); err != nil {
		return nil, err
	}
	if err := each(`SELECT channel, account, handle, person_id, verified, since FROM person_handles ORDER BY channel, account, handle`, func(r *sql.Rows) error {
		var h PersonHandle
		err := r.Scan(&h.Channel, &h.Account, &h.ID, &h.PersonID, &h.Verified, &h.Since)
		if p := at[h.PersonID]; p != nil && err == nil {
			p.Handles = append(p.Handles, h)
		}
		return err
	}); err != nil {
		return nil, err
	}
	err = each(`SELECT id, channel, account, handle, person_id, verified, since, ended_at FROM person_handle_history ORDER BY since, id`, func(r *sql.Rows) error {
		var row string
		var h PersonHandle
		var until sql.NullTime
		err := r.Scan(&row, &h.Channel, &h.Account, &h.ID, &h.PersonID, &h.Verified, &h.Since, &until)
		if p := at[h.PersonID]; p != nil && err == nil {
			if until.Valid {
				h.Until = &until.Time
				p.Past = append(p.Past, h)
			}
			p.history[row] = h
		}
		return err
	})
	return all, err
}

// ImportPeople adds people all or nothing. plan says what to add to the
// directory as it is, with no other write in between; keep is given what was
// added just before it is committed, and its error adds nobody. With nothing
// to add keep is not called.
func (s *Store) ImportPeople(plan func([]KnownPerson) ([]PersonImport, error), keep func([]ImportedPerson) error) error {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return err
	}
	return s.inTx(func(q workQuerier) error {
		known, err := knownPeople(q)
		if err != nil {
			return err
		}
		adds, err := plan(known)
		if err != nil || len(adds) == 0 {
			return err
		}
		done := make([]ImportedPerson, 0, len(adds))
		for _, a := range adds {
			d, err := importPerson(q, a)
			if err != nil {
				return err
			}
			done = append(done, d)
		}
		return keep(done)
	})
}

func importPerson(q workQuerier, a PersonImport) (ImportedPerson, error) {
	p, d := a.Person, ImportedPerson{}
	if p.ID == "" {
		var err error
		if p, err = insertPerson(q, p); err != nil {
			return d, err
		}
		d.New = true
	}
	d.ID, d.Name, d.Role = p.ID, p.Name, p.Role
	for _, c := range p.Companies {
		if _, err := q.Exec(insertCompany, p.ID, c); err != nil {
			return d, err
		}
		d.Companies = append(d.Companies, c)
	}
	if a.Slug != "" {
		got, err := slugIn(q, SubjectPerson, p.ID, a.Slug, true)
		if err != nil {
			return d, err
		}
		if got != a.Slug {
			return d, fmt.Errorf("%w: %s", ErrSlugTaken, a.Slug)
		}
		d.Slug = got
	}
	for _, n := range a.Aliases {
		n = strings.TrimSpace(n)
		if _, err := q.Exec(insertAlias, SubjectPerson, p.ID, AliasKey(n), n); err != nil {
			return d, err
		}
		d.Aliases = append(d.Aliases, n)
	}
	for _, h := range a.Handles {
		h.PersonID = p.ID
		if err := linkHandle(q, h); err != nil {
			return d, err
		}
		in := ImportedHandle{Channel: h.Channel, Account: h.Account, ID: h.ID}
		if err := q.QueryRow(`SELECT id FROM person_handle_history
WHERE channel = ? AND account = ? AND handle = ? AND person_id = ? AND ended_at IS NULL`, h.Channel, h.Account, h.ID, p.ID).Scan(&in.Row); err != nil {
			return d, err
		}
		d.Handles = append(d.Handles, in)
	}
	return d, nil
}

// UndoPeopleImport takes away what an import added and nothing else. Somebody
// it made who has gained anything since stays, with their folder. Without apply
// it only says what it would do.
func (s *Store) UndoPeopleImport(added []ImportedPerson, apply bool) (out []UndonePerson, err error) {
	if !apply {
		known, err := s.KnownPeople()
		if err != nil || len(known) == 0 {
			return nil, err
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		return undoImport(storeQuerier{s}, known, added, false)
	}
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	err = s.inTx(func(q workQuerier) error {
		known, err := knownPeople(q)
		if err == nil {
			out, err = undoImport(q, known, added, true)
		}
		return err
	})
	return out, err
}

func undoImport(q workQuerier, known []KnownPerson, added []ImportedPerson, apply bool) ([]UndonePerson, error) {
	at := make(map[string]KnownPerson, len(known))
	for _, p := range known {
		at[p.ID] = p
	}
	used, err := usedFolders(q)
	if err != nil {
		return nil, err
	}
	var out []UndonePerson
	var failed error
	del := func(query string, args ...any) {
		if apply && failed == nil {
			_, failed = q.Exec(query, args...)
		}
	}
	for _, a := range added {
		p, ok := at[a.ID]
		if !ok {
			continue // gone already
		}
		u := UndonePerson{ID: p.ID, Name: p.Name}
		if p.Role == "operator" {
			u.Stays = []string{"is the operator now, so nothing of theirs is taken away"}
			out = append(out, u)
			continue
		}
		for _, h := range a.Handles {
			row, ours := p.history[h.Row]
			if !ours {
				continue
			}
			if row.Until == nil {
				del(`DELETE FROM person_handles WHERE channel = ? AND account = ? AND handle = ? AND person_id = ?`, row.Channel, row.Account, row.ID, p.ID)
				u.Handles++
			}
			del(`DELETE FROM person_handle_history WHERE id = ?`, h.Row)
			delete(p.history, h.Row)
		}
		aliases, companies := slices.Clone(p.Aliases), slices.Clone(p.Companies)
		for _, n := range a.Aliases {
			if i := slices.Index(aliases, n); i >= 0 {
				del(`DELETE FROM subject_aliases WHERE type = ? AND id = ? AND alias = ?`, SubjectPerson, p.ID, n)
				aliases = slices.Delete(aliases, i, i+1)
				u.Aliases++
			}
		}
		for _, c := range a.Companies {
			if i := slices.Index(companies, c); i >= 0 {
				del(`DELETE FROM person_companies WHERE person_id = ? AND company = ?`, p.ID, c)
				companies = slices.Delete(companies, i, i+1)
				u.Companies++
			}
		}
		stays := func(gained bool, why string) {
			if gained {
				u.Stays = append(u.Stays, why)
			}
		}
		stays(a.Slug != "" && p.Slug == a.Slug && used[a.Slug], "notes were filed in their folder")
		if a.New {
			stays(len(p.history) > 0, "a handle was linked to them since")
			stays(len(aliases) > 0, "they were given another name since")
			stays(len(companies) > 0, "they were given a company since")
			stays(p.proposals > 0, "a handle was proposed as theirs since (karmax people proposals)")
			stays(p.Name != a.Name || p.Role != a.Role || p.Member != "" || p.Left != nil, "what they are was changed since")
			stays(p.Slug != a.Slug, "their folder is another one now")
		}
		if len(u.Stays) == 0 {
			if a.Slug != "" {
				del(`DELETE FROM subject_slugs WHERE type = ? AND id = ? AND slug = ?`, SubjectPerson, p.ID, a.Slug)
			}
			if a.New {
				del(`DELETE FROM people WHERE id = ?`, p.ID)
				u.Removed = true
			}
		}
		if failed != nil {
			return nil, failed
		}
		out = append(out, u)
	}
	return out, nil
}

// usedFolders is the folders of people this database knows of notes in.
func usedFolders(q workQuerier) (map[string]bool, error) {
	const people = "facts/people/"
	out := map[string]bool{}
	for _, from := range []string{"path FROM memory_outbox", "path FROM memory_said", "doc FROM memory_find_docs",
		"new_path FROM memory_path_aliases", "new_path FROM memory_moved_facts"} {
		column, _, _ := strings.Cut(from, " ")
		rows, err := q.Query(`SELECT DISTINCT `+from+` WHERE `+column+` LIKE ?`, people+"%")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				rows.Close()
				return nil, err
			}
			if slug, _, in := strings.Cut(strings.TrimPrefix(path, people), "/"); in {
				out[slug] = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
