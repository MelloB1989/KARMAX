package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// ErrSlugTaken: the slug is another person's folder.
var ErrSlugTaken = errors.New("that folder belongs to somebody else")

// AliasKey folds a name for comparing: lower case, accents dropped, anything
// that is not a letter or digit a space, spaces collapsed. "Omar  Haddad",
// "omar-haddad" and "Ómar Haddad" fold alike; "Omar" and "Omar Haddad" do not.
func AliasKey(name string) string {
	var b strings.Builder
	space := false
	for _, r := range norm.NFD.String(name) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(unicode.ToLower(r))
		default:
			space = true
		}
	}
	return b.String()
}

// PersonSlug returns the folder a person has, if they have one.
func (s *Store) PersonSlug(id string) (string, bool, error) {
	if err := s.ensurePeople(); err != nil {
		return "", false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var slug string
	err := s.queryRow(`SELECT slug FROM person_slugs WHERE person_id = ?`, id).Scan(&slug)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return slug, err == nil, err
}

// PersonBySlug returns whose folder a slug is.
func (s *Store) PersonBySlug(slug string) (Person, bool, error) {
	if err := s.ensurePeople(); err != nil {
		return Person{}, false, err
	}
	s.mu.RLock()
	var id string
	err := s.queryRow(`SELECT person_id FROM person_slugs WHERE slug = ?`, slug).Scan(&id)
	s.mu.RUnlock()
	if errors.Is(err, sql.ErrNoRows) {
		return Person{}, false, nil
	} else if err != nil {
		return Person{}, false, err
	}
	return s.GetPerson(id)
}

// GivePersonSlug gives a person a folder named from base, or returns the one
// they have: a slug, once given, never changes. A base somebody else holds
// becomes base-2, base-3 and so on.
func (s *Store) GivePersonSlug(id, base string) (string, error) {
	if slug, ok, err := s.PersonSlug(id); err != nil || ok {
		return slug, err
	}
	if _, ok, err := s.GetPerson(id); err != nil {
		return "", err
	} else if !ok {
		return "", ErrNoPerson
	}
	name := base
	if base = strings.ReplaceAll(AliasKey(base), " ", "-"); base == "" {
		return "", fmt.Errorf("no folder name in %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := 1; n < 1000; n++ {
		slug := base
		if n > 1 {
			slug = fmt.Sprintf("%s-%d", base, n)
		}
		var holder string
		err := s.queryRow(`SELECT person_id FROM person_slugs WHERE slug = ?`, slug).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := s.exec(`INSERT INTO person_slugs (person_id, slug) VALUES (?, ?)`, id, slug); err != nil {
				return "", err
			}
			return slug, nil
		} else if err != nil {
			return "", err
		}
		if holder == id {
			return slug, nil
		}
	}
	return "", ErrSlugTaken
}

// AddPersonAlias records another name a person goes by.
func (s *Store) AddPersonAlias(id, alias string) error {
	key := AliasKey(alias)
	if key == "" {
		return fmt.Errorf("no name in %q", alias)
	}
	if _, ok, err := s.GetPerson(id); err != nil {
		return err
	} else if !ok {
		return ErrNoPerson
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO person_aliases (person_id, alias_key, alias) VALUES (?, ?, ?)
ON CONFLICT(alias_key, person_id) DO NOTHING`, id, key, strings.TrimSpace(alias))
	return err
}

// RemovePersonAlias takes a name away from a person, reporting whether they
// had it.
func (s *Store) RemovePersonAlias(id, alias string) (bool, error) {
	if err := s.ensurePeople(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`DELETE FROM person_aliases WHERE person_id = ? AND alias_key = ?`, id, AliasKey(alias))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PersonAliases returns the other names of a person, as given.
func (s *Store) PersonAliases(id string) ([]string, error) {
	return s.strings(`SELECT alias FROM person_aliases WHERE person_id = ? ORDER BY alias_key`, id)
}

// PeopleByAlias returns everybody who goes by a name, as ids. More than one
// means the name tells nobody apart.
func (s *Store) PeopleByAlias(alias string) ([]string, error) {
	key := AliasKey(alias)
	if key == "" {
		return nil, nil
	}
	return s.strings(`SELECT person_id FROM person_aliases WHERE alias_key = ? ORDER BY person_id`, key)
}

func (s *Store) strings(q string, args ...any) ([]string, error) {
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
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
