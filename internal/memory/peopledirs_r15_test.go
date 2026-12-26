package memory

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Somebody known shares the operator's first name. Whom does a note tagged with
// that name go to, by how they are in the directory and where it was said?
func TestR15SomebodyKnownHasTheOperatorsFirstName(t *testing.T) {
	const baker, omar, zed, group = "baker@s.whatsapp.net", "omar@s.whatsapp.net", "zed@s.whatsapp.net", "1@g.us"
	from := func(chat, writer string, op, several bool) Source {
		s := ChatSource("whatsapp", "", chat, "", "", time.Now())
		s.Writer, s.WriterOperator, s.Group = writer, op, several
		return s
	}
	for _, dir := range []string{"Quinn Baker", "Quinn Baker, alias Quinn", "Quinn"} {
		for _, listed := range []bool{false, true} { // the operator is in the directory too
			for _, c := range []struct {
				where string
				src   Source
			}{
				{"in Baker's chat, Baker wrote", from(baker, baker, false, false)},
				{"in Baker's chat, the operator alone wrote", from(baker, "", true, false)},
				{"in Omar's chat, Omar wrote", from(omar, omar, false, false)},
				{"in a stranger's chat, they wrote", from(zed, zed, false, false)},
				{"in a group, others wrote", from(group, "", false, true)},
				{"in a group, the operator alone wrote", from(group, "", true, true)},
				{"KARMAX's own note", Internal("t")},
			} {
				r := newPeopleRig(t, PeopleDirsOn)
				name, alias, _ := strings.Cut(dir, ", alias ")
				r.person("baker", name, nil, "whatsapp:"+baker)
				if alias != "" {
					r.alias("baker", alias)
				}
				r.person("omar", "Omar Haddad", nil, "whatsapp:"+omar)
				if listed {
					if _, err := r.db.CreatePerson(store.Person{Name: "Quinn Harper", Role: "operator"}); err != nil {
						t.Fatal(err)
					}
				}
				reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}, Operator: []string{"Quinn", "Quinn Harper"}}
				r.f.UseSubjects(reg)
				for _, tag := range []string{"Quinn", "Quinn Harper"} {
					e := MemoryEntry{Content: tag + " is moving to Delhi in May.", Category: "relationship", Tags: []string{tag, "whatsapp"}, Source: c.src}
					person, ok := reg.Person(e, tag)
					if !ok {
						person = "-"
					}
					placed, folder := e, "-"
					if got := r.m.peopleDirs().place(&placed); len(got) > 0 {
						folder = got[0].Slug
					}
					flag := ""
					if folder != "-" && folder != person {
						flag = "  <- differ"
					}
					t.Logf("%-25s listed=%-5v %-42s %-12s register %-12s folder %s%s", dir, listed, c.where, tag, person, folder, flag)
				}
			}
		}
	}
}

// With one-word operator's name, a note about the operator out of the chat of
// somebody known with that first name must not go to that person's folder.
func TestR15TheOperatorsNoteIsNotFiledWithTheirNamesake(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("baker", "Quinn Baker", nil, "whatsapp:baker@s.whatsapp.net")
	r.f.UseSubjects(&StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}, Operator: []string{"Quinn"}})
	e := MemoryEntry{Content: "Quinn Baker asked Quinn to send the invoice by Friday; Quinn agreed.", Category: "relationship", Tags: []string{"Quinn", "whatsapp"},
		Source: ChatSource("whatsapp", "", "baker@s.whatsapp.net", "", "", time.Now())}
	e.Source.WriterOperator = true
	if got := r.save(e); strings.HasPrefix(got, "facts/people/quinn-baker/") {
		t.Errorf("what the operator agreed to went to %s", got)
	}
}

// place and the register name the same person, or both nobody, in every case of
// the table above, by the operator's names and by the namesake's own, for a note
// that is filed with a person and one that is only linked. The one difference
// left is the operator, whom the register names and who has no folder.
func TestR15TheFolderAndTheRegisterNameTheSamePerson(t *testing.T) {
	const baker, omar, zed, group = "baker@s.whatsapp.net", "omar@s.whatsapp.net", "zed@s.whatsapp.net", "1@g.us"
	from := func(chat, writer string, op, several bool) Source {
		s := ChatSource("whatsapp", "", chat, "", "", time.Now())
		s.Writer, s.WriterOperator, s.Group = writer, op, several
		return s
	}
	sources := map[string]Source{
		"in Baker's chat, Baker wrote":              from(baker, baker, false, false),
		"in Baker's chat, the operator alone wrote": from(baker, "", true, false),
		"in Omar's chat, Omar wrote":                from(omar, omar, false, false),
		"in a stranger's chat, they wrote":          from(zed, zed, false, false),
		"in a group, others wrote":                  from(group, "", false, true),
		"in a group, the operator alone wrote":      from(group, "", true, true),
		"KARMAX's own note":                         Internal("t"),
	}
	filed := 0
	for _, dir := range []string{"Quinn Baker", "Quinn Baker, alias Quinn", "Quinn"} {
		for _, listed := range []bool{false, true} {
			for _, names := range [][]string{{"Quinn"}, {"Quinn", "Quinn Harper"}} {
				r := newPeopleRig(t, PeopleDirsOn)
				name, alias, _ := strings.Cut(dir, ", alias ")
				r.person("baker", name, nil, "whatsapp:"+baker)
				if alias != "" {
					r.alias("baker", alias)
				}
				r.person("omar", "Omar Haddad", nil, "whatsapp:"+omar)
				if listed {
					if _, err := r.db.CreatePerson(store.Person{Name: "Quinn Harper", Role: "operator"}); err != nil {
						t.Fatal(err)
					}
				}
				reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}, Operator: names}
				r.f.UseSubjects(reg)
				for where, src := range sources {
					for _, tag := range []string{"Quinn", "Quinn bhai", "Quinn Harper", "Quinn Baker", "Omar Haddad"} {
						for _, cat := range []string{"relationship", "context", "project"} {
							e := MemoryEntry{Content: tag + " is moving to Delhi in May.", Category: cat, Tags: []string{tag, "whatsapp"}, Source: src}
							person, ok := reg.Person(e, tag)
							if !ok || person == store.OperatorSlug {
								person = ""
							}
							folder, placed := "", e
							if got := r.m.peopleDirs().place(&placed); len(got) > 0 {
								folder = got[0].Slug
							}
							at := strings.Join([]string{dir, where, tag, cat}, " / ")
							if folder != person {
								t.Errorf("%s (listed %v, operator %q): folder %q, register %q", at, listed, names, folder, person)
							}
							if strings.HasPrefix(tag, "Quinn") && tag != "Quinn Baker" && tag != "Quinn Harper" && folder != "" {
								t.Errorf("%s: the operator's name went to %q", at, folder)
							}
							if tag == "Quinn Baker" && name == tag {
								if folder != "quinn-baker" {
									t.Errorf("%s: the namesake's full name went to %q", at, folder)
								}
								filed++
							}
						}
					}
				}
			}
		}
	}
	if filed == 0 {
		t.Error("the namesake's full name was never tried")
	}
}
