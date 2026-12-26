package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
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

// anusvaraFor is the anusvara of a script in which it is written for the
// chandrabindu (and in Gurmukhi the tippi) too, a matter of spelling. In others, as
// Bengali, the two are different sounds, and may tell names apart.
var anusvaraFor = map[rune]rune{
	'\u0901': '\u0902', // Devanagari
	'\u0a01': '\u0a02', // Gurmukhi
	'\u0a70': '\u0a02',
	'\u0a81': '\u0a82', // Gujarati
}

// nuktaClass is the canonical combining class of the nuktas alone.
const nuktaClass = 7

// ErrNoFolderName: nothing in a name can name a folder.
var ErrNoFolderName = errors.New("no folder name in that name")

// AliasKey folds a name for comparing: lower case, accents dropped, anything
// that is not a letter or digit a space, spaces collapsed. "Omar  Haddad",
// "omar-haddad" and "Ómar Haddad" fold alike; "Omar" and "Omar Haddad" do not.
// The vowel signs of an Indic script are no accents: they tell names apart, and
// stay. Its nukta, which many leave out, is dropped as an accent is, and a
// chandrabindu is the anusvara many write for it (anusvaraFor).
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
				if to, ok := anusvaraFor[r]; ok {
					r = to
				}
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
	var hash [8]byte // in letters: digits would read as a phone number (HoldsNumber)
	for i := range hash {
		hash[i] = 'a' + sum[i/2]>>(4*(i%2))&15
	}
	if plain == "" {
		plain = "n"
	}
	return plain + "-" + string(hash[:])
}

// HoldsNumber reports a run of seven digits or more, as a phone number and most
// chat ids are written, with or without spaces and hyphens between them.
func HoldsNumber(name string) bool {
	n := 0
	for _, r := range name {
		switch {
		case unicode.IsDigit(r):
			if n++; n >= 7 {
				return true
			}
		case r != ' ' && r != '-':
			n = 0
		}
	}
	return false
}

// slugCount is the number GivePersonSlug adds to a name somebody else holds.
var slugCount = regexp.MustCompile(`-\d+$`)

// folderName is a name as a folder's: empty for a phone number or a chat id,
// which no folder is named by.
func folderName(name string, handles []PersonHandle) string {
	key := AliasKey(name)
	if strings.Contains(name, "@") || HoldsNumber(key) {
		return ""
	}
	slug := strings.ReplaceAll(key, " ", "-") // as handles fold, before it is made plain
	for _, h := range handles {
		id := strings.ReplaceAll(AliasKey(h.ID), " ", "-")
		if strings.IndexFunc(id, unicode.IsDigit) >= 0 && (slug == id || slugCount.ReplaceAllString(slug, "") == id) {
			return ""
		}
	}
	return PlainSlug(name)
}

// PersonSlug returns the folder a person has, if they have one. One named by
// a phone number or a chat id, as folders once were for a person without a
// name, is none.
func (s *Store) PersonSlug(id string) (string, bool, error) {
	slug, ok, err := s.subjectSlug(SubjectPerson, id)
	if err != nil || !ok {
		return "", false, err
	}
	handles, err := s.PersonHandles(id)
	if err != nil {
		return "", false, err
	}
	if folderName(slug, handles) == "" {
		return "", false, nil
	}
	return slug, true, nil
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
// becomes base-2, base-3 and so on. A phone number or a chat id names no
// folder: ErrNoFolderName.
func (s *Store) GivePersonSlug(id, base string) (string, error) {
	return s.personSlugFrom(id, base, true)
}

// WouldPersonSlug is the folder GivePersonSlug would give, and stores nothing.
func (s *Store) WouldPersonSlug(id, base string) (string, error) {
	return s.personSlugFrom(id, base, false)
}

func (s *Store) personSlugFrom(id, base string, give bool) (string, error) {
	if slug, ok, err := s.PersonSlug(id); err != nil || ok {
		return slug, err
	}
	if _, ok, err := s.GetPerson(id); err != nil {
		return "", err
	} else if !ok {
		return "", ErrNoPerson
	}
	handles, err := s.PersonHandles(id)
	if err != nil {
		return "", err
	}
	return s.slugFrom(SubjectPerson, id, folderName(base, handles), give)
}

// slugFrom is the first free slug of base for a subject that has none, stored
// as theirs when give is set.
func (s *Store) slugFrom(typ, id, base string, give bool) (slug string, err error) {
	if give {
		defer s.subjectsChanged()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if slug, err = slugIn(tx, typ, id, base, give); err != nil || !give {
		return slug, err
	}
	return slug, tx.Commit()
}

func slugIn(tx workQuerier, typ, id, base string, give bool) (string, error) {
	if base = PlainSlug(base); base == "" {
		return "", ErrNoFolderName
	}
	insert := `INSERT INTO subject_slugs (type, id, slug) VALUES (?, ?, ?)`
	if typ == SubjectPerson { // a row they have is one PersonSlug does not count
		insert += ` ON CONFLICT(type, id) DO UPDATE SET slug = excluded.slug`
	}
	for n := 1; n < 1000; n++ {
		slug := base
		if n > 1 {
			slug = fmt.Sprintf("%s-%d", base, n)
		}
		if typ == SubjectPerson && slug == OperatorSlug {
			continue
		}
		var holder string
		err := tx.QueryRow(`SELECT id FROM subject_slugs WHERE type = ? AND slug = ?`, typ, slug).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) {
			if !give {
				return slug, nil
			}
			if _, err := tx.Exec(insert, typ, id, slug); err != nil {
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

const insertAlias = `INSERT INTO subject_aliases (type, id, alias_key, alias) VALUES (?, ?, ?, ?)
ON CONFLICT(type, alias_key, id) DO NOTHING`

func (s *Store) addAlias(typ, id, alias string) error {
	defer s.subjectsChanged()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(insertAlias, typ, id, AliasKey(alias), strings.TrimSpace(alias))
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
// means the name tells nobody apart. A name nobody has is that of the one
// person with a similar name, if there is one (PersonBySimilarName).
func (s *Store) PeopleByAlias(alias string) ([]string, error) {
	ids, err := s.byAlias(SubjectPerson, alias)
	if err != nil || len(ids) > 0 {
		return ids, err
	}
	if id, ok, err := s.PersonBySimilarName(alias); err != nil || !ok {
		return nil, err
	} else {
		return []string{id}, nil
	}
}

// PersonBySimilarName is the one person with another name that is a name but
// for the vowel signs, as names were compared before AliasKey kept those.
// Nobody, when anybody has the name itself or two people have such a one. It is
// for who looks a person up and sees whom they got: it may well be somebody
// else, so nothing is to be filed by it.
func (s *Store) PersonBySimilarName(name string) (id string, ok bool, err error) {
	ids, err := s.PeopleBySimilarName(name)
	if err != nil || len(ids) != 1 {
		return "", false, err
	}
	return ids[0], true, nil
}

// PeopleBySimilarName is everybody with such a name, nobody when anybody has
// the name itself.
func (s *Store) PeopleBySimilarName(name string) (ids []string, err error) {
	key := AliasKey(name)
	if key == "" {
		return nil, nil
	}
	names, err := s.PersonAliasKeys()
	if err != nil {
		return nil, err
	}
	people, err := s.ListPeople()
	if err != nil {
		return nil, err
	}
	for _, p := range people {
		k := AliasKey(p.Name)
		names[k] = append(names[k], p.ID)
	}
	if len(names[key]) > 0 {
		return nil, nil
	}
	for k, of := range names {
		if k == "" || withoutSigns(k) != withoutSigns(key) {
			continue
		}
		ids = append(ids, of...)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// withoutSigns is a folded name as AliasKey folded it before it kept the vowel
// signs of Indic scripts.
func withoutSigns(key string) string {
	key = strings.Map(func(r rune) rune {
		switch {
		case unicode.Is(unicode.Mn, r):
			return -1
		case unicode.IsMark(r):
			return ' '
		}
		return r
	}, key)
	return strings.Join(strings.Fields(key), " ")
}

func (s *Store) byAlias(typ, alias string) ([]string, error) {
	key := AliasKey(alias)
	if key == "" {
		return nil, nil
	}
	if s.readOnly { // rekeyNames has not been here: the names say what the keys may not
		if err := s.ensurePeople(); err != nil {
			return nil, err
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		var ids []string
		err := s.eachRow(`SELECT type, id, alias FROM subject_aliases ORDER BY id`, func(t, id, name string) {
			if t == typ && AliasKey(name) == key && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		})
		return ids, err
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

// unresolvedLimit is how many unresolved names are kept, of all types.
const unresolvedLimit = 5000

// CountUnresolvedSubject records once more a name that is no known subject of
// a type, and where its note went. Beyond the limit the names seen once go
// first, the oldest before the others.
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
	if err != nil {
		return err
	}
	return s.trimUnresolved(typ, key)
}

// trimUnresolved drops what is over the limit, but never the row just counted:
// with the table full of names seen twice, a new one could never be. The caller
// holds s.mu.
func (s *Store) trimUnresolved(typ, key string) error {
	limit := unresolvedLimit
	if s.unresolvedLimit > 0 {
		limit = s.unresolvedLimit
	}
	var n int
	if err := s.queryRow(`SELECT COUNT(*) FROM subject_unresolved`).Scan(&n); err != nil || n <= limit {
		return err
	}
	var drop [][2]string
	err := s.eachRow(`SELECT type, name_key, '' FROM subject_unresolved ORDER BY CASE WHEN seen > 1 THEN 1 ELSE 0 END, last_at, type, name_key`,
		func(t, k, _ string) {
			if len(drop) < n-limit && (t != typ || k != key) {
				drop = append(drop, [2]string{t, k})
			}
		})
	if err != nil {
		return err
	}
	for _, d := range drop {
		if _, err := s.exec(`DELETE FROM subject_unresolved WHERE type = ? AND name_key = ?`, d[0], d[1]); err != nil {
			return err
		}
	}
	return nil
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
	rows, err := s.query(`SELECT alias_key, id, alias FROM subject_aliases WHERE type = ? ORDER BY alias_key, id`, SubjectPerson)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var k, id, name string
		if err := rows.Scan(&k, &id, &name); err != nil {
			return nil, err
		}
		if now := AliasKey(name); s.readOnly && now != "" {
			k = now // as rekeyNames would have it
		}
		if !slices.Contains(out[k], id) {
			out[k] = append(out[k], id)
		}
	}
	return out, rows.Err()
}

// PeopleNames is every name of everybody in the directory of people but the
// operator: their display names and every alias, as given.
func (s *Store) PeopleNames() ([]string, error) {
	return s.strings(`SELECT name FROM people WHERE name != '' AND role != 'operator'
UNION SELECT alias FROM subject_aliases WHERE type = ? AND id NOT IN (SELECT id FROM people WHERE role = 'operator') ORDER BY 1`, SubjectPerson)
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

// RecordMovedFacts keeps which facts, by hash, move from an old path to a new
// one: what the old path stands for once it is an alias.
func (s *Store) RecordMovedFacts(from, to string, facts []string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	return s.inTx(func(q workQuerier) error {
		for _, f := range facts {
			if _, err := q.Exec(`INSERT INTO memory_moved_facts (old_path, fact, new_path) VALUES (?, ?, ?)
ON CONFLICT(old_path, fact) DO UPDATE SET new_path = excluded.new_path`, from, f, to); err != nil {
				return err
			}
		}
		return nil
	})
}

// MovedFacts are the facts, by hash, that an old path (a document's, or a
// section's) stands for after its move: a section of a document moved whole
// stands for no more than the document does.
func (s *Store) MovedFacts(path string) (map[string]bool, error) {
	file, _, _ := strings.Cut(path, "#")
	out := map[string]bool{}
	for _, at := range []string{path, file} {
		got, err := s.strings(`SELECT fact FROM memory_moved_facts WHERE old_path = ?`, at)
		if err != nil {
			return nil, err
		}
		for _, f := range got {
			out[f] = true
		}
		if len(out) > 0 {
			break
		}
	}
	return out, nil
}

// FollowMovedFacts has the old paths that stood for a fact of a document
// stand for what took its place there.
func (s *Store) FollowMovedFacts(path string, was, now []string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	return s.inTx(func(q workQuerier) error {
		for _, w := range was {
			for _, n := range now {
				if _, err := q.Exec(`INSERT INTO memory_moved_facts (old_path, fact, new_path)
SELECT old_path, ?, new_path FROM memory_moved_facts WHERE new_path = ? AND fact = ?
ON CONFLICT(old_path, fact) DO NOTHING`, n, path, w); err != nil {
					return err
				}
			}
		}
		return nil
	})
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
	if err := s.queryRow(`SELECT new_path FROM memory_path_aliases WHERE old_path = ?`, path).Scan(&whole); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return path, err
	}
	file, section, has := strings.Cut(path, "#")
	if whole != "" { // a section moved by itself, to a document that may have moved since
		file, has = whole, false
	}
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

// MoveKey is the plan to keep a line's state under (see SetMoveState): the
// plan's id, after which document moves where and which part of it, so that
// ForgetMoves and MoveBegun find it in any plan.
func MoveKey(plan, from, to, part string) string {
	return movePair(from, to) + shortSum(part) + ":" + plan
}

func movePair(from, to string) string { return shortSum(from+"\x00"+to) + ":" }

func shortSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// ForgetMoves forgets how far every move from one document to another has gone,
// in any plan (kept under its MoveKey), as a move back makes them moves to do
// again.
func (s *Store) ForgetMoves(from, to string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pair := movePair(from, to)
	_, err := s.exec(`DELETE FROM memory_moves WHERE substr(plan, 1, length(?)) = ?`, pair, pair)
	return err
}

// MoveBegun reports a move of this part that some plan began or did, since it
// was last undone.
func (s *Store) MoveBegun(from, to, part string) (bool, error) {
	n, err := s.countMoves(MoveKey("", from, to, part), "")
	return n > 0, err
}

// MovesOpen reports a move from one document to another that was begun and is
// not in the state done.
func (s *Store) MovesOpen(from, to, done string) (bool, error) {
	n, err := s.countMoves(movePair(from, to), done)
	return n > 0, err
}

func (s *Store) countMoves(prefix, but string) (n int, err error) {
	if err := s.ensurePeople(); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	err = s.queryRow(`SELECT COUNT(*) FROM memory_moves WHERE substr(plan, 1, length(?)) = ? AND state <> ?`, prefix, prefix, but).Scan(&n)
	return n, err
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

// DropMemoryPathAlias has a path, and every section of it, read itself again:
// a move back to it, or an undo. An undo of only some facts (by hash) leaves
// the sections that stand for others as they are.
func (s *Store) DropMemoryPathAlias(path string, facts ...string) error {
	if err := s.ensurePeople(); err != nil {
		return err
	}
	const section = `substr(old_path, 1, length(?) + 1) = ? || '#'`
	return s.inTx(func(q workQuerier) error {
		for _, table := range []string{"memory_path_aliases", "memory_moved_facts"} {
			if _, err := q.Exec(`DELETE FROM `+table+` WHERE old_path = ?`, path); err != nil {
				return err
			}
			if len(facts) > 0 {
				continue
			}
			if _, err := q.Exec(`DELETE FROM `+table+` WHERE `+section, path, path); err != nil {
				return err
			}
		}
		for _, f := range facts {
			if _, err := q.Exec(`DELETE FROM memory_moved_facts WHERE fact = ? AND `+section, f, path, path); err != nil {
				return err
			}
		}
		if len(facts) == 0 {
			return nil
		}
		_, err := q.Exec(`DELETE FROM memory_path_aliases WHERE `+section+`
AND NOT EXISTS (SELECT 1 FROM memory_moved_facts m WHERE m.old_path = memory_path_aliases.old_path)`, path, path)
		return err
	})
}
