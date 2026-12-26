package memory

import (
	"strings"
	"testing"
	"time"
)

// As internal/chatmemory/extract.go writes what it reads out of a chat: the
// chat is known, who said it is not.
func TestR13AStrangerInAnExtractedChatIsNotTheOperator(t *testing.T) {
	_, reg := subjectStore(t)
	reg.Operator = []string{"Quinn"}
	src := ChatSource("whatsapp", "", "zed@s.whatsapp.net", "", "", time.Now())
	for _, tag := range []string{"Quinn", "operator"} {
		if r := recordOf(MemoryEntry{Content: tag + " is moving to another city", Category: "relationship", Tags: []string{tag, "whatsapp"}, Source: src}, reg); r.Subject == "person:operator" {
			t.Errorf("%q out of a stranger's chat is %s", tag, r.Subject)
		}
	}
}

// In their own chat a first name is the sender's, also when somebody else was
// given it as an alias.
func TestR13AFirstNameInTheirOwnChatIsStillTheirs(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
	r.person("khan", "Omar Khan", nil, "whatsapp:khan@s.whatsapp.net")
	r.alias("omar", "Omar")
	e := fromChat(about("Omar", "Omar is moving to Delhi in May."), "whatsapp", "khan@s.whatsapp.net")
	if got := r.save(e); got != "facts/people/omar-khan/facts.md" {
		t.Errorf("what Omar Khan said of himself went to %s", got)
	}
}

// The same as extracted from their chat, which does not say who wrote it.
func TestR13AFirstNameInAnExtractedChatOfAnotherIsNotTheAliass(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
	r.person("khan", "Omar Khan", nil, "whatsapp:khan@s.whatsapp.net")
	r.alias("omar", "Omar")
	e := about("Omar", "Omar is moving to Delhi in May.")
	e.Source = ChatSource("whatsapp", "", "khan@s.whatsapp.net", "", "", time.Now())
	if got := r.save(e); strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Errorf("a note out of Omar Khan's chat went to %s", got)
	}
}

// More than a first name is whose it was given, also in the chat of another;
// and looking at who that is gives them no folder.
func TestAnAliasSaysMoreThanAFirstName(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
	khan := r.person("khan", "Omar Khan", nil, "whatsapp:khan@s.whatsapp.net")
	r.alias("omar", "Omar bhai")
	e := fromChat(about("Omar bhai", "Omar bhai is moving to Delhi in May."), "whatsapp", "khan@s.whatsapp.net")
	if got := r.save(e); !strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Errorf("a note about Omar bhai went to %s", got)
	}
	if slug, has, err := r.db.PersonSlug(khan); has || err != nil {
		t.Errorf("Omar Khan was given the folder %q (%v)", slug, err)
	}
}

// The directory is read once for all names, and again when it changes.
func TestNamesAreReadOnceUntilTheyChange(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	omar := r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
	r.person("me", "Quinn Adler", nil)
	p := r.m.peopleDirs()
	p.known()
	table := p.table.table
	for range 3 {
		if id, ok := p.named("Omar Haddad", "", ""); !ok || id != omar {
			t.Fatalf("Omar is %q", id)
		}
	}
	if table == nil || p.table.table != table {
		t.Error("the names were read again")
	}
	if _, ok := p.named("Haddu", "", ""); ok {
		t.Fatal("Haddu is somebody already")
	}
	r.alias("omar", "Haddu")
	if id, ok := p.named("Haddu", "", ""); !ok || id != omar {
		t.Errorf("a new alias is %q", id)
	}
}
