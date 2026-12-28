package memory

import (
	"testing"
)

const quinnChat, omarChat, belaChat = "15550001111@s.whatsapp.net", "15550002222@s.whatsapp.net", "15550003333@s.whatsapp.net"

func (r *peopleRig) slug(key string) string {
	f, _ := StoreRegister{DB: r.db}.Would(r.ids[key])
	return f.Slug
}

func (r *peopleRig) said(text, chat string, tags ...string) string {
	r.t.Helper()
	return r.save(fromChat(MemoryEntry{Content: text, Category: "context", Tags: tags}, "whatsapp", chat))
}

// A name written with an initial first ("A Quinn Rao") has no first name "A":
// a note that opens with the article is not about them, and "Quinn" is.
func TestAnInitialIsNoFirstName(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("quinn", "A Quinn Rao", nil, "whatsapp:"+quinnChat)
	r.person("omar", "Omar Haddad", nil, "whatsapp:"+omarChat)
	r.person("bela", "B Bela Kumar", nil, "whatsapp:"+belaChat)
	quinn, bela := "facts/people/"+r.slug("quinn")+"/facts.md", "facts/people/"+r.slug("bela")+"/facts.md"
	for text, chat := range map[string]string{
		"A console sign-in without a second factor hit the Fabrikam account.": quinnChat,
		"On 2026-12-08 the backlog alarm of plan A went off.":                 quinnChat,
		"B.E. I Sem hall tickets are out.":                                    belaChat,
		"Plan B needs a new crane.":                                           belaChat,
	} {
		if got := r.said(text, chat); got == quinn || got == bela {
			t.Errorf("WRONG PERSON: %q went to %s", text, got)
		}
	}
	for _, c := range []struct{ text, chat, tag, want string }{
		{"Quinn likes window seats on trains.", quinnChat, "Quinn", quinn},
		{"Quinn prefers tea.", quinnChat, "", quinn},
		{"Quinn Rao takes the night train.", quinnChat, "", quinn},
		{"A Quinn Rao owns two bicycles.", quinnChat, "", quinn},
		{"A. Quinn Rao owns a canoe.", quinnChat, "", quinn},
		{"Quinn Rao moved to the Pune office in May.", omarChat, "Quinn Rao", quinn},
		{"A. Quinn Rao speaks Tamil.", omarChat, "A. Quinn Rao", quinn},
		{"B. Bela sings in a choir.", belaChat, "", bela},
		{"Bela Kumar plays chess.", omarChat, "Bela Kumar", bela},
	} {
		var tags []string
		if c.tag != "" {
			tags = []string{c.tag}
		}
		if got := r.said(c.text, c.chat, tags...); got != c.want {
			t.Errorf("missed: %q went to %s", c.text, got)
		}
	}
}

// Without its initial a name is nobody's as soon as two people have it, and
// what is left of "K V Rao" is a surname when another Rao is known.
func TestANameWithoutItsInitialIsOnePersons(t *testing.T) {
	who := func(names map[string][]string, name string) string {
		id, _ := WhoIs(names, map[string][]string{})(name)
		return id
	}
	one := func(id string) []string { return []string{id} }
	for _, c := range []struct {
		names      map[string][]string
		name, want string
	}{
		{map[string][]string{"a quinn rao": one("q")}, "Quinn Rao", "q"},
		{map[string][]string{"a quinn rao": one("q")}, "A. Quinn Rao", "q"},
		{map[string][]string{"k v quinn rao": one("q")}, "Quinn Rao", "q"},
		{map[string][]string{"md quinn rao": one("q")}, "Quinn Rao", "q"},
		{map[string][]string{"a quinn rao": one("q"), "b quinn rao": one("z")}, "Quinn Rao", ""},
		{map[string][]string{"a quinn rao": one("q"), "quinn rao": one("z")}, "Quinn Rao", "z"},
		{map[string][]string{"k v rao": one("q")}, "Rao", "q"},
		{map[string][]string{"k v rao": one("q"), "omar rao": one("o")}, "Rao", ""},
		{map[string][]string{"a quinn": one("q"), "quinn baker": one("b")}, "Quinn", ""},
		{map[string][]string{"a quinn rao": one("q")}, "A", ""},
	} {
		if got := who(c.names, c.name); got != c.want {
			t.Errorf("%q in %v is %q, want %q", c.name, c.names, got, c.want)
		}
	}
}

// A first name that is also a word needs more than its capital where a
// sentence begins.
func TestAWordThatBeginsASentenceIsNoName(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	chats := map[string]string{"An Tran": "15550004441@s.whatsapp.net", "Will Baker": "15550004442@s.whatsapp.net", "Jai Mehta": "15550004443@s.whatsapp.net", "Sai Mehta": "15550004444@s.whatsapp.net", "Om Verma": "15550004445@s.whatsapp.net"}
	for name, h := range chats {
		r.person(name, name, nil, "whatsapp:"+h)
	}
	for _, c := range []struct {
		text, who string
		theirs    bool
	}{
		{"An invoice from Fabrikam is overdue.", "An Tran", false},
		{"The crane is late. Will it come on Friday?", "Will Baker", false},
		{"Jai ho, the launch went well.", "Jai Mehta", false},
		{"An Tran likes long walks.", "An Tran", true},
		{"Will Baker owns a boat.", "Will Baker", true},
		{"Jai bhai is on leave until Monday.", "Jai Mehta", true},
		{"Sai said the review is done.", "Sai Mehta", true},
		{"Om moved to the night shift.", "Om Verma", true},
	} {
		got := r.said(c.text, chats[c.who])
		if theirs := got == "facts/people/"+r.slug(c.who)+"/facts.md"; theirs != c.theirs {
			t.Errorf("%q went to %s", c.text, got)
		}
	}
}

// The fact check names the subject of a note as it always did while the
// folders are unset or in shadow, and as the folders do once they are on.
func TestTheSubjectOfAFactIsAsBeforeWithoutTheFolders(t *testing.T) {
	for _, mode := range []PeopleDirsMode{PeopleDirsOff, PeopleDirsShadow, PeopleDirsOn} {
		for _, first := range []string{"subjects", "folders"} {
			r := newPeopleRig(t, PeopleDirsOff)
			r.person("quinn", "A Quinn Rao", nil, "whatsapp:"+quinnChat)
			reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}}
			if first == "subjects" {
				r.f.UseSubjects(reg)
			}
			r.f.UsePeopleDirs(mode, StoreRegister{DB: r.db})
			if first == "folders" {
				r.f.UseSubjects(reg)
			}
			article := fromChat(MemoryEntry{Content: "A console sign-in failed.", Category: "context"}, "whatsapp", quinnChat)
			_, own := reg.Person(article, "")
			_, short := reg.Person(about("Quinn Rao", "Quinn Rao is away."), "Quinn Rao")
			if on := mode == PeopleDirsOn; own == on || short != on {
				t.Errorf("%v, %s first: the article is theirs %v, the short name found %v", mode, first, own, short)
			}
		}
	}
}
