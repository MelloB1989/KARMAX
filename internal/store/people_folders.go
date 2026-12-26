package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SubjectPerson is the type of a person's rows in the subject tables: their
// id is a people row's. Other types of subject share the tables.
const SubjectPerson = "person"

// ErrSlugTaken: the slug is another person's folder.
var ErrSlugTaken = errors.New("that folder belongs to somebody else")

// indicScripts are the scripts that write vowels as marks on a consonant.
var indicScripts = []*unicode.RangeTable{unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya,
	unicode.Tamil, unicode.Telugu, unicode.Kannada, unicode.Malayalam, unicode.Sinhala}

// nuktaClass is the canonical combining class of the nuktas alone.
const nuktaClass = 7

// AliasKey folds a name for comparing: lower case, accents dropped, anything
// that is not a letter or digit a space, spaces collapsed. "Omar  Haddad",
// "omar-haddad" and "Ómar Haddad" fold alike; "Omar" and "Omar Haddad" do not.
// The vowel signs of an Indic script are no accents: they tell names apart, and
// stay. Its nukta, which many leave out, is dropped as an accent is.
// A change here changes the keys stored: see rekeyNames.
func AliasKey(name string) string {
	var b strings.Builder
	space, indic := false, false // indic: the last letter was of such a script
	for _, r := range norm.NFD.String(name) {
		switch {
		case indic && (r == '\u200c' || r == '\u200d'):
			continue // joiners only say how the letters are drawn
		case unicode.IsMark(r) && unicode.In(r, indicScripts...) && norm.NFD.PropertiesString(string(r)).CCC() != nuktaClass:
			if b.Len() > 0 && !space {
				b.WriteRune(r)
			}
			continue
		case unicode.Is(unicode.Mn, r):
			continue
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(unicode.ToLower(r))
			indic = unicode.In(r, indicScripts...)
		default:
			space, indic = true, false
		}
	}
	return b.String()
}

// OperatorSlug is the operator's slug among persons, whatever they are called.
// Nobody else is given it.
const OperatorSlug = "operator"

// PlainSlug is a name as a slug of a-z, 0-9 and hyphens, which is all GitLoom
// takes. A name with letters outside those keeps what it has of them and gets
// a short hash of the whole, always the same for one name; a plain slug stays
// as it is. Empty when the name has no letter or digit.
func PlainSlug(name string) string {
	key := AliasKey(name)
	plain := strings.Join(strings.FieldsFunc(key, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }), "-")
	if whole := strings.ReplaceAll(key, " ", "-"); plain == whole {
		return whole
	}
	sum := sha256.Sum256([]byte(key))
	if hash := hex.EncodeToString(sum[:4]); plain != "" {
		return plain + "-" + hash
	} else {
		return "n-" + hash
	}
}

// PersonSlug returns the folder a person has, if they have one.
func (s *Store) PersonSlug(id string) (string, bool, error) {
	return s.subjectSlug(SubjectPerson, id)
}

func (s *Store) subjectSlug(typ, id string) (string, bool, error) {
	if err := s.ensurePeople(); err != nil {
		return "", false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var slug string
	err := s.queryRow(`SELECT slug FROM subject_slugs WHERE type = ? AND id = ?`, typ, id).Scan(&slug)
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
	err := s.queryRow(`SELECT id FROM subject_slugs WHERE type = ? AND slug = ?`, SubjectPerson, slug).Scan(&id)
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
	return s.giveSlug(SubjectPerson, id, base)
}

// giveSlug gives a subject that has none the first free slug of base.
func (s *Store) giveSlug(typ, id, base string) (string, error) {
	defer s.subjectsChanged()
	name := base
	if base = PlainSlug(base); base == "" {
		return "", fmt.Errorf("no folder name in %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := 1; n < 1000; n++ {
		slug := base
		if n > 1 {
			slug = fmt.Sprintf("%s-%d", base, n)
		}
		if typ == SubjectPerson && slug == OperatorSlug {
			continue
		}
		var holder string
		err := s.queryRow(`SELECT id FROM subject_slugs WHERE type = ? AND slug = ?`, typ, slug).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := s.exec(`INSERT INTO subject_slugs (type, id, slug) VALUES (?, ?, ?)`, typ, id, slug); err != nil {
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
	if AliasKey(alias) == "" {
		return fmt.Errorf("no name in %q", alias)
	}
	if _, ok, err := s.GetPerson(id); err != nil {
		return err
	} else if !ok {
		return ErrNoPerson
	}
	return s.addAlias(SubjectPerson, id, alias)
}

func (s *Store) addAlias(typ, id, alias string) error {
	defer s.subjectsChanged()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO subject_aliases (type, id, alias_key, alias) VALUES (?, ?, ?, ?)
ON CONFLICT(type, alias_key, id) DO NOTHING`, typ, id, AliasKey(alias), strings.TrimSpace(alias))
	return err
}

// RemovePersonAlias takes a name away from a person, reporting whether they
// had it.
func (s *Store) RemovePersonAlias(id, alias string) (bool, error) {
	return s.removeAlias(SubjectPerson, id, alias)
}

func (s *Store) removeAlias(typ, id, alias string) (bool, error) {
	defer s.subjectsChanged()
	if err := s.ensurePeople(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`DELETE FROM subject_aliases WHERE type = ? AND id = ? AND alias_key = ?`, typ, id, AliasKey(alias))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PersonAliases returns the other names of a person, as given.
func (s *Store) PersonAliases(id string) ([]string, error) {
	return s.aliases(SubjectPerson, id)
}

func (s *Store) aliases(typ, id string) ([]string, error) {
	return s.strings(`SELECT alias FROM subject_aliases WHERE type = ? AND id = ? ORDER BY alias_key`, typ, id)
}

// PeopleByAlias returns everybody who goes by a name, as ids. More than one
// means the name tells nobody apart.
func (s *Store) PeopleByAlias(alias string) ([]string, error) {
	return s.byAlias(SubjectPerson, alias)
}

func (s *Store) byAlias(typ, alias string) ([]string, error) {
	key := AliasKey(alias)
	if key == "" {
		return nil, nil
	}
	return s.strings(`SELECT id FROM subject_aliases WHERE type = ? AND alias_key = ? ORDER BY id`, typ, key)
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

// UnresolvedName is a name memory was told about that is nobody's folder.
type UnresolvedName struct {
	Key, Name, LastPath string
	Seen                int
	LastAt              time.Time
}

// CountUnresolvedName records once more that a note named somebody memory
// could not tell, and where the note went instead.
func (s *Store) CountUnresolvedName(name, path string, at time.Time) error {
	return s.CountUnresolvedSubject(SubjectPerson, name, path, at)
}

// CountUnresolvedSubject records once more a name that is no known subject of
// a type, and where its note went.
func (s *Store) CountUnresolvedSubject(typ, name, path string, at time.Time) error {
	key := AliasKey(name)
	if key == "" {
		return nil
	}
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO subject_unresolved (type, name_key, name, seen, last_path, last_at) VALUES (?, ?, ?, 1, ?, ?)
ON CONFLICT(type, name_key) DO UPDATE SET seen = subject_unresolved.seen + 1, name = excluded.name, last_path = excluded.last_path, last_at = excluded.last_at`,
		typ, key, strings.TrimSpace(name), path, at.UTC())
	return err
}

// UnresolvedNames returns the names counted, most seen first.
func (s *Store) UnresolvedNames() ([]UnresolvedName, error) {
	return s.UnresolvedSubjects(SubjectPerson)
}

// UnresolvedSubjects returns the names counted for a type, most seen first.
func (s *Store) UnresolvedSubjects(typ string) ([]UnresolvedName, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT name_key, name, seen, last_path, last_at FROM subject_unresolved WHERE type = ? ORDER BY seen DESC, name_key`, typ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnresolvedName
	for rows.Next() {
		var u UnresolvedName
		if err := rows.Scan(&u.Key, &u.Name, &u.Seen, &u.LastPath, &u.LastAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ForgetUnresolvedName drops a name from the count, once it is decided.
func (s *Store) ForgetUnresolvedName(name string) error {
	return s.ForgetUnresolvedSubject(SubjectPerson, name)
}

// ForgetUnresolvedSubject drops a name from the count of a type.
func (s *Store) ForgetUnresolvedSubject(typ, name string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM subject_unresolved WHERE type = ? AND name_key = ?`, typ, AliasKey(name))
	return err
}

// PersonAliasKeys returns every alias as folded, with whose it is.
func (s *Store) PersonAliasKeys() (map[string][]string, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT alias_key, id FROM subject_aliases WHERE type = ? ORDER BY alias_key, id`, SubjectPerson)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var k, id string
		if err := rows.Scan(&k, &id); err != nil {
			return nil, err
		}
		out[k] = append(out[k], id)
	}
	return out, rows.Err()
}

// PeopleNames is every name of everybody in the directory of people: their
// display names and every alias, as given.
func (s *Store) PeopleNames() ([]string, error) {
	return s.strings(`SELECT name FROM people WHERE name != ''
UNION SELECT alias FROM subject_aliases WHERE type = ? ORDER BY 1`, SubjectPerson)
}

// AliasMemoryPath records that the document at from now lives at to.
func (s *Store) AliasMemoryPath(from, to string, at time.Time) error {
	if from == "" || to == "" || from == to {
		return fmt.Errorf("no move from %q to %q", from, to)
	}
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.exec(`INSERT INTO memory_path_aliases (old_path, new_path, moved_at) VALUES (?, ?, ?)
ON CONFLICT(old_path) DO UPDATE SET new_path = excluded.new_path, moved_at = excluded.moved_at`, from, to, at.UTC()); err != nil {
		return err
	}
	// A move back undoes the move.
	_, err := s.exec(`DELETE FROM memory_path_aliases WHERE old_path = ?`, to)
	return err
}

// MovedMemoryPath is where the document at path (or a section of it) is now:
// path itself when it was never moved.
func (s *Store) MovedMemoryPath(path string) (string, error) {
	if err := s.ensurePeople(); err != nil {
		return path, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var whole string
	if err := s.queryRow(`SELECT new_path FROM memory_path_aliases WHERE old_path = ?`, path).Scan(&whole); err == nil {
		return whole, nil // a section moved by itself
	} else if !errors.Is(err, sql.ErrNoRows) {
		return path, err
	}
	file, section, has := strings.Cut(path, "#")
	for range 32 { // a chain of moves, never a loop: a move back drops the alias
		var to string
		err := s.queryRow(`SELECT new_path FROM memory_path_aliases WHERE old_path = ?`, file).Scan(&to)
		if errors.Is(err, sql.ErrNoRows) {
			break
		} else if err != nil {
			return path, err
		}
		file = to
	}
	if has {
		return file + "#" + section, nil
	}
	return file, nil
}

// MemoryPathAliases returns every move, old path to new.
func (s *Store) MemoryPathAliases() (map[string]string, error) {
	if err := s.ensurePeople(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.memoryPathAliases()
}

// memoryPathAliases needs s.mu held, and the people tables made.
func (s *Store) memoryPathAliases() (map[string]string, error) {
	if _, ok := peopleReady.Load(s); !ok {
		return nil, nil // never made: nothing was moved
	}
	rows, err := s.query(`SELECT old_path, new_path FROM memory_path_aliases`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		out[from] = to
	}
	return out, rows.Err()
}

// followMove is where path is after the moves, a section staying a section.
func followMove(moved map[string]string, path string) string {
	file, section, has := strings.Cut(path, "#")
	for range len(moved) {
		to, ok := moved[file]
		if !ok {
			break
		}
		file = to
	}
	if has {
		return file + "#" + section
	}
	return file
}

// MoveState is how far one line of a plan of moves has gone.
func (s *Store) MoveState(plan string, line int) (string, error) {
	if err := s.ensurePeople(); err != nil {
		return "", err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var state string
	err := s.queryRow(`SELECT state FROM memory_moves WHERE plan = ? AND line = ?`, plan, line).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return state, err
}

// SetMoveState records how far one line of a plan of moves has gone.
func (s *Store) SetMoveState(plan string, line int, state string, at time.Time) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT INTO memory_moves (plan, line, state, moved_at) VALUES (?, ?, ?, ?)
ON CONFLICT(plan, line) DO UPDATE SET state = excluded.state, moved_at = excluded.moved_at`, plan, line, state, at.UTC())
	return err
}

// DropMemoryPathAlias has a path read itself again: a move back to it, or an
// undo.
func (s *Store) DropMemoryPathAlias(path string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM memory_path_aliases WHERE old_path = ?`, path)
	return err
}
