package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"go.uber.org/zap"
	"golang.org/x/text/unicode/norm"
)

// AliasKey as 65325cac has it: what the binary before this one asks with.
func r12OldKey(name string) string {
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

func r12StaleDB(t *testing.T, stale bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.db")
	s, err := New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	p := newPerson(t, s, "Meena Rao", "colleague")
	if err := s.AddPersonAlias(p.ID, "मीना"); err != nil {
		t.Fatal(err)
	}
	if stale {
		if _, err := s.DB().Exec(`UPDATE subject_aliases SET alias_key = ?`, r12OldKey("मीना")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// The commands that open the database read only (people preview, people move
// without --apply) must still read people when a stored key is an old one.
func TestR12AReadOnlyStoreWithAnOldKeyStillReadsPeople(t *testing.T) {
	for _, stale := range []bool{false, true} {
		s, err := OpenReadOnly(r12StaleDB(t, stale), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		all, err := s.ListPeople()
		if err != nil || len(all) != 1 {
			t.Errorf("old key %v: %d people, %v", stale, len(all), err)
		}
		s.Close()
	}
}

// A second name whose old key was the first one's was never stored, but was
// found by it. After the rekey it is not.
func TestR12ANameTheOldKeyFoundIsStillFound(t *testing.T) {
	s := newTestStore(t)
	p := newPerson(t, s, "Meena Rao", "colleague")
	a, b := "मीना", "मीनू"
	t.Logf("old keys %q %q, new keys %q %q", r12OldKey(a), r12OldKey(b), AliasKey(a), AliasKey(b))
	if r12OldKey(a) != r12OldKey(b) {
		t.Skip("not one old key")
	}
	if _, err := s.PersonAliases(p.ID); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{a, b} { // as the old AddPersonAlias wrote them
		if _, err := s.DB().Exec(`INSERT INTO subject_aliases (type, id, alias_key, alias) VALUES ('person', ?, ?, ?) ON CONFLICT(type, alias_key, id) DO NOTHING`, p.ID, r12OldKey(n), n); err != nil {
			t.Fatal(err)
		}
	}
	peopleReady.Delete(s)
	for _, n := range []string{a, b} {
		if ids, err := s.PeopleByAlias(n); err != nil || len(ids) != 1 {
			t.Errorf("%q: %v %v", n, ids, err)
		}
	}
}

// Two usual spellings of one name.
func TestR12UsualSpellingsOfOneName(t *testing.T) {
	for _, c := range [][3]string{
		{"chandrabindu and anusvara", "आँचल", "आंचल"},
		{"nukta", "फ़राज़", "फराज"},
		{"chillu: one letter, or with a joiner", "മോഹൻ", "മോഹന്\u200d"},
		{"anusvara and the nasal", "नंदिनी", "नन्दिनी"},
		{"joiner", "ಶ್ರೀ\u200cನಿಧಿ", "ಶ್ರೀನಿಧಿ"},
	} {
		t.Logf("%s: one key before %v, now %v", c[0], r12OldKey(c[1]) == r12OldKey(c[2]), AliasKey(c[1]) == AliasKey(c[2]))
		if r12OldKey(c[1]) == r12OldKey(c[2]) && AliasKey(c[1]) != AliasKey(c[2]) {
			t.Errorf("%s: one name before, two now", c[0])
		}
	}
	for _, c := range [][3]string{{"Thai", "กิ", "กุ"}, {"Khmer", "គិ", "គុ"}, {"Burmese", "မိ", "မု"}} {
		t.Logf("%s vowel signs tell names apart: %v", c[0], AliasKey(c[1]) != AliasKey(c[2]))
	}
}

// The binary before this one, put back: what it finds of a rekeyed table, and
// what this one makes of what it wrote.
func TestR12TheOldBinaryPutBack(t *testing.T) {
	s := newTestStore(t)
	p := newPerson(t, s, "Meena Rao", "colleague")
	for _, a := range []string{"मीना", "MR"} {
		if err := s.AddPersonAlias(p.ID, a); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"मीना", "MR"} {
		var n int
		if err := s.DB().QueryRow(`SELECT COUNT(*) FROM subject_aliases WHERE type='person' AND alias_key = ?`, r12OldKey(a)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		t.Logf("%q found by the old key: %v", a, n > 0)
	}
	// It adds the name again and counts an unresolved one.
	if _, err := s.DB().Exec(`INSERT INTO subject_aliases (type, id, alias_key, alias) VALUES ('person', ?, ?, 'मीना')`, p.ID, r12OldKey("मीना")); err != nil {
		t.Fatal(err)
	}
	if err := s.CountUnresolvedName("मोना", "a.md", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`INSERT INTO subject_unresolved (type, name_key, name, seen, last_path, last_at) VALUES ('person', ?, 'मोना', 7, 'b.md', ?)`, r12OldKey("मोना"), time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	peopleReady.Delete(s)
	as, err := s.PersonAliases(p.ID)
	if err != nil || len(as) != 2 {
		t.Errorf("aliases %d %v", len(as), err)
	}
	un, err := s.UnresolvedNames()
	if err != nil || len(un) != 1 {
		t.Fatalf("%+v %v", un, err)
	}
	t.Logf("seen after 1 and 7: %d", un[0].Seen)
}

// Two unresolved rows that become one keep every sighting, and the last place.
func TestSightingsAddUpWhenRowsMerge(t *testing.T) {
	s := newTestStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := s.CountUnresolvedName("आंचल", "a.md", at); err != nil {
		t.Fatal(err)
	}
	for i, r := range []struct {
		key, name, path string
		seen            int
	}{{"old one", "आँचल", "b.md", 7}, {"old two", "आँचल", "c.md", 3}} {
		if _, err := s.DB().Exec(`INSERT INTO subject_unresolved (type, name_key, name, seen, last_path, last_at) VALUES ('person', ?, ?, ?, ?, ?)`,
			r.key, r.name, r.seen, r.path, at.Add(time.Duration(1-2*i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	peopleReady.Delete(s)
	got, err := s.UnresolvedNames()
	if err != nil || len(got) != 1 || got[0].Seen != 11 || got[0].LastPath != "b.md" || got[0].Key != AliasKey("आंचल") || !got[0].LastAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("%+v %v", got, err)
	}
}

// A name that is stored under an old key is found by it when read only.
func TestAReadOnlyStoreFindsNamesByOldKeys(t *testing.T) {
	for _, stale := range []bool{false, true} {
		s, err := OpenReadOnly(r12StaleDB(t, stale), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		if ids, err := s.byAlias(SubjectPerson, "मीना"); err != nil || len(ids) != 1 {
			t.Errorf("old key %v: %v %v", stale, ids, err)
		}
		if keys, err := s.PersonAliasKeys(); err != nil || len(keys[AliasKey("मीना")]) != 1 {
			t.Errorf("old key %v: %v %v", stale, keys, err)
		}
		s.Close()
	}
}

// A similar name finds the one person it can be, and nobody once it is
// somebody's own or two people's; and it names no subject.
func TestASimilarNameNeverTakesAnothersPlace(t *testing.T) {
	s := newTestStore(t)
	meena := newPerson(t, s, "Meena Rao", "colleague")
	if err := s.AddPersonAlias(meena.ID, "मीना"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.PeopleByAlias("मोना"); len(ids) != 1 {
		t.Errorf("%v", ids)
	}
	if ids, _ := s.byAlias(SubjectPerson, "मोना"); len(ids) != 0 {
		t.Errorf("a key folds two names: %v", ids)
	}
	mona := newPerson(t, s, "मोना", "colleague") // a full name, and no alias
	if ids, _ := s.PeopleByAlias("मोना"); len(ids) != 0 {
		t.Errorf("Mona is %v", ids)
	}
	if ids, _ := s.PeopleByAlias("मीनू"); len(ids) != 0 {
		t.Errorf("a similar name of two is %v", ids)
	}
	if err := s.AddPersonAlias(mona.ID, "मोना"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.PeopleByAlias("मोना"); len(ids) != 1 || ids[0] != mona.ID {
		t.Errorf("Mona is %v", ids)
	}
	if AliasKey("চাঁদ") == AliasKey("চাংদ") {
		t.Error("two sounds of Bengali fold together")
	}
}

func TestUnresolvedNamesHaveALimit(t *testing.T) {
	s := newTestStore(t)
	s.unresolvedLimit = 3
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	count := func(typ, name string) {
		t.Helper()
		at = at.Add(time.Minute)
		if err := s.CountUnresolvedSubject(typ, name, "x.md", at); err != nil {
			t.Fatal(err)
		}
	}
	has := func(want ...string) {
		t.Helper()
		var got []string
		for _, typ := range []string{SubjectPerson, SubjectTopic} {
			rows, err := s.UnresolvedSubjects(typ)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				got = append(got, r.Name)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("kept %v, want %v", got, want)
		}
	}
	count(SubjectPerson, "A")
	count(SubjectPerson, "A") // twice: stays although the oldest
	count(SubjectTopic, "B")
	count(SubjectPerson, "C")
	has("A", "B", "C")
	count(SubjectPerson, "D")
	has("A", "C", "D")
	count(SubjectPerson, "C")
	count(SubjectPerson, "D")
	count(SubjectTopic, "E") // all others twice: the new one still gets in
	has("C", "D", "E")
}
