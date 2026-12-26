package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The types of subject beside SubjectPerson. Their ids are whatever names them
// for good: a company's folded name, a project's owner/repo.
const (
	SubjectCompany = "company"
	SubjectProject = "project"
	SubjectGroup   = "group"
	SubjectTopic   = "topic"
)

var (
	// ErrSubjectType: not a type written here. A person is made and named in
	// the directory of people (GivePersonSlug, AddPersonAlias).
	ErrSubjectType = errors.New("not a type of subject written here")
	// ErrNoSubject: no subject of the type has the id.
	ErrNoSubject = errors.New("no such subject")
)

// SubjectsRev changes whenever this process changes people, their handles, or
// a subject's slug or names, once the change can be read. Another process's
// changes do not show in it.
func (s *Store) SubjectsRev() int64 { return s.subjectsRev.Load() }

func (s *Store) subjectsChanged() { s.subjectsRev.Add(1) }

func checkSubject(typ, id string) error {
	switch typ {
	case SubjectCompany, SubjectProject, SubjectGroup, SubjectTopic:
	default:
		return fmt.Errorf("%w: %q", ErrSubjectType, typ)
	}
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: a %s without an id", ErrNoSubject, typ)
	}
	return nil
}

// SubjectSlug returns the slug a subject has, if it has one.
func (s *Store) SubjectSlug(typ, id string) (string, bool, error) { return s.subjectSlug(typ, id) }

// GiveSubjectSlug makes a subject, with a slug named from base, or returns the
// slug it has: once given, it never changes. A base another subject of the
// type holds becomes base-2, base-3 and so on.
func (s *Store) GiveSubjectSlug(typ, id, base string) (string, error) {
	if err := checkSubject(typ, id); err != nil {
		return "", err
	}
	if slug, ok, err := s.subjectSlug(typ, id); err != nil || ok {
		return slug, err
	}
	return s.slugFrom(typ, id, base, true)
}

// MakeSubject makes a subject with a slug named from base and its names, all of
// it or nothing, and reports whether it did: one that has a slug is left as it
// is. Names without a letter or digit are left out.
func (s *Store) MakeSubject(typ, id, base string, names ...string) (bool, error) {
	if err := checkSubject(typ, id); err != nil {
		return false, err
	}
	if _, has, err := s.subjectSlug(typ, id); err != nil || has {
		return false, err
	}
	defer s.subjectsChanged()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := slugIn(tx, typ, id, base, true); err != nil {
		return false, err
	}
	for _, n := range names {
		if AliasKey(n) == "" {
			continue
		}
		if _, err := tx.Exec(insertAlias, typ, id, AliasKey(n), strings.TrimSpace(n)); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// AddSubjectAlias records a name a subject goes by. Its slug is no name: what
// it is called is recorded here too.
func (s *Store) AddSubjectAlias(typ, id, alias string) error {
	if err := checkSubject(typ, id); err != nil {
		return err
	}
	if AliasKey(alias) == "" {
		return fmt.Errorf("no name in %q", alias)
	}
	if _, ok, err := s.subjectSlug(typ, id); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%w: %s %q", ErrNoSubject, typ, id)
	}
	return s.addAlias(typ, id, alias)
}

// RemoveSubjectAlias takes a name away from a subject, reporting whether it
// had it.
func (s *Store) RemoveSubjectAlias(typ, id, alias string) (bool, error) {
	if err := checkSubject(typ, id); err != nil {
		return false, err
	}
	return s.removeAlias(typ, id, alias)
}

// SubjectAliases returns the names of a subject, as given.
func (s *Store) SubjectAliases(typ, id string) ([]string, error) { return s.aliases(typ, id) }

// SubjectsByAlias returns every subject of a type that goes by a name, as ids.
// More than one means the name tells none apart.
func (s *Store) SubjectsByAlias(typ, alias string) ([]string, error) { return s.byAlias(typ, alias) }

// Subject is one row of the subject tables, with its names as given.
type Subject struct {
	Type, ID, Slug string
	Names          []string
}

// Subjects returns every subject that has a slug, people's folders among
// them, by type and slug. As for PersonSlug, a folder named by a number is none.
func (s *Store) Subjects() ([]Subject, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	handles := map[string][]PersonHandle{}
	err := s.eachRow(`SELECT person_id, channel, handle FROM person_handles`, func(person, channel, handle string) {
		handles[person] = append(handles[person], PersonHandle{Channel: channel, ID: handle})
	})
	if err != nil {
		return nil, err
	}
	var out []Subject
	at := map[[2]string]int{}
	err = s.eachRow(`SELECT type, id, slug FROM subject_slugs ORDER BY type, slug`, func(typ, id, slug string) {
		if typ == SubjectPerson && folderName(slug, handles[id]) == "" {
			return
		}
		at[[2]string{typ, id}] = len(out)
		out = append(out, Subject{Type: typ, ID: id, Slug: slug})
	})
	if err != nil {
		return nil, err
	}
	err = s.eachRow(`SELECT type, id, alias FROM subject_aliases ORDER BY type, id, alias_key`, func(typ, id, alias string) {
		if i, ok := at[[2]string{typ, id}]; ok {
			out[i].Names = append(out[i].Names, alias)
		}
	})
	return out, err
}

// eachRow runs f over rows of three strings. The caller holds s.mu.
func (s *Store) eachRow(q string, f func(a, b, c string)) error {
	rows, err := s.query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a, b, c string
		if err := rows.Scan(&a, &b, &c); err != nil {
			return err
		}
		f(a, b, c)
	}
	return rows.Err()
}

// CompanyNames is every company somebody in the directory of people is of.
func (s *Store) CompanyNames() ([]string, error) {
	return s.strings(`SELECT DISTINCT company FROM person_companies ORDER BY company`)
}

// OrgNames is the name of every organisation whose profile gives one, by org.
func (s *Store) OrgNames() (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT org, name FROM org_profile WHERE name <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var org, name string
		if err := rows.Scan(&org, &name); err != nil {
			return nil, err
		}
		out[org] = name
	}
	return out, rows.Err()
}

// PullRequestRepos is every repository (owner/repo) the record of work holds a
// pull request of. A ref a model only judged proves no repository.
func (s *Store) PullRequestRepos() ([]string, error) {
	refs, err := s.strings(`SELECT ref FROM work_refs WHERE kind = 'pr' AND how <> 'judged'`)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range refs {
		if repo, _, ok := strings.Cut(r, "#"); ok && strings.Contains(repo, "/") {
			out = append(out, repo)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
